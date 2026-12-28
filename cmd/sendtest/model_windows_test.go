package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestModelSettingsLifecycle(t *testing.T) {
	dir := t.TempDir()
	p := newPanel(t.Context(), &stubControl{}, testHost, "private-root")
	var err error
	p.models, err = loadModelSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	resets := 0
	p.resetCore = func() { resets++ }
	const secret = "sk-test-ABC&%/123"
	form := url.Values{
		"baseURL": {"https://example.test/v1"},
		"model":   {"files-test"}, "apiKey": {secret}, "allowPreview": {"yes"},
	}
	for _, path := range []string{"/model", "/model/test", "/model/clear"} {
		r := request(p, "POST", path, form.Encode())
		r.Header.Del("X-Panel-Key")
		check(t, p, r, 403)
		r = request(p, "POST", path, form.Encode())
		r.Header.Set("Origin", "http://untrusted.example")
		check(t, p, r, 403)
	}
	if _, ok := p.models.Current(); ok || resets != 0 {
		t.Fatal("configuration mutated without permission")
	}
	check(t, p, request(p, "POST", "/model", form.Encode()), 204)
	saved, ok := p.models.Current()
	if !ok || saved.APIKey != secret || !saved.AllowPreview || resets != 1 {
		t.Fatal("settings not applied")
	}
	body := check(t, p, request(p, "GET", "/status", ""), 200)
	var status struct{ Model modelStatus }
	if err := json.Unmarshal([]byte(body), &status); err != nil || !status.Model.HasKey || status.Model.Name != saved.Model ||
		!status.Model.AllowPreview || strings.Contains(body, "APIKey") || strings.Contains(body, "sk-test") {
		t.Fatal("unexpected model status or exposed key")
	}
	encrypted, err := os.ReadFile(p.models.path)
	if err != nil || bytes.Contains(encrypted, []byte("sk-test")) || bytes.Contains(encrypted, []byte(saved.BaseURL)) {
		t.Fatal("unencrypted or missing configuration")
	}
	reloaded, err := loadModelSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, ok := reloaded.Current(); !ok || cfg != saved {
		t.Fatal("configuration lost on restart")
	}
	form.Set("model", "files-test-2")
	form.Del("apiKey")
	form.Del("allowPreview")
	check(t, p, request(p, "POST", "/model", form.Encode()), 204)
	if cfg, ok := p.models.Current(); !ok || cfg.APIKey != secret || cfg.AllowPreview || cfg.Model != "files-test-2" {
		t.Fatal("key retention or preview update failed")
	}
	form.Set("baseURL", "https://other.example.test/v1")
	check(t, p, request(p, "POST", "/model", form.Encode()), 204)
	if cfg, ok := p.models.Current(); !ok || cfg.APIKey != "" {
		t.Fatal("key persisted across endpoint change")
	}
	form.Set("baseURL", "http://unknown.example")
	check(t, p, request(p, "POST", "/model", form.Encode()), 400)
	check(t, p, request(p, "POST", "/model/clear", ""), 400)
	if cfg, ok := p.models.Current(); !ok || cfg.BaseURL != "https://other.example.test/v1" || resets != 3 {
		t.Fatal("invalid request changed active settings")
	}
	check(t, p, request(p, "POST", "/model/clear", "confirm=yes"), 204)
	if _, ok := p.models.Current(); ok || resets != 4 {
		t.Fatal("clear did not reset live configuration")
	}
	if _, err := os.Stat(p.models.path); !os.IsNotExist(err) {
		t.Fatal("saved configuration still exists")
	}
	if err := os.WriteFile(p.models.path, encrypted[:len(encrypted)/2], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadModelSettings(dir); err == nil {
		t.Fatal("corrupted settings must not silently select literal lookup")
	}
}

func TestModelProbeIsolated(t *testing.T) {
	p := newPanel(t.Context(), &stubControl{}, testHost, "private-root")
	var err error
	p.models, err = loadModelSettings(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(raw, []byte("ping")) || bytes.Contains(raw, []byte(p.root)) || bytes.Contains(raw, []byte(p.key)) {
			t.Error("probe should only send synthetic input")
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer sk-test" {
				t.Error("missing saved key for original endpoint")
			}
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"type":"function","id":"1","function":{"name":"ping","arguments":"{}"}}]}}]}`)
		case "/alternate/chat/completions":
			if r.Header.Get("Authorization") != "" {
				t.Error("saved key sent to changed API path")
			}
			http.Error(w, "private provider diagnostic", http.StatusUnauthorized)
		default:
			t.Errorf("unexpected probe URL %q", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	form := url.Values{"baseURL": {api.URL}, "model": {"initial"}, "apiKey": {"sk-test"}}
	check(t, p, request(p, "POST", "/model", form.Encode()), 204)
	form.Del("apiKey")
	form.Set("model", "new")
	check(t, p, request(p, "POST", "/model/test", form.Encode()), 204)
	form.Set("baseURL", api.URL+"/alternate")
	body := check(t, p, request(p, "POST", "/model/test", form.Encode()), 502)
	if cfg, _ := p.models.Current(); cfg.Model != "initial" || cfg.BaseURL != api.URL || strings.Contains(body, "private provider") {
		t.Fatal("probe modified configuration or leaked error details")
	}
}
