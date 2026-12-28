package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"filefindagent/internal/localchat"
)

type message struct {
	Role  string           `json:"role"`
	Text  string           `json:"text"`
	Steps []localchat.Step `json:"steps"`
	Files []localchat.Card `json:"files"`
}

func (a *App) ask(text string) error {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 8192 {
		return errors.New("请输入简短的文件描述")
	}
	c := a.cfg.Load()
	if c.Model.Model == "" {
		return errors.New("请先配置模型")
	}
	if len(c.Roots) == 0 {
		return errors.New("请先添加可搜索的目录")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.chatCancel != nil {
		return errors.New("请先停止当前任务")
	}
	ctx, cancel := context.WithCancel(a.ctx)
	done := make(chan struct{})
	a.chatDone, a.chatCancel = done, cancel
	if len(a.chat) >= 40 {
		a.chat = append([]message(nil), a.chat[2:]...)
	}
	a.chat = append(a.chat, message{Role: "user", Text: text}, message{Role: "assistant"})
	idx := len(a.chat) - 1
	a.chatRevision++
	a.lastChat = time.Now()
	go func() {
		defer close(done)
		defer cancel()
		reply, err := a.local.Ask(ctx, text, func(s localchat.Step) {
			a.mu.Lock()
			a.chat[idx].Steps = append(a.chat[idx].Steps, s)
			a.chatRevision++
			a.mu.Unlock()
		})
		a.mu.Lock()
		m := &a.chat[idx]
		status := "本地对话已完成"
		switch {
		case errors.Is(err, context.Canceled):
			m.Text = "已停止。"
			status = "已停止本地对话"
		case errors.Is(err, context.DeadlineExceeded):
			m.Text = "本次查找超时，请缩小范围再试。"
			status = "本地查找超时"
		case err != nil:
			m.Text = err.Error()
			status = "本地对话失败"
		default:
			m.Text, m.Files, m.Steps = reply.Text, reply.Files, reply.Steps
		}
		a.lastChat = time.Now()
		a.chatCancel = nil
		a.chatRevision++
		a.mu.Unlock()
		a.record(status)
	}()
	return nil
}

func (a *App) stopChat() {
	a.mu.Lock()
	if a.chatCancel != nil {
		a.chatCancel()
	}
	done := a.chatDone
	a.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (a *App) resetChat() {
	a.stopChat()
	a.local.Reset()
	a.mu.Lock()
	a.chat = nil
	a.chatRevision++
	a.chatDone = nil
	a.lastChat = time.Time{}
	a.mu.Unlock()
}

// Opening is opt-in via a card click. Never pass a shell command, arbitrary
// path, shortcut, application, script or unknown file type to the OS.
func canOpen(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".pdf", ".txt", ".md", ".docx", ".xlsx", ".pptx", ".odt", ".ods", ".odp",
		".png", ".jpg", ".jpeg", ".webp", ".bmp", ".gif", ".tif", ".tiff",
		".mp3", ".wav", ".flac", ".m4a", ".mp4", ".mkv", ".mov", ".avi", ".webm":
		return true
	}
	return false
}
func (a *App) fileAction(method, id string) error {
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()
	path, err := a.local.Resolve(ctx, id)
	if err != nil {
		return err
	}
	d := a.desktop()
	var action func(string) error
	switch method {
	case "copy":
		action = d.Copy
	case "reveal":
		action = d.Reveal
	case "open":
		if !canOpen(path) {
			return errors.New("该类型不支持直接打开，请先在资源管理器中定位")
		}
		action = d.Open
	}
	if action == nil || action(path) != nil {
		return errors.New("系统操作失败，请检查文件或默认应用")
	}
	return nil
}
