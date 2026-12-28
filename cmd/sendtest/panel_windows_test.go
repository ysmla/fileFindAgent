package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"filefindagent/internal/send"
)

type stubControl struct{ state send.Status }

func (s *stubControl) Status() send.Status { return s.state }
func (s *stubControl) Logout(context.Context) error {
	s.state.Bound = false
	return nil
}
func (s *stubControl) SetMaxMiB(n int64) error {
	s.state.MaxMiB = n
	return nil
}
func (s *stubControl) Login(ctx context.Context, show func(string), pin func(context.Context) (string, error)) error {
	show("test-qr")
	code, err := pin(ctx)
	if err != nil {
		return err
	}
	if code != "123456" {
		return errors.New("invalid test PIN")
	}
	s.state.Bound = true
	return nil
}

const testHost = "127.0.0.1:9876"

func request(p *panel, method, path, body string) *http.Request {
	req := httptest.NewRequest(method, "http://"+testHost+path, strings.NewReader(body))
	req.Header.Set("Origin", "http://"+testHost)
	req.Header.Set("X-Panel-Key", p.key)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func check(t *testing.T, p *panel, req *http.Request, code int) string {
	t.Helper()
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)
	if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s got %d, want %d", req.Method, req.URL.Path, w.Code, code)
	}
	return w.Body.String()
}

func TestPanelAccessAndLimit(t *testing.T) {
	s := &stubControl{}
	p := newPanel(t.Context(), s, testHost, "private-root")
	for _, path := range []string{"/", "/settings.js"} {
		r := httptest.NewRequest("GET", "http://"+testHost+path, nil)
		if b := check(t, p, r, 200); strings.Contains(b, p.key) || strings.Contains(b, p.root) {
			t.Fatal("public page contains private state")
		}
	}
	r := request(p, "GET", "/status", "")
	r.Header.Del("X-Panel-Key")
	check(t, p, r, 403)
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("Origin", "https://other.example") },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Set("X-Panel-Key", "wrong") },
		func(r *http.Request) { r.Host = "other.example" },
	} {
		r := request(p, "POST", "/limit", "limit=123")
		mutate(r)
		check(t, p, r, 403)
	}
	for _, bad := range []string{"0", "-1", "1.5", strings.Repeat("9", 1025)} {
		check(t, p, request(p, "POST", "/limit", "limit="+bad), 400)
	}
	if s.state.MaxMiB != 0 {
		t.Fatal("untrusted requests modified settings")
	}
	check(t, p, request(p, "POST", "/limit", "limit=123"), 204)
	if s.state.MaxMiB != 123 {
		t.Fatal(s.state.MaxMiB)
	}
}

func TestPanelQRRefreshAndLogout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &stubControl{}
		p := newPanel(t.Context(), s, testHost, "root")
		resets := 0
		p.resetCore = func() { resets++ }
		check(t, p, request(p, "POST", "/pin", "pin=123456"), 400)
		for range 2 {
			check(t, p, request(p, "POST", "/login", ""), 204)
			synctest.Wait()
			body := check(t, p, request(p, "GET", "/status", ""), 200)
			var state struct {
				QR                string
				Scanning, NeedPIN bool
			}
			if json.Unmarshal([]byte(body), &state) != nil || !state.Scanning || !state.NeedPIN || !strings.HasPrefix(state.QR, "data:image/png;base64,") {
				t.Fatal("missing QR or platform challenge")
			}
		}
		check(t, p, request(p, "POST", "/pin", "pin=123456"), 204)
		synctest.Wait()
		if !s.state.Bound || p.qr != "" || p.pin != nil {
			t.Fatal("binding incomplete or QR retained")
		}
		check(t, p, request(p, "POST", "/login", ""), 409)
		check(t, p, request(p, "POST", "/logout", ""), 400)
		if !s.state.Bound || resets != 0 {
			t.Fatal("logout without confirmation")
		}
		check(t, p, request(p, "POST", "/logout", "confirm=yes"), 204)
		if s.state.Bound || resets != 1 {
			t.Fatal("logout did not reset binding and session")
		}
	})
}
