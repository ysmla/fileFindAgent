package send

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"filefindagent/internal/file"
	"filefindagent/internal/send/ilink"
)

const (
	working    = "working"
	merged     = "merged" // backwards compatibility with pending notices
	sealed     = "sealed"
	submitting = "submitting"
	submitted  = "submitted"
	failed     = "failed"
	unknown    = "unknown"
	reporting  = "reporting"
)

var errStorage = errors.New("本机消息状态保存失败，已停止处理")

type responseDeadlineKey struct{}
type responseDeadlines struct{ notice, prepare time.Time }

// WithResponseDeadline limits the time available to report finding a file.
// The optional prepareBy leaves time to respond if opening the file stalls.
// After Weixin accepts that notice the upload still follows ctx cancellation.
func WithResponseDeadline(ctx context.Context, deadline time.Time, prepareBy ...time.Time) context.Context {
	limits := responseDeadlines{notice: deadline}
	if len(prepareBy) > 0 {
		limits.prepare = prepareBy[0]
	}
	return context.WithValue(ctx, responseDeadlineKey{}, limits)
}

func (c *connection) execute(j *job) (string, error) {
	switch j.Phase {
	case "":
		if err := c.db.phase(j.Msg.ID, working); err != nil {
			return "", err
		}
		if j.Ahead > 0 {
			if err := c.progress(j.Msg.Context, "轮到你的请求了，正在处理…"); err != nil {
				return "", err
			}
		}
		return c.run(j)
	case working, sealed:
		return c.systemReply(j, "上次任务在提交附件前中断，请重新发送请求。", "任务已中断")
	case submitting, unknown:
		return c.systemReply(j, "附件提交结果不明，请先检查微信是否已收到。为避免重复发送，本次不会自动重发。", "附件提交结果不明")
	case submitted:
		return c.systemReply(j, "上次附件已提交给微信，请在聊天中查看。", "附件已提交")
	case failed:
		return c.systemReply(j, "上次附件提交失败，请重新发起请求。", "附件提交失败")
	case reporting:
		return "上次文字提交结果不明，未重复发送", nil
	default:
		return "", errors.New("无效的发送状态")
	}
}

// Only crash recovery or inability to respond gets a system reply. All
// normal user-visible content is supplied by Core, with no extra report.
func (c *connection) systemReply(j *job, text, last string) (string, error) {
	if err := c.waitOnline(c.ctx); err != nil {
		return "", err
	}
	if err := c.db.phase(j.Msg.ID, reporting); err != nil {
		return "", err
	}
	c.setStage(reporting)
	err := c.text(c.ctx, j.Msg.Context, text)
	if errors.Is(err, ilink.ErrExpired) {
		return "", err
	}
	if errors.Is(err, ilink.ErrUnknown) {
		last += "，汇报结果不明"
	} else if err != nil {
		last += "，汇报失败"
	}
	return last, nil
}

func (c *connection) setStage(stage string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Stage = stage
	if stage == working {
		c.status.Name = ""
		c.status.Bytes, c.status.Size = 0, 0
	}
}

// jobOutput is scoped to one durable inbox row and one binding. A fresh
// instance cannot be created after a crash because the row is already working.
type jobOutput struct {
	c                *connection
	msg              Message
	reply            string
	life             context.Context
	mu               sync.Mutex
	locked, separate bool
	classifying      bool
	progressSent     bool
	fatal            error
	messages         map[[32]byte]Delivery
	files            map[string]Delivery
}

func (c *connection) run(j *job) (string, error) {
	ctx, cancel := context.WithCancel(c.ctx)
	out := &jobOutput{
		c: c, life: ctx, reply: j.Msg.Context,
		msg:      Message{ID: j.Msg.ID, SessionID: c.session, Text: j.Msg.Text, ReceivedAt: j.ReceivedAt},
		messages: make(map[[32]byte]Delivery), files: make(map[string]Delivery),
	}
	last, err := c.cfg.Run(ctx, out.msg, out)
	cancel()
	// Invalidate this capability before allowing the queue to advance.
	out.mu.Lock()
	defer out.mu.Unlock()
	if c.ctx.Err() != nil {
		return "", c.ctx.Err()
	}
	if out.fatal != nil {
		return "", out.fatal
	}
	if err != nil && len(out.messages)+len(out.files) == 0 {
		// A final timeout reply may itself have raced a new request. Only
		// the current row is closed here. Leave new input for the next Run.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrPending) {
			return c.systemReply(j, "还没能确定要发的文件，请补充文件名、类型或时间线索后重试。", "处理超时")
		}
		return c.systemReply(j, "这次请求处理失败，本次未发送。请稍后重试。", "处理失败")
	}
	return last, nil
}

// The caller's context carries Core's budget. Also stop on logout, service
// shutdown or a returned Run, even if a caller passes a detached context.
func (o *jobOutput) enter(parent context.Context) (context.Context, func()) {
	o.mu.Lock()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(o.life, cancel)
	if o.life.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel(); o.mu.Unlock() }
}

func (o *jobOutput) storageError() error {
	o.fatal = errStorage
	return o.fatal
}

// Progress is an optional, best-effort update while Core is searching. It
// consumes neither the first-delivery boundary nor a final reply.
func (o *jobOutput) Progress(parent context.Context, text string) error {
	ctx, leave := o.enter(parent)
	defer leave()
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.fatal != nil {
		return o.fatal
	}
	if o.progressSent || o.locked || strings.TrimSpace(text) == "" {
		return nil
	}
	o.progressSent = true
	if err := o.c.waitOnline(ctx); err != nil {
		return err
	}
	err := o.c.text(ctx, o.reply, text)
	if errors.Is(err, ilink.ErrExpired) {
		o.fatal = ilink.ErrExpired
		return o.fatal
	}
	return ctx.Err()
}

// ShouldMerge can involve a long model call. Allow an advisory Progress
// during that call, but no other Check or delivery until its result is known.
// The caller holds o.mu and regains it before using the classifier's result.
func (o *jobOutput) classify(ctx context.Context, text string) (bool, error) {
	msg := o.msg
	o.classifying = true
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		o.classifying = false
	}()
	return o.c.cfg.ShouldMerge(ctx, msg, text)
}

// Check consumes only adjacent refinements. Once the model identifies a
// separate request, it is a FIFO boundary and must never be skipped.
func (o *jobOutput) Check(parent context.Context) ([]string, error) {
	ctx, leave := o.enter(parent)
	defer leave()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.fatal != nil {
		return nil, o.fatal
	}
	if o.classifying {
		return nil, ErrPending
	}
	if o.locked || o.separate || o.c.cfg.ShouldMerge == nil {
		return nil, nil
	}
	var extra []string
	for {
		next, err := o.c.db.following()
		if err != nil {
			return extra, o.storageError()
		}
		if next == nil {
			return extra, nil
		}
		if next.Phase != "" {
			o.separate = true
			return extra, nil
		}
		combine, err := o.classify(ctx, next.Msg.Text)
		if ctx.Err() != nil {
			return extra, ctx.Err()
		}
		if o.life.Err() != nil {
			return extra, o.life.Err()
		}
		if o.fatal != nil {
			return extra, o.fatal
		}
		if err != nil {
			return extra, errors.New("无法确认补充条件，本次未发送。")
		}
		if !combine {
			o.separate = true
			return extra, nil
		}
		if err := o.c.db.finish(next.Msg.ID); err != nil {
			return extra, o.storageError()
		}
		o.msg.Followups = append(o.msg.Followups, next.Msg.Text)
		extra = append(extra, next.Msg.Text)
	}
}

// Race the last check against polling in a single SQL statement. Once any
// delivery begins, later input belongs to a new task and is left in the queue.
func (o *jobOutput) begin(ctx context.Context) error {
	if o.fatal != nil {
		return o.fatal
	}
	if o.classifying {
		return ErrPending
	}
	if err := o.c.waitOnline(ctx); err != nil {
		return err
	}
	if !o.locked {
		if o.separate || o.c.cfg.ShouldMerge == nil {
			if err := o.phase(sealed); err != nil {
				return err
			}
		} else {
			ok, err := o.c.db.sealIfAlone(o.msg.ID)
			if err != nil {
				return o.storageError()
			}
			if !ok {
				return ErrPending
			}
		}
		o.locked = true
	}
	return ctx.Err()
}

func (o *jobOutput) phase(name string) error {
	if err := o.c.db.phase(o.msg.ID, name); err != nil {
		return o.storageError()
	}
	return nil
}

func (o *jobOutput) receipt(ctx context.Context, err error, kind string) (Delivery, error) {
	switch {
	case err == nil:
		return Submitted, nil
	case errors.Is(err, ilink.ErrExpired):
		o.fatal = ilink.ErrExpired
		return Failed, o.fatal
	case errors.Is(err, ilink.ErrUnknown) || ctx.Err() != nil:
		return Uncertain, errors.New(kind + "提交结果不明，请先检查微信，不要自动重发。")
	default:
		return Failed, errors.New(kind + "发送失败，请稍后重试。")
	}
}

func duplicate(d Delivery) (Delivery, error) {
	if d == Uncertain {
		return d, errors.New("上次提交结果不明，本次没有重发。")
	}
	return d, nil
}

func (o *jobOutput) SendMessage(parent context.Context, text string) (Delivery, error) {
	ctx, leave := o.enter(parent)
	defer leave()
	if strings.TrimSpace(text) == "" {
		return Failed, errors.New("消息内容不能为空")
	}
	if err := o.begin(ctx); err != nil {
		return Failed, err
	}
	key := sha256.Sum256([]byte(text))
	if prev, ok := o.messages[key]; ok {
		return duplicate(prev)
	}
	if err := o.phase(reporting); err != nil {
		return Failed, err
	}
	if err := ctx.Err(); err != nil {
		return Failed, err
	}
	o.c.setStage(reporting)
	defer o.c.setStage(working)
	d, err := o.receipt(ctx, o.c.text(ctx, o.reply, text), "文字")
	if d != Failed {
		o.messages[key] = d
	}
	return d, err
}

// A native volume check can outlive cancellation. Limit stuck opens, and
// only transfer handle ownership if the caller is still waiting. This worker
// has no transport capability and cannot upload a late result.
var openSlots = make(chan struct{}, 2)

func openAttachment(ctx context.Context, files Files, session string, ref file.Ref) (*file.Attachment, error) {
	select {
	case openSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return nil, file.ErrBusy
	}
	type result struct {
		a   *file.Attachment
		err error
	}
	ready := make(chan result)
	go func() {
		defer func() { <-openSlots }()
		a, err := files.OpenForSend(ctx, session, ref)
		select {
		case ready <- result{a, err}:
		case <-ctx.Done():
			if a != nil {
				a.Close()
			}
		}
	}()
	select {
	case r := <-ready:
		if r.err != nil && r.a != nil {
			r.a.Close()
		}
		return r.a, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type rejectedFile struct{ error }

func (rejectedFile) Unwrap() error { return ErrUploadFailed }

func (o *jobOutput) SendFile(parent context.Context, item file.Item) (Delivery, error) {
	active, leave := o.enter(parent)
	defer leave()
	limits, _ := active.Value(responseDeadlineKey{}).(responseDeadlines)
	ctx := active
	if !limits.notice.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(active, limits.notice)
		defer cancel()
	}
	prepare := ctx
	if !limits.prepare.IsZero() {
		var cancel context.CancelFunc
		prepare, cancel = context.WithDeadline(ctx, limits.prepare)
		defer cancel()
	}
	if err := o.begin(prepare); err != nil {
		return Failed, err
	}
	if item.Ref == "" {
		return Failed, errors.New("无效的文件引用")
	}
	key := item.Entity
	if key == "" {
		key = string(item.Ref)
	}
	if prev, ok := o.files[key]; ok {
		return duplicate(prev)
	}
	c := o.c
	a, err := openAttachment(prepare, c.cfg.Files, c.session, item.Ref)
	if err != nil {
		switch {
		case prepare.Err() != nil:
			return Failed, prepare.Err()
		case errors.Is(err, file.ErrDenied):
			return Failed, errors.New("当前没有权限发送这份文件，请检查电脑端的发送范围。")
		case errors.Is(err, file.ErrBusy):
			return Failed, errors.New("文件正被占用，请稍后重试。")
		case errors.Is(err, file.ErrStale):
			return Failed, errors.New("文件已变化或引用已过期，请重新查找。")
		default:
			return Failed, errors.New("无法打开文件，请稍后重试。")
		}
	}
	defer a.Close()
	if err := prepare.Err(); err != nil {
		return Failed, err
	}
	if item.Name != a.Name || item.Size != a.Size || a.Size < 0 {
		return Failed, errors.New("文件信息已变化，请重新查找。")
	}
	c.mu.Lock()
	limit := c.status.MaxMiB
	c.mu.Unlock()
	if a.Size > limit<<20 {
		return Failed, fmt.Errorf("文件大小 %s 超过当前 %d MiB 的发送上限。", sizeText(a.Size), limit)
	}
	if err := ctx.Err(); err != nil {
		return Failed, err
	}
	err = c.text(ctx, o.reply, fmt.Sprintf("找到了「%s」（%s），正在上传…", a.Name, sizeText(a.Size)))
	if errors.Is(err, ilink.ErrExpired) {
		o.fatal = ilink.ErrExpired
		return Failed, o.fatal
	}
	if err := ctx.Err(); err != nil {
		return Failed, err
	}
	if err != nil {
		return Failed, errors.New("未能确认微信收到上传提示，文件尚未发送。")
	}
	// Only a confirmed, timely notice permits the upload to outlive the
	// response deadline. The caller and service may still cancel it.
	ctx = active
	c.mu.Lock()
	c.status.Name, c.status.Size, c.status.Stage = a.Name, a.Size, "uploading"
	c.mu.Unlock()
	defer c.setStage(working)
	progress := func(n int64) { c.mu.Lock(); c.status.Bytes = n; c.mu.Unlock() }
	var media ilink.Media
	for attempt := 0; attempt < 2; attempt++ {
		progress(0)
		media, err = c.client.Upload(ctx, c.binding, a, a.Name, a.Size, progress)
		if !errors.Is(err, ilink.ErrTemporary) || attempt == 1 {
			break
		}
		if err := pause(ctx, time.Second); err != nil {
			return Failed, err
		}
	}
	if errors.Is(err, ilink.ErrExpired) {
		o.fatal = ilink.ErrExpired
		return Failed, o.fatal
	}
	if err := ctx.Err(); err != nil {
		return Failed, err
	}
	if err != nil {
		return Failed, ErrUploadFailed
	}
	// Record the point of no replay before each individual submission.
	if err := o.phase(submitting); err != nil {
		return Failed, err
	}
	c.setStage(submitting)
	if err := ctx.Err(); err != nil {
		return Failed, err
	}
	d, err := o.receipt(ctx, c.client.Submit(ctx, c.binding, o.reply, media), "附件")
	if d != Failed {
		o.files[key] = d
	} else if o.fatal == nil {
		err = rejectedFile{err}
	}
	if dbErr := o.phase(string(d)); dbErr != nil {
		return d, dbErr
	}
	return d, err
}

func sizeText(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d 字节", n)
	}
	if n < 1<<20 {
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20))
}
