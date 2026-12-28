package app

import (
	"context"
	"encoding/base64"
	"errors"
	"filefindagent/internal/send/ilink"
	qr "github.com/skip2/go-qrcode"
	"strings"
	"time"
)

type loginState struct {
	scanning bool
	qr, err  string
	pin      chan string
}

func (a *App) cancelLogin() {
	if a.loginCancel != nil {
		a.loginCancel()
		<-a.loginDone
		a.loginCancel = nil
	}
	a.mu.Lock()
	a.login = loginState{}
	a.mu.Unlock()
}
func (a *App) beginLogin() error {
	a.cancelLogin()
	if a.Paused() {
		return errors.New("请先恢复微信服务")
	}
	if a.wx.Status().Bound {
		return errors.New("已绑定微信，请先解除本机绑定")
	}
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Minute)
	done := make(chan struct{})
	a.loginCancel, a.loginDone = cancel, done
	a.mu.Lock()
	a.login.scanning = true
	a.mu.Unlock()
	go func() {
		defer close(done)
		defer cancel()
		show := func(content string) {
			png, err := qr.Encode(content, qr.Medium, 256)
			if err != nil {
				cancel()
				return
			}
			a.mu.Lock()
			a.login.qr = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
			a.mu.Unlock()
		}
		pair := func(ctx context.Context) (string, error) {
			ch := make(chan string, 1)
			a.mu.Lock()
			a.login.pin = ch
			a.mu.Unlock()
			select {
			case code := <-ch:
				return code, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		var err error
		for i := 0; i < 3; i++ {
			err = a.wx.Login(ctx, show, pair)
			if !errors.Is(err, ilink.ErrQRExpired) || ctx.Err() != nil {
				break
			}
			a.mu.Lock()
			a.login = loginState{scanning: true}
			a.mu.Unlock()
		}
		a.mu.Lock()
		a.login = loginState{}
		if err != nil {
			a.login.err = "绑定未完成，请检查网络并刷新二维码。"
		}
		a.mu.Unlock()
		if err == nil {
			a.record("微信已绑定")
		}
	}()
	return nil
}
func (a *App) pin(code string) error {
	code = strings.TrimSpace(code)
	a.mu.Lock()
	defer a.mu.Unlock()
	if code == "" || len(code) > 64 || a.login.pin == nil {
		return errors.New("配对码无效或已过期")
	}
	a.login.pin <- code
	a.login.pin = nil
	return nil
}
func (a *App) logout() error {
	a.cancelLogin()
	if err := a.wx.Logout(a.ctx); err != nil {
		return errors.New("解除本机绑定失败")
	}
	a.remote.Reset()
	a.mu.Lock()
	a.lastFile = ""
	a.mu.Unlock()
	a.record("已解除微信绑定")
	return nil
}
