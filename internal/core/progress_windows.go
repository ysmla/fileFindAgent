package core

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

// An advisory update never commits a delivery or closes the follow-up window.
type progressOutput interface {
	Progress(context.Context, string) error
}

type progressReport struct {
	activity atomic.Pointer[string]
	cancel   context.CancelFunc
	done     chan struct{}
	due      time.Time
	sent     atomic.Bool
}

func (t *task) updateProgress() {
	s := fmt.Sprintf("已完成 %d 次检索，共返回 %d 个不同的候选文件", t.searches, len(t.matches))
	if t.searches == 0 {
		s = "已核对历史候选"
	} else if len(t.matches) == 0 {
		s = fmt.Sprintf("已完成 %d 次检索，暂时没有匹配项", t.searches)
	}
	if t.reads > 0 {
		s += fmt.Sprintf("，已读取 %d 段正文", t.reads)
	}
	t.progress.activity.Store(&s)
}

func (t *task) startProgress(delay time.Duration) {
	out, ok := t.out.(progressOutput)
	if !ok || t.progress.sent.Load() {
		return
	}
	if t.progress.due.IsZero() {
		t.progress.due = time.Now().Add(delay)
	}
	due := t.progress.due
	ctx, cancel := context.WithCancel(t.ctx)
	t.progress.cancel = cancel
	done := make(chan struct{})
	t.progress.done = done
	go func() {
		defer close(done)
		timer := time.NewTimer(time.Until(due))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		text := "还在处理你的要求，暂时没有检索结果。"
		if s := t.progress.activity.Load(); s != nil {
			text = *s + "，还在核对。"
		}
		report, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		if report.Err() == nil && t.progress.sent.CompareAndSwap(false, true) {
			_ = out.Progress(report, text)
		}
	}()
}
func (t *task) stopProgress() {
	if t.progress.cancel != nil {
		t.progress.cancel()
		<-t.progress.done
		t.progress.cancel = nil
	}
}
func (t *task) timeoutText() string {
	if t.found {
		return "已找到文件，附件" + deliveryText(t.mem.delivery) + "，后续处理超时。"
	}
	if s := t.progress.activity.Load(); s != nil {
		return *s + "。还没能确认目标文件，请补充文件名、类型或大致修改时间。"
	}
	return timeoutReply
}
