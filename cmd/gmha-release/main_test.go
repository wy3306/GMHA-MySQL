package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gmha/internal/release"
)

func TestFeedReadOnly(t *testing.T) {
	dir := t.TempDir()
	h := handler(dir)
	for _, path := range []string{"/v1/files/sign.key", "/v1/files/catalog.json", "/v1/latest"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code < 400 {
			t.Fatal(path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/latest", nil))
	if w.Code != 405 {
		t.Fatal(w.Code)
	}
}

func TestReleaseHTTP(t *testing.T) {
	dir := os.Getenv("GMHA_TEST_FEED")
	if dir == "" {
		t.Skip("set GMHA_TEST_FEED to signed build directory")
	}
	h := handler(dir)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/latest", nil))
	raw := w.Body.Bytes()
	c, err := release.Verify(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // exit the stream immediately after the initial flush
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/v1/events", nil))
	if !w.Flushed || !bytes.Equal(w.Body.Bytes(), []byte("data: "+string(raw)+"\n\n")) {
		t.Fatal("push differs from latest")
	}
	for _, a := range c.Items {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/files/"+a.Name, nil))
		got, err := release.Describe(filepath.Base(a.Name), w.Body)
		if w.Code != 200 || err != nil || got != a {
			t.Fatal(a.Name, w.Code, err)
		}
	}
}
