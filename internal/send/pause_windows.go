package send

import (
	"errors"
	"time"
)

// Pause joins the poller, notifier and worker before returning. A caller
// changing policy must cancel Login first. Pending jobs survive ordinary pauses.
func (s *Service) Pause() error {
	s.mu.Lock()
	if s.closed || s.ctx == nil || s.ctx.Err() != nil || s.loginDone != nil {
		s.mu.Unlock()
		return errStopped
	}
	c := s.active
	if c != nil {
		c.cancel()
		s.mu.Unlock()
		<-c.done
		s.mu.Lock()
		if s.closed || s.active != c {
			s.mu.Unlock()
			return errStopped
		}
		s.active = nil
	}
	s.status.Connection = "paused"
	s.mu.Unlock()
	return nil
}

// DiscardPending removes old task data while retaining the binding, cursor
// and deduplication keys. Only valid with no worker able to process jobs.
func (s *Service) DiscardPending() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.status.Connection != "paused" || s.active != nil {
		return errors.New("请先暂停微信服务")
	}
	_, err := s.db.db.Exec(`UPDATE messages SET done=?, payload=NULL, ahead=NULL,
 noticed=NULL, phase=NULL WHERE done IS NULL`, time.Now().Unix())
	return err
}

func (s *Service) Resume() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx == nil || s.ctx.Err() != nil || s.status.Connection != "paused" {
		return errStopped
	}
	b, id, cursor, _, err := s.db.load()
	if err != nil {
		return err
	}
	s.status.Connection = "unbound"
	if b.Valid() {
		s.connect(b, id, cursor)
	}
	return nil
}
