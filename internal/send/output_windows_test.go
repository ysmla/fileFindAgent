package send

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"filefindagent/internal/file"
	"filefindagent/internal/send/ilink"
)

func sendText(ctx context.Context, out Output, text string) (string, error) {
	d, err := out.SendMessage(ctx, text)
	return string(d), err
}

func TestSizeLimitAndSubmitOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		size         int64
		open, submit error
		want         Delivery
		reason       string
	}{
		{"oversize", 1<<20 + 1, nil, nil, Failed, "超过当前 1 MiB"},
		{"exact size", 1 << 20, nil, nil, Submitted, ""},
		{"denied", 10, file.ErrDenied, nil, Failed, "没有权限"},
		{"replaced", 10, file.ErrStale, nil, Failed, "重新查找"},
		{"busy", 10, file.ErrBusy, nil, Failed, "占用"},
		{"unknown", 10, nil, ilink.ErrUnknown, Uncertain, "结果不明"},
		{"refused", 10, nil, errors.New("sensitive raw error"), Failed, "发送失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mockTransport()
			m.submitErr = tc.submit
			run := func(ctx context.Context, msg Message, out Output) (string, error) {
				item := file.Item{Ref: "first", Name: "paper.pdf", Size: tc.size, Entity: "asset"}
				status, err := out.SendFile(ctx, item)
				if status != tc.want || (err == nil) != (tc.want == Submitted) {
					t.Errorf("wrong receipt: %s %v", status, err)
				}
				if errors.Is(err, ErrUploadFailed) != (tc.submit != nil && status == Failed) {
					t.Errorf("incorrect transfer failure classification: %v", err)
				}
				if err != nil && (!strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), "paper.pdf")) {
					t.Errorf("bad error: %v", err)
				}
				if status != Failed {
					// Even a new reference to the entity must not submit twice.
					item.Ref = "second"
					if got, _ := out.SendFile(ctx, item); got != status {
						t.Errorf("duplicate status %s", got)
					}
				}
				return sendText(ctx, out, "模型收到的状态 "+string(status))
			}
			s := openTestService(t, Config{Dir: t.TempDir(), Files: fakeFiles{tc.size, tc.open}, Run: run}, m)
			check(t, s.SetMaxMiB(1))
			m.in <- batch{msgs: []ilink.Message{request("1")}}
			expect(t, m.events, "收到")
			if tc.size <= 1<<20 && tc.open == nil {
				expect(t, m.events, "正在上传")
				expect(t, m.events, "upload:paper.pdf")
				expect(t, m.events, "reply1:submit")
			}
			expect(t, m.events, "reply1:模型收到的状态 "+string(tc.want))
			waitFor(t, func() bool { return s.Status().Stage == "idle" })
			if len(m.events) != 0 {
				t.Fatal("unexpected auto-report or duplicate submission")
			}
		})
	}
}

type namedFiles struct{}

func (namedFiles) OpenForSend(_ context.Context, session string, ref file.Ref) (*file.Attachment, error) {
	if session == "" || (ref != "one" && ref != "two") {
		return nil, file.ErrDenied
	}
	return &file.Attachment{ReadSeekCloser: seekAttachment{strings.NewReader("a")}, Name: string(ref) + ".pdf", Size: 1}, nil
}

func TestInterleavedDeliveriesAndUploadFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		m := mockTransport()
		if fail {
			m.uploadErr = errors.New("sensitive internal error")
		}
		run := func(ctx context.Context, _ Message, out Output) (string, error) {
			for _, name := range []string{"one", "two"} {
				if _, err := out.SendMessage(ctx, "准备发送 "+name); err != nil {
					return "", err
				}
				d, err := out.SendFile(ctx, file.Item{Ref: file.Ref(name), Name: name + ".pdf", Entity: name, Size: 1})
				if fail {
					if d != Failed || !errors.Is(err, ErrUploadFailed) || strings.Contains(err.Error(), "sensitive") {
						t.Errorf("unexpected upload failure %s %v", d, err)
					}
					return sendText(ctx, out, "文件上传失败。")
				}
				if err != nil || d != Submitted {
					t.Errorf("failed to submit %s %v", d, err)
				}
			}
			return "完成", nil
		}
		s := openTestService(t, Config{Dir: t.TempDir(), Files: namedFiles{}, Run: run}, m)
		m.in <- batch{msgs: []ilink.Message{request("1")}}
		expect(t, m.events, "reply1:收到")
		for _, name := range []string{"one", "two"} {
			expect(t, m.events, "reply1:准备发送 "+name)
			expect(t, m.events, "reply1:找到了「"+name+".pdf」")
			expect(t, m.events, "upload:"+name+".pdf")
			if fail {
				expect(t, m.events, "reply1:文件上传失败。")
				break
			}
			expect(t, m.events, "reply1:submit")
		}
		waitFor(t, func() bool { return s.Status().Stage == "idle" })
		if len(m.events) != 0 {
			t.Fatal("unexpected extra delivery")
		}
	}
}

func TestTextReceiptsAndOutputScope(t *testing.T) {
	for _, tc := range []struct {
		status Delivery
		err    error
	}{
		{Submitted, nil}, {Uncertain, ilink.ErrUnknown}, {Failed, errors.New("secret")},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			m := mockTransport()
			m.textErr = tc.err
			saved := make(chan Output, 1)
			run := func(ctx context.Context, msg Message, out Output) (string, error) {
				if msg.ReceivedAt.IsZero() || msg.ReceivedAt.After(time.Now()) {
					t.Error("invalid receipt time")
				}
				for _, text := range []string{"第一条", "补充内容"} {
					d, err := out.SendMessage(ctx, text)
					if d != tc.status || (err == nil) != (d == Submitted) || (err != nil && strings.Contains(err.Error(), "secret")) {
						t.Errorf("bad receipt %s %v", d, err)
					}
					if d != Failed {
						if d2, _ := out.SendMessage(ctx, text); d2 != d {
							t.Error("duplicate replayed")
						}
					}
				}
				saved <- out
				return "对话结束", nil
			}
			s := openTestService(t, Config{Dir: t.TempDir(), Files: fakeFiles{}, Run: run}, m)
			m.in <- batch{msgs: []ilink.Message{request("1")}}
			for _, want := range []string{"收到", "reply1:第一条", "reply1:补充内容"} {
				expect(t, m.events, want)
			}
			waitFor(t, func() bool { return s.Status().Last == "对话结束" })
			out := <-saved
			if _, err := out.SendMessage(t.Context(), "late"); !errors.Is(err, context.Canceled) {
				t.Fatal("output still active", err)
			}
			if len(m.events) != 0 {
				t.Fatal("unexpected event", <-m.events)
			}
		})
	}
}

func TestCancellationDuringUploadPreventsSubmit(t *testing.T) {
	m := mockTransport()
	m.hold = make(chan struct{})
	started := make(chan context.CancelFunc, 1)
	s := openTestService(t, Config{Dir: t.TempDir(), Files: fakeFiles{size: 8}, Run: func(parent context.Context, _ Message, out Output) (string, error) {
		ctx, cancel := context.WithCancel(parent)
		defer cancel()
		started <- cancel
		d, err := out.SendFile(ctx, file.Item{Name: "paper.pdf", Ref: "first", Size: 8})
		if d != Failed || !errors.Is(err, context.Canceled) {
			t.Errorf("expected cancel, got %s %v", d, err)
		}
		if _, err := out.SendMessage(ctx, "late"); !errors.Is(err, context.Canceled) {
			t.Error("late reply", err)
		}
		return "取消", nil
	}}, m)
	m.in <- batch{msgs: []ilink.Message{request("1")}}
	expect(t, m.events, "收到")
	expect(t, m.events, "正在上传")
	expect(t, m.events, "upload:")
	cancel := <-started
	cancel()
	waitFor(t, func() bool { return s.Status().Last == "取消" })
	if len(m.events) != 0 {
		t.Fatal("submitted after cancellation")
	}
}

func TestResponseDeadlineBeforeLookupAndAfterConfirmedNotice(t *testing.T) {
	m := mockTransport()
	m.hold = make(chan struct{})
	m.onNotice = func(ctx context.Context) {
		cutoff, ok := ctx.Deadline()
		if !ok || time.Until(cutoff) > time.Second {
			t.Error("upload notice lacks response deadline")
		}
	}
	deadline := make(chan time.Time, 1)
	run := func(ctx context.Context, _ Message, out Output) (string, error) {
		item := file.Item{Name: "paper.pdf", Ref: "first", Size: 8}
		if d, err := out.SendFile(WithResponseDeadline(ctx, time.Now().Add(-time.Minute)), item); d != Failed || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("started after response deadline: %s %v", d, err)
		}
		cutoff := time.Now().Add(500 * time.Millisecond)
		deadline <- cutoff
		d, err := out.SendFile(WithResponseDeadline(ctx, cutoff), item)
		if d != Submitted || err != nil {
			t.Errorf("confirmed upload interrupted: %s %v", d, err)
		}
		return string(d), err
	}
	s := openTestService(t, Config{Dir: t.TempDir(), Files: fakeFiles{size: 8}, Run: run}, m)
	m.in <- batch{msgs: []ilink.Message{request("1")}}
	expect(t, m.events, "reply1:收到")
	expect(t, m.events, "reply1:找到了")
	expect(t, m.events, "upload:paper.pdf")
	time.Sleep(time.Until(<-deadline) + 30*time.Millisecond)
	close(m.hold)
	expect(t, m.events, "reply1:submit")
	waitFor(t, func() bool { return s.Status().Last == "submitted" })
	if len(m.events) != 0 {
		t.Fatal("file submission followed by an auto-report")
	}
}

func TestPrepareByAppliesOnlyBeforeNotification(t *testing.T) {
	m := mockTransport()
	deadline := time.Now().Add(10 * time.Second)
	m.onNotice = func(ctx context.Context) {
		if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
			t.Errorf("expected notice deadline %v, got %v", deadline, got)
		}
	}
	run := func(ctx context.Context, _ Message, out Output) (string, error) {
		transport := out.(*jobOutput)
		c := transport.c
		c.mu.Lock()
		c.reconnected = make(chan struct{})
		c.mu.Unlock()
		item := file.Item{Name: "paper.pdf", Ref: "first", Size: 8}
		d, err := out.SendFile(WithResponseDeadline(ctx, deadline, time.Now().Add(100*time.Millisecond)), item)
		if d != Failed || !errors.Is(err, context.DeadlineExceeded) || time.Until(deadline) <= 0 {
			t.Errorf("waiting for connection consumed response budget: %s %v", d, err)
		}
		c.mu.Lock()
		close(c.reconnected)
		c.reconnected = nil
		c.mu.Unlock()
		d, err = out.SendFile(WithResponseDeadline(ctx, deadline, time.Now().Add(time.Second)), item)
		return string(d), err
	}
	s := openTestService(t, Config{Dir: t.TempDir(), Files: fakeFiles{size: 8}, Run: run}, m)
	m.in <- batch{msgs: []ilink.Message{request("1")}}
	for _, event := range []string{"收到", "找到了", "upload:paper.pdf", "reply1:submit"} {
		expect(t, m.events, event)
	}
	waitFor(t, func() bool { return s.Status().Last == "submitted" })
}

func TestUnconfirmedUploadNoticeAndProgressAreNotResults(t *testing.T) {
	m := mockTransport()
	m.textErr = ilink.ErrUnknown
	run := func(ctx context.Context, _ Message, out Output) (string, error) {
		progress := out.(interface {
			Progress(context.Context, string) error
		})
		if err := progress.Progress(ctx, "核对中"); err != nil {
			t.Errorf("progress aborted run: %v", err)
		}
		d, err := out.SendFile(WithResponseDeadline(ctx, time.Now().Add(time.Minute)), file.Item{Name: "paper.pdf", Ref: "first", Size: 8})
		if d != Failed || err == nil || !strings.Contains(err.Error(), "尚未发送") {
			t.Errorf("unconfirmed notice allowed upload %s %v", d, err)
		}
		return "", context.DeadlineExceeded
	}
	s := openTestService(t, Config{Dir: t.TempDir(), Files: fakeFiles{size: 8}, Run: run}, m)
	m.in <- batch{msgs: []ilink.Message{request("1")}}
	expect(t, m.events, "reply1:收到")
	expect(t, m.events, "reply1:核对中")
	expect(t, m.events, "reply1:找到了")
	expect(t, m.events, "reply1:还没能确定要发的文件，请补充文件名、类型或时间线索后重试。")
	waitFor(t, func() bool { return s.Status().Stage == "idle" })
	if len(m.events) != 0 {
		t.Fatal("unexpected upload or replay")
	}
}

type stalledOpen struct {
	started, release, closed chan struct{}
}

type lateFile struct {
	*strings.Reader
	closed chan struct{}
}

func (f lateFile) Close() error {
	close(f.closed)
	return nil
}

func (f stalledOpen) OpenForSend(context.Context, string, file.Ref) (*file.Attachment, error) {
	close(f.started)
	<-f.release // Simulate a native call that ignores context cancellation.
	return &file.Attachment{ReadSeekCloser: lateFile{strings.NewReader(""), f.closed}, Name: "paper.pdf"}, nil
}

func TestLateOpenCannotSuppressFeedbackOrLeakHandle(t *testing.T) {
	m := mockTransport()
	files := stalledOpen{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	run := func(ctx context.Context, _ Message, out Output) (string, error) {
		respondBy := time.Now().Add(10 * time.Second)
		d, err := out.SendFile(WithResponseDeadline(ctx, respondBy, time.Now().Add(300*time.Millisecond)), file.Item{Name: "paper.pdf", Ref: "first"})
		if d != Failed || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("unexpected result %s %v", d, err)
		}
		reply, stop := context.WithDeadline(ctx, respondBy)
		defer stop()
		return sendText(reply, out, "还没能确定要发的文件，已为回复预留时间。")
	}
	s := openTestService(t, Config{Dir: t.TempDir(), Files: files, Run: run}, m)
	m.in <- batch{msgs: []ilink.Message{request("1")}}
	expect(t, m.events, "收到")
	select {
	case <-files.started:
	case <-time.After(time.Second):
		t.Fatal("failed to start open")
	}
	expect(t, m.events, "已为回复预留时间")
	close(files.release)
	select {
	case <-files.closed:
	case <-time.After(time.Second):
		t.Fatal("late handle was not released")
	}
	waitFor(t, func() bool { return s.Status().Stage == "idle" })
	if len(m.events) != 0 {
		t.Fatal("late upload attempted")
	}
}

func TestTimeoutReplyWithPendingInputDoesNotConsumeNextMessage(t *testing.T) {
	m := mockTransport()
	ready := make(chan struct{})
	run := func(ctx context.Context, msg Message, out Output) (string, error) {
		if msg.ID == "1" {
			select {
			case <-ready:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			_, err := out.SendMessage(ctx, "原超时回复")
			if !errors.Is(err, ErrPending) {
				t.Errorf("expected pending, got %v", err)
			}
			return "", err
		}
		return sendText(ctx, out, "下一条继续执行")
	}
	s := openTestService(t, Config{Dir: t.TempDir(), Files: fakeFiles{}, Run: run,
		ShouldMerge: func(context.Context, Message, string) (bool, error) {
			t.Error("deadline must not trigger another model call")
			return false, nil
		},
	}, m)
	m.in <- batch{msgs: []ilink.Message{request("1"), request("2")}}
	expect(t, m.events, "reply1:收到")
	expect(t, m.events, "reply2:收到，已加入队列")
	close(ready)
	expect(t, m.events, "reply1:还没能确定要发的文件")
	expect(t, m.events, "reply2:轮到")
	expect(t, m.events, "reply2:下一条继续执行")
	waitFor(t, func() bool { return s.Status().Stage == "idle" })
	if len(m.events) != 0 {
		t.Fatal("duplicate reply")
	}
}
