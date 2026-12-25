package core

import (
	"context"
	"fmt"
	"gmha/internal/mysql"
	"log"
	"net/url"
	"strings"
	"time"

	taskdomain "gmha/internal/domain/task"
	"golang.org/x/net/websocket"
)

// Receiver 是 WebSocket 任务接收器，通过 WebSocket 长连接从管理端接收任务并交给分发器处理。
type Receiver struct {
	InstallDir       string
	probes           chan struct{}
	managerHTTPAddrs []string
	agentID          string
	machineID        string
	dispatcher       *Dispatcher
	OnProbe          func()
	TaskContext      context.Context
}

// NewReceiver 创建一个新的任务接收器实例。
func NewReceiver(managerHTTPAddr, agentID, machineID string, dispatcher *Dispatcher) *Receiver {
	addrs := make([]string, 0, 2)
	for _, addr := range strings.Split(managerHTTPAddr, ",") {
		if addr = strings.TrimSpace(addr); addr != "" {
			addrs = append(addrs, addr)
		}
	}
	return &Receiver{probes: make(chan struct{}, 4),
		managerHTTPAddrs: addrs,
		agentID:          agentID,
		machineID:        machineID,
		dispatcher:       dispatcher,
	}
}

// Run 启动任务接收循环，自动重连 WebSocket 并接收任务。
func (r *Receiver) Run(ctx context.Context) error {
	index := 0
	for {
		if len(r.managerHTTPAddrs) == 0 {
			return fmt.Errorf("manager_http_addr is required")
		}
		err := r.runOnce(ctx, r.managerHTTPAddrs[index%len(r.managerHTTPAddrs)])
		index++
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Printf("task channel disconnected: %v; retry in 3s", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(3 * time.Second):
			}
		}
	}
}

func (r *Receiver) runOnce(ctx context.Context, managerHTTPAddr string) error {
	capabilities := append(
		r.dispatcher.Types(),
		taskdomain.CapabilityMySQLDefaultsFile,
		taskdomain.CapabilityTaskStepResumeV1, taskdomain.CapabilityTaskPing, mysql.DiagnosticProbe,
	)
	wsURL, err := buildTaskWSURL(managerHTTPAddr, r.agentID, r.machineID, capabilities)
	if err != nil {
		return err
	}
	config, err := websocket.NewConfig(wsURL, managerHTTPAddr)
	if err != nil {
		return err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	conn, err := config.DialContext(dialCtx)
	cancel()
	if err != nil {
		return err
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	log.Print("task channel connected")

	reporter := NewReporter(conn, r.agentID, r.machineID)
	for {
		var envelope taskdomain.DispatchEnvelope
		if err := websocket.JSON.Receive(conn, &envelope); err != nil {
			return err
		}
		if envelope.Kind == mysql.DiagnosticProbe {
			go r.handleDiagnostic(ctx, envelope.Task, reporter)
			continue
		}
		if envelope.Kind == "agent_ping" {
			if r.OnProbe != nil {
				r.OnProbe()
			}
			// Older Managers do not send probes. Only enforce the deadline after negotiation.
			conn.SetReadDeadline(time.Now().Add(30 * time.Second))
			if err := reporter.Report(taskdomain.ReportEnvelope{Kind: "agent_pong"}); err != nil {
				return err
			}
			continue
		}
		// 任务中的本地资源下载必须跟随当前实际可用的 Manager 连接。
		// Agent 可能配置了多个地址并从备用地址连接成功，不能继续固定使用首地址。
		taskCtx := ctx
		if r.TaskContext != nil {
			taskCtx = r.TaskContext
		}
		dispatchCtx := WithManagerHTTPAddr(taskCtx, managerHTTPAddr)
		go r.dispatcher.Dispatch(dispatchCtx, envelope, reporter)
	}
}

func buildTaskWSURL(managerHTTPAddr, agentID, machineID string, capabilities []string) (string, error) {
	managerHTTPAddr = strings.TrimSpace(managerHTTPAddr)
	if managerHTTPAddr == "" {
		return "", fmt.Errorf("manager_http_addr is required")
	}
	u, err := url.Parse(managerHTTPAddr)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported manager http scheme %s", u.Scheme)
	}
	u.Path = "/ws/agent/tasks"
	q := u.Query()
	q.Set("agent_id", agentID)
	q.Set("machine_id", machineID)
	if len(capabilities) > 0 {
		q.Set("capabilities", strings.Join(capabilities, ","))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}
