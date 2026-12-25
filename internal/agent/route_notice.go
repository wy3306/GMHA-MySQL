package agent

import (
	"context"
	"fmt"
	"golang.org/x/net/dns/dnsmessage"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gmha/internal/routehint"
)

func automaticRoute(c Config) bool {
	g, _, e := net.SplitHostPort(c.ManagerGRPCAddr)
	u, w := url.Parse(c.ManagerHTTPAddr)
	return e == nil && w == nil && len(c.ManagerHTTPAddrs) == 1 && len(c.ManagerGRPCAddrs) == 1 && net.ParseIP(g).IsPrivate() && u.Scheme == "http" && u.User == nil && net.ParseIP(u.Hostname()).IsPrivate() && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}

// Do not overwrite operator edits or custom DNS, TLS and failover lists.
func saveRoute(c Config, r routehint.Route) (Config, error) {
	disk, err := LoadConfig(c.configPath)
	if err != nil {
		return c, err
	}
	if !automaticRoute(disk) || disk.MachineID != c.MachineID || disk.AgentID != c.AgentID || disk.routeKey != c.routeKey || disk.ManagerGRPCAddr != c.ManagerGRPCAddr || disk.ManagerHTTPAddr != c.ManagerHTTPAddr {
		return c, fmt.Errorf("Agent 配置已变更，跳过地址覆盖")
	}
	data, err := os.ReadFile(c.configPath)
	if err != nil {
		return c, err
	}
	lines := strings.Split(string(data), "\n")
	foundWeb := false
	for i, line := range lines {
		k, _, _ := strings.Cut(line, ":")
		switch strings.TrimSpace(k) {
		case "manager_grpc_addr":
			lines[i] = "manager_grpc_addr: " + r.GRPC
		case "manager_http_addr":
			lines[i] = "manager_http_addr: http://" + r.Web
			foundWeb = true
		}
	}
	if !foundWeb {
		lines = append(lines, "manager_http_addr: http://"+r.Web, "")
	}
	f, err := os.CreateTemp(filepath.Dir(c.configPath), ".agent-route-*")
	if err != nil {
		return c, err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(strings.Join(lines, "\n"))
	closeErr := f.Close()
	if err != nil {
		return c, err
	}
	if closeErr != nil {
		return c, closeErr
	}
	next, err := LoadConfig(f.Name())
	if err != nil {
		return c, err
	}
	next.configPath = c.configPath
	return next, os.Rename(f.Name(), c.configPath)
}

// Legacy unicast mDNS works on minimal Linux hosts without an Avahi daemon.
// A DNS answer is only a candidate. It never authorizes a configuration change.
func localCandidate(ctx context.Context, c Config) (string, error) {
	name, err := dnsmessage.NewName(c.routeName + ".")
	if err != nil {
		return "", err
	}
	msg := dnsmessage.Message{Header: dnsmessage.Header{ID: 1}, Questions: []dnsmessage.Question{{Name: name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}
	q, err := msg.Pack()
	if err != nil {
		return "", err
	}
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(c.MachineIP)})
	if err != nil {
		return "", err
	}
	defer sock.Close()
	stop := context.AfterFunc(ctx, func() { sock.Close() })
	defer stop()
	sock.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err = sock.WriteToUDP(q, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}); err != nil {
		return "", err
	}
	var buf [2048]byte
	for {
		n, from, e := sock.ReadFromUDP(buf[:])
		if e != nil {
			return "", e
		}
		var reply dnsmessage.Message
		if from.Port != 5353 || !from.IP.IsPrivate() || reply.Unpack(buf[:n]) != nil || !reply.Response {
			continue
		}
		for _, a := range reply.Answers {
			if v, ok := a.Body.(*dnsmessage.AResource); ok && strings.EqualFold(a.Header.Name.String(), name.String()) && from.IP.Equal(net.IP(v.A[:])) {
				u, _ := url.Parse(c.ManagerHTTPAddr)
				return net.JoinHostPort(from.IP.String(), u.Port()), nil
			}
		}
	}
}

func verifiedRoute(ctx context.Context, c Config, web string) (routehint.Route, error) {
	challenge := routehint.Challenge()
	q := url.Values{"agent_id": {c.AgentID}, "machine_id": {c.MachineID}, "challenge": {challenge}}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+web+"/agent/route?"+q.Encode(), nil)
	if err != nil {
		return routehint.Route{}, err
	}
	client := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return routehint.Route{}, err
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 1024))
	host, _, _ := net.SplitHostPort(web)
	r, ok := routehint.Verify(c.routeKey, challenge, c.MachineID, host, b)
	if e != nil || resp.StatusCode != 200 || !ok || r.Web != web {
		return r, fmt.Errorf("Manager %s 地址签名核验失败", web)
	}
	return r, nil
}

func listenWake(ctx context.Context, c Config, wake chan<- string) {
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(c.MachineIP), Port: routehint.Port})
	if err != nil {
		log.Printf("Agent 地址通知不可用: %v", err)
		return
	}
	defer sock.Close()
	stop := context.AfterFunc(ctx, func() { sock.Close() })
	defer stop()
	var buf [1024]byte
	for {
		n, from, e := sock.ReadFromUDP(buf[:])
		if e != nil {
			return
		}
		if r, ok := routehint.Verify(c.routeKey, routehint.Wake, c.MachineID, from.IP.String(), buf[:n]); ok {
			select {
			case wake <- r.Web:
			default:
			}
		}
	}
}

func watchRoute(ctx context.Context, c Config, healthy func() bool, updates chan<- Config) {
	if c.routeKey == "" || !automaticRoute(c) || !net.ParseIP(c.MachineIP).IsPrivate() {
		return
	}
	wake := make(chan string, 1)
	go listenWake(ctx, c, wake)
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	var last time.Time
	first := time.After(4 * time.Second)
	for {
		var web string
		select {
		case <-ctx.Done():
			return
		case web = <-wake:
		case <-first:
		case <-tick.C:
			if healthy() {
				continue
			}
		}
		if time.Since(last) < 2*time.Second {
			continue
		}
		last = time.Now()
		if web == "" {
			if !strings.HasSuffix(c.routeName, ".local") {
				continue
			}
			var e error
			web, e = localCandidate(ctx, c)
			if e != nil {
				log.Printf("Manager 本地发现失败: %v", e)
				continue
			}
		}
		r, e := verifiedRoute(ctx, c, web)
		if e != nil {
			log.Printf("Manager 回连地址核验失败: %v", e)
			continue
		}
		if r.GRPC == c.ManagerGRPCAddr && "http://"+r.Web == c.ManagerHTTPAddr {
			log.Printf("Manager 地址签名核验通过 %s %s", r.GRPC, r.Web)
			continue
		}
		d := net.Dialer{Timeout: 3 * time.Second}
		conn, e := d.DialContext(ctx, "tcp4", r.GRPC)
		if e != nil {
			log.Printf("Manager 新地址探测失败: %v", e)
			continue
		}
		conn.Close()
		next, e := saveRoute(c, r)
		if e != nil {
			log.Printf("Manager 地址保存失败: %v", e)
			continue
		}
		log.Printf("Manager 地址已核验，重新建立双通道 %s %s", r.GRPC, r.Web)
		select {
		case updates <- next:
		case <-ctx.Done():
			return
		}
		c = next
	}
}
