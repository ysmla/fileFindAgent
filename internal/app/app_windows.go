// Package app owns the desktop services independently of the window.
package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"filefindagent/internal/core"
	"filefindagent/internal/file"
	"filefindagent/internal/localchat"
	"filefindagent/internal/send"
)

type Desktop struct {
	PickFolder         func() (string, error)
	Open, Reveal, Copy func(string) error
	AutoStart          func(bool) error
	Notify             func(title, text string)
}

type activity struct {
	Time string `json:"time"`
	Text string `json:"text"`
}

type App struct {
	ctx       context.Context
	cancel    context.CancelFunc
	closeOnce sync.Once
	workers   sync.WaitGroup
	// Serializes commands. Workers never acquire actions, even on cancellation.
	actions       sync.Mutex
	dataRoot, dir string
	cfg           atomic.Pointer[settings]
	files         *file.Service
	scope         remoteFiles
	remote        *core.Agent
	wx            *send.Service
	local         *localchat.Agent
	loginCancel   context.CancelFunc
	loginDone     chan struct{}

	mu           sync.Mutex
	ui           Desktop
	admin        adminStatus
	adminCancel  context.CancelFunc
	adminSeq     uint64
	login        loginState
	activity     []activity
	chat         []message
	chatRevision uint64
	lastFile     string
	chatCancel   context.CancelFunc
	chatDone     chan struct{}
	lastChat     time.Time
}

func New() (*App, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	return newApp(filepath.Join(base, "FileFindAgent"))
}

func newApp(dataRoot string) (*App, error) {
	a := &App{dataRoot: dataRoot, dir: filepath.Join(dataRoot, "desktop")}
	cfg, err := loadSettings(filepath.Join(a.dir, "settings.dat"))
	if err != nil {
		return nil, err
	}
	a.cfg.Store(&cfg)
	// A revision of zero requests a complete initial snapshot.
	a.chatRevision = 1
	a.ctx, a.cancel = context.WithCancel(context.Background())
	a.files, err = file.New(a.fileConfig(cfg))
	if err != nil {
		a.cancel()
		return nil, err
	}
	a.scope = remoteFiles{files: a.files, record: a.record}
	a.scope.set(cfg.Roots)
	a.remote = core.New(&a.scope, a.current)
	a.local = localchat.New(a.files, a.current)
	a.wx, err = send.New(send.Config{Dir: filepath.Join(a.dir, "wechat"), Files: &a.scope, Run: a.runRemote, ShouldMerge: a.remote.ShouldMerge})
	if err != nil {
		a.cancel()
		a.files.Close()
		return nil, err
	}
	if a.wx.Status().MaxMiB != cfg.Preferences.MaxMiB {
		err = a.wx.SetMaxMiB(cfg.Preferences.MaxMiB)
	}
	if err == nil {
		if cfg.Paused {
			err = a.wx.StartPaused(a.ctx)
		} else {
			err = a.wx.Start(a.ctx)
		}
	}
	if err != nil {
		a.Close()
		return nil, err
	}
	a.record("客户端已启动")
	a.workers.Go(a.monitor)
	return a, nil
}

func (a *App) SetDesktop(d Desktop) { a.mu.Lock(); a.ui = d; a.mu.Unlock() }
func (a *App) desktop() Desktop     { a.mu.Lock(); defer a.mu.Unlock(); return a.ui }
func (a *App) StartHidden() bool    { c := a.cfg.Load(); return c.Onboarded && c.Preferences.StartHidden }
func (a *App) Paused() bool         { return a.wx.Status().Connection == "paused" }
func (a *App) TrayStatus() string {
	st := a.wx.Status()
	switch st.Connection {
	case "paused":
		return "微信已暂停"
	case "unbound":
		return "微信未绑定"
	case "online":
		if a.cfg.Load().Model.Model == "" {
			return "微信在线 · 未配置模型"
		}
		if st.Stage == "uploading" {
			return "微信正在上传"
		}
		if st.Stage != "idle" {
			return "微信正在处理请求"
		}
		return "微信已连接"
	case "connecting":
		return "微信连接中"
	case "reconnecting":
		return "微信断线，正在重连"
	case "expired":
		return "微信绑定已失效"
	default:
		return "微信服务不可用"
	}
}
func (a *App) TogglePause() error {
	a.actions.Lock()
	defer a.actions.Unlock()
	if a.ctx.Err() != nil {
		return errClosed
	}
	return a.togglePause()
}
func (a *App) togglePause() error {
	c := *a.cfg.Load()
	c.Paused = !a.Paused()
	if c.Paused {
		a.cancelLogin()
		if err := a.wx.Pause(); err != nil {
			return err
		}
		if err := a.save(c); err != nil {
			_ = a.wx.Resume()
			return err
		}
		a.record("微信服务已暂停")
	} else {
		if err := a.save(c); err != nil {
			return err
		}
		if err := a.wx.Resume(); err != nil {
			c.Paused = true
			_ = a.save(c)
			return err
		}
		a.record("微信服务已恢复")
	}
	return nil
}

func (a *App) record(text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.activity = append([]activity{{time.Now().Format("15:04:05"), text}}, a.activity[:min(len(a.activity), 99)]...)
}
func (a *App) notify(text string) {
	if d := a.desktop(); d.Notify != nil && a.cfg.Load().Preferences.Notifications && a.ctx.Err() == nil {
		d.Notify("FileFindAgent", text)
	}
}
func (a *App) runRemote(ctx context.Context, msg send.Message, out send.Output) (string, error) {
	a.record("正在处理微信请求")
	status, err := a.remote.Run(ctx, msg, observedOutput{out, a})
	if ctx.Err() == nil {
		if err != nil {
			a.record("微信任务处理失败")
		} else {
			a.record("微信任务 · " + status)
		}
	}
	return status, err
}
func (a *App) monitor() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	last := ""
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-tick.C:
			st := a.wx.Status()
			if st.Connection != last {
				last = st.Connection
				switch last {
				case "online", "expired", "error", "reconnecting":
					text := a.TrayStatus()
					a.record(text)
					if last != "online" {
						a.notify(text)
					}
				}
			}
			a.mu.Lock()
			if !a.lastChat.IsZero() && a.chatCancel == nil && time.Since(a.lastChat) >= 2*time.Hour {
				a.chat = nil
				a.chatRevision++
				a.lastChat = time.Time{}
			}
			a.mu.Unlock()
		}
	}
}

var errClosed = errors.New("客户端正在退出")

func (a *App) Close() {
	a.closeOnce.Do(func() {
		a.cancel()
		a.actions.Lock()
		a.cancelLogin()
		a.resetChat()
		a.remote.Reset()
		a.actions.Unlock()
		_ = a.wx.Close(context.Background())
		a.workers.Wait()
		_ = a.files.Close()
	})
}
