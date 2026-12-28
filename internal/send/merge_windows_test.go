package send

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"filefindagent/internal/file"
	"filefindagent/internal/send/ilink"
)

func TestRefineDuringLookup(t *testing.T) {
	m := mockTransport()
	started := make(chan struct{})
	release := make(chan struct{})
	var deadline time.Time
	handle := func(ctx context.Context, msg Message, out Output) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		deadline, _ = ctx.Deadline()
		if msg.ID != "1" || msg.ReceivedAt.IsZero() {
			return "", errors.New("supplement was executed as a job")
		}
		if extras, err := out.Check(ctx); err != nil || len(extras) != 0 {
			return "", errors.New("unexpected followup")
		}
		progress := out.(interface {
			Progress(context.Context, string) error
		})
		for range 2 {
			if err := progress.Progress(ctx, "还在核对版本"); err != nil {
				return "", err
			}
		}
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		if _, err := out.SendMessage(ctx, "stale answer"); !errors.Is(err, ErrPending) {
			return "", errors.New("first action should have been blocked")
		}
		extra, err := out.Check(ctx)
		if err != nil || !slices.Equal(extra, []string{"pdf 的就行"}) {
			return "", errors.New("bad supplements")
		}
		d, err := out.SendFile(ctx, file.Item{Ref: "first", Name: "paper.pdf", Size: 8})
		if err != nil {
			return "", err
		}
		m.events <- "delivery:" + string(d)
		more, err := out.Check(ctx)
		if err != nil || len(more) > 0 {
			return "", errors.New("supplement consumed twice")
		}
		return sendText(ctx, out, "已发送论文。")
	}
	classify := func(ctx context.Context, msg Message, next string) (bool, error) {
		got, _ := ctx.Deadline()
		if !got.Equal(deadline) || next != "pdf 的就行" || msg.Text != "论文" {
			return false, errors.New("wrong pair")
		}
		return true, nil
	}
	s := openTestService(t, Config{Dir: t.TempDir(), Files: fakeFiles{size: 8}, ShouldMerge: classify, Run: handle}, m)
	original, supplement := request("1"), request("2")
	original.Text, supplement.Text = "论文", "pdf 的就行"
	m.in <- batch{msgs: []ilink.Message{original}}
	expect(t, m.events, "reply1:收到")
	expect(t, m.events, "reply1:还在核对版本")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("core did not start")
	}
	m.in <- batch{msgs: []ilink.Message{supplement, supplement}}
	expect(t, m.events, "reply2:收到，已加入队列")
	close(release)
	for _, event := range []string{"reply1:找到了", "upload:paper.pdf", "reply1:submit", "delivery:submitted", "reply1:已发送论文。"} {
		expect(t, m.events, event)
	}
	waitFor(t, func() bool { return s.Status().Stage == "idle" && s.Status().Waiting == 0 })
	if len(m.events) > 0 || time.Until(deadline) > 90*time.Second {
		t.Fatalf("lookup was duplicated or deadline extended: %v", deadline)
	}
}

func TestRefinementPersistenceAndBoundary(t *testing.T) {
	dir := t.TempDir()
	s := testStoreOpen(t, dir)
	original, supplement, other := request("1"), request("2"), request("3")
	original.Text, supplement.Text = "论文", "pdf 的就行"
	_, err := s.enqueue([]ilink.Message{original, supplement, supplement, other}, "one")
	check(t, err)
	if n, err := s.count(); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	check(t, s.close())
	s = testStoreOpen(t, dir)
	j, err := s.head()
	if err != nil || j == nil || j.Msg.ID != "1" || j.Msg.Text != "论文" {
		t.Fatal(j, err)
	}
	check(t, s.noticed(j.Msg.ID))
	check(t, s.phase(j.Msg.ID, working))
	next, err := s.following()
	if err != nil || next.Msg.ID != "2" || next.Msg.Text != "pdf 的就行" {
		t.Fatal(next, err)
	}
	check(t, s.finish(next.Msg.ID))
	// A notification already in flight cannot resurrect a consumed row.
	check(t, s.noticed(next.Msg.ID))
	check(t, s.close())
	s = testStoreOpen(t, dir)
	if n, err := s.enqueue([]ilink.Message{supplement}, "two"); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	j, err = s.head()
	if err != nil || j.Phase != sealed {
		t.Fatal(j, err)
	}
	next, err = s.following()
	if err != nil || next.Msg.ID != "3" {
		t.Fatal(next, err)
	}
}

func TestPollBetweenFollowupCheckAndSeal(t *testing.T) {
	s := testStoreOpen(t, t.TempDir())
	_, err := s.enqueue([]ilink.Message{request("1")}, "")
	check(t, err)
	check(t, s.phase("1", working))
	if next, err := s.following(); err != nil || next != nil {
		t.Fatal(next, err)
	}
	_, err = s.enqueue([]ilink.Message{request("2")}, "")
	check(t, err)
	if ok, err := s.sealIfAlone("1"); err != nil || ok {
		t.Fatal("supplement skipped", ok, err)
	}
	check(t, s.finish("2"))
	if ok, err := s.sealIfAlone("1"); err != nil || !ok {
		t.Fatal("failed to seal", ok, err)
	}
	if j, err := s.head(); err != nil || j == nil || j.Phase != sealed {
		t.Fatal(j, err)
	}
}

func TestIndependentOrUnclassifiedMessageStaysQueued(t *testing.T) {
	for _, fail := range []bool{false, true} {
		dir := t.TempDir()
		db := testStoreOpen(t, dir)
		check(t, db.bind(testBinding, "bound"))
		_, err := db.enqueue([]ilink.Message{request("1"), request("2")}, "")
		check(t, err)
		check(t, db.noticed("1"))
		check(t, db.noticed("2"))
		check(t, db.close())
		m := mockTransport()
		classify := func(ctx context.Context, current Message, next string) (bool, error) {
			if current.ID != "1" || next != "find 2" {
				t.Error("wrong order")
			}
			if fail {
				return false, errors.New("missing model decision")
			}
			return false, nil
		}
		handle := func(ctx context.Context, msg Message, out Output) (string, error) {
			extras, err := out.Check(ctx)
			if err != nil {
				return "", err
			}
			if len(extras) > 0 {
				t.Error("lost independent job")
			}

			if len(msg.Followups) > 0 {
				t.Error("lost independent job")
			}
			return sendText(ctx, out, "processed "+msg.ID)
		}
		openTestService(t, Config{Dir: dir, Files: fakeFiles{}, ShouldMerge: classify, Run: handle}, m)
		m.in <- batch{cursor: "ready"}
		if fail {
			expect(t, m.events, "本次未发送")
		} else {
			expect(t, m.events, "processed 1")
		}
		expect(t, m.events, "轮到")
		expect(t, m.events, "processed 2")
	}
}

func TestProgressDuringClassificationDoesNotPermitDelivery(t *testing.T) {
	db := testStoreOpen(t, t.TempDir())
	_, err := db.enqueue([]ilink.Message{request("1"), request("2")}, "")
	check(t, err)
	check(t, db.phase("1", working))
	m := mockTransport()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started, proceed := make(chan struct{}), make(chan struct{})
	classify := func(ctx context.Context, _ Message, _ string) (bool, error) {
		close(started)
		select {
		case <-proceed:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	out := &jobOutput{
		life: ctx, reply: "reply1", msg: Message{ID: "1"},
		c: &connection{binding: testBinding, Service: &Service{
			db: db, client: m, cfg: Config{ShouldMerge: classify},
		}},
	}
	done := make(chan error, 1)
	go func() {
		extra, err := out.Check(ctx)
		if err == nil && !slices.Equal(extra, []string{"find 2"}) {
			err = errors.New("missed followup")
		}
		done <- err
	}()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-started:
	}
	report, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	check(t, out.Progress(report, "正在核对"))
	expect(t, m.events, "reply1:正在核对")
	if _, err := out.SendMessage(ctx, "过早回复"); !errors.Is(err, ErrPending) {
		t.Fatalf("delivery during classification: %v", err)
	}
	if _, err := out.Check(ctx); !errors.Is(err, ErrPending) {
		t.Fatalf("duplicate classification: %v", err)
	}
	close(proceed)
	check(t, <-done)
	if len(m.events) != 0 {
		t.Fatal("premature output")
	}
}
