package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filefindagent/internal/send"
)

// Start the actual loopback server with a fresh, unbound account. Only the
// settings and status endpoints are used; no Weixin requests leave the process.
func TestPanelPersistsLimitPerFolder(t *testing.T) {
	root, other, dir := t.TempDir(), t.TempDir(), t.TempDir()
	for i, tc := range []struct {
		root string
		want int64
	}{{root, 100}, {root, 235}, {other, 100}} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		link := make(chan string, 1)
		done := make(chan error, 1)
		go func() { done <- run(ctx, tc.root, filepath.Join(dir, "app"), func(s string) { link <- s }) }()
		var address string
		select {
		case address = <-link:
		case err := <-done:
			t.Fatal("failed to start", err)
		case <-ctx.Done():
			t.Fatal("timeout")
		}
		u, err := url.Parse(address)
		if err != nil || u.Hostname() != "127.0.0.1" || u.Fragment == "" {
			t.Fatal("invalid local link")
		}
		origin := "http://" + u.Host
		call := func(method, path, body string, want int) send.Status {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Panel-Key", u.Fragment)
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != want {
				t.Fatalf("unexpected status %d", res.StatusCode)
			}
			var st send.Status
			if want == 200 {
				if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
					t.Fatal(err)
				}
			}
			return st
		}
		if st := call("GET", "/status", "", 200); st.MaxMiB != tc.want || st.Bound || st.Connection != "unbound" {
			t.Fatal(st)
		}
		if i == 0 {
			call("POST", "/limit", "limit=235", 204)
			if st := call("GET", "/status", "", 200); st.MaxMiB != 235 {
				t.Fatal(st)
			}
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
