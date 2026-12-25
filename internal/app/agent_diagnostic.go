package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	task "gmha/internal/domain/task"
	"gmha/internal/mysql"
)

type diagnosticWait struct {
	conn   TaskConnection
	result chan task.ReportEnvelope
}

func (s *TaskService) diagnostic(ctx context.Context, q mysql.DiagnosticRequest) (mysql.DiagnosticSample, error) {
	var out mysql.DiagnosticSample
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	spec, err := json.Marshal(q)
	if err != nil {
		return out, err
	}
	s.mu.Lock()
	aid := s.machineAgents[q.Instance.MachineID]
	conn := s.agents[aid]
	if conn == nil {
		s.mu.Unlock()
		return out, errors.New("Agent 任务通道未连接")
	}
	if !s.agentCaps[aid][mysql.DiagnosticProbe] {
		s.mu.Unlock()
		return out, errors.New("当前 Agent 缺少本机 SQL 诊断能力，请在 Agent 管理中升级至支持该功能的版本（本地构建 V0.3.4）")
	}
	if s.diagnostics == nil {
		s.diagnostics = make(map[string]diagnosticWait)
	}
	ch := make(chan task.ReportEnvelope, 1)
	s.diagnostics[id] = diagnosticWait{conn, ch}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.diagnostics, id); s.mu.Unlock() }()
	if err = conn.Send(task.DispatchEnvelope{Kind: mysql.DiagnosticProbe, Task: task.DispatchTask{ID: id, MachineID: q.Instance.MachineID, AgentID: aid, Spec: spec}}); err != nil {
		return out, err
	}
	select {
	case <-ctx.Done():
		return out, ctx.Err()
	case <-time.After(10 * time.Second):
		return out, errors.New("Agent 本机 SQL 采集超时")
	case resp := <-ch:
		if resp.Error != "" {
			return out, errors.New(resp.Error)
		}
		if err = json.Unmarshal(resp.Result, &out); err != nil {
			return out, err
		}
		for i := range out.Sessions {
			out.Sessions[i].Instance = q.Instance
		}
		for i := range out.Events {
			out.Events[i].Instance = q.Instance
		}
		for i := range out.Slow {
			out.Slow[i].Instance = q.Instance
		}
		for i := range out.Digests {
			out.Digests[i].Instance = q.Instance
		}
		return out, nil
	}
}

func (s *TaskService) AcceptDiagnostic(conn TaskConnection, resp task.ReportEnvelope) bool {
	if resp.Kind != mysql.DiagnosticProbe {
		return false
	}
	s.mu.RLock()
	pending, ok := s.diagnostics[resp.TaskID]
	s.mu.RUnlock()
	if ok && pending.conn == conn {
		select {
		case pending.result <- resp:
		default:
		}
	}
	return true
}
