package app

import (
	"context"
	"database/sql"
	dyn "gmha/internal/domain/dynamic"
	hb "gmha/internal/domain/heartbeat"
	diag "gmha/internal/domain/sqldiagnostic"
	store "gmha/internal/infrastructure/persistence/sqlite"
	rpc "gmha/pkg/rpc/heartbeat"
	"testing"
	"time"
)

func TestCompactHistory(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	repo := store.NewHeartbeatRepository(store.NewDB(db, store.DialectSQLite))
	repo.EnableRecentTrends()
	if err := repo.Migrate(); err != nil {
		t.Fatal(err)
	}
	s := NewHeartbeatService(repo, HeartbeatConfig{}, nil, nil, nil)
	s.compactHistory = true
	at := time.Now().UTC().Add(-time.Minute)
	req := &rpc.HeartbeatRequest{Identity: rpc.AgentIdentity{AgentID: "a", MachineID: "m", ClusterID: "c"}, Health: rpc.AgentHealth{Overall: "HEALTHY"}}
	send := func(seq uint64, success bool) {
		t.Helper()
		req.Runtime.Seq = seq
		req.Metrics = &dyn.MetricBatchResult{Items: []dyn.MetricResult{{Name: "cpu_usage_percent", Success: success, Value: 42., CollectedAt: at.Add(time.Duration(seq) * time.Second)}}}
		if _, err := s.ProcessHeartbeat(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(query).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: got %d want %d error %v", query, n, want, err)
		}
	}
	for i := 1; i <= 20; i++ {
		send(uint64(i), true)
	}
	send(20, true)
	check("select count(*) from agent_latest_status", 1)
	check("select count(*) from performance_metric_sample", 0)
	check("select count(*) from agent_metric_snapshot", 0)
	send(21, false)
	send(22, false)
	check("select last_seq from agent_last_normal", 20)
	check("select count(*) from performance_metric_sample where success=0", 1)
	check("select count(*) from agent_metric_snapshot where is_abnormal=1", 1)
	send(23, true)
	check("select count(*) from agent_last_normal", 0)
	check("select count(*) from agent_event_log where event_type='health_change'", 2)
	q := hb.MetricSampleQuery{ClusterID: "c", MachineID: "m", Metric: "cpu_usage_percent", StartAt: at, EndAt: time.Now()}
	rows, err := s.MetricSamples(ctx, q)
	if err != nil || len(rows) != 22 || rows[20].Success {
		t.Fatalf("merged samples %d %v", len(rows), err)
	}
	snaps, err := s.MetricHistoryRange(ctx, "c", at, time.Now(), 1)
	if err != nil || len(snaps) != 1 || !snaps[0].Abnormal {
		t.Fatalf("recent snapshot %v %v", snaps, err)
	}
	if err := repo.DeleteByMachineID(ctx, "m"); err != nil {
		t.Fatal(err)
	}
	rows, err = s.MetricSamples(ctx, q)
	if err != nil || len(rows) != 0 {
		t.Fatal("deleted machine still visible", err)
	}
}

func TestCompactDigest(t *testing.T) {
	s := SQLDiagnosticService{compactDigests: true, digests: make(map[string]digestCounter)}
	at := time.Now()
	test := func(sec int, count, errors uint64, want int) {
		t.Helper()
		rows := s.changedDigestSnapshots([]diag.DigestSnapshot{{Digest: "a", Count: count, SumErrors: errors, CollectedAt: at.Add(time.Duration(sec) * time.Second)}}, diag.Config{})
		if len(rows) != want {
			t.Fatalf("at %d: got %d", sec, len(rows))
		}
	}
	test(0, 1, 0, 1)
	test(5, 2, 0, 0)
	test(60, 2, 0, 1)
	test(61, 3, 1, 1)
	test(62, 1, 1, 1)
}
