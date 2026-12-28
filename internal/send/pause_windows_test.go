package send

import (
	"context"
	"filefindagent/internal/send/ilink"
	"testing"
)

func TestDesktopPauseAndScopeChange(t *testing.T) {
	cfg := Config{Dir: t.TempDir(), Files: fakeFiles{}, Run: func(context.Context, Message, Output) (string, error) {
		t.Error("old request executed after scope change")
		return "", nil
	}}
	m := mockTransport()
	s := openTestService(t, cfg, m)
	expect(t, m.cursors, "")
	if s.DiscardPending() == nil {
		t.Fatal("discard allowed while running")
	}
	check(t, s.Pause())
	if st := s.Status(); st.Connection != "paused" || !st.Bound {
		t.Fatal(st)
	}
	msgs := []ilink.Message{request("old")}
	n, err := s.db.enqueue(msgs, "position")
	check(t, err)
	if n != 1 {
		t.Fatal(n)
	}
	check(t, s.Close(context.Background()))
	s, err = New(cfg)
	check(t, err)
	defer s.Close(context.Background())
	s.client = m
	check(t, s.StartPaused(t.Context()))
	if st := s.Status(); st.Waiting != 1 || !st.Bound || st.Connection != "paused" {
		t.Fatal(st)
	}
	check(t, s.DiscardPending())
	n, err = s.db.enqueue(msgs, "")
	check(t, err)
	if n != 0 || s.Status().Waiting != 0 {
		t.Fatal("deduplication or queue reset failed")
	}
	check(t, s.Resume())
	expect(t, m.cursors, "position")
	check(t, s.Pause())
	check(t, s.Logout(t.Context()))
	check(t, s.Resume())
	if st := s.Status(); st.Bound || st.Connection != "unbound" {
		t.Fatal(st)
	}
}
