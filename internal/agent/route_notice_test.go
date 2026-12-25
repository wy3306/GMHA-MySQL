package agent

import (
	"gmha/internal/routehint"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDHCPRouteChange(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent.yaml")
	old := "agent_id: agent-m\nmachine_id: m\nmachine_ip: 192.168.31.211\nmanager_grpc_addr: 192.168.31.170:9100\nmanager_http_addr: http://192.168.31.170:8080\nheartbeat_interval: 5s\n"
	load := func(data string) Config {
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		c, e := LoadConfig(p)
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	c := load(old)
	r := routehint.Route{Machine: "m", GRPC: "192.168.31.112:9100", Web: "192.168.31.112:8080"}
	if _, err := saveRoute(c, r); err != nil {
		t.Fatal(err)
	}
	n, err := LoadConfig(p)
	if err != nil || n.ManagerHTTPAddr != "http://"+r.Web || n.ManagerGRPCAddr != r.GRPC || n.AgentID != c.AgentID {
		t.Fatal(n, err)
	}
	for _, v := range []string{"https://192.168.31.170:8080", "http://manager.local:8080", "http://192.168.31.170:8080,http://192.168.31.171:8080"} {
		if automaticRoute(load(strings.ReplaceAll(old, "http://192.168.31.170:8080", v))) {
			t.Fatal("explicit config selected", v)
		}
		if _, err := saveRoute(c, r); err == nil {
			t.Fatal("concurrent edit overwritten")
		}
	}
}
