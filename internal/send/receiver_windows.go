package send

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"filefindagent/internal/send/ilink"
)

// Each connection owns exactly one binding. Signals are coalesced; SQLite,
// not these channels, determines which messages have yet to be processed.
type connection struct {
	*Service
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	binding      ilink.Binding
	session      string
	notice, work chan struct{}
	// Non-nil only while the poller is reconnecting. Protected by Service.mu.
	reconnected chan struct{}
}

// Caller holds s.mu.
func (s *Service) connect(b ilink.Binding, id, cursor string) {
	ctx, cancel := context.WithCancel(s.ctx)
	c := &connection{Service: s, ctx: ctx, cancel: cancel, done: make(chan struct{}), binding: b, session: id,
		notice: make(chan struct{}, 1), work: make(chan struct{}, 1)}
	s.active = c
	s.status.Connection = "connecting"
	s.status.OwnerHint = ownerHint(b)
	s.status.Bound = true
	go func() {
		defer close(c.done)
		defer cancel()
		var group sync.WaitGroup
		run := func(fn func() error) {
			group.Go(func() {
				if err := fn(); err != nil {
					s.mu.Lock()
					if ctx.Err() == nil {
						s.status.Connection = "error"
						if errors.Is(err, ilink.ErrExpired) {
							s.status.Connection = "expired"
						}
						cancel()
					}
					s.mu.Unlock()
				}
			})
		}
		run(func() error { return c.receive(cursor) })
		run(c.notify)
		run(c.process)
		group.Wait()
		s.mu.Lock()
		s.status.Stage = "idle"
		s.status.Name = ""
		s.status.Size, s.status.Bytes = 0, 0
		s.mu.Unlock()
	}()
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func pause(ctx context.Context, delay time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

func (c *connection) receive(cursor string) error {
	delay := time.Second
	online := false
	for c.ctx.Err() == nil {
		msgs, next, err := c.client.Poll(c.ctx, c.binding, cursor)
		if c.ctx.Err() != nil {
			return c.ctx.Err()
		}
		if errors.Is(err, ilink.ErrExpired) {
			return err
		}
		if err != nil {
			c.mu.Lock()
			if c.ctx.Err() == nil {
				c.status.Connection = "reconnecting"
				if c.reconnected == nil {
					c.reconnected = make(chan struct{})
				}
			}
			c.mu.Unlock()
			if err := pause(c.ctx, delay); err != nil {
				return err
			}
			delay = min(2*delay, time.Minute)
			continue
		}
		delay = time.Second
		// Avoid re-encrypting the same cursor on every empty poll.
		changed := ""
		if next != "" && next != cursor {
			changed = next
		}
		n, err := c.db.enqueue(msgs, changed)
		if err != nil {
			return err
		}
		if changed != "" {
			cursor = changed
		}
		c.mu.Lock()
		if c.ctx.Err() == nil {
			c.status.Connection = "online"
			if c.reconnected != nil {
				close(c.reconnected)
				c.reconnected = nil
			}
		}
		c.mu.Unlock()
		// Wait for a successful authenticated poll before resuming old work.
		if !online || n > 0 {
			signal(c.notice)
		}
		if !online {
			signal(c.work)
			online = true
		}
		if n == 0 {
			if err := pause(c.ctx, 300*time.Millisecond); err != nil {
				return err
			}
		}
	}
	return c.ctx.Err()
}

// Don't drain the durable queue into a known outage. The poller is the
// only goroutine that changes connectivity; shutdown always wakes waiters.
func (c *connection) waitOnline(ctx context.Context) error {
	for {
		c.mu.Lock()
		ready := c.reconnected
		c.mu.Unlock()
		if ready == nil {
			return ctx.Err()
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Retry only a definitely rejected transient request. A timeout during
// sendmessage can mean the message is already on the user's phone.
func (c *connection) text(ctx context.Context, reply, text string) error {
	err := c.client.Text(ctx, c.binding, reply, text)
	if errors.Is(err, ilink.ErrTemporary) && !errors.Is(err, ilink.ErrUnknown) {
		if err := pause(ctx, time.Second); err != nil {
			return err
		}
		err = c.client.Text(ctx, c.binding, reply, text)
	}
	return err
}

// An uncertain progress notification must not cause replay of a task.
func (c *connection) progress(reply, text string) error {
	err := c.text(c.ctx, reply, text)
	if errors.Is(err, ilink.ErrExpired) {
		return err
	}
	return c.ctx.Err()
}

func (c *connection) notify() error {
	for {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-c.notice:
		}
		for c.ctx.Err() == nil {
			j, err := c.db.nextNotice()
			if err != nil {
				return err
			}
			if j == nil {
				break
			}
			if err := c.waitOnline(c.ctx); err != nil {
				return err
			}
			msg := "收到，正在处理你的请求…"
			if j.Phase == merged {
				msg = "收到，已将补充条件并入上一条请求。"
			} else if j.Ahead > 0 {
				msg = fmt.Sprintf("收到，已加入队列，前面还有 %d 个任务。", j.Ahead)
			}
			if err := c.progress(j.Msg.Context, msg); err != nil {
				return err
			}
			if j.Phase == merged {
				if err := c.db.finish(j.Msg.ID); err != nil {
					return err
				}
				continue
			}
			if err := c.db.noticed(j.Msg.ID); err != nil {
				return err
			}
			signal(c.work)
		}
	}
}

func (c *connection) process() error {
	for {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-c.work:
		}
		for c.ctx.Err() == nil {
			j, err := c.db.head()
			if err != nil {
				return err
			}
			if j == nil || !j.Noticed {
				break
			}
			if err := c.waitOnline(c.ctx); err != nil {
				return err
			}
			c.mu.Lock()
			c.status.Stage = "working"
			c.mu.Unlock()
			last, err := c.execute(j)
			if err != nil {
				return err
			}
			c.mu.Lock()
			err = c.db.finish(j.Msg.ID)
			c.status.Last = last
			c.status.Stage, c.status.Name = "idle", ""
			c.status.Bytes, c.status.Size = 0, 0
			c.mu.Unlock()
			if err != nil {
				return err
			}
		}
	}
}
