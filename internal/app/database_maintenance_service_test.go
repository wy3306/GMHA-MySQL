package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqliteinfra "gmha/internal/infrastructure/persistence/sqlite"
)

func newWALMaintenanceTestDatabase(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "manager.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`
		pragma journal_mode = wal;
		pragma wal_autocheckpoint = 0;
		create table wal_test (id integer primary key, payload text not null);
	`); err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("wal-data-", 1024)
	for i := 0; i < 64; i++ {
		if _, err := db.Exec(`insert into wal_test(payload) values (?)`, payload); err != nil {
			t.Fatal(err)
		}
	}
	return db, path
}

func TestDatabaseMaintenanceServiceStatusAndCleanup(t *testing.T) {
	db, path := newWALMaintenanceTestDatabase(t)
	service := NewDatabaseMaintenanceService(db, sqliteinfra.DialectSQLite, Config{
		DBPath:         path,
		DatabaseDriver: "sqlite",
	})

	before, err := service.WALStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !before.Supported || before.JournalMode != "wal" {
		t.Fatalf("unexpected WAL status: %+v", before)
	}
	if before.WALBytes == 0 {
		t.Fatalf("expected WAL data before cleanup: %+v", before)
	}

	result, err := service.CleanupWAL(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed || result.Busy != 0 {
		t.Fatalf("cleanup did not complete: %+v", result)
	}
	if result.Before.WALBytes == 0 || result.After.WALBytes != 0 {
		t.Fatalf("WAL was not truncated: before=%d after=%d", result.Before.WALBytes, result.After.WALBytes)
	}
	if result.ReleasedBytes != result.Before.WALBytes {
		t.Fatalf("unexpected released bytes: %+v", result)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() != 0 {
		t.Fatalf("WAL file is not empty: info=%v err=%v", info, err)
	}
}

func TestDatabaseMaintenanceServiceRejectsNonSQLite(t *testing.T) {
	service := NewDatabaseMaintenanceService(nil, sqliteinfra.DialectMySQL, Config{
		DatabaseDriver: "mysql",
		DatabaseDSN:    "gmha:top-secret@tcp(database.internal:3306)/gmha",
	})
	status, err := service.WALStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Supported || status.Driver != "mysql" || status.Reason == "" || status.DatabasePath != "" {
		t.Fatalf("unexpected unsupported status: %+v", status)
	}
	if _, err := service.CleanupWAL(context.Background()); !errors.Is(err, ErrWALCleanupUnsupported) {
		t.Fatalf("expected unsupported cleanup error, got %v", err)
	}
}

func TestDatabaseMaintenanceServiceReportsBusyReader(t *testing.T) {
	db, path := newWALMaintenanceTestDatabase(t)
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	reader.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = reader.Close() })

	tx, err := reader.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow(`select count(*) from wal_test`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into wal_test(payload) values ('newer-than-reader')`); err != nil {
		t.Fatal(err)
	}

	service := NewDatabaseMaintenanceService(db, sqliteinfra.DialectSQLite, Config{DBPath: path, DatabaseDriver: "sqlite"})
	result, err := service.CleanupWAL(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Completed || result.Busy == 0 {
		t.Fatalf("expected a busy checkpoint result, got %+v", result)
	}
	if !strings.Contains(result.Message, "活跃读取事务") {
		t.Fatalf("unexpected busy message: %q", result.Message)
	}
}

func TestDatabaseMaintenanceServiceRejectsConcurrentCleanup(t *testing.T) {
	db, path := newWALMaintenanceTestDatabase(t)
	service := NewDatabaseMaintenanceService(db, sqliteinfra.DialectSQLite, Config{DBPath: path, DatabaseDriver: "sqlite"})
	service.cleaning.Store(true)
	if _, err := service.CleanupWAL(context.Background()); !errors.Is(err, ErrWALCleanupInProgress) {
		t.Fatalf("expected in-progress error, got %v", err)
	}
}

func TestSQLiteMaintenanceFilePathHandlesURIAndMemory(t *testing.T) {
	want := filepath.Join(t.TempDir(), "manager db.sqlite")
	got := sqliteMaintenanceFilePath(Config{DatabaseDSN: "file:" + strings.ReplaceAll(want, " ", "%20") + "?cache=shared"})
	if got != want {
		t.Fatalf("path=%q want=%q", got, want)
	}
	if got := sqliteMaintenanceFilePath(Config{DatabaseDSN: "file:memory-db?mode=memory&cache=shared"}); got != "" {
		t.Fatalf("memory DSN resolved to %q", got)
	}
}

func TestWALPolicyThresholdAndRestart(t *testing.T) {
	db, path := newWALMaintenanceTestDatabase(t)
	ctx := context.Background()
	service := func() *DatabaseMaintenanceService {
		return NewDatabaseMaintenanceService(db, sqliteinfra.DialectSQLite, Config{DBPath: path})
	}
	s := service()
	before, err := s.WALStatus(ctx)
	if err != nil || before.LimitBytes != 256<<20 {
		t.Fatal(before, err)
	}
	if !errors.Is(s.SetWALLimit(ctx, 42), ErrInvalidWALLimit) {
		t.Fatal("accepted invalid threshold")
	}
	for _, limit := range []int64{-1, 16 << 20, 0} {
		if err := s.SetWALLimit(ctx, limit); err != nil {
			t.Fatal(err)
		}
		s = service()
		status, err := s.WALStatus(ctx)
		if err != nil || status.LimitBytes != limit {
			t.Fatal(status, err)
		}
		s.checkWAL(ctx)
		after, err := s.WALStatus(ctx)
		if err != nil || (limit == 0) != (after.WALBytes == 0) {
			t.Fatal(after, err)
		}
	}
}

func TestWALPolicyRetriesAfterReader(t *testing.T) {
	db, path := newWALMaintenanceTestDatabase(t)
	ctx := context.Background()
	s := NewDatabaseMaintenanceService(db, sqliteinfra.DialectSQLite, Config{DBPath: path})
	if err := s.SetWALLimit(ctx, 0); err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow("select count(*) from wal_test").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("insert into wal_test(payload) values('committed')"); err != nil {
		t.Fatal(err)
	}
	s.checkWAL(ctx)
	blocked, err := s.WALStatus(ctx)
	if err != nil || !blocked.Waiting || blocked.AutoError != "" || blocked.WALBytes == 0 {
		t.Fatal(blocked, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	s.checkWAL(ctx)
	after, err := s.WALStatus(ctx)
	if err != nil || after.Waiting || after.LastCleanup == nil || after.AutoError != "" || after.WALBytes != 0 {
		t.Fatal(after, err)
	}
	var total int
	if err := db.QueryRow("select count(*) from wal_test").Scan(&total); err != nil || total != count+1 {
		t.Fatal(total, err)
	}
}

func TestWALPolicyWaitsForSoleWriter(t *testing.T) {
	db, path := newWALMaintenanceTestDatabase(t)
	s := NewDatabaseMaintenanceService(db, sqliteinfra.DialectSQLite, Config{DBPath: path})
	if err := s.initWALPolicy(); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("insert into wal_test(payload) values('held')"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	for _, limit := range []int64{-1, 0} {
		if err = s.SetWALLimit(ctx, limit); err != nil {
			t.Fatal(err)
		}
	}
	go s.RunWALMaintenance(ctx)
	read := func() DatabaseWALStatus {
		st, err := s.WALStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	for !read().Waiting {
		if ctx.Err() != nil {
			t.Fatal("never waited")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := read(); !st.Pending || st.LimitBytes != 0 {
		t.Fatal(st)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for read().LastCleanup == nil {
		if ctx.Err() != nil {
			t.Fatal("never resumed")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st := read(); st.Pending || st.Waiting || st.WALBytes != 0 {
		t.Fatal(st)
	}
	var n int
	if err = db.QueryRow("select count(*) from wal_test where payload='held'").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
