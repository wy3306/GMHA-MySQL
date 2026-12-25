package core

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"gmha/internal/agent/mysqlcheck"
	task "gmha/internal/domain/task"
	"gmha/internal/mysql"
)

func (r *Receiver) diagnostic(ctx context.Context, t task.DispatchTask) (json.RawMessage, error) {
	var q mysql.DiagnosticRequest
	if json.Unmarshal(t.Spec, &q) != nil || q.Instance.MachineID != r.machineID || q.Instance.Port < 1 || q.Instance.Port > 65535 {
		return nil, errors.New("SQL 诊断目标无效")
	}
	cfg, _, err := mysqlcheck.LoadConfig(filepath.Join(r.InstallDir, mysqlcheck.DefaultConfigFile))
	if err != nil {
		return nil, err
	}
	for _, item := range cfg.Instances {
		if item.Port != q.Instance.Port {
			continue
		}
		db, err := mysqlcheck.OpenMonitorDB(item)
		if err != nil {
			return nil, err
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		s, err := (mysql.DiagnosticClient{}).Sample(ctx, db, q)
		if err != nil {
			return nil, err
		}
		// Preserve live data and explicitly flag incomplete history on oversized frames.
		for {
			b, err := json.Marshal(s)
			if err != nil || len(b) < 8<<20 {
				return b, err
			}
			switch {
			case len(s.Events) > 0:
				s.Events = nil
				s.Warnings = append(s.Warnings, "历史事件过大，已跳过")
			case len(s.Digests) > 0:
				s.Digests = nil
				s.Warnings = append(s.Warnings, "摘要过大，已跳过")
			case len(s.Slow) > 0:
				s.Slow = nil
				s.Warnings = append(s.Warnings, "慢日志过大，已跳过")
			default:
				return nil, errors.New("实时会话数据超过传输上限")
			}
		}
	}
	return nil, errors.New("Agent 本机未配置该端口的 MySQL 监控账号")
}

func (r *Receiver) handleDiagnostic(ctx context.Context, t task.DispatchTask, reporter *Reporter) {
	reply := task.ReportEnvelope{Kind: mysql.DiagnosticProbe, TaskID: t.ID}
	select {
	case r.probes <- struct{}{}:
		defer func() { <-r.probes }()
		b, err := r.diagnostic(ctx, t)
		if err != nil {
			reply.Error = err.Error()
		} else {
			reply.Result = b
		}
	default:
		reply.Error = "Agent 诊断采集繁忙"
	}
	_ = reporter.Report(reply)
}
