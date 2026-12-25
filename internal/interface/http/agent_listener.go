package http

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"gmha/internal/app"
	"gmha/internal/interface/http/handler"
)

// In automatic routing mode, keep the console on loopback and expose only
// Agent transport routes to registered peers on the selected LAN addresses.
func serveAgentHTTP(ctx context.Context, core *app.App, lis net.Listener) {
	host, port, err := net.SplitHostPort(lis.Addr().String())
	if err != nil || !net.ParseIP(host).IsLoopback() || core.RecoveryService == nil || core.RecoveryService.Routes == nil {
		return
	}
	routes := &app.AgentRoutes{}
	tasks := handler.NewTaskHandler(core.TaskService)
	packages := handler.NewPackageHandler(core.PackageService)
	mux := http.NewServeMux()
	mux.Handle("/ws/agent/tasks", tasks.HandleAgentWS())
	mux.HandleFunc("/api/v1/software/packages/", packages.HandleAgentPackageDownload)
	mux.HandleFunc("/api/v1/software/mysql/", tasks.HandleMySQLPackageDownload)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || r.Method != "GET" || (r.URL.Path != "/agent/route" && r.URL.Path != "/ws/agent/tasks" && !strings.HasPrefix(r.URL.Path, "/api/v1/software/")) {
			http.NotFound(w, r)
			return
		}
		agent, ok, err := core.AgentService.GetByIP(r.Context(), ip)
		if err != nil || !ok || !agentPeerAllowed(r, agent.ID, agent.MachineID) {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/agent/route" {
			b := core.RecoveryService.SignedCallback(routes, ip, agent.MachineID, r.URL.Query().Get("challenge"))
			if len(b) == 0 {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(b)
			return
		}
		mux.ServeHTTP(w, r)
	})}

	go core.RecoveryService.NotifyRoutes(ctx, routes)
	defer srv.Close()
	routes.Watch(ctx, core.MachineService, port, func(l net.Listener) {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			log.Printf("Agent task listener: %v", err)
		}
	})
}

func agentPeerAllowed(r *http.Request, agentID, machineID string) bool {
	if agentID == "" || machineID == "" {
		return false
	}
	if r.URL.Path == "/agent/route" || r.URL.Path == "/ws/agent/tasks" {
		q := r.URL.Query()
		return q.Get("agent_id") == agentID && q.Get("machine_id") == machineID
	}
	return strings.HasPrefix(r.URL.Path, "/api/v1/software/mysql/") || strings.HasPrefix(r.URL.Path, "/api/v1/software/packages/")
}
