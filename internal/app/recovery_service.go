package app

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	agentdomain "gmha/internal/domain/agent"
	hbdomain "gmha/internal/domain/heartbeat"
	machinedomain "gmha/internal/domain/machine"
	recoverydomain "gmha/internal/domain/recovery"
)

// RecoveryExecutor 定义了恢复执行器的接口，通过 SSH 检查和控制 Agent 服务。
type RecoveryExecutor interface {
	Inspect(ctx context.Context, endpoint machinedomain.Endpoint, auth machinedomain.SSHAuth) (string, error)
	Start(ctx context.Context, endpoint machinedomain.Endpoint, auth machinedomain.SSHAuth) (string, error)
	Restart(ctx context.Context, endpoint machinedomain.Endpoint, auth machinedomain.SSHAuth) (string, error)
}

// RecoveryService 是自动恢复服务，负责扫描离线 Agent、创建恢复任务、
// 通过 SSH 检查和重启 Agent 服务、等待心跳恢复。支持冷却抑制机制。
type RecoveryService struct {
	routeKey     ed25519.PrivateKey
	Routes       *AgentRoutes
	tasks        *TaskService
	httpPort     string
	missingSince map[string]time.Time // accessed only by ScanAndRecover
	repo         recoverydomain.Repository
	machineRepo  machinedomain.Repository
	agentRepo    agentdomain.Repository
	heartbeat    *HeartbeatService
	executor     RecoveryExecutor
}

type RecoveryConfig struct {
	ScanInterval        time.Duration
	ConfirmWindow       time.Duration
	WaitHeartbeat       time.Duration
	MinAutoRecoverEvery time.Duration
	StaleStateAfter     time.Duration
	SuppressAfterFails  int
	SuppressFor         time.Duration
	MaxRecentTasks      int
}

type RecoveryView struct {
	ID            string `json:"id"`
	MachineID     string `json:"machine_id"`
	MachineIP     string `json:"machine_ip"`
	Status        string `json:"status"`
	Trigger       string `json:"trigger"`
	Action        string `json:"action"`
	Attempt       int    `json:"attempt"`
	LastError     string `json:"last_error"`
	LastSSHOutput string `json:"last_ssh_output"`
	CreatedAt     string `json:"created_at"`
}

func NewRecoveryService(repo recoverydomain.Repository, machineRepo machinedomain.Repository, agentRepo agentdomain.Repository, heartbeat *HeartbeatService, executor RecoveryExecutor) *RecoveryService {
	return &RecoveryService{repo: repo, machineRepo: machineRepo, agentRepo: agentRepo, heartbeat: heartbeat, executor: executor}
}

func (s *RecoveryService) config() RecoveryConfig {
	return RecoveryConfig{
		ScanInterval:        10 * time.Second,
		ConfirmWindow:       7 * time.Second,
		WaitHeartbeat:       20 * time.Second,
		MinAutoRecoverEvery: 2 * time.Minute,
		StaleStateAfter:     3 * time.Minute,
		SuppressAfterFails:  3,
		SuppressFor:         15 * time.Minute,
		MaxRecentTasks:      20,
	}
}

func (s *RecoveryService) ListRecent(ctx context.Context, limit int) ([]RecoveryView, error) {
	if limit <= 0 {
		limit = s.config().MaxRecentTasks
	}
	items, err := s.repo.ListRecent(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]RecoveryView, 0, len(items))
	for _, item := range items {
		out = append(out, RecoveryView{
			ID:            item.ID,
			MachineID:     item.MachineID,
			MachineIP:     item.MachineIP,
			Status:        string(item.Status),
			Trigger:       string(item.Trigger),
			Action:        string(item.Action),
			Attempt:       item.Attempt,
			LastError:     item.LastError,
			LastSSHOutput: item.LastSSHOutput,
			CreatedAt:     item.CreatedAt.Format("2006-01-02 15:04:05"),
		})
	}
	return out, nil
}

func (s *RecoveryService) LatestSnapshot(ctx context.Context) (map[string]recoverydomain.LatestState, error) {
	items, err := s.repo.ListLatestStates(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]recoverydomain.LatestState, len(items))
	now := time.Now().UTC()
	for _, item := range items {
		if recoveryStateExpired(item, now, s.config().StaleStateAfter) {
			item.InProgress = false
			item.LastResult = "stale recovery state cleared"
			if s.heartbeat != nil {
				hb, ok, heartbeatErr := s.heartbeat.GetByMachineID(ctx, item.MachineID)
				if heartbeatErr == nil && ok && s.channelReady(item.MachineID) && (hb.CurrentState == hbdomain.StateOnline || hb.CurrentState == hbdomain.StateDegraded) {
					item.LastSuccessAt = ptrTime(now)
					item.ConsecutiveFailures = 0
					item.SuppressedUntil = nil
					item.LastResult = "heartbeat restored; stale recovery state cleared"
				}
			}
			if err := s.repo.SaveLatestState(ctx, item); err != nil {
				return nil, err
			}
		}
		out[item.MachineID] = item
	}
	return out, nil
}

func recoveryStateExpired(state recoverydomain.LatestState, now time.Time, staleAfter time.Duration) bool {
	if !state.InProgress || staleAfter <= 0 {
		return false
	}
	reference := state.UpdatedAt
	if state.LastAttemptAt != nil && state.LastAttemptAt.After(reference) {
		reference = *state.LastAttemptAt
	}
	return !reference.IsZero() && !reference.Add(staleAfter).After(now)
}

func (s *RecoveryService) TriggerManualRecoverByIP(ctx context.Context, ip string) (RecoveryView, error) {
	machine, ok, err := s.machineRepo.GetByIP(ctx, ip)
	if err != nil {
		return RecoveryView{}, err
	}
	if !ok {
		return RecoveryView{}, errors.New("machine not found")
	}
	task := recoverydomain.Task{
		ID:          fmt.Sprintf("recovery-%d", time.Now().UnixNano()),
		MachineID:   machine.ID,
		MachineIP:   machine.IP,
		Status:      recoverydomain.StatusPending,
		Trigger:     recoverydomain.TriggerManual,
		Action:      recoverydomain.ActionNone,
		Attempt:     1,
		MaxAttempts: 3,
	}
	if agent, ok, _ := s.agentRepo.GetByMachineID(ctx, machine.ID); ok {
		task.AgentID = agent.ID
	}
	task, err = s.repo.CreateTask(ctx, task)
	if err != nil {
		return RecoveryView{}, err
	}
	// 手动操作应立即返回任务号，让 UI 能展示检查、拉起和心跳等待的实时过程。
	// 执行使用独立上下文，避免浏览器请求结束时取消正在进行的 SSH 恢复。
	go func(task recoverydomain.Task) {
		execCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = s.ExecuteTask(execCtx, task)
	}(task)
	return RecoveryView{
		ID:            task.ID,
		MachineID:     task.MachineID,
		MachineIP:     task.MachineIP,
		Status:        string(task.Status),
		Trigger:       string(task.Trigger),
		Action:        string(task.Action),
		Attempt:       task.Attempt,
		LastError:     task.LastError,
		LastSSHOutput: task.LastSSHOutput,
		CreatedAt:     task.CreatedAt.Format("2006-01-02 15:04:05"),
	}, nil
}

func (s *RecoveryService) ExecuteTask(ctx context.Context, task recoverydomain.Task) (resultErr error) {
	defer func() {
		if resultErr != nil && task.Status != recoverydomain.StatusSuppressed && task.Status != recoverydomain.StatusSucceeded {
			clean, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			task.Status = recoverydomain.StatusFailed
			if task.LastError == "" {
				task.LastError = resultErr.Error()
			}
			_ = s.repo.UpdateTask(clean, task)
		}
	}()
	cfg := s.config()
	lockUntil := time.Now().Add(2 * time.Minute)
	locked, err := s.repo.TryAcquireLock(ctx, task.MachineID, lockUntil)
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("recovery already in progress")
	}
	defer func() {
		// The execution context can be canceled exactly when a recovery times
		// out. Releasing with that canceled context leaves in_progress stuck.
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.repo.ReleaseLock(releaseCtx, task.MachineID)
	}()

	state, _, _ := s.repo.GetLatestState(ctx, task.MachineID)
	// 冷却窗口用于限制后台自动恢复的重复尝试。用户主动点击“手动拉起”
	// 时应明确绕过该限制，否则故障排查期间无法立即再次尝试恢复。
	if task.Trigger != recoverydomain.TriggerManual && state.SuppressedUntil != nil && state.SuppressedUntil.After(time.Now()) {
		task.Status = recoverydomain.StatusSuppressed
		task.LastError = "recovery suppressed by cooldown"
		_ = s.repo.UpdateTask(ctx, task)
		return errors.New(task.LastError)
	}
	state.MachineID = task.MachineID
	state.InProgress = true
	state.LastAttemptAt = ptrTime(time.Now())
	state.LastTaskID = task.ID
	state.LastResult = "executing"
	_ = s.repo.SaveLatestState(ctx, state)

	task.Status = recoverydomain.StatusConfirming
	_ = s.repo.UpdateTask(ctx, task)
	confirmedAfter := time.Now().UTC()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(cfg.ConfirmWindow):
	}
	if hb, ok, _ := s.heartbeat.GetByMachineID(ctx, task.MachineID); ok && !hb.LastHeartbeatAt.Before(confirmedAfter) && s.channelReady(task.MachineID) {
		if hb.CurrentState == hbdomain.StateOnline || hb.CurrentState == hbdomain.StateDegraded {
			task.Status = recoverydomain.StatusSucceeded
			task.LastError = ""
			task.LastSSHOutput = "already recovered during confirmation window"
			if err := s.repo.UpdateTask(ctx, task); err != nil {
				task.Status = recoverydomain.StatusFailed
				return err
			}
			return s.repo.SaveLatestState(ctx, recoverydomain.LatestState{
				MachineID:     task.MachineID,
				InProgress:    false,
				LastSuccessAt: ptrTime(time.Now()),
				LastTaskID:    task.ID,
				LastResult:    "already recovered",
			})
		}
	}

	machine, ok, err := s.machineRepo.GetByID(ctx, task.MachineID)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("machine not found")
	}
	endpoint := machinedomain.Endpoint{IP: machine.IP, SSHPort: machine.SSHPort}
	auth := machinedomain.SSHAuth{User: machine.SSHUser}

	task.Status = recoverydomain.StatusExecuting
	_ = s.repo.UpdateTask(ctx, task)
	inspectOut, err := s.executor.Inspect(ctx, endpoint, auth)
	if err != nil && runtime.GOOS == "darwin" && strings.Contains(err.Error(), "no route to host") {
		err = fmt.Errorf("Manager 无法通过 SSH 连接 %s，请检查路由及 macOS 本地网络权限：%w", machine.IP, err)
	}
	if err == nil && s.Routes != nil {
		addr := s.Routes.Address(machine.IP)
		agent, exists, lookupErr := s.agentRepo.GetByMachineID(ctx, machine.ID)
		repair, canRepair := s.executor.(interface {
			RepairManagerAddresses(context.Context, machinedomain.Endpoint, machinedomain.SSHAuth, string, string, string, string) error
		})
		switch {
		case lookupErr != nil:
			err = lookupErr
		case addr == "":
			err = fmt.Errorf("没有可供 %s 回连的 gRPC 监听地址", machine.IP)
		case !exists || !canRepair:
			err = errors.New("未找到 Agent 安装记录或地址修复器")
		default:
			err = repair.RepairManagerAddresses(ctx, endpoint, auth, machine.ID, agent.InstallDir, addr, s.httpPort)
		}
	}
	if err != nil {
		task.Status = recoverydomain.StatusFailed
		task.LastError = err.Error()
		task.LastSSHOutput = inspectOut
		return s.markFailed(ctx, task)
	}

	action := recoverydomain.ActionRestart
	serviceState := strings.TrimSpace(strings.SplitN(inspectOut, "\n", 2)[0])
	if serviceState == "inactive" || serviceState == "failed" {
		action = recoverydomain.ActionStart
	}
	task.Action = action
	_ = s.repo.UpdateTask(ctx, task)

	startedAt := time.Now().UTC()
	var execOut string
	if action == recoverydomain.ActionStart {
		execOut, err = s.executor.Start(ctx, endpoint, auth)
	} else {
		execOut, err = s.executor.Restart(ctx, endpoint, auth)
	}
	if err != nil {
		task.Status = recoverydomain.StatusFailed
		task.LastError = err.Error()
		task.LastSSHOutput = execOut
		return s.markFailed(ctx, task)
	}

	task.Status = recoverydomain.StatusWaitingHeartbeat
	task.LastSSHOutput = execOut
	deadline := time.Now().Add(cfg.WaitHeartbeat)
	task.HeartbeatDeadline = &deadline
	_ = s.repo.UpdateTask(ctx, task)

	waitCtx, cancel := context.WithTimeout(ctx, cfg.WaitHeartbeat)
	defer cancel()
	if err := s.waitForAgent(waitCtx, task.MachineID, startedAt); err != nil {
		task.Status = recoverydomain.StatusFailed
		task.LastError = err.Error()
		if diagnostics, _ := s.executor.Inspect(ctx, endpoint, auth); diagnostics != "" {
			task.LastSSHOutput = diagnostics
		}
		return s.markFailed(ctx, task)
	}

	task.Status = recoverydomain.StatusSucceeded
	task.LastError = ""
	if err := s.repo.UpdateTask(ctx, task); err != nil {
		task.Status = recoverydomain.StatusFailed
		return err
	}
	return s.repo.SaveLatestState(ctx, recoverydomain.LatestState{
		MachineID:           task.MachineID,
		InProgress:          false,
		LastAttemptAt:       ptrTime(time.Now()),
		LastSuccessAt:       ptrTime(time.Now()),
		ConsecutiveFailures: 0,
		SuppressedUntil:     nil,
		LastTaskID:          task.ID,
		LastResult:          "recovered",
	})
}

func (s *RecoveryService) markFailed(ctx context.Context, task recoverydomain.Task) error {
	state, _, _ := s.repo.GetLatestState(ctx, task.MachineID)
	cfg := s.config()
	state.MachineID = task.MachineID
	state.InProgress = false
	state.LastAttemptAt = ptrTime(time.Now())
	state.ConsecutiveFailures++
	state.LastTaskID = task.ID
	state.LastResult = task.LastError
	if state.ConsecutiveFailures >= cfg.SuppressAfterFails {
		until := time.Now().Add(cfg.SuppressFor)
		state.SuppressedUntil = &until
	}
	return errors.Join(errors.New(task.LastError), s.repo.SaveLatestState(ctx, state))
}

func (s *RecoveryService) TickInterval() time.Duration {
	return s.config().ScanInterval
}

func (s *RecoveryService) ScanAndRecover(ctx context.Context) error {
	if s == nil || s.heartbeat == nil {
		return nil
	}
	machines, err := s.machineRepo.List(ctx)
	if err != nil {
		return err
	}
	for _, machine := range machines {
		if strings.TrimSpace(machine.Cluster) == "" {
			continue
		}
		hb, ok, err := s.heartbeat.GetByMachineID(ctx, machine.ID)
		if err != nil || !ok {
			continue
		}
		online := hb.CurrentState == hbdomain.StateOnline || hb.CurrentState == hbdomain.StateDegraded
		missingChannel := online && !s.channelReady(machine.ID)
		if missingChannel {
			// Allow normal WebSocket reconnection after a Manager restart.
			if s.missingSince == nil {
				s.missingSince = make(map[string]time.Time)
			}
			if s.missingSince[machine.ID].IsZero() {
				s.missingSince[machine.ID] = time.Now()
			}
			if time.Since(s.missingSince[machine.ID]) < time.Minute {
				continue
			}
		} else {
			delete(s.missingSince, machine.ID)
		}
		if online && !missingChannel {
			state, found, err := s.repo.GetLatestState(ctx, machine.ID)
			if err != nil {
				return err
			}
			if found && !state.InProgress && (state.ConsecutiveFailures > 0 || state.SuppressedUntil != nil) && !hb.LastHeartbeatAt.IsZero() && (state.LastAttemptAt == nil || hb.LastHeartbeatAt.After(*state.LastAttemptAt)) {
				state.LastSuccessAt = ptrTime(hb.LastHeartbeatAt)
				state.ConsecutiveFailures = 0
				state.SuppressedUntil = nil
				state.LastResult = "heartbeat restored"
				if err := s.repo.SaveLatestState(ctx, state); err != nil {
					return err
				}
			}
			continue
		}
		if !missingChannel && hb.CurrentState != hbdomain.StateOffline {
			continue
		}
		state, found, err := s.repo.GetLatestState(ctx, machine.ID)
		if err != nil {
			return err
		}
		if found {
			if state.InProgress && !recoveryStateExpired(state, time.Now(), s.config().StaleStateAfter) {
				continue
			}
			if state.SuppressedUntil != nil && state.SuppressedUntil.After(time.Now()) {
				continue
			}
			if state.LastAttemptAt != nil && state.LastAttemptAt.Add(s.config().MinAutoRecoverEvery).After(time.Now()) {
				continue
			}
		}

		task := recoverydomain.Task{
			ID:          fmt.Sprintf("recovery-%d", time.Now().UnixNano()),
			MachineID:   machine.ID,
			MachineIP:   machine.IP,
			Status:      recoverydomain.StatusPending,
			Trigger:     recoverydomain.TriggerOfflineAuto,
			Action:      recoverydomain.ActionNone,
			Attempt:     state.ConsecutiveFailures + 1,
			MaxAttempts: s.config().SuppressAfterFails,
			Reason:      "agent heartbeat offline, auto recovery requested",
		}
		if missingChannel {
			task.Reason = "心跳在线，任务通道已断开超过 1 分钟"
		}
		if agent, ok, _ := s.agentRepo.GetByMachineID(ctx, machine.ID); ok {
			task.AgentID = agent.ID
		}
		task, err = s.repo.CreateTask(ctx, task)
		if err != nil {
			return err
		}
		if err := s.ExecuteTask(ctx, task); err != nil {
			continue
		}
	}
	return nil
}

func ptrTime(t time.Time) *time.Time { return &t }

func (s *RecoveryService) channelReady(id string) bool {
	if s.tasks == nil {
		return true
	}
	ready, _ := s.tasks.MachineAgentReady(id)
	return ready
}
func (s *RecoveryService) waitForAgent(ctx context.Context, id string, started time.Time) error {
	if err := s.heartbeat.WaitForFreshHeartbeat(ctx, id, started, 0); err != nil {
		return fmt.Errorf("未收到新的 Agent 心跳，请检查 manager_grpc_addr：%w", err)
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if s.channelReady(id) {
			hb, ok, err := s.heartbeat.GetByMachineID(ctx, id)
			if err == nil && ok && !hb.LastHeartbeatAt.Before(started) && (hb.CurrentState == hbdomain.StateOnline || hb.CurrentState == hbdomain.StateDegraded) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("已收到心跳，但未同时确认在线状态与任务通道，请检查 manager_http_addr 和 WebSocket 端口")
		case <-ticker.C:
		}
	}
}
