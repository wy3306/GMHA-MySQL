package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	sqliteinfra "gmha/internal/infrastructure/persistence/sqlite"
)

const defaultWALLimit = 256 << 20

var walLimitsMB = []int64{0, 16, 32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, -1}
var ErrInvalidWALLimit = errors.New("请选择有效的 WAL 回收阈值")

type walPolicy struct {
	init        sync.Once
	initErr     error
	mu          sync.Mutex
	limit       int64
	message     string
	pending     bool
	waiting     bool
	mode        string
	lastCleanup *time.Time
	wake        chan struct{}
}

func validWALLimit(n int64) bool {
	for _, mb := range walLimitsMB {
		if (mb == -1 && n == -1) || (mb >= 0 && n == mb<<20) {
			return true
		}
	}
	return false
}

func (s *DatabaseMaintenanceService) initWALPolicy() error {
	s.policy.init.Do(func() { s.policy.initErr = s.loadWALPolicy() })
	return s.policy.initErr
}

func (s *DatabaseMaintenanceService) loadWALPolicy() error {
	if s.dialect != sqliteinfra.DialectSQLite || s.filePath == "" {
		return nil
	}
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&s.policy.mode); err != nil {
		return err
	}
	if s.policy.mode != "wal" {
		return nil
	}
	if _, err := s.db.Exec("CREATE TABLE IF NOT EXISTS gmha_wal_policy (id INTEGER PRIMARY KEY CHECK(id=1), limit_bytes INTEGER NOT NULL)"); err != nil {
		return err
	}
	limit := int64(defaultWALLimit)
	err := s.db.QueryRow("SELECT limit_bytes FROM gmha_wal_policy WHERE id=1").Scan(&limit)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if raw, readErr := os.ReadFile(s.pendingPath()); readErr == nil {
		limit, err = strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil {
			return err
		}
		s.policy.pending = true
	} else if !os.IsNotExist(readErr) {
		return readErr
	}
	if !validWALLimit(limit) {
		return ErrInvalidWALLimit
	}
	s.policy.limit = limit
	if s.policy.pending {
		return nil
	}
	conn, err := s.db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	return applyLimit(context.Background(), conn, limit)
}

// journal_size_limit controls retained bytes on WAL reset. The periodic
// checkpoint also handles an already oversized file with no new writes.
func applyLimit(ctx context.Context, conn *sql.Conn, limit int64) error {
	var applied int64
	if err := conn.QueryRowContext(ctx, fmt.Sprintf("PRAGMA journal_size_limit=%d", limit)).Scan(&applied); err != nil {
		return err
	}
	if applied != limit {
		return fmt.Errorf("SQLite WAL limit: requested %d, got %d", limit, applied)
	}
	return nil
}

// A writer may own the only connection for the entire HTTP request.
// Persist the latest request independently until SQLite accepts it.
func (s *DatabaseMaintenanceService) pendingPath() string { return s.filePath + ".wal-limit.pending" }

func (s *DatabaseMaintenanceService) savePending(limit int64) error {
	path := s.pendingPath()
	f, err := os.CreateTemp(filepath.Dir(path), ".wal-limit-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = fmt.Fprintln(f, limit); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (s *DatabaseMaintenanceService) SetWALLimit(ctx context.Context, limit int64) error {
	if !validWALLimit(limit) {
		return ErrInvalidWALLimit
	}
	status, err := s.WALStatus(ctx)
	if err != nil {
		return err
	}
	if !status.Supported {
		return ErrWALCleanupUnsupported
	}
	p := &s.policy
	p.mu.Lock()
	defer p.mu.Unlock()
	if err = s.savePending(limit); err != nil {
		return err
	}
	p.limit = limit
	p.pending = true
	p.waiting = false
	p.message = ""
	select {
	case p.wake <- struct{}{}:
	default:
	}
	return nil
}

func (s *DatabaseMaintenanceService) RunWALMaintenance(ctx context.Context) {
	if s.dialect != sqliteinfra.DialectSQLite || s.filePath == "" {
		return
	}
	if err := s.initWALPolicy(); err != nil || s.policy.mode != "wal" {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		s.checkWAL(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.policy.wake:
		case <-ticker.C:
		}
	}
}

func (s *DatabaseMaintenanceService) checkWAL(ctx context.Context) {
	p := &s.policy
	p.mu.Lock()
	defer p.mu.Unlock()
	if !s.cleaning.CompareAndSwap(false, true) {
		return
	}
	defer s.cleaning.Store(false)
	size, err := maintenanceFileSize(s.filePath + "-wal")
	due := p.limit >= 0 && size > 0 && size >= p.limit
	p.waiting = false
	if err == nil && (p.pending || due) {
		err = s.processWAL(ctx, due)
	}
	if ctx.Err() != nil {
		return
	}
	message := ""
	if err != nil {
		var sqliteErr interface{ Code() int }
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errWALBusy) || (errors.As(err, &sqliteErr) && (sqliteErr.Code()&255 == 5 || sqliteErr.Code()&255 == 6)) {
			p.waiting = true
		} else {
			message = err.Error()
			if message != p.message {
				log.Printf("WAL maintenance: %s", message)
			}
		}
	}
	p.message = message
}

var errWALBusy = errors.New("WAL checkpoint busy")

func (s *DatabaseMaintenanceService) processWAL(ctx context.Context, due bool) error {
	acquire, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	conn, err := s.db.Conn(acquire)
	if err != nil {
		return err
	}
	defer conn.Close()
	// Don't hold up the single Manager connection for the normal 10s busy timeout.
	var timeout int
	if err = conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&timeout); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		return err
	}
	defer func() {
		if _, err := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA busy_timeout=%d", timeout)); err != nil {
			log.Printf("restore busy_timeout: %v", err)
		}
	}()
	p := &s.policy
	if p.pending {
		if _, err = conn.ExecContext(ctx, "INSERT OR REPLACE INTO gmha_wal_policy(id,limit_bytes) VALUES(1,?)", p.limit); err != nil {
			return err
		}
		if err = applyLimit(ctx, conn, p.limit); err != nil {
			return err
		}
		if err = os.Remove(s.pendingPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		p.pending = false
		if p.limit == 0 {
			due = true
		}
	}
	if !due {
		return nil
	}
	var busy, frames, done int
	if err = conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errWALBusy
	}
	now := time.Now().UTC()
	p.lastCleanup = &now
	return nil
}
