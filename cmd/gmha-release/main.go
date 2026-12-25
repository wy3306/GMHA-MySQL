// gmha-release signs a complete set of current binaries offline, or serves a
// read-only directory. Publishing catalog.json last commits a release.
package main

import (
	"bytes"
	"debug/buildinfo"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"gmha/internal/release"
)

func main() {
	dir := flag.String("dir", "dist/feed", "public directory")
	key := flag.String("sign", "", "offline signing key (sign package arguments and exit)")
	listen := flag.String("listen", ":9188", "HTTP address")
	flag.Parse()
	if *key != "" {
		if err := publish(*dir, *key, flag.Args()); err != nil {
			log.Fatal(err)
		}
		return
	}
	if _, err := readCatalog(*dir); err != nil {
		log.Fatal(err)
	}
	srv := http.Server{Addr: *listen, Handler: handler(*dir), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second, WriteTimeout: 30 * time.Minute}
	log.Fatal(srv.ListenAndServe())
}

func publish(dir, keyPath string, names []string) error {
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	c := release.Catalog{Published: time.Now().Unix()}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if !release.ValidName(name) {
			return fmt.Errorf("invalid filename %q", name)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		a, err := release.Describe(name, f)
		f.Close()
		if err != nil {
			return err
		}
		info, err := buildinfo.ReadFile(path)
		if err != nil {
			return err
		}
		settings := map[string]string{}
		for _, s := range info.Settings {
			settings[s.Key] = s.Value
		}
		want := "gmha/cmd/agent"
		if a.Component == "manager" {
			want = "gmha/cmd/gmha"
		}
		if info.Path != want || settings["GOOS"] != a.OS || settings["GOARCH"] != a.Arch {
			return fmt.Errorf("binary does not match %s", name)
		}
		c.Items = append(c.Items, a)
	}
	raw, err := release.Sign(c, key)
	if err != nil {
		return err
	}
	if _, err = release.Verify(raw); err != nil {
		return err
	}
	path := filepath.Join(dir, "catalog.json")
	if err = os.WriteFile(path+".tmp", raw, 0644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func readCatalog(dir string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	if err != nil {
		return nil, err
	}
	_, err = release.Verify(raw)
	return raw, err
}

func handler(dir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/files/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !release.ValidName(name) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, filepath.Join(dir, name))
	})
	mux.HandleFunc("GET /v1/latest", func(w http.ResponseWriter, r *http.Request) {
		raw, err := readCatalog(dir)
		if err != nil {
			http.Error(w, "catalog unavailable", 503)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.Write(raw)
	})
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		tick := time.NewTicker(25 * time.Second)
		defer tick.Stop()
		var last []byte
		for {
			ctrl := http.NewResponseController(w)
			_ = ctrl.SetWriteDeadline(time.Now().Add(60 * time.Second))
			raw, err := readCatalog(dir)
			if err != nil {
				return
			}
			if !bytes.Equal(raw, last) {
				if _, err = fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
					return
				}
				last = raw
			} else if _, err = fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if ctrl.Flush() != nil {
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-tick.C:
			}
		}
	})
	return mux
}
