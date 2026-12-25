package app

import (
	"context"
	hbdomain "gmha/internal/domain/heartbeat"
	"strings"
	"testing"
	"time"

	recoverydomain "gmha/internal/domain/recovery"
)

func TestRecoveryStateExpirationRequiresAnOldActiveLease(t *testing.T) {
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	oldAttempt := now.Add(-10 * time.Minute)
	freshAttempt := now.Add(-time.Minute)

	if !recoveryStateExpired(recoverydomain.LatestState{InProgress: true, LastAttemptAt: &oldAttempt, UpdatedAt: oldAttempt}, now, 3*time.Minute) {
		t.Fatal("an abandoned recovery must expire")
	}
	if recoveryStateExpired(recoverydomain.LatestState{InProgress: true, LastAttemptAt: &freshAttempt, UpdatedAt: freshAttempt}, now, 3*time.Minute) {
		t.Fatal("an active recovery lease must remain visible")
	}
	if recoveryStateExpired(recoverydomain.LatestState{InProgress: false, LastAttemptAt: &oldAttempt, UpdatedAt: oldAttempt}, now, 3*time.Minute) {
		t.Fatal("an idle state must never be treated as stale recovery")
	}
}

func TestRecoveryNeedsNewHeartbeatAndTaskChannel(t *testing.T) {
	now := time.Now().UTC()
	repo := &instanceViewHeartbeatRepository{items: []hbdomain.LatestStatus{{AgentID: "agent-m", MachineID: "m", CurrentState: hbdomain.StateOnline, LastHeartbeatAt: now}}}
	tasks := NewTaskService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	svc := &RecoveryService{tasks: tasks, heartbeat: NewHeartbeatService(repo, HeartbeatConfig{}, nil, nil, nil)}
	wait := func(start time.Time) error {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		return svc.waitForAgent(ctx, "m", start)
	}
	if err := wait(now); err == nil || !strings.Contains(err.Error(), "任务通道") {
		t.Fatalf("heartbeat alone: %v", err)
	}
	tasks.RegisterAgentForMachineWithCapabilities("agent-m", "m", &recordingArchitectureAgent{}, nil)
	if err := wait(now.Add(time.Second)); err == nil || !strings.Contains(err.Error(), "新") {
		t.Fatalf("stale heartbeat: %v", err)
	}
	if err := wait(now); err != nil {
		t.Fatal(err)
	}
}
