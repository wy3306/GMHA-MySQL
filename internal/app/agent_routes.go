package app

import (
	"context"
	"log"
	"net"
	"sync"
	"time"
)

// AgentRoutes tracks only addresses the Manager has successfully bound.
// Never send an old configured IP to a machine after a DHCP change.
type AgentRoutes struct {
	mu      sync.RWMutex
	targets map[string]string
}

func (r *AgentRoutes) Address(ip string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.targets[ip]
}

func (r *AgentRoutes) Watch(ctx context.Context, machines *MachineService, port string, serve func(net.Listener)) {
	listeners := make(map[string]net.Listener)
	defer func() {
		for _, l := range listeners {
			l.Close()
		}
	}()
	refresh := func() {
		items, err := machines.ListMachines(ctx)
		if err != nil {
			log.Printf("Agent route refresh: %v", err)
			return
		}
		locals := managerLocalIPv4Addrs()
		desired := map[string]bool{}
		targets := map[string]string{}
		for _, m := range items {
			target := parseTargetIPv4(m.IP)
			candidates := selectManagerHostCandidates(target, "", locals, routeSourceIPv4(target))
			if len(candidates) == 0 {
				continue
			}
			addr := net.JoinHostPort(candidates[0], port)
			if listeners[addr] == nil {
				l, err := net.Listen("tcp4", addr)
				if err != nil {
					log.Printf("Agent listener %s: %v", addr, err)
					continue
				}
				listeners[addr] = l
				log.Printf("Agent transport listening on %s", addr)
				go serve(l)
			}
			desired[addr] = true
			targets[m.IP] = addr
		}
		r.mu.Lock()
		r.targets = targets
		r.mu.Unlock()
		for addr, l := range listeners {
			if !desired[addr] {
				l.Close()
				delete(listeners, addr)
			}
		}
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	refresh()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			refresh()
		}
	}
}
