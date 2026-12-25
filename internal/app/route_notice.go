package app

import (
	"context"
	"log"
	"net"
	"time"

	"gmha/internal/routehint"
)

func (s *RecoveryService) callback(web *AgentRoutes, ip, id string) (routehint.Route, bool) {
	if s.Routes == nil || len(s.routeKey) == 0 || !net.ParseIP(ip).IsPrivate() {
		return routehint.Route{}, false
	}
	r := routehint.Route{Machine: id, GRPC: s.Routes.Address(ip), Web: web.Address(ip)}
	host, _, e := net.SplitHostPort(r.GRPC)
	h, _, w := net.SplitHostPort(r.Web)
	return r, e == nil && w == nil && host == h && net.ParseIP(host).IsPrivate()
}

func (s *RecoveryService) SignedCallback(web *AgentRoutes, ip, id, challenge string) []byte {
	r, ok := s.callback(web, ip, id)
	if !ok || !routehint.IsQuery(challenge) {
		return nil
	}
	return r.Sign(s.routeKey, challenge)
}

// Advertise the two bound addresses together. Agents challenge the Manager over
// HTTP before accepting any change, even if the wake packet is replayed.
func (s *RecoveryService) NotifyRoutes(ctx context.Context, web *AgentRoutes) {
	known := map[string]routehint.Route{}
	sent := map[string]time.Time{}
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		machines, e := s.machineRepo.List(ctx)
		if e != nil {
			continue
		}
		next := map[string]routehint.Route{}
		for _, m := range machines {
			r, ok := s.callback(web, m.IP, m.ID)
			if !ok {
				continue
			}
			next[m.IP] = r
			if known[m.IP] == r && (s.channelReady(m.ID) || time.Since(sent[m.IP]) < 30*time.Second) {
				continue
			}
			sent[m.IP] = time.Now()
			host, _, _ := net.SplitHostPort(r.Web)
			conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.ParseIP(host)}, &net.UDPAddr{IP: net.ParseIP(m.IP), Port: routehint.Port})
			if err == nil {
				_, err = conn.Write(r.Sign(s.routeKey, routehint.Wake))
				conn.Close()
			}
			if err != nil {
				log.Printf("通知 Agent %s 回连失败，等待 Agent 主动发现或 SSH 恢复: %v", m.IP, err)
			} else {
				log.Printf("已发送 Agent %s 地址核验请求 grpc=%s web=%s", m.IP, r.GRPC, r.Web)
			}
		}
		known = next
	}
}
