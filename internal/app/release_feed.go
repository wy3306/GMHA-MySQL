package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"gmha/internal/release"
)

const defaultReleaseServer = "http://47.106.187.138:9188"
const releaseInterval = 4 * time.Hour

type ReleaseStatus struct {
	Server   string          `json:"server"`
	Checked  string          `json:"checked,omitempty"`
	Error    string          `json:"error,omitempty"`
	Push     bool            `json:"push"`
	Catalog  release.Catalog `json:"catalog"`
	Platform string          `json:"platform"`
}

type feedDisk struct {
	Server  string
	Checked string
	Signed  []byte
}

type releaseFeed struct {
	mu       sync.Mutex
	path     string
	status   ReleaseStatus
	raw      []byte
	changed  chan struct{}
	client   *http.Client
	download sync.Mutex
}

func releaseURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return defaultReleaseServer, nil
	}
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || u.ForceQuery {
		return "", errors.New("请填写 IP 或域名，可包含 http(s) 和端口")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", errors.New("端口必须在 1 到 65535 之间")
		}
	}
	if u.Port() == "" && u.Scheme == "http" {
		u.Host = strings.TrimSuffix(u.Host, ":") + ":9188"
	}
	return u.Scheme + "://" + u.Host, nil
}

func newReleaseFeed(path string) *releaseFeed {
	f := &releaseFeed{path: path, changed: make(chan struct{}, 1), client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	f.status = ReleaseStatus{Server: defaultReleaseServer, Platform: runtime.GOOS + "/" + runtime.GOARCH}
	var disk feedDisk
	if b, e := os.ReadFile(path); e == nil && json.Unmarshal(b, &disk) == nil {
		if server, e := releaseURL(disk.Server); e == nil {
			f.status.Server = server
			if c, e := release.Verify(disk.Signed); e == nil {
				f.raw = disk.Signed
				f.status.Catalog = c
				f.status.Checked = disk.Checked
			}
		}
	}
	return f
}

func (f *releaseFeed) snapshot() ReleaseStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *releaseFeed) save(d feedDisk) error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0700); err != nil {
		return err
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err = os.WriteFile(f.path+".tmp", b, 0600); err != nil {
		return err
	}
	return os.Rename(f.path+".tmp", f.path)
}

func (f *releaseFeed) configure(value string) error {
	server, err := releaseURL(value)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status.Server == server {
		return nil
	}
	if err = f.save(feedDisk{Server: server}); err != nil {
		return err
	}
	f.status = ReleaseStatus{Server: server, Platform: f.status.Platform}
	f.raw = nil
	select {
	case f.changed <- struct{}{}:
	default:
	}
	return nil
}

func (f *releaseFeed) accept(server string, raw []byte) error {
	c, err := release.Verify(raw)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if server != f.status.Server {
		return errors.New("更新源已切换")
	}
	if c.Published < f.status.Catalog.Published || c.Published == f.status.Catalog.Published && !bytes.Equal(raw, f.raw) {
		return errors.New("拒绝过期或冲突的版本清单")
	}
	checked := time.Now().Format(time.RFC3339)
	if err = f.save(feedDisk{server, checked, raw}); err != nil {
		return err
	}
	f.status.Checked = checked
	f.status.Catalog = c
	f.status.Error = ""
	f.raw = raw
	return nil
}

func (f *releaseFeed) get(ctx context.Context, address string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("更新服务 HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (f *releaseFeed) check(ctx context.Context) (err error) {
	server := f.snapshot().Server
	defer func() {
		if err != nil {
			f.mu.Lock()
			if server == f.status.Server {
				f.status.Error = err.Error()
			}
			f.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, err := f.get(ctx, server+"/v1/latest")
	if err != nil {
		return err
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, release.MaxCatalog+1))
	if err != nil {
		return err
	}
	return f.accept(server, raw)
}

func (f *releaseFeed) stream(ctx context.Context, server string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchdog := time.AfterFunc(90*time.Second, cancel)
	defer watchdog.Stop()
	body, err := f.get(ctx, server+"/v1/events")
	if err != nil {
		return
	}
	defer body.Close()
	defer func() { f.mu.Lock(); f.status.Push = false; f.mu.Unlock() }()
	scanner := bufio.NewScanner(body)
	scanner.Buffer(nil, release.MaxCatalog+32)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			if f.accept(server, []byte(line[6:])) != nil {
				return
			}
			f.mu.Lock()
			f.status.Push = f.status.Server == server
			f.mu.Unlock()
		}
		watchdog.Reset(90 * time.Second)
	}
}

// RunReleaseFeed runs only in a serving Manager. UI refreshes read memory.
func (s *UpgradeService) RunReleaseFeed(ctx context.Context) {
	f := s.feed
	for {
		run, cancel := context.WithCancel(ctx)
		server := f.snapshot().Server
		done := make(chan struct{})
		go func() {
			defer close(done)
			for run.Err() == nil {
				f.stream(run, server)
				select {
				case <-run.Done():
					return
				case <-time.After(5 * time.Minute):
				}
			}
		}()
		tick := time.NewTicker(releaseInterval)
		last, _ := time.Parse(time.RFC3339, f.snapshot().Checked)
		if time.Since(last) >= releaseInterval || last.After(time.Now()) {
			_ = f.check(run)
		}
	loop:
		for {
			select {
			case <-ctx.Done():
				break loop
			case <-f.changed:
				break loop
			case <-tick.C:
				_ = f.check(run)
			}
		}
		tick.Stop()
		cancel()
		<-done
		if ctx.Err() != nil {
			return
		}
	}
}

func (s *UpgradeService) UpdateReleaseSource(ctx context.Context, server *string) (ReleaseStatus, error) {
	if server != nil {
		if err := s.feed.configure(*server); err != nil {
			return ReleaseStatus{}, err
		}
	} else if err := s.feed.check(ctx); err != nil {
		return ReleaseStatus{}, err
	}
	return s.feed.snapshot(), nil
}

func (s *UpgradeService) DownloadRelease(ctx context.Context, name string) (PackageItem, error) {
	f := s.feed
	if !f.download.TryLock() {
		return PackageItem{}, errors.New("已有制品正在下载")
	}
	defer f.download.Unlock()
	state := f.snapshot()
	for _, a := range state.Catalog.Items {
		if a.Name != name {
			continue
		}
		if a.Component == "manager" && a.OS+"/"+a.Arch != state.Platform {
			return PackageItem{}, errors.New("Manager 平台不匹配")
		}
		ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
		defer cancel()
		body, err := f.get(ctx, state.Server+"/v1/files/"+a.Name)
		if err != nil {
			return PackageItem{}, err
		}
		defer body.Close()
		tmp, err := os.CreateTemp("", "gmha-download-*")
		if err != nil {
			return PackageItem{}, err
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		got, err := release.Describe(name, io.TeeReader(io.LimitReader(body, a.Size+1), tmp))
		if err != nil {
			return PackageItem{}, err
		}
		if got != a {
			return PackageItem{}, errors.New("安装包大小或 SHA-256 与签名清单不符")
		}
		if _, err = tmp.Seek(0, 0); err != nil {
			return PackageItem{}, err
		}
		current := f.snapshot()
		if current.Server != state.Server || current.Catalog.Published != state.Catalog.Published {
			return PackageItem{}, errors.New("版本清单已变化，请重新选择")
		}
		return s.packages.SaveUploadWithMetadata("gmha-"+a.Component, normalizeComponentArch(a.Arch), name, a.Version, "已验证发布签名与 SHA-256", tmp)
	}
	return PackageItem{}, errors.New("未找到已签名的制品")
}
