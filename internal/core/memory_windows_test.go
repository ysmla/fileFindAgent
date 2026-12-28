package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

func TestResumeWaitingTaskAndRecallCompletedResult(t *testing.T) {
	f := fake()
	f.result.Items[1].Name = "论文.pdf"
	a := scripted(t, f, false,
		step{"论文", "update_task", `{"goal":"发送最新的论文","constraints":["最新"],"pending":["确认格式"]}`},
		step{"确认格式", "search_files", `{"keywords":["论文"]}`},
		step{"论文.pdf", "send_message", `{"text":"你想要 Word 版还是 PDF 版？"}`}, waitForClue(),
		step{`"status":"waiting"`, "update_task", `{"resume_task_id":"T1","constraints":["最新","PDF"],"pending":[]}`},
		step{"论文.pdf", "send_file", `{"id":"F2"}`}, done(),
		step{"目录", "update_task", `{"parent_task_id":"T1"}`},
		step{`"parent_task_id":"T1"`, "get_task_result", `{"task_id":"T1"}`},
		step{`"name":"论文.pdf"`, "send_message", `{"text":"在 {{F1.directory}}。","focus_id":"F1"}`}, done(),
		step{"再看", "get_task_result", `{"task_id":"T1"}`},
		step{`"unavailable":true`, "send_message", `{"text":"原文件已失效，请确认新文件名。"}`}, waitForClue(),
	)
	ask(t, a, "把我的最新论文发我")
	if w := a.memory.tasks[0]; w.Status != "waiting" || len(w.candidates) != 3 || len(w.Pending) != 1 {
		t.Fatal(w)
	}
	if o := ask(t, a, "pdf 的就行"); len(o.files) != 1 || o.files[0].Name != "论文.pdf" {
		t.Fatal(o)
	}
	if len(a.memory.tasks) != 1 || len(a.memory.turns) != 2 {
		t.Fatal("续办生成重复任务或遗漏对话轮次")
	}
	r := a.memory.tasks[0]
	if r.ID != "T1" || r.Status != "completed" || len(r.Constraints) != 2 || len(r.Pending) != 0 || len(r.results) != 1 || len(r.candidates) != 0 {
		t.Fatal(r)
	}
	if o := ask(t, a, "在哪个目录"); len(o.files) != 0 || !strings.Contains(o.text(), "private-folder") {
		t.Fatal(o)
	}
	if a.memory.tasks[1].Parent != "T1" || strings.Contains(jsonText(a.memory.turns), "private-folder") {
		t.Fatal("历史没有正确关联或泄漏了本机路径")
	}
	f.invalid["private-ref2"] = file.ErrStale
	if o := ask(t, a, "再看一下原文件"); len(o.files) != 0 || !strings.Contains(o.text(), "失效") {
		t.Fatal(o)
	}
}

func TestTaskHistoryPagingAndRoleRetention(t *testing.T) {
	s := session{owner: "private-session"}
	for i := 1; i <= 35; i++ {
		x := newTask(t.Context(), fake(), send.Message{SessionID: s.owner, Text: fmt.Sprintf("问题%d", i)}, s, model.Config{}, &recordedOutput{}, taskTimeout)
		x.work.Status = "completed"
		x.dialogue = append(x.dialogue, model.Message{Role: "assistant", Content: fmt.Sprintf("回复%d", i)})
		x.archive()
		s = x.mem
		x.cancel()
	}
	if len(s.tasks) != 30 || len(s.turns) != 20 {
		t.Fatal("会话保留上限错误")
	}
	x := newTask(t.Context(), fake(), send.Message{SessionID: s.owner, Text: "接着说"}, s, model.Config{}, &recordedOutput{}, taskTimeout)
	defer x.cancel()
	m := x.prompt()
	if len(m) != 42 || m[1].Role != "user" || m[1].Content != "问题16" || m[2].Role != "assistant" || m[2].Content != "回复16" {
		t.Fatal("未保留完整的近期问答")
	}
	last := m[len(m)-1].Content
	if strings.Count(last, `"status":"completed"`) != 5 || strings.Contains(last, `"task_id":"T30"`) {
		t.Fatal(last)
	}
	for offset := 0; offset < 30; offset += 10 {
		data := x.history(fmt.Sprintf(`{"offset":%d}`, offset))
		tasks := data["tasks"].([]record)
		if len(tasks) != 10 || tasks[9].ID != fmt.Sprintf("T%d", 35-offset) || data["more"] != (offset < 20) {
			t.Fatal(data)
		}
	}
	if x.history(`{"offset":-1}`)["error"] == nil || x.result(`{"task_id":"T5"}`)["error"] == nil ||
		x.update(`{"resume_task_id":"T34"}`)["error"] == nil {
		t.Fatal("接受了无效的历史操作")
	}
}

func TestWaitingDoesNotConsumeResponseTime(t *testing.T) {
	s := session{owner: "private-session", sequence: 1, tasks: []record{{ID: "T1", Status: "waiting", CanResume: true, Goal: "最新的论文"}}}
	x := newTask(t.Context(), fake(), send.Message{SessionID: s.owner, ReceivedAt: time.Now().Add(-time.Hour), Text: "PDF"}, s, model.Config{}, &recordedOutput{}, taskTimeout)
	defer x.cancel()
	before, _ := x.ctx.Deadline()
	if x.update(`{"resume_task_id":"T1"}`)["error"] != nil {
		t.Fatal("无法继续待补充任务")
	}
	after, _ := x.ctx.Deadline()
	if after != before || x.respondBy.Sub(after).Round(time.Second) != 10*time.Second || time.Until(after) < 79*time.Second {
		t.Fatal("排队或等待扣减了本轮响应时间")
	}
}

type slowInfo struct {
	*fakeFiles
	release chan struct{}
}

func (f slowInfo) GetFileInfo(context.Context, string, file.Ref) (file.Item, error) {
	<-f.release
	return f.result.Items[0], nil
}

type progressRecorder struct {
	recordedOutput
	notices   []string
	repliedAt time.Time
	deadline  time.Time
}

func (p *progressRecorder) Progress(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.notices = append(p.notices, text)
	return nil
}
func (p *progressRecorder) SendMessage(ctx context.Context, text string) (send.Delivery, error) {
	p.repliedAt = time.Now()
	p.deadline, _ = ctx.Deadline()
	return p.recordedOutput.SendMessage(ctx, text)
}

func TestActiveTurnReportsProgressThenResultBeforeDeadline(t *testing.T) {
	f := slowInfo{fake(), make(chan struct{})}
	defer close(f.release)
	a := scripted(t, f, false,
		step{"报告", "search_files", `{}`},
		step{"report1", "search_files", `{"keywords":["report"]}`},
		step{"report2", "send_file", `{"id":"F1"}`},
	)
	if a.progressAfter != 30*time.Second {
		t.Fatal("unexpected progress default")
	}
	a.timeout = time.Second
	a.progressAfter = 500 * time.Millisecond
	p := &progressRecorder{}
	start := time.Now()
	_, err := a.Run(t.Context(), send.Message{SessionID: "private-session", ReceivedAt: start.Add(-time.Hour), Text: "报告"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.notices) != 1 || !strings.Contains(p.notices[0], "2 次检索") || !strings.Contains(p.notices[0], "3 个不同的候选") {
		t.Fatal(p.notices)
	}
	if len(p.files) != 0 || len(p.texts) != 1 || !strings.Contains(p.text(), "2 次检索") || !strings.Contains(p.text(), "补充") {
		t.Fatal(p)
	}
	if p.deadline.IsZero() || !p.repliedAt.Before(p.deadline) || p.deadline.Sub(start) > 1100*time.Millisecond || a.memory.tasks[0].Status != "timeout" {
		t.Fatal(p)
	}
	next := newTask(t.Context(), f.fakeFiles, send.Message{SessionID: "private-session", Text: "第二版"}, a.memory, model.Config{}, &recordedOutput{}, taskTimeout)
	defer next.cancel()
	result := next.update(`{"resume_task_id":"T1"}`)
	if result["error"] != nil || len(next.pool) != 3 || next.left() < 79*time.Second {
		t.Fatal("补充线索后未恢复候选和本轮时间", result)
	}
}

func TestStaleListEntryCannotAliasNextFile(t *testing.T) {
	f := fake()
	a := scripted(t, f, false,
		step{"报告", "search_files", "{}"},
		step{"report1", "send_message", `{"text":"1. {{F1.name}}\n2. {{F2.name}}","ranked_ids":["F1","F2"]}`}, done(),
		step{"unavailable", "send_file", `{"id":"F1"}`},
		step{"unknown_id", "", "原来的第一份已失效。"},
	)
	ask(t, a, "只列出报告")
	f.invalid["private-ref1"] = file.ErrStale
	if o := ask(t, a, "发第一份"); len(o.files) != 0 || !strings.Contains(o.text(), "失效") {
		t.Fatal(o)
	}
}

func TestNoAdvisoryAfterResult(t *testing.T) {
	a := scripted(t, fake(), false, step{"问候", "send_message", `{"text":"你好！"}`}, done())
	out := &progressRecorder{}
	_, err := a.Run(t.Context(), send.Message{SessionID: "private-session", Text: "问候"}, out)
	if err != nil || len(out.notices) != 0 || out.text() != "你好！" {
		t.Fatal(err, out)
	}
}

func TestIntermediateMessageCannotHideTimeout(t *testing.T) {
	f := slowInfo{fake(), make(chan struct{})}
	defer close(f.release)
	a := scripted(t, f, false,
		step{"报告", "send_message", `{"text":"我先核对一下版本。"}`},
		step{"submitted", "search_files", "{}"},
		step{"report1", "get_file_info", `{"id":"F1"}`},
	)
	a.timeout = 500 * time.Millisecond
	o := ask(t, a, "发报告")
	if len(o.texts) != 2 || !strings.Contains(o.texts[1], "1 次检索") || !strings.Contains(o.texts[1], "补充") || len(o.files) != 0 {
		t.Fatal(o)
	}
}

func TestCompletedRefinementsSurviveLaterClassificationError(t *testing.T) {
	a := scripted(t, fake(), false)
	o := &recordedOutput{check: func(context.Context) ([]string, error) {
		return []string{"只要 PDF"}, errors.New("第二条消息暂时无法分类")
	}}
	run(t, a, send.Message{Text: "发论文"}, o)
	if len(o.files) != 0 || len(a.memory.turns) != 1 || a.memory.turns[0][1].Content != "只要 PDF" {
		t.Fatal(o, a.memory.turns)
	}
}

type failedTransfer struct{ recordedOutput }

func (o *failedTransfer) SendFile(ctx context.Context, item file.Item) (send.Delivery, error) {
	// The transport acknowledged the found-file notification and then
	// returned a definite upload failure after the first reply deadline.
	time.Sleep(600 * time.Millisecond)
	return send.Failed, send.ErrUploadFailed
}

func TestConfirmedNoticeAllowsLateUploadFailureExplanation(t *testing.T) {
	a := scripted(t, fake(), false,
		step{"报告", "search_files", "{}"},
		step{"report1", "send_file", `{"id":"F1"}`},
		step{"failed", "send_message", `{"text":"找到了报告，但上传失败了。"}`},
		step{"submitted", "finish_task", `{"status":"failed","summary":"上传失败"}`},
	)
	a.timeout = 500 * time.Millisecond
	o := &failedTransfer{}
	_, err := a.Run(t.Context(), send.Message{SessionID: "private-session", Text: "发报告"}, o)
	if err != nil || o.text() != "找到了报告，但上传失败了。" || a.memory.tasks[0].Status != "failed" {
		t.Fatal(err, o)
	}
}
