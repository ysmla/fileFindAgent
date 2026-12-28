package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"filefindagent/internal/send"
	qr "github.com/skip2/go-qrcode"
)

//go:embed settings.html
var page []byte

//go:embed settings.js
var script []byte

type control interface {
	Login(context.Context, func(string), func(context.Context) (string, error)) error
	Logout(context.Context) error
	SetMaxMiB(int64) error
	Status() send.Status
}

type panel struct {
	ctx             context.Context
	svc             control
	host, root, key string
	models          *modelSettings
	resetCore       func()

	// A refresh must release the old Login before starting its replacement.
	actions sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}

	mu       sync.Mutex
	scanning bool
	qr       string
	pin      chan string
	err      string
}

func newPanel(ctx context.Context, svc control, host, root string) *panel {
	return &panel{ctx: ctx, svc: svc, host: host, root: root, key: rand.Text()}
}

func (p *panel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; img-src data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	origin := r.Header.Get("Origin")
	if r.Host != p.host || (origin != "" && origin != "http://"+p.host) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/":
			h.Set("Content-Type", "text/html; charset=utf-8")
			w.Write(page)
			return
		case "/settings.js":
			h.Set("Content-Type", "text/javascript; charset=utf-8")
			w.Write(script)
			return
		}
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Panel-Key")), []byte(p.key)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/status" {
		status := p.svc.Status()
		p.mu.Lock()
		state := struct {
			send.Status
			Root, QR, Error   string
			Scanning, NeedPIN bool
			Model             modelStatus
		}{status, p.root, p.qr, p.err, p.scanning, p.pin != nil, p.models.status()}
		p.mu.Unlock()
		h.Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(state)
		return
	}
	if r.Method != http.MethodPost || origin != "http://"+p.host {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	maxBody := int64(1024)
	if r.URL.Path == "/model" || r.URL.Path == "/model/test" {
		maxBody = 16 << 10
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "请检查输入内容。", http.StatusBadRequest)
		return
	}
	switch r.URL.Path {
	case "/model", "/model/test", "/model/clear":
		p.updateModel(w, r)
		return
	case "/limit":
		n, err := strconv.ParseInt(r.PostForm.Get("limit"), 10, 64)
		if err != nil || n < 1 || p.svc.SetMaxMiB(n) != nil {
			http.Error(w, "保存失败，请填写有效的正整数并检查本机存储。", http.StatusBadRequest)
			return
		}
	case "/login":
		p.actions.Lock()
		defer p.actions.Unlock()
		if p.cancel != nil {
			p.cancel()
			<-p.done
		}
		if p.svc.Status().Bound {
			http.Error(w, "已绑定微信，请先解除本机绑定。", http.StatusConflict)
			return
		}
		ctx, cancel := context.WithTimeout(p.ctx, 5*time.Minute)
		p.cancel, p.done = cancel, make(chan struct{})
		p.mu.Lock()
		p.scanning, p.err = true, ""
		p.mu.Unlock()
		go p.login(ctx, cancel, p.done)
	case "/pin":
		code := strings.TrimSpace(r.PostForm.Get("pin"))
		p.mu.Lock()
		defer p.mu.Unlock()
		if code == "" || len(code) > 64 || p.pin == nil {
			http.Error(w, "配对码无效或已过期，请刷新二维码。", http.StatusBadRequest)
			return
		}
		p.pin <- code
		p.pin = nil
	case "/logout":
		p.actions.Lock()
		defer p.actions.Unlock()
		if r.PostForm.Get("confirm") != "yes" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := p.svc.Logout(r.Context()); err != nil {
			http.Error(w, "解除本机绑定失败，请稍后重试。", http.StatusConflict)
			return
		}
		if p.resetCore != nil {
			p.resetCore()
		}
	default:
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *panel) login(ctx context.Context, cancel context.CancelFunc, done chan struct{}) {
	defer close(done)
	defer cancel()
	show := func(content string) {
		png, err := qr.Encode(content, qr.Medium, 256)
		if err != nil {
			cancel()
			return
		}
		p.mu.Lock()
		p.qr = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
		p.mu.Unlock()
	}
	pair := func(ctx context.Context) (string, error) {
		ch := make(chan string, 1)
		p.mu.Lock()
		p.pin = ch
		p.mu.Unlock()
		select {
		case code := <-ch:
			return code, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	err := p.svc.Login(ctx, show, pair)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scanning, p.qr, p.pin = false, "", nil
	if err != nil {
		p.err = "绑定未完成，请检查网络并重新获取二维码。"
	}
}
