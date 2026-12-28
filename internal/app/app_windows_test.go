package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

func startTest(t *testing.T, data string) *App {
	t.Helper()
	a, err := newApp(data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}
func command(t *testing.T, a *App, method string, v any) string {
	t.Helper()
	if v == nil {
		v = struct{}{}
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	result, err := (&Bridge{a}).Dispatch(method, string(b))
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return result
}
func wait(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("timeout waiting for desktop state")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func folder(t *testing.T, p, name string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, name), []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}
func grant(t *testing.T, a *App, roots []root, deny ...string) {
	t.Helper()
	if deny == nil {
		deny = []string{}
	}
	command(t, a, "saveRoots", map[string]any{"roots": roots, "deny": deny})
	wait(t, func() bool {
		for _, v := range a.files.Status() {
			if v.State != "ready" {
				return false
			}
		}
		return true
	})
}
func TestSharedIndexIsolatesWeixin(t *testing.T) {
	data := t.TempDir()
	a := startTest(t, filepath.Join(data, "state"))
	local := folder(t, filepath.Join(data, "local"), "local.txt")
	shared := folder(t, filepath.Join(data, "shared"), "shared.txt")
	private := folder(t, filepath.Join(shared, "private"), "secret.txt")
	grant(t, a, []root{{local, false}, {shared, true}}, private)
	scope := file.Scope{Session: "same"}
	q := file.Query{Extensions: []string{"txt"}}
	all, err := a.files.Search(t.Context(), q, scope)
	if err != nil || !all.Complete || all.Total != 2 {
		t.Fatal(all, err)
	}
	wx, err := a.scope.Search(t.Context(), q, scope)
	if err != nil || len(wx.Items) != 1 || wx.Items[0].Name != "shared.txt" {
		t.Fatal(wx, err)
	}
	if _, err = a.scope.OpenForSend(t.Context(), "same", all.Items[0].Ref); err == nil {
		t.Fatal("local ticket reused by Weixin")
	}
	if _, err = a.scope.GetFileInfo(t.Context(), "same", wx.Items[0].Ref); err != nil {
		t.Fatal(err)
	}
	r, err := a.scope.Search(t.Context(), file.Query{RootIDs: []string{"r1"}}, scope)
	if err != nil || r.Total != 0 {
		t.Fatal("widened remote scope", r, err)
	}
	grant(t, a, []root{{local, false}, {shared, false}}, private)
	if _, err = a.scope.PathForOwner(t.Context(), "same", wx.Items[0].Ref); err == nil {
		t.Fatal("old ticket still valid")
	}
	r, err = a.scope.Search(t.Context(), q, scope)
	if err != nil || r.Total != 0 {
		t.Fatal("empty authorization", r, err)
	}
	if err := validateFolders(settings{Roots: []root{{shared, true}, {private, true}}}, settings{}, a.dataRoot); err == nil {
		t.Fatal("overlapping roots accepted")
	}
}

func TestSettingsRestartAndKeyIsolation(t *testing.T) {
	dir := t.TempDir()
	a := startTest(t, dir)
	started := false
	a.SetDesktop(Desktop{AutoStart: func(b bool) error { started = b; return nil }})
	command(t, a, "savePreferences", preferences{Theme: "dark", AutoStart: true, StartHidden: true, MaxMiB: 33})
	if a.StartHidden() || !started {
		t.Fatal("unexpected first-run behavior")
	}
	command(t, a, "finishSetup", nil)
	command(t, a, "togglePause", nil)
	command(t, a, "saveModel", map[string]string{"baseURL": "https://example.org", "apiKey": "sample-api-key", "name": "one"})
	command(t, a, "saveModel", map[string]string{"baseURL": "https://example.org", "name": "two"})
	data, err := os.ReadFile(filepath.Join(a.dir, "settings.dat"))
	if err != nil || strings.Contains(string(data), "sample-api-key") {
		t.Fatal("unprotected settings", err)
	}
	if s := command(t, a, "state", nil); strings.Contains(s, "sample-api-key") || !strings.Contains(s, `"hasKey":true`) {
		t.Fatal("unexpected state", s)
	}
	a.Close()
	b := startTest(t, dir)
	if !b.Paused() || !b.StartHidden() || b.cfg.Load().Model.APIKey != "sample-api-key" || b.wx.Status().MaxMiB != 33 {
		t.Fatal("settings did not restore")
	}
	command(t, b, "saveModel", map[string]string{"baseURL": "https://example.net", "name": "three"})
	if b.cfg.Load().Model.APIKey != "" {
		t.Fatal("retained key on another endpoint")
	}
	command(t, b, "togglePause", nil)
	if b.Paused() {
		t.Fatal("failed to resume")
	}
	if _, err := (&Bridge{b}).Dispatch("open", `{"id":"C:/arbitrary.txt"}`); err == nil {
		t.Fatal("opened forged card")
	}
	for _, path := range []string{"a.exe", "a.docx.bat", "a.cmd", "a.lnk", "a.ps1", "a.pdf.url"} {
		if canOpen(path) {
			t.Fatal(path)
		}
	}
}

func TestDesktopEndToEnd(t *testing.T) {
	dir := t.TempDir()
	a := startTest(t, filepath.Join(dir, "state"))
	p := folder(t, filepath.Join(dir, "docs"), "invoice.txt")
	grant(t, a, []root{{p, false}})
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if strings.Contains(string(data), `"name":"send_file"`) || strings.Contains(string(data), `"name":"read_file"`) || strings.Contains(string(data), "TestDesktopEndToEnd") {
			t.Error("unexpected protocol")
		}
		tool, args := "search_files", `{"keywords":["invoice"]}`
		switch n.Add(1) {
		case 1:
			tool, args = "ping", "{}"
		case 3:
			tool, args = "show_files", `{"ids":["F1"],"text":"找到了。"}`
		case 4:
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		call := map[string]any{"id": "test", "type": "function", "function": map[string]string{"name": tool, "arguments": args}}
		msg := map[string]any{"role": "assistant", "tool_calls": []any{call}, "reasoning_content": "private-data"}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	defer server.Close()
	m := map[string]string{"baseURL": server.URL, "name": "test"}
	command(t, a, "testModel", m)
	command(t, a, "saveModel", m)
	command(t, a, "ask", map[string]string{"text": "找发票"})
	wait(t, func() bool {
		var state struct{ Busy bool }
		return json.Unmarshal([]byte(command(t, a, "state", nil)), &state) == nil && !state.Busy
	})
	s := command(t, a, "state", nil)
	var snapshot struct {
		Chat         []message
		ChatRevision uint64
	}
	if json.Unmarshal([]byte(s), &snapshot) != nil || len(snapshot.Chat) != 2 || len(snapshot.Chat[1].Files) != 1 || !strings.Contains(s, "search_files") || strings.Contains(s, "private-data") {
		t.Fatal(s)
	}
	if delta := command(t, a, "state", map[string]any{"chatRevision": snapshot.ChatRevision}); strings.Contains(delta, `"chat":`) {
		t.Fatal("unchanged chat was transferred")
	}
	card := snapshot.Chat[1].Files[0]
	var opened string
	a.SetDesktop(Desktop{Open: func(path string) error { opened = path; return nil }})
	command(t, a, "open", map[string]string{"id": card.ID})
	if opened != filepath.Join(p, "invoice.txt") {
		t.Fatal(opened)
	}
	command(t, a, "ask", map[string]string{"text": "继续"})
	wait(t, func() bool { return n.Load() == 4 })
	command(t, a, "stop", nil)
	if !strings.Contains(command(t, a, "state", nil), "已停止") {
		t.Fatal("not stopped")
	}
	command(t, a, "newChat", nil)
	if _, err := a.local.Resolve(context.Background(), card.ID); err == nil {
		t.Fatal("stale file card")
	}
}

type testOutput struct {
	send.Output
	result send.Delivery
	err    error
}

func (o testOutput) SendFile(context.Context, file.Item) (send.Delivery, error) {
	return o.result, o.err
}

func TestDisplayDelivery(t *testing.T) {
	a := startTest(t, t.TempDir())
	for _, step := range []struct {
		out  testOutput
		want string
	}{
		{testOutput{result: send.Failed, err: send.ErrPending}, ""},
		{testOutput{result: send.Submitted}, "已提交至微信"},
		{testOutput{result: send.Uncertain}, "结果不明"},
		{testOutput{result: send.Failed}, "发送失败"},
	} {
		out := observedOutput{step.out, a}
		d, err := out.SendFile(t.Context(), file.Item{Name: "test.txt"})
		if d != step.out.result || err != step.out.err || !strings.Contains(a.lastFile, step.want) || step.want == "" && a.lastFile != "" {
			t.Fatal(d, err, a.lastFile)
		}
	}
}
