package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gmha/internal/release"
)

type feedTransport func(*http.Request) (*http.Response, error)

func (fn feedTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestReleaseSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.json")
	f := newReleaseFeed(path)
	if f.snapshot().Server != "http://47.106.187.138:9188" {
		t.Fatal(f.snapshot())
	}
	for in, want := range map[string]string{"updates.example.org": "http://updates.example.org:9188", "https://example.org/": "https://example.org", "127.0.0.1:8001": "http://127.0.0.1:8001", "": defaultReleaseServer} {
		if err := f.configure(in); err != nil || newReleaseFeed(path).snapshot().Server != want {
			t.Fatal(in, err)
		}
	}
	for _, in := range []string{"ftp://host", "https://user:secret@host", "http://host/path", "http://host?x=y"} {
		if err := f.configure(in); err == nil {
			t.Fatal(in)
		}
	}
	if f.accept(f.snapshot().Server, []byte("{}")) == nil {
		t.Fatal("unsigned catalog")
	}
}

func TestReleaseDownload(t *testing.T) {
	d := t.TempDir()
	f := newReleaseFeed(filepath.Join(d, "source.json"))
	pkg := &PackageService{settingsPath: filepath.Join(d, "settings.json")}
	if err := pkg.SetStoragePath(filepath.Join(d, "packages")); err != nil {
		t.Fatal(err)
	}
	s := &UpgradeService{packages: pkg, feed: f}
	a, err := release.Describe("gmha-agent-V1.0.1-linux-amd64.bin", strings.NewReader("good"))
	if err != nil {
		t.Fatal(err)
	}
	f.status.Catalog.Items = []release.Artifact{a}
	data := "evil"
	f.client.Transport = feedTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/files/"+a.Name {
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	ctx := context.Background()
	if _, err = s.DownloadRelease(ctx, a.Name); err == nil {
		t.Fatal("wrong hash")
	}
	data = "good"
	item, err := s.DownloadRelease(ctx, a.Name)
	if err != nil || item.SHA256 != a.SHA256 {
		t.Fatal(item, err)
	}
	_, path, err := s.resolvePackage("gmha-agent", a.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("evil"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, _, err = s.resolvePackage("gmha-agent", a.Name); err == nil {
			t.Fatal("tampering after download")
		}
	}
}

func TestReleaseBuiltFeed(t *testing.T) {
	dir := os.Getenv("GMHA_TEST_FEED")
	if dir == "" {
		t.Skip("set GMHA_TEST_FEED to signed build directory")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	f := newReleaseFeed(filepath.Join(d, "source.json"))
	f.client.Transport = feedTransport(func(r *http.Request) (*http.Response, error) {
		var body io.ReadCloser
		switch r.URL.Path {
		case "/v1/latest":
			body = io.NopCloser(bytes.NewReader(raw))
		case "/v1/events":
			body = io.NopCloser(strings.NewReader("data: " + string(raw) + "\n\n"))
		default:
			file, e := os.Open(filepath.Join(dir, filepath.Base(r.URL.Path)))
			if e != nil {
				return nil, e
			}
			body = file
		}
		return &http.Response{StatusCode: 200, Body: body}, nil
	})
	ctx := context.Background()
	f.stream(ctx, defaultReleaseServer)
	if len(newReleaseFeed(f.path).snapshot().Catalog.Items) == 0 {
		t.Fatal("push not cached")
	}
	if err = f.check(ctx); err != nil {
		t.Fatal(err)
	}
	pkg := &PackageService{settingsPath: filepath.Join(d, "settings.json")}
	if err = pkg.SetStoragePath(filepath.Join(d, "store")); err != nil {
		t.Fatal(err)
	}
	s := &UpgradeService{packages: pkg, feed: f}
	for _, a := range f.snapshot().Catalog.Items {
		if a.Component == "manager" && a.OS+"/"+a.Arch != f.snapshot().Platform {
			continue
		}
		item, err := s.DownloadRelease(ctx, a.Name)
		if err != nil {
			t.Fatal(err)
		}
		_, path, err := s.resolvePackage(item.Category, item.Name)
		if err != nil {
			t.Fatal(err)
		}
		if a.Component == "agent" {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err = validateAgentBinary(b, a.Arch); err != nil {
				t.Fatal(err)
			}
		}
		t.Log(item.Name)
	}
}
