package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filefindagent/internal/adminindex"
	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

// Explicitly opt in. Use a disposable app profile and only read the content
// of the test file. The existing desktop database and Weixin are never opened.
func TestWholeCDrive(t *testing.T) {
	if os.Getenv("FFA_TEST_C_DRIVE") != "1" {
		t.Skip("set FFA_TEST_C_DRIVE=1 to index C:")
	}
	dir := t.TempDir()
	if !strings.EqualFold(filepath.VolumeName(dir), "C:") {
		t.Fatal("set TEMP to a directory on C:")
	}
	key := "全盘验收-" + rand.Text()
	name := key + ".txt"
	docs := folder(t, filepath.Join(dir, "documents"), name)
	target := filepath.Join(docs, name)
	folder(t, filepath.Join(docs, "private"), name)
	folder(t, filepath.Join(docs, ".ssh"), name)
	appData, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	a := startTest(t, filepath.Join(dir, "profile"))
	// The service automatically excludes its own profile. Exclude the real
	// application data too, as the production desktop does.
	started := time.Now()
	command(t, a, "saveRoots", map[string]any{"roots": []root{{"C:\\", true}}, "deny": []string{filepath.Join(appData, "FileFindAgent"), filepath.Join(docs, "private")}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	var status file.Status
	next := time.Now().Add(10 * time.Second)
	for {
		status = a.files.Status()[0]
		if status.State == "partial" || status.State == "ready" {
			break
		}
		if time.Now().After(next) {
			t.Logf("state=%s scanned=%d dirs=%d", status.State, status.Paths, status.Directories)
			next = time.Now().Add(10 * time.Second)
		}
		if ctx.Err() != nil || status.State == "unavailable" || status.State == "offline" {
			t.Fatalf("failed to build C: state=%s", status.State)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("C: initial=%s state=%s files=%d paths=%d dirs=%d skipped_entries=%d directory_issues=%d", time.Since(started).Round(time.Millisecond), status.State, status.Files, status.Paths, status.Directories, status.Skipped, status.IssueCount)
	if status.Files == 0 || (status.State == "partial" && (status.IssueCount == 0 || len(status.Issues) == 0)) {
		t.Fatal("missing files or diagnostics")
	}
	if status.IssueCount > 0 {
		var s struct {
			Volumes []struct {
				GapCount      int
				CanSupplement bool
				Gaps          []file.DirectoryIssue
			}
		}
		if err := json.Unmarshal([]byte(command(t, a, "state", nil)), &s); err != nil || len(s.Volumes) != 1 || s.Volumes[0].GapCount == 0 || len(s.Volumes[0].Gaps) == 0 || len(s.Volumes[0].Gaps) > 200 || s.Volumes[0].Gaps[0].Reason == "" {
			t.Fatal("missing local diagnostics")
		}
		for _, issue := range s.Volumes[0].Gaps {
			switch issue.Path {
			case "C:\\System Volume Information", "C:\\Program Files\\WindowsApps", "C:\\Windows\\System32\\config":
				t.Logf("system directory: %s (%s)", issue.Path, issue.Reason)
			}
		}
		if status.CanSupplement {
			if !s.Volumes[0].CanSupplement {
				t.Fatal("missing admin button eligibility")
			}
			// No UAC interaction in automated tests. Check refusal and a
			// normal-token exchange on the real, unresolved directories.
			for _, cancelled := range []bool{true, false} {
				exchange := file.ScanSupplement
				if cancelled {
					exchange = func(context.Context, []byte) ([]byte, error) { return nil, adminindex.ErrCancelled }
				}
				if err := a.startSupplement("C:", exchange); err != nil {
					t.Fatal(err)
				}
				var state struct{ AdminIndex adminStatus }
				wait(t, func() bool {
					if json.Unmarshal([]byte(command(t, a, "state", nil)), &state) != nil {
						t.Fatal("invalid state")
					}
					return !state.AdminIndex.Busy
				})
				if state.AdminIndex.Failed != cancelled || state.AdminIndex.Message == "" {
					t.Fatal(state.AdminIndex)
				}
			}
			t.Log("supplement button eligible; simulated cancellation and normal-account supplemental scan passed")
			status = a.files.Status()[0]
		}
	}
	scope := file.Scope{Session: "drive-check"}
	q := file.Query{Keywords: []string{key}, Extensions: []string{"txt"}}
	start := time.Now()
	var wx file.Result
	for i := 0; i < 20; i++ {
		var result file.Result
		var e error
		if i%2 == 0 {
			result, e = a.files.Search(ctx, q, scope)
		} else {
			result, e = a.scope.Search(ctx, q, scope)
			wx = result
		}
		if e != nil || !result.Complete || result.Total != 1 || len(result.Items) != 1 || result.Items[0].Name != name || status.IssueCount > 0 && !result.Skipped {
			t.Fatalf("lookup %d complete=%t total=%d skipped=%t reasons=%v error=%v", i, result.Complete, result.Total, result.Skipped, result.Reasons, e)
		}
	}
	t.Logf("20 local/Weixin searches on full drive: mean %s, one accessible result (excluded and sensitive copies omitted)", time.Since(start)/20)
	// Query a normal Windows filename as a separate check outside the fixture.
	if _, err := os.Stat("C:\\Windows\\System32\\notepad.exe"); err == nil {
		r, e := a.files.Search(ctx, file.Query{Keywords: []string{"notepad.exe"}, ParentKeywords: []string{"System32"}}, scope)
		if e != nil || !r.Complete || r.Total < 1 {
			t.Fatalf("system query: total=%d reasons=%v error=%v", r.Total, r.Reasons, e)
		}
		t.Logf("system file query: %d accessible match(es)", r.Total)
	}
	if p, e := a.scope.PathForOwner(ctx, scope.Session, wx.Items[0].Ref); e != nil || !strings.EqualFold(p, target) {
		t.Fatal("unexpected remote path", e)
	}
	// Exercise both tool loops against a local, deterministic provider. Never
	// forward machine paths or real file contents, even to the mock provider.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
			Tools    []struct{ Function struct{ Name string } }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) == 0 {
			w.WriteHeader(400)
			return
		}
		local := false
		for _, tool := range req.Tools {
			if tool.Function.Name == "show_files" {
				local = true
			}
		}
		last := req.Messages[len(req.Messages)-1]
		tool, args := "search_files", map[string]any{"keywords": []string{key}}
		if last.Role == "tool" {
			if strings.Contains(last.Content, "C:\\") {
				t.Error("path leaked into tool output")
			}
			switch {
			case strings.Contains(last.Content, name):
				if local {
					tool, args = "show_files", map[string]any{"ids": []string{"F1"}, "text": "找到了。"}
				} else {
					tool, args = "send_file", map[string]any{"id": "F1"}
				}
			case strings.Contains(last.Content, "submitted"):
				if len(req.Messages) > 7 {
					tool, args = "finish_task", map[string]any{"status": "completed"}
				} else {
					tool, args = "send_message", map[string]any{"text": "1. {{F1.name}}（已发送）", "ranked_ids": []string{"F1"}}
				}
			default:
				w.WriteHeader(400)
				return
			}
		}
		argsJSON, _ := json.Marshal(args)
		call := map[string]any{"id": rand.Text(), "type": "function", "function": map[string]string{"name": tool, "arguments": string(argsJSON)}}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "tool_calls": []any{call}}}}})
	}))
	defer server.Close()
	command(t, a, "saveModel", map[string]string{"baseURL": server.URL, "name": "drive-test"})
	reply, e := a.local.Ask(ctx, "查找测试文件", nil)
	if e != nil || len(reply.Files) != 1 || !strings.EqualFold(reply.Files[0].Path, target) {
		t.Fatal("local chat did not return expected card", e)
	}
	sink := &driveOutput{files: &a.scope, session: scope.Session, target: target}
	result, e := a.runRemote(ctx, send.Message{ID: "drive", SessionID: scope.Session, Text: "发送测试文件", ReceivedAt: time.Now()}, sink)
	if e != nil || sink.count != 1 || result != "任务已完成" {
		t.Fatalf("Weixin mock: result=%s count=%d err=%v", result, sink.count, e)
	}
	t.Log("local chat card and simulated Weixin delivery with verified file handle passed")
	start = time.Now()
	if err := os.Rename(target, target+".renamed"); err != nil {
		t.Fatal(err)
	}
	if f, e := a.scope.OpenForSend(ctx, scope.Session, sink.ref); e == nil {
		f.Close()
		t.Fatal("stale ticket accepted")
	}
	wait(t, func() bool {
		r, e := a.files.Search(ctx, file.Query{Keywords: []string{key}, Extensions: []string{"renamed"}}, scope)
		return e == nil && r.Complete && r.Total == 1
	})
	r, e := a.scope.Search(ctx, q, scope)
	if e != nil || !r.Complete || r.Total != 0 {
		t.Fatal("old filename still available or query blocked")
	}
	t.Logf("stale ticket rejected, rename visible and zero-match search passed after %s", time.Since(start).Round(time.Millisecond))
}

type driveOutput struct {
	files           *remoteFiles
	session, target string
	ref             file.Ref
	count           int
}

func (s *driveOutput) Check(context.Context) ([]string, error) { return nil, nil }
func (s *driveOutput) SendMessage(context.Context, string) (send.Delivery, error) {
	return send.Submitted, nil
}
func (s *driveOutput) SendFile(ctx context.Context, item file.Item) (send.Delivery, error) {
	p, err := s.files.PathForOwner(ctx, s.session, item.Ref)
	if err != nil || !strings.EqualFold(p, s.target) {
		return send.Failed, file.ErrDenied
	}
	f, err := s.files.OpenForSend(ctx, s.session, item.Ref)
	if err != nil {
		return send.Failed, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64))
	if err != nil || string(b) != "sample" {
		return send.Failed, file.ErrStale
	}
	s.ref = item.Ref
	s.count++
	return send.Submitted, nil
}
