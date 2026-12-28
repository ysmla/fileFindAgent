// Package core runs a session-scoped, tool-calling file assistant.
package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

const (
	taskTimeout  = 90 * time.Second
	sessionTTL   = 2 * time.Hour
	timeoutReply = "处理超时，还没能确定目标文件。请补充文件名、类型或时间线索后重试。"
)

type Files interface {
	Search(context.Context, file.Query, file.Scope) (file.Result, error)
	GetFileInfo(context.Context, string, file.Ref) (file.Item, error)
	PathForOwner(context.Context, string, file.Ref) (string, error)
	OpenForSend(context.Context, string, file.Ref) (*file.Attachment, error)
}

// Send serializes requests for one owner. Settings changes may interrupt Run.
type Agent struct {
	files         Files
	current       func() (model.Config, bool)
	timeout       time.Duration
	progressAfter time.Duration
	slot          chan struct{}
	mu            sync.Mutex
	cancel        context.CancelFunc
	timer         *time.Timer
	memory        session
}

func New(files Files, current func() (model.Config, bool)) *Agent {
	return &Agent{files: files, current: current, timeout: taskTimeout, progressAfter: 30 * time.Second, slot: make(chan struct{}, 1)}
}
func (a *Agent) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
	if a.timer != nil {
		a.timer.Stop()
	}
	a.memory = session{}
}

func (a *Agent) save(ctx context.Context, s session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if a.timer != nil {
		a.timer.Stop()
	}
	now := time.Now()
	s.updated = now
	a.memory = s
	a.timer = time.AfterFunc(sessionTTL, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.memory.updated == now {
			a.memory = session{}
		}
	})
}

// Run is the sole owner of Output. No detached worker is ever allowed to
// commit an attachment or write a reply after the queue moves on.
func (a *Agent) Run(parent context.Context, msg send.Message, out send.Output) (string, error) {
	if err := parent.Err(); err != nil {
		return "", err
	}
	if msg.SessionID == "" {
		return "", file.ErrDenied
	}
	select {
	case a.slot <- struct{}{}:
		defer func() { <-a.slot }()
	default:
		return "", errors.New("当前请求仍在处理")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	a.mu.Lock()
	a.cancel = cancel
	mem := a.memory
	if mem.owner != msg.SessionID || time.Since(mem.updated) >= sessionTTL {
		mem = session{owner: msg.SessionID}
	}
	a.mu.Unlock()
	cfg, enabled := a.current()
	if !enabled {
		return systemReply(parent, out, "尚未配置模型，请在电脑端设置模型后再试。")
	}
	msg.Text = strings.TrimSpace(msg.Text)
	if msg.Text == "" || messageBytes(msg) > 8192 {
		return systemReply(parent, out, "请简短描述要找的文件。")
	}
	t := newTask(ctx, deadlineFiles{a.files}, msg, mem, cfg, out, a.timeout)
	defer func() { t.cancel() }()
	t.startProgress(a.progressAfter)
	explanation := t.loop()
	t.stopProgress()
	if parent.Err() != nil {
		return "", parent.Err()
	}
	if ctx.Err() != nil {
		if t.visible {
			return "设置已变更，任务已中止", nil
		}
		return systemReply(parent, out, "设置已变更，请重新发送请求。")
	}
	if t.expired() && t.work.Status == "running" {
		t.work.Status = "timeout"
		explanation = t.timeoutText()
	}
	if t.work.Status == "running" {
		t.work.Status = "failed"
	}
	if t.work.Status == "completed" && t.failed {
		t.work.Status = "failed"
	}
	defer func() { t.archive(); a.save(ctx, t.mem) }()
	// A message can be an intermediate answer. A stalled model must not
	// leave the user with just that message and no outcome for this turn.
	if !t.visible || t.fileIssue || explanation != "" && (!t.found || t.lastOutput == "file") {
		if t.fileIssue && !t.found && t.work.Status == "timeout" {
			explanation = "已选中候选文件，但未能及时完成发送准备，附件未发送。请稍后重试。"
		} else if t.fileIssue {
			explanation = "附件" + deliveryText(t.mem.delivery) + "。"
			if t.mem.delivery == send.Uncertain {
				explanation += "请先检查微信是否已收到，避免重复发送。"
			} else {
				explanation += "请稍后重试。"
			}
		} else if t.found && t.work.Status != "timeout" {
			explanation = "已找到文件，附件" + deliveryText(t.mem.delivery) + "，后续处理未完成。"
		}
		if explanation == "" {
			explanation = "未能完成本次请求，请稍后重试。"
		}
		replyCtx := ctx
		if !t.found {
			var stop context.CancelFunc
			replyCtx, stop = context.WithDeadline(ctx, t.respondBy)
			defer stop()
		}
		last, err := systemReply(replyCtx, out, explanation)
		if err == nil {
			t.dialogue = append(t.dialogue, model.Message{Role: "assistant", Content: explanation})
		}
		return last, err
	}
	return map[string]string{"completed": "任务已完成", "waiting": "等待补充", "failed": "任务未完成", "cancelled": "任务已取消", "timeout": "任务超时"}[t.work.Status], nil
}

func systemReply(ctx context.Context, out send.Output, text string) (string, error) {
	status, err := out.SendMessage(ctx, text)
	if err != nil {
		return "提示发送失败", err
	}
	return "任务提示" + deliveryText(status), nil
}
func deliveryText(status send.Delivery) string {
	switch status {
	case send.Submitted:
		return "已提交"
	case send.Uncertain:
		return "提交结果不明"
	default:
		return "提交失败"
	}
}
