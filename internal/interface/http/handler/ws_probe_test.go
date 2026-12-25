package handler

import (
	"gmha/internal/app"
	task "gmha/internal/domain/task"
	"golang.org/x/net/websocket"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWebSocketProbeLifecycle(t *testing.T) {
	s := app.NewTaskService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	server := httptest.NewServer(NewTaskHandler(s).HandleAgentWS())
	defer server.Close()
	conn, err := websocket.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/?agent_id=agent-m&machine_id=m&capabilities="+task.CapabilityTaskPing, "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	var ping task.DispatchEnvelope
	if err = websocket.JSON.Receive(conn, &ping); err != nil || ping.Kind != "agent_ping" || s.IsAgentOnline("agent-m") {
		t.Fatalf("premature registration: %v", err)
	}
	if err = websocket.JSON.Send(conn, task.ReportEnvelope{Kind: "agent_pong", MachineID: "m", AgentID: "agent-m"}); err != nil {
		t.Fatal(err)
	}
	wait := func(want bool) {
		for range 100 {
			if s.IsAgentOnline("agent-m") == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("expected online", want)
	}
	wait(true)
	conn.Close()
	wait(false)
}
