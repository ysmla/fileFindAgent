package localchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
)

const (
	folder = "D:\\private-location\\"
	body   = "preview payload"
)

type fixture struct {
	offline, stale bool
	previews       int
	session        string
}

func (f *fixture) Search(_ context.Context, q file.Query, scope file.Scope) (file.Result, error) {
	if scope.Session == "" || !slices.Equal(q.Keywords, []string{"项目"}) || q.ModifiedFrom == nil || q.ModifiedFrom.Format(time.DateOnly) != "2026-10-03" {
		return file.Result{}, file.ErrInvalid
	}
	f.session = scope.Session
	return file.Result{Complete: !f.offline, Reasons: []string{"offline"}, Total: 2, Items: []file.Item{
		{Ref: "private-ref1", Entity: "private-entity1", Name: "项目甲.txt", Size: int64(len(body))},
		{Ref: "private-ref2", Entity: "private-entity2", Name: "项目乙.txt", Size: 567},
	}}, nil
}

func (f *fixture) GetFileInfo(_ context.Context, s string, ref file.Ref) (file.Item, error) {
	if f.stale || s == "" || s != f.session {
		return file.Item{}, file.ErrStale
	}
	switch ref {
	case "private-ref1":
		return file.Item{Ref: ref, Entity: "private-entity1", Name: "项目甲.txt", Size: int64(len(body))}, nil
	case "private-ref2":
		return file.Item{Ref: ref, Entity: "private-entity2", Name: "项目乙.txt", Size: 567}, nil
	}
	return file.Item{}, file.ErrDenied
}
func (f *fixture) PathForOwner(ctx context.Context, s string, ref file.Ref) (string, error) {
	i, err := f.GetFileInfo(ctx, s, ref)
	if err != nil {
		return "", err
	}
	return folder + i.Name, nil
}

type document struct{ *strings.Reader }

func (document) Close() error { return nil }

func (f *fixture) OpenForSend(ctx context.Context, s string, ref file.Ref) (*file.Attachment, error) {
	f.previews++
	i, err := f.GetFileInfo(ctx, s, ref)
	if err != nil {
		return nil, err
	}
	return &file.Attachment{ReadSeekCloser: document{strings.NewReader(body)}, Name: i.Name, Size: i.Size}, nil
}

type response struct{ want, tool, content string }

const search = `{"keywords":["项目"],"modified_from":"2026-10-03"}`

func scripted(t *testing.T, f *fixture, preview bool, script ...response) *Agent {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		if i >= len(script) {
			t.Errorf("extra model call %d", i)
			w.WriteHeader(400)
			return
		}
		step := script[i]
		b, err := io.ReadAll(r.Body)
		var req struct {
			Messages []model.Message
			Tools    []model.Tool
		}
		if err != nil || json.Unmarshal(b, &req) != nil || len(req.Messages) < 2 {
			t.Error("invalid request")
			w.WriteHeader(400)
			return
		}
		has := func(name string) bool {
			return slices.ContainsFunc(req.Tools, func(tool model.Tool) bool { return tool.Function.Name == name })
		}
		if len(req.Tools) > 4 || has("send_file") || has("send_message") || !has("show_files") || has("read_file") != preview {
			t.Errorf("unexpected schema %v", req.Tools)
		}
		for _, s := range []string{"private-entity", "private-ref", "private-location", "test-key"} {
			if strings.Contains(string(b), s) {
				t.Errorf("model saw %s", s)
			}
		}
		last := req.Messages[len(req.Messages)-1]
		if !strings.Contains(last.Content, step.want) {
			t.Errorf("call %d wanted %s in %s", i, step.want, last.Content)
		}
		if last.Role == "user" {
			for _, s := range []string{body, "hidden reasoning", "internal explanation"} {
				if strings.Contains(string(b), s) {
					t.Errorf("history disclosed %s", s)
				}
			}
		}
		msg := object{"role": "assistant", "reasoning_content": "hidden reasoning", "content": step.content}
		if step.tool != "" {
			msg["content"] = "internal explanation"
			msg["tool_calls"] = []object{{"id": fmt.Sprint("call", i), "type": "function", "function": object{"name": step.tool, "arguments": step.content}}}
		}
		json.NewEncoder(w).Encode(object{"choices": []object{{"message": msg}}})
	}))
	a := New(f, func() (model.Config, bool) {
		return model.Config{Model: "test", APIKey: "test-key", BaseURL: srv.URL, AllowPreview: preview}, true
	})
	t.Cleanup(func() {
		a.Reset()
		srv.Close()
		if int(n.Load()) != len(script) {
			t.Errorf("expected %d calls, got %d", len(script), n.Load())
		}
	})
	return a
}

func TestChatScopedCardsAndRecall(t *testing.T) {
	f := new(fixture)
	a := scripted(t, f, true,
		response{"查找", "search_files", search},
		response{"项目甲", "read_file", `{"id":"F1"}`},
		response{body, "get_file_info", `{"id":"F2"}`},
		response{"项目乙", "show_files", `{"ids":["F2","F1"],"text":"找到两份文件。" }`},
		response{`"number":2`, "show_files", `{"ids":["F2"],"text":"这是第二份。" }`},
		response{`"unavailable":true`, "", "<think>hidden reasoning</think>已过期。"},
	)
	var progress []Step
	got, err := a.Ask(t.Context(), "查找", func(s Step) { progress = append(progress, s) })
	if err != nil || len(got.Files) != 2 || got.Files[0].Name != "项目乙.txt" || got.Files[1].Path != folder+"项目甲.txt" || got.Text != "找到两份文件。" || f.previews != 1 {
		t.Fatalf("unexpected reply %+v %v", got, err)
	}
	if !slices.Equal(got.Steps, progress) || len(progress) != 5 || !strings.Contains(progress[1].Args, "项目") || !strings.Contains(progress[1].Result, "2") || !strings.Contains(progress[2].Result, "15") {
		t.Fatalf("bad steps %+v", progress)
	}
	for _, s := range []string{body, "private-ref", "private-entity", "hidden reasoning", "internal explanation", "test-key"} {
		if strings.Contains(encode(got), s) {
			t.Errorf("renderer saw %s", s)
		}
	}
	next, err := a.Ask(t.Context(), "第二份呢", nil)
	if err != nil || len(next.Files) != 1 || next.Files[0].Name != "项目甲.txt" || next.Files[0].ID == got.Files[1].ID {
		t.Fatalf("follow-up %+v %v", next, err)
	}
	id := got.Files[0].ID
	if path, err := a.Resolve(t.Context(), id); err != nil || path != got.Files[0].Path {
		t.Fatalf("path %q %v", path, err)
	}
	for _, invalid := range []string{folder + "项目乙.txt", "private-ref2", "F1", ""} {
		if path, err := a.Resolve(t.Context(), invalid); err == nil || path != "" {
			t.Fatalf("invalid handle accepted: %s", invalid)
		}
	}
	f.stale = true
	if _, err := a.Resolve(t.Context(), id); err == nil {
		t.Error("stale handle accepted")
	}
	final, err := a.Ask(t.Context(), "文件还在吗", nil)
	if err != nil || final.Text != "已过期。" {
		t.Fatalf("bad response %+v %v", final, err)
	}
	f.stale = false
	a.Reset()
	if _, err := a.Resolve(t.Context(), id); err == nil {
		t.Error("old handle survived reset")
	}
}

func TestDeniedToolsAndBadCards(t *testing.T) {
	f := new(fixture)
	a := scripted(t, f, false,
		response{"请求", "search_files", search},
		response{"项目乙", "read_file", `{"id":"F1"}`},
		response{"unknown_tool", "send_file", `{"id":"F1"}`},
		response{"unknown_tool", "show_files", `{"ids":["F1","F1"],"text":"sensitive"}`},
		response{"use_show_files_alone", "show_files", `{"ids":["F2","F9"],"text":"sensitive"}`},
		response{"use_show_files_alone", "", "无法完成"},
	)
	got, err := a.Ask(t.Context(), "请求", nil)
	if err != nil || f.previews != 0 || len(got.Files) != 0 || strings.Contains(encode(got), "sensitive") {
		t.Fatalf("unexpected effects %+v %v", got, err)
	}
}

func TestIncompleteSearch(t *testing.T) {
	f := &fixture{offline: true}
	a := scripted(t, f, false, response{"查找", "search_files", search})
	got, err := a.Ask(t.Context(), "查找", nil)
	if err == nil || !strings.Contains(err.Error(), "离线") || len(got.Files) != 0 || len(a.history) != 0 {
		t.Fatalf("bad partial search %+v %v", got, err)
	}
}

func TestCancellationAndReset(t *testing.T) {
	for _, reset := range []bool{false, true} {
		a := scripted(t, new(fixture), false)
		ctx, cancel := context.WithCancel(t.Context())
		entered, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := a.Ask(ctx, "请求", func(Step) { close(entered); <-release })
			done <- err
		}()
		<-entered
		if _, err := a.Ask(ctx, "重复", nil); err == nil {
			t.Error("accepted concurrent request")
		}
		if reset {
			a.Reset()
		} else {
			cancel()
		}
		close(release)
		if err := <-done; !errors.Is(err, context.Canceled) || len(a.history) != 0 {
			t.Errorf("canceled turn saved: %v", err)
		}
		cancel()
	}
}

func TestRedaction(t *testing.T) {
	data := object{"items": []object{}, "total": 0}
	step := toolStep("search_files", `{"keywords":["C:\\sensitive"],"limit":5,"untrusted":"sensitive"}`, data, nil)
	if strings.Contains(step.Args, "sensitive") || !strings.Contains(step.Args, `"limit":5`) {
		t.Fatalf("trace leak %+v", step)
	}
	if answer("<think>unfinished") != "" {
		t.Fatal("incomplete reasoning displayed")
	}
}

type slowVolume struct {
	*fixture
	entered, release chan struct{}
}

func (s *slowVolume) PathForOwner(context.Context, string, file.Ref) (string, error) {
	close(s.entered)
	<-s.release
	return folder + "项目甲.txt", nil
}

func TestResolveCanStopDuringIdentityCheck(t *testing.T) {
	volume := &slowVolume{new(fixture), make(chan struct{}), make(chan struct{})}
	defer close(volume.release)
	a := New(volume, nil)
	a.history = []turn{{ids: []string{"card"}, items: []file.Item{{Ref: "private-ref1"}}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan string, 1)
	go func() {
		path, _ := a.Resolve(ctx, "card")
		done <- path
	}()
	<-volume.entered
	cancel()
	select {
	case path := <-done:
		if path != "" {
			t.Fatalf("late path %s", path)
		}
	case <-time.After(time.Second):
		t.Fatal("canceling a file action waited for a stalled volume")
	}
}
