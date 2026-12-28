package send

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filefindagent/internal/file"
	"filefindagent/internal/send/ilink"
)

var testBinding = ilink.Binding{Owner: "owner", BaseURL: "https://ilinkai.weixin.qq.com", Token: "test-token"}

type batch struct {
	msgs   []ilink.Message
	cursor string
	err    error
}

type mockLink struct {
	in        chan batch
	events    chan string
	cursors   chan string
	hold      chan struct{}
	onNotice  func(context.Context)
	uploadErr error
	submitErr error
	textErr   error
}

func mockTransport() *mockLink {
	return &mockLink{in: make(chan batch, 16), events: make(chan string, 64), cursors: make(chan string, 32)}
}
func (*mockLink) QR(context.Context) (string, string, error) { return "code", "image", nil }
func (*mockLink) Confirm(_ context.Context, code string, _ func(context.Context) (string, error)) (ilink.Binding, error) {
	if code != "code" {
		return ilink.Binding{}, errors.New("bad code")
	}
	return testBinding, nil
}
func (m *mockLink) Poll(ctx context.Context, b ilink.Binding, cursor string) ([]ilink.Message, string, error) {
	if b != testBinding {
		return nil, "", ilink.ErrExpired
	}
	m.cursors <- cursor
	select {
	case <-ctx.Done():
		return nil, "", ctx.Err()
	case batch := <-m.in:
		return batch.msgs, batch.cursor, batch.err
	}
}
func (m *mockLink) Text(ctx context.Context, b ilink.Binding, reply, text string) error {
	if b != testBinding {
		return ilink.ErrExpired
	}
	if m.onNotice != nil && strings.HasPrefix(text, "找到了") {
		m.onNotice(ctx)
	}
	m.events <- reply + ":" + text
	return m.textErr
}
func (m *mockLink) Upload(ctx context.Context, b ilink.Binding, r io.ReadSeeker, name string, size int64, progress func(int64)) (ilink.Media, error) {
	if b != testBinding {
		return ilink.Media{}, ilink.ErrExpired
	}
	for range 2 {
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return ilink.Media{}, err
		}
		n, err := io.Copy(io.Discard, r)
		if n != size || err != nil {
			return ilink.Media{}, io.ErrUnexpectedEOF
		}
	}
	progress(size)
	m.events <- "upload:" + name
	if m.hold != nil {
		select {
		case <-ctx.Done():
			return ilink.Media{}, ctx.Err()
		case <-m.hold:
		}
	}
	return ilink.Media{}, m.uploadErr
}
func (m *mockLink) Submit(_ context.Context, b ilink.Binding, reply string, _ ilink.Media) error {
	if b != testBinding {
		return ilink.ErrExpired
	}
	m.events <- reply + ":submit"
	return m.submitErr
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	until := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(until) {
			t.Fatal("timeout waiting for state")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
func expect(t *testing.T, ch <-chan string, contains string) string {
	t.Helper()
	select {
	case e := <-ch:
		if !strings.Contains(e, contains) {
			t.Fatalf("wanted %q in %q", contains, e)
		}
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("missing event", contains)
		return ""
	}
}
func request(id string) ilink.Message {
	return ilink.Message{ID: id, Text: "find " + id, Context: "reply" + id}
}
func openTestService(t *testing.T, cfg Config, m *mockLink) *Service {
	t.Helper()
	s, err := New(cfg)
	check(t, err)
	s.client = m
	t.Cleanup(func() { check(t, s.Close(context.Background())) })
	check(t, s.Start(t.Context()))
	if !s.Status().Bound {
		var shown string
		check(t, s.Login(t.Context(), func(img string) { shown = img }, nil))
		if shown != "image" {
			t.Fatal("QR was not displayed")
		}
	}
	return s
}

// Exercise the real File reference, scope, open handle and both passes, without
// transmitting any data to Weixin or requiring credentials.
func TestFIFOAndImmediateNoticeDuringUpload(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "paper")
	check(t, os.Mkdir(root, 0700))
	for _, name := range []string{"实验1.txt", "实验2.txt", "实验3.txt", "实验4.txt"} {
		check(t, os.WriteFile(filepath.Join(root, name), []byte("abcdefgh"), 0600))
	}
	files, err := file.New(file.Config{Index: map[string]string{"d": root}, Search: []string{root}, Send: []string{root}, CacheDir: filepath.Join(dir, "cache")})
	check(t, err)
	t.Cleanup(func() { check(t, files.Close()) })
	waitFor(t, func() bool { return files.Status()[0].State == "ready" })
	m := mockTransport()
	m.hold = make(chan struct{})
	handler := func(ctx context.Context, msg Message, out Output) (string, error) {
		if msg.SessionID == "" || msg.Text != "find "+msg.ID {
			return "", errors.New("invalid session")
		}
		m.events <- "core:" + msg.ID
		if msg.ID == "2" {
			return sendText(ctx, out, "请补充时间范围。")
		}
		res, err := files.Search(ctx, file.Query{Keywords: []string{"实验"}}, file.Scope{Session: msg.SessionID})
		if err != nil || len(res.Items) != 4 {
			return "", errors.New("expected four real files")
		}
		d, err := out.SendFile(ctx, res.Items[0])
		if err != nil || d != Submitted {
			return "", errors.New("missing submission")
		}
		return sendText(ctx, out, "一共四份，第一份是"+res.Items[0].Name)
	}
	s := openTestService(t, Config{Dir: filepath.Join(dir, "send"), Files: files, Run: handler}, m)
	if s.Status().MaxMiB != 100 || s.SetMaxMiB(0) == nil {
		t.Fatal(s.Status())
	}
	m.in <- batch{msgs: []ilink.Message{request("1")}, cursor: "c1"}
	expect(t, m.events, "reply1:收到")
	expect(t, m.events, "core:1")
	hint := expect(t, m.events, "正在上传")
	name := strings.TrimPrefix(expect(t, m.events, "upload:"), "upload:")
	if !strings.Contains(hint, name) {
		t.Fatal("upload name mismatch")
	}
	m.in <- batch{msgs: []ilink.Message{request("1"), request("2"), request("2")}, cursor: "c2"}
	expect(t, m.events, "reply2:收到，已加入队列，前面还有 1 个任务")
	if st := s.Status(); st.Waiting != 1 || st.Stage != "uploading" || st.Name != name || st.Bytes != 8 || st.Size != 8 {
		t.Fatal(st)
	}
	close(m.hold)
	expect(t, m.events, "reply1:submit")
	expect(t, m.events, "一共四份，第一份是"+name)
	expect(t, m.events, "reply2:轮到")
	expect(t, m.events, "core:2")
	expect(t, m.events, "reply2:请补充时间范围")
	waitFor(t, func() bool { return s.Status().Stage == "idle" && s.Status().Waiting == 0 })
	if len(m.events) != 0 {
		t.Fatal("duplicate execution")
	}
	check(t, s.Logout(t.Context()))
	if st := s.Status(); st.Bound || st.Connection != "unbound" || st.Last != "" {
		t.Fatal(st)
	}
}

type seekAttachment struct{ *strings.Reader }

func (seekAttachment) Close() error { return nil }

type fakeFiles struct {
	size int64
	err  error
}

func (f fakeFiles) OpenForSend(_ context.Context, session string, ref file.Ref) (*file.Attachment, error) {
	if ref != "first" || session == "" {
		return nil, file.ErrDenied
	}
	if f.err != nil {
		return nil, f.err
	}
	return &file.Attachment{ReadSeekCloser: seekAttachment{strings.NewReader(strings.Repeat("a", int(f.size)))}, Name: "paper.pdf", Size: f.size}, nil
}

func TestCrashRecoveryAndReconnection(t *testing.T) {
	dir := t.TempDir()
	db := testStoreOpen(t, dir)
	check(t, db.bind(testBinding, "same-session"))
	check(t, db.setMax(131))
	for _, phase := range []string{working, submitting, submitted, unknown, failed, reporting, "queued"} {
		_, err := db.enqueue([]ilink.Message{request(phase)}, "resume")
		check(t, err)
		if phase != "queued" {
			check(t, db.noticed(phase))
			check(t, db.phase(phase, phase))
		}
	}
	check(t, db.close())
	m := mockTransport()
	s := openTestService(t, Config{Dir: dir, Files: fakeFiles{}, Run: func(ctx context.Context, msg Message, out Output) (string, error) {
		m.events <- "core:" + msg.ID + ":" + msg.SessionID
		return sendText(ctx, out, "队列完成")
	}}, m)
	expect(t, m.cursors, "resume")
	m.in <- batch{err: ilink.ErrTemporary}
	waitFor(t, func() bool { return s.Status().Connection == "reconnecting" })
	expect(t, m.cursors, "resume")
	m.in <- batch{msgs: []ilink.Message{request("queued"), request(submitted)}, cursor: "new"}
	expect(t, m.cursors, "new")
	waitFor(t, func() bool { st := s.Status(); return st.Stage == "idle" && st.Waiting == 0 })
	if st := s.Status(); st.MaxMiB != 131 || st.Connection != "online" {
		t.Fatal(st)
	}
	var events []string
	for len(m.events) > 0 {
		events = append(events, <-m.events)
	}
	all := strings.Join(events, "\n")
	for _, wanted := range []string{"任务在提交附件前中断", "replysubmitting:附件提交结果不明", "replysubmitted:上次附件已提交", "replyunknown:附件提交结果不明", "replyfailed:上次附件提交失败", "core:queued:same-session", "队列完成"} {
		if !strings.Contains(all, wanted) {
			t.Fatalf("missing %s: %s", wanted, all)
		}
	}
	if strings.Count(all, "core:") != 1 || strings.Contains(all, ":submit") || strings.Contains(all, "replyreporting") {
		t.Fatal(all)
	}
	m.in <- batch{err: ilink.ErrExpired}
	waitFor(t, func() bool { return s.Status().Connection == "expired" })
	check(t, s.Logout(t.Context()))
	check(t, s.Close(t.Context()))
}

func TestShutdownDuringOutagePreservesQueue(t *testing.T) {
	dir := t.TempDir()
	first := mockTransport()
	release := make(chan struct{})
	s := openTestService(t, Config{Dir: dir, Files: fakeFiles{}, Run: func(ctx context.Context, msg Message, out Output) (string, error) {
		first.events <- "started:" + msg.ID
		select {
		case <-release:
			return sendText(ctx, out, "response")
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}, first)
	first.in <- batch{msgs: []ilink.Message{request("a")}}
	expect(t, first.events, "replya:收到")
	expect(t, first.events, "started:a")
	first.in <- batch{msgs: []ilink.Message{request("b")}, cursor: "saved"}
	expect(t, first.events, "replyb:收到，已加入队列")
	first.in <- batch{err: ilink.ErrTemporary}
	waitFor(t, func() bool { return s.Status().Connection == "reconnecting" })
	close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	check(t, s.Close(ctx))
	if len(first.events) != 0 {
		t.Fatal("drained during outage")
	}

	second := mockTransport()
	resumed := openTestService(t, Config{Dir: dir, Files: fakeFiles{}, Run: func(ctx context.Context, msg Message, out Output) (string, error) {
		second.events <- "started:" + msg.ID
		return sendText(ctx, out, "finished")
	}}, second)
	expect(t, second.cursors, "saved")
	second.in <- batch{}
	expect(t, second.events, "replya:上次任务在提交附件前中断")
	expect(t, second.events, "replyb:轮到")
	expect(t, second.events, "started:b")
	expect(t, second.events, "replyb:finished")
	waitFor(t, func() bool { return resumed.Status().Stage == "idle" })
}
