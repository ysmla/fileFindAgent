package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

type step struct{ want, tool, args string }

func done() step {
	return step{"", "finish_task", `{"status":"completed","summary":"已完成。"}`}
}

func waitForClue() step {
	return step{"submitted", "finish_task", `{"status":"waiting","summary":"等待用户补充线索。"}`}
}

func scripted(t *testing.T, f Files, allow bool, steps ...step) *Agent {
	t.Helper()
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(count.Add(1)) - 1
		if i >= len(steps) {
			t.Errorf("unexpected request %d", i)
			w.WriteHeader(400)
			return
		}
		s := steps[i]
		b, err := io.ReadAll(r.Body)
		var in struct {
			Messages []model.Message
			Tools    []model.Tool
		}
		if err != nil || json.Unmarshal(b, &in) != nil || len(in.Messages) < 2 || r.Header.Get("Authorization") != "Bearer test-only" || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("invalid protocol for request %d", i)
			w.WriteHeader(400)
			return
		}
		hasTool := func(name string) bool {
			return slices.ContainsFunc(in.Tools, func(tool model.Tool) bool { return tool.Function.Name == name })
		}
		if s.tool == "classify_followup" {
			if len(in.Tools) != 1 || !hasTool("classify_followup") {
				t.Error("classification must not grant access to files or delivery")
			}
		} else if hasTool("read_file") != allow || !hasTool("send_file") || !hasTool("send_message") || !hasTool("finish_task") {
			t.Error("unexpected output or preview schema")
		}
		last := in.Messages[len(in.Messages)-1]
		if !strings.Contains(last.Content, s.want) {
			t.Errorf("step %d: missing %q in %s", i, s.want, last.Content)
		}
		for _, sensitive := range []string{"private-ref", "private-entity", "private-page", "private-session", "private-message", "private-folder", "api-secret", ".env", "hidden.txt"} {
			if strings.Contains(string(b), sensitive) {
				t.Errorf("sent %s", sensitive)
			}
		}
		call := object{"type": "function", "id": fmt.Sprint("call", i), "function": object{"name": s.tool, "arguments": s.args}}
		msg := object{"role": "assistant", "content": nil, "tool_calls": []object{call}}
		if s.tool == "" {
			msg = object{"role": "assistant", "content": s.args}
		}
		json.NewEncoder(w).Encode(object{"choices": []object{{"message": msg}}})
	}))
	t.Cleanup(func() {
		srv.Close()
		if int(count.Load()) != len(steps) {
			t.Errorf("got %d requests, want %d", count.Load(), len(steps))
		}
	})
	a := New(f, func() (model.Config, bool) {
		return model.Config{Model: "test", APIKey: "test-only", BaseURL: srv.URL, AllowPreview: allow}, true
	})
	t.Cleanup(a.Reset)
	return a
}

// The mock records actual effects in the order the model requested them.
// Only synthetic transport status values cross the model boundary.
type recordedOutput struct {
	texts                  []string
	files                  []file.Item
	events                 []string
	last                   string
	fileStatus, textStatus send.Delivery
	check                  func(context.Context) ([]string, error)
	beforeFile             func(file.Item) error
}

func (o *recordedOutput) Check(ctx context.Context) ([]string, error) {
	if o.check != nil {
		return o.check(ctx)
	}
	return nil, ctx.Err()
}
func (o *recordedOutput) SendMessage(ctx context.Context, text string) (send.Delivery, error) {
	if err := ctx.Err(); err != nil {
		return send.Failed, err
	}
	o.texts = append(o.texts, text)
	o.events = append(o.events, "message")
	if o.textStatus != "" {
		return o.textStatus, nil
	}
	return send.Submitted, nil
}
func (o *recordedOutput) SendFile(ctx context.Context, item file.Item) (send.Delivery, error) {
	if err := ctx.Err(); err != nil {
		return send.Failed, err
	}
	if o.beforeFile != nil {
		if err := o.beforeFile(item); err != nil {
			return send.Failed, err
		}
	}
	o.files = append(o.files, item)
	o.events = append(o.events, "file")
	if o.fileStatus != "" {
		return o.fileStatus, nil
	}
	return send.Submitted, nil
}

func (o *recordedOutput) text() string { return strings.Join(o.texts, "\n") }
func run(t *testing.T, a *Agent, msg send.Message, out *recordedOutput) {
	t.Helper()
	if msg.SessionID == "" {
		msg.SessionID = "private-session"
	}
	if msg.ReceivedAt.IsZero() {
		msg.ReceivedAt = time.Now()
	}
	if msg.ID == "" {
		msg.ID = fmt.Sprintf("private-message-%d", time.Now().UnixNano())
	}
	var err error
	out.last, err = a.Run(t.Context(), msg, out)
	if err != nil {
		t.Fatal(err)
	}
}
func ask(t *testing.T, a *Agent, text string) *recordedOutput {
	t.Helper()
	out := &recordedOutput{}
	run(t, a, send.Message{Text: text}, out)
	return out
}

type fakeFiles struct {
	result  file.Result
	invalid map[file.Ref]error
	search  func(file.Query) file.Result
}

func (f *fakeFiles) PathForOwner(ctx context.Context, owner string, ref file.Ref) (string, error) {
	item, err := f.GetFileInfo(ctx, owner, ref)
	if err != nil {
		return "", err
	}
	return filepath.Join(`D:\private-folder`, item.Name), nil
}

func (f *fakeFiles) Search(_ context.Context, q file.Query, s file.Scope) (file.Result, error) {
	if s.Session != "private-session" {
		return file.Result{}, file.ErrDenied
	}
	if f.search != nil {
		return f.search(q), nil
	}
	return f.result, nil
}
func (f *fakeFiles) GetFileInfo(_ context.Context, owner string, ref file.Ref) (file.Item, error) {
	if err := f.invalid[ref]; err != nil {
		return file.Item{}, err
	}
	for _, item := range f.result.Items {
		if item.Ref == ref && owner == "private-session" {
			return item, nil
		}
	}
	return file.Item{}, file.ErrDenied
}
func (*fakeFiles) OpenForSend(context.Context, string, file.Ref) (*file.Attachment, error) {
	panic("unexpected open")
}
func fake() *fakeFiles {
	items := []file.Item{}
	for i := 1; i <= 3; i++ {
		items = append(items, file.Item{Name: fmt.Sprintf("report%d.txt", i), Ref: file.Ref(fmt.Sprintf("private-ref%d", i)), Entity: fmt.Sprintf("private-entity%d", i)})
	}
	return &fakeFiles{result: file.Result{Items: items, Total: 7, Complete: true}, invalid: map[file.Ref]error{}}
}

func TestModelRequired(t *testing.T) {
	f := fake()
	f.search = func(file.Query) file.Result { t.Error("unexpected automatic lookup"); return f.result }
	a := New(f, func() (model.Config, bool) { return model.Config{}, false })
	defer a.Reset()
	for _, text := range []string{"report1.txt", "你是什么模型", "发第二个", "它在哪", "PDF 的就行"} {
		if r := ask(t, a, text); !strings.Contains(r.text(), "配置模型") || len(r.files) > 0 {
			t.Fatal(r)
		}
	}
}

func TestRealFilesWithModel(t *testing.T) {
	root := t.TempDir()
	put := func(name, text string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("paper01.txt", "很早的研究")
	put("paper02.txt", "目标论文内容。更多段落")
	put(".env", "api-secret")
	put("hidden.txt", "api-secret")
	svc, err := file.New(file.Config{Index: map[string]string{"docs": root}, Search: []string{root}, Send: []string{root}, Deny: []string{filepath.Join(root, "hidden.txt")}, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	until := time.Now().Add(6 * time.Second)
	for svc.Status()[0].State != "ready" {
		if time.Now().After(until) {
			t.Fatal(svc.Status())
		}
		time.Sleep(20 * time.Millisecond)
	}
	a := scripted(t, svc, true,
		step{"论文", "search_files", `{"keywords":["论文"]}`},
		step{`"total":0`, "search_files", `{"extensions":["txt"],"limit":1}`},
		step{`"next_cursor":"P1"`, "search_files", `{"cursor":"P1"}`},
		step{"paper02.txt", "get_file_info", `{"id":"F2"}`},
		step{"paper02.txt", "read_file", `{"id":"F2","limit":6}`},
		step{"目标论文内容", "send_file", `{"id":"F2"}`},
		step{"submitted", "send_message", `{"text":"1. {{F2.name}}（已发送）\n2. {{F1.name}}","ranked_ids":["F2","F1"],"focus_id":"F2"}`},
		done(),
		step{"哪个路径", "send_message", `{"text":"完整路径是 {{F1.path}}","focus_id":"F1"}`},
		done(),
		step{"换一个", "search_files", `{"keywords":["paper01"]}`},
		step{"paper01.txt", "send_message", `{"text":"1. {{F2.name}}","ranked_ids":["F2"]}`},
		done(),
	)
	r := ask(t, a, "帮我找目标论文")
	if len(r.files) != 1 || r.files[0].Name != "paper02.txt" || r.text() != "1. paper02.txt（已发送）\n2. paper01.txt" {
		t.Fatal(r)
	}
	if info := ask(t, a, "这个文件在电脑上哪个路径的"); len(info.files) > 0 || !strings.Contains(info.text(), filepath.Join(root, "paper02.txt")) {
		t.Fatal(info)
	}
	if other := ask(t, a, "换一个，只列出"); len(other.files) > 0 || other.text() != "1. paper01.txt" {
		t.Fatal(other)
	}
}

func TestFollowUpAndNumbering(t *testing.T) {
	f := fake()
	const second = `{"number":2}`
	a := scripted(t, f, false,
		step{"报告", "send_message", `{"text":"哪门课？"}`}, waitForClue(),
		step{"数据库", "search_files", `{"keywords":["report"]}`},
		step{"report1.txt", "send_message", `{"text":"1. {{F3.name}}\n2. {{F2.name}}\n3. {{F1.name}}","ranked_ids":["F3","F2","F1"]}`},
		done(),
		step{"发第二个", "send_file", second}, step{"list_changed", "", "请核对新列表。"},
		step{"发第 2 个", "send_file", second}, step{"submitted", "finish_task", `{"status":"completed","summary":"已提交第二个。"}`},
		step{"第三个", "send_file", `{"number":3}`}, done(),
		step{"第4个", "send_file", `{"number":4}`}, step{"invalid_number", "", "编号无效。"},
		step{"发第二个", "send_file", second}, step{"stale_ref", "", "文件已失效。"},
	)
	if r := ask(t, a, "只列出上次的报告"); r.text() != "哪门课？" || len(r.files) > 0 {
		t.Fatal(r)
	}
	before := time.Now().Add(-time.Second)
	if r := ask(t, a, "数据库"); r.text() != "1. report3.txt\n2. report2.txt\n3. report1.txt" || len(r.files) > 0 {
		t.Fatal(r)
	}
	queued := &recordedOutput{}
	run(t, a, send.Message{Text: "发第二个", ReceivedAt: before}, queued)
	if len(queued.files) > 0 || !strings.Contains(queued.text(), "核对") {
		t.Fatal(queued)
	}
	for _, tc := range []struct{ q, want string }{{"发第 2 个", "report2.txt"}, {"第三个", "report1.txt"}} {
		if r := ask(t, a, tc.q); len(r.files) != 1 || r.files[0].Name != tc.want {
			t.Fatal(tc.q, r)
		}
	}
	if got := ask(t, a, "第4个"); len(got.files) > 0 {
		t.Fatal(got)
	}
	f.invalid["private-ref2"] = file.ErrStale
	if got := ask(t, a, "发第二个"); len(got.files) > 0 || !strings.Contains(got.text(), "失效") {
		t.Fatal(got)
	}
}

func TestToolBoundaries(t *testing.T) {
	f := fake()
	marker := "private-page"
	f.search = func(q file.Query) file.Result {
		if q.ModifiedFrom == nil || q.ModifiedFrom.Location() != time.Local || q.Limit != 2 || q.Sort != "modified_asc" {
			t.Errorf("lost query %#v", q)
		}
		result := f.result
		if q.Cursor == "" {
			result.NextCursor = &marker
		} else if q.Cursor != marker {
			t.Error(q.Cursor)
		}
		return result
	}
	a := scripted(t, f, false,
		step{"报告", "search_files", `{"root_ids":["remote"]}`},
		step{"invalid_query", "search_files", `{"modified_from":"2026-01-01","limit":2,"sort":"modified_asc"}`},
		step{"P1", "search_files", `{"cursor":"P1"}`},
		step{"F3", "read_file", `{"id":"F1"}`},
		step{"invalid_request", "send_file", `{"id":"F1","number":1}`},
		step{"error", "send_file", `{"id":"F1","path":"fake.txt"}`},
		step{"error", "send_file", `{"id":"F4"}`},
		step{"unknown_id", "send_file", `{"id":"F1"}`},
		step{"submitted", "send_message", `{"text":"1. {{F1.name}}","ranked_ids":["F1"]}`}, done(),
		step{"发第一个", "send_file", `{"number":1}`}, step{"", "", "这里还没有列表。"},
		step{"1", "send_file", `{"number":1}`}, step{"", "", "这里还没有列表。"},
	)
	r := ask(t, a, "报告")
	if len(r.files) != 1 || r.files[0].Name != "report1.txt" {
		t.Fatal(r)
	}
	other := &recordedOutput{}
	run(t, a, send.Message{SessionID: "other", Text: "发第一个"}, other)
	if len(other.files) != 0 {
		t.Fatal(other)
	}
	a.Reset()
	if len(ask(t, a, "1").files) != 0 {
		t.Fatal("persisted session")
	}
}

func TestAccessibleMatchWithSkippedEntries(t *testing.T) {
	f := fake()
	f.result.Skipped = true
	f.result.Reasons = []string{"private-folder"}
	a := scripted(t, f, false,
		step{"报告", "search_files", "{}"},
		step{`"skipped":true`, "send_file", `{"id":"F1"}`},
		step{"submitted", "send_message", `{"text":"1. {{F1.name}}（已发送）","ranked_ids":["F1"]}`},
		done(),
	)
	if r := ask(t, a, "发报告"); len(r.files) != 1 || r.files[0].Name != "report1.txt" || !strings.Contains(r.text(), "已发送") {
		t.Fatal(r)
	}
}

func TestIncompleteAndUnavailable(t *testing.T) {
	for reason, want := range map[string]string{"offline": "离线", "building": "建立", "coverage_gap": "访问权限", "timeout": "超时"} {
		f := fake()
		f.result.Complete, f.result.Reasons = false, []string{reason}
		a := scripted(t, f, false, step{"报告", "search_files", "{}"})
		if r := ask(t, a, "报告"); len(r.files) > 0 || !strings.Contains(r.text(), want) {
			t.Fatal(reason, r)
		}
	}
	f := fake()
	f.invalid["private-ref1"] = file.ErrDenied
	a := scripted(t, f, false,
		step{"报告", "search_files", "{}"},
		step{"F1", "send_file", `{"id":"F1"}`}, step{"", "", "该文件不可用，未发送。"},
	)
	if r := ask(t, a, "报告"); len(r.files) > 0 || !strings.Contains(r.text(), "未发送") {
		t.Fatal("must not substitute second candidate", r)
	}
}

func TestLateCompletionCannotAuthorizeSend(t *testing.T) {
	f := fake()
	release := make(chan struct{})
	f.search = func(file.Query) file.Result {
		// Simulate an OS call that ignores cancellation. Bound the wait so
		// regressions in deadline handling cannot hang the entire test suite.
		select {
		case <-release:
		case <-time.After(3 * time.Second):
			t.Error("the task waited for the blocked search past its deadline")
		}
		return f.result
	}
	a := scripted(t, f, false, step{"查询", "search_files", "{}"}, step{"发第二个", "send_file", `{"number":2}`}, step{"", "", "没有列表。"})
	a.timeout = 500 * time.Millisecond
	r := ask(t, a, "查询")
	close(release)
	if !strings.Contains(r.text(), "补充") || len(r.files) != 0 {
		t.Fatal(r)
	}
	select {
	case a.slot <- struct{}{}:
		<-a.slot
	case <-time.After(time.Second):
		t.Fatal("worker did not exit")
	}
	if len(ask(t, a, "发第二个").files) != 0 {
		t.Fatal("timed out task changed numbering")
	}
}

func TestTimeoutAndReset(t *testing.T) {
	started := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()
	a := New(fake(), func() (model.Config, bool) { return model.Config{BaseURL: server.URL, Model: "m"}, true })
	defer a.Reset()
	if a.timeout != 90*time.Second {
		t.Fatal("unexpected timeout")
	}
	a.timeout = 200 * time.Millisecond
	if r := ask(t, a, "论文"); !strings.Contains(r.text(), "补充") || len(r.files) > 0 {
		t.Fatal(r)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("model request never started")
	}
	select {
	case a.slot <- struct{}{}:
		<-a.slot
	case <-time.After(time.Second):
		t.Fatal("timeout did not cancel model")
	}
	a.timeout = 5 * time.Second
	go func() { <-started; a.Reset() }()
	if r := ask(t, a, "论文"); !strings.Contains(r.text(), "变更") {
		t.Fatal(r)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.Run(ctx, send.Message{SessionID: "x", Text: "1"}, &recordedOutput{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
