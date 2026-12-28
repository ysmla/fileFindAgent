// Package send runs a single-owner Weixin inbox and attachment delivery service.
package send

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"filefindagent/internal/file"
	"filefindagent/internal/send/ilink"
)

// Message intentionally omits the owner's Weixin ID and reply token.
type Message struct {
	ID, SessionID, Text string
	Followups           []string // Original text in receipt order, classified by the model.
	// Local receipt time, before queueing. Zero for pre-upgrade pending jobs.
	ReceivedAt time.Time
}

type Delivery string

const (
	Submitted Delivery = "submitted"
	Uncertain Delivery = "unknown"
	Failed    Delivery = "failed"
)

// ErrPending means a message arrived between Check and the first send. No
// action was taken. Call Check again before deciding whether to proceed.
var ErrPending = errors.New("有新消息待判断，请先检查补充条件")

// ErrUploadFailed indicates a definite failure after Weixin acknowledged
// the "found" notice. The caller can still explain the transfer failure.
var ErrUploadFailed = errors.New("文件上传失败，请稍后重试。")

// Output is valid only during Run. The owner and reply token cannot be
// supplied by the model. Calls are synchronous, including submission to Weixin.
type Output interface {
	Check(context.Context) ([]string, error)
	SendMessage(context.Context, string) (Delivery, error)
	SendFile(context.Context, file.Item) (Delivery, error)
}

type Files interface {
	OpenForSend(context.Context, string, file.Ref) (*file.Attachment, error)
}

type Config struct {
	Dir   string
	Files Files
	// Run owns the task deadline and all normal replies. Its return value
	// is a short local status, never a message body or user data.
	Run func(context.Context, Message, Output) (string, error)
	// ShouldMerge runs outside SQLite with Check's deadline.
	ShouldMerge func(context.Context, Message, string) (bool, error)
}

type Status struct {
	Connection  string
	OwnerHint   string
	Bound       bool
	MaxMiB      int64
	Waiting     int
	Stage, Name string
	Bytes, Size int64
	Last        string
}

// The login ID is a channel identifier, not necessarily a WeChat nickname.
func ownerHint(b ilink.Binding) string {
	id, _, _ := strings.Cut(b.Owner, "@")
	runes := []rune(id)
	if !b.Valid() || len(runes) < 6 {
		return ""
	}
	return "••••" + string(runes[len(runes)-4:])
}

type transport interface {
	QR(context.Context) (string, string, error)
	Confirm(context.Context, string, func(context.Context) (string, error)) (ilink.Binding, error)
	Poll(context.Context, ilink.Binding, string) ([]ilink.Message, string, error)
	Text(context.Context, ilink.Binding, string, string) error
	Upload(context.Context, ilink.Binding, io.ReadSeeker, string, int64, func(int64)) (ilink.Media, error)
	Submit(context.Context, ilink.Binding, string, ilink.Media) error
}

type Service struct {
	cfg    Config
	db     *store
	client transport

	mu        sync.Mutex
	status    Status
	ctx       context.Context
	cancel    context.CancelFunc
	loginDone chan struct{}
	active    *connection
	closed    bool
	done      chan struct{}
	closeErr  error
}

func DefaultDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "FileFindAgent", "send"), nil
}

func New(cfg Config) (*Service, error) {
	if cfg.Files == nil || cfg.Run == nil {
		return nil, errors.New("缺少文件服务或消息处理函数")
	}
	if cfg.Dir == "" {
		dir, err := DefaultDir()
		if err != nil {
			return nil, err
		}
		cfg.Dir = dir
	}
	db, err := openStore(cfg.Dir)
	if err != nil {
		return nil, err
	}
	b, _, _, n, err := db.load()
	if err != nil {
		db.close()
		return nil, err
	}
	return &Service{cfg: cfg, db: db, client: ilink.New(), done: make(chan struct{}),
		status: Status{Connection: "stopped", Stage: "idle", MaxMiB: n, Bound: b.Valid(), OwnerHint: ownerHint(b)}}, nil
}

var errStopped = errors.New("微信服务未启动或已停止")

func (s *Service) Start(parent context.Context) error {
	return s.start(parent, false)
}

// StartPaused restores settings without contacting Weixin or processing the queue.
func (s *Service) StartPaused(parent context.Context) error {
	return s.start(parent, true)
}

func (s *Service) start(parent context.Context, paused bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errStopped
	}
	if s.ctx != nil {
		return errors.New("微信服务已经启动")
	}
	if err := parent.Err(); err != nil {
		return err
	}
	b, id, cursor, _, err := s.db.load()
	if err != nil {
		return err
	}
	s.ctx, s.cancel = context.WithCancel(parent)
	s.status.Connection = "unbound"
	if paused {
		s.status.Connection = "paused"
	} else if b.Valid() {
		s.connect(b, id, cursor)
	}
	return nil
}

// Login blocks until the QR expires, the context ends, or binding completes.
// pin is only used for a verification challenge issued by Weixin itself.
func (s *Service) Login(ctx context.Context, show func(string), pin func(context.Context) (string, error)) error {
	s.mu.Lock()
	if s.closed || s.ctx == nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return errStopped
	}
	if show == nil || s.active != nil || s.loginDone != nil || s.status.Connection == "paused" {
		s.mu.Unlock()
		return errors.New("请先解除现有绑定或结束上一次扫码")
	}
	s.loginDone = make(chan struct{})
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	s.mu.Unlock()
	defer func() {
		stop()
		cancel()
		s.mu.Lock()
		close(s.loginDone)
		s.loginDone = nil
		s.mu.Unlock()
	}()

	code, image, err := s.client.QR(ctx)
	if err != nil {
		return err
	}
	show(image)
	b, err := s.client.Confirm(ctx, code, pin)
	if err != nil {
		return err
	}
	if !b.Valid() {
		return errors.New("微信绑定信息不完整")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return errStopped
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := rand.Text()
	if err := s.db.bind(b, id); err != nil {
		return err
	}
	s.connect(b, id, "")
	return nil
}

// Logout only clears this machine's binding. Stop all old work before
// clearing its queue so a reply can never cross into a new binding.
func (s *Service) Logout(ctx context.Context) error {
	s.mu.Lock()
	if s.closed || s.ctx == nil {
		s.mu.Unlock()
		return errStopped
	}
	if s.loginDone != nil {
		s.mu.Unlock()
		return errors.New("请先结束扫码")
	}
	c := s.active
	if c == nil {
		if s.status.Connection == "paused" && s.status.Bound {
			if err := s.db.bind(ilink.Binding{}, ""); err != nil {
				s.mu.Unlock()
				return err
			}
			s.status = Status{Connection: "paused", Stage: "idle", MaxMiB: s.status.MaxMiB}
		}
		s.mu.Unlock()
		return nil
	}
	c.cancel()
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errStopped
	}
	if s.active != c {
		return nil
	}
	if err := s.db.bind(ilink.Binding{}, ""); err != nil {
		return err
	}
	s.active = nil
	s.status = Status{Connection: "unbound", Stage: "idle", MaxMiB: s.status.MaxMiB}
	return nil
}

func (s *Service) SetMaxMiB(n int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errStopped
	}
	if n < 1 || n > MaxAllowedMiB {
		return errors.New("请输入有效的单文件大小上限（正整数 MiB）")
	}
	if err := s.db.setMax(n); err != nil {
		return err
	}
	s.status.MaxMiB = n
	return nil
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	if s.closed || (s.ctx != nil && s.ctx.Err() != nil) {
		st.Connection = "stopped"
		return st
	}
	if st.Bound {
		n, err := s.db.count()
		if err != nil {
			st.Connection = "error"
		}
		if st.Stage != "idle" && n > 0 {
			n--
		}
		st.Waiting = n
	}
	return st
}

// Close cancels the entire service. If the caller times out cleanup continues.
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		if s.cancel != nil {
			s.cancel()
		}
		go func(login chan struct{}, c *connection) {
			if login != nil {
				<-login
			}
			if c != nil {
				<-c.done
			}
			s.closeErr = s.db.close()
			close(s.done)
		}(s.loginDone, s.active)
	}
	s.mu.Unlock()
	select {
	case <-s.done:
		return s.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}
