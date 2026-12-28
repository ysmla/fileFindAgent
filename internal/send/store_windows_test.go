package send

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"filefindagent/internal/send/ilink"
)

func testStoreOpen(t *testing.T, dir string) *store {
	t.Helper()
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestStoreResumeAndErase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "微信状态")
	s := testStoreOpen(t, dir)
	if other, err := openStore(dir); err == nil {
		other.close()
		t.Fatal("second listener acquired the same state")
	}
	b, session, cursor, maxMiB, err := s.load()
	if err != nil || b != (ilink.Binding{}) || session != "" || cursor != "" || maxMiB != 100 {
		t.Fatalf("initial settings: %d, %v", maxMiB, err)
	}
	for _, invalid := range []int64{0, -1, MaxAllowedMiB + 1} {
		if s.setMax(invalid) == nil {
			t.Fatal("accepted invalid size", invalid)
		}
	}
	if err := s.setMax(143); err != nil {
		t.Fatal(err)
	}
	b = ilink.Binding{BaseURL: "https://ilinkai.weixin.qq.com", Token: "token-for-store", Owner: "owner-for-store"}
	if err := s.bind(b, "session-for-store"); err != nil {
		t.Fatal(err)
	}
	m1 := ilink.Message{ID: "12345678901", Context: "reply-token-one", Text: "private text goes here"}
	m2 := ilink.Message{ID: "12345678902", Context: "reply-token-two", Text: "不要保存聊天记录"}
	before := time.Now()
	if n, err := s.enqueue([]ilink.Message{m1, m1, m2}, "secret-cursor"); err != nil || n != 2 {
		t.Fatalf("poll: %d, %v", n, err)
	}
	j, err := s.nextNotice()
	if err != nil || j == nil || j.Msg != m1 || j.Ahead != 0 || j.Noticed || j.Phase != "" || j.ReceivedAt.Before(before) {
		t.Fatalf("first notice: %+v, %v", j, err)
	}
	receivedAt := j.ReceivedAt
	if err := s.noticed(m1.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.phase(m1.ID, "submitting"); err != nil {
		t.Fatal(err)
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "send.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{b.Owner, b.Token, "session-for-store", "secret-cursor", m1.ID, m1.Text, m1.Context, m2.Text} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("plaintext persisted")
		}
	}
	s = testStoreOpen(t, dir)
	got, session, cursor, maxMiB, err := s.load()
	if err != nil || got != b || session != "session-for-store" || cursor != "secret-cursor" || maxMiB != 143 {
		t.Fatalf("reloaded settings: %d, %v", maxMiB, err)
	}
	if j, err := s.head(); err != nil || j == nil || j.Msg != m1 || j.Phase != "submitting" || !j.Noticed {
		t.Fatalf("lost submission marker: %+v, %v", j, err)
	}
	if j, err := s.nextNotice(); err != nil || j == nil || j.Msg != m2 || j.Ahead != 1 || !j.ReceivedAt.Equal(receivedAt) {
		t.Fatalf("next notice: %+v, %v", j, err)
	}
	if err := s.finish(m1.ID); err != nil {
		t.Fatal(err)
	}
	var cleared int
	if err := s.db.QueryRow("SELECT count(*) FROM messages WHERE done IS NOT NULL AND payload IS NULL AND phase IS NULL").Scan(&cleared); err != nil || cleared != 1 {
		t.Fatalf("payload not cleared: %d, %v", cleared, err)
	}
	if n, err := s.enqueue([]ilink.Message{m1, m2}, ""); n != 0 || err != nil {
		t.Fatalf("duplicate poll: %d, %v", n, err)
	}
	if _, err := s.db.Exec("UPDATE messages SET done=? WHERE done IS NOT NULL", time.Now().Add(-8*24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if n, err := s.enqueue([]ilink.Message{m1, m2}, ""); n != 1 || err != nil {
		t.Fatalf("retention: %d, %v", n, err)
	}
	if j, err := s.head(); err != nil || j == nil || j.Msg != m2 {
		t.Fatalf("lost pending job: %+v, %v", j, err)
	}
	if err := s.bind(ilink.Binding{}, ""); err != nil {
		t.Fatal(err)
	}
	got, session, cursor, maxMiB, err = s.load()
	if err != nil || got != (ilink.Binding{}) || session != "" || cursor != "" || maxMiB != 143 {
		t.Fatalf("logout: %d, %v", maxMiB, err)
	}
	if j, err := s.head(); err != nil || j != nil {
		t.Fatalf("logout leaked tasks: %+v, %v", j, err)
	}
}

func TestStoreLegacyPayload(t *testing.T) {
	s := testStoreOpen(t, t.TempDir())
	msg := request("legacy")
	key := sha256.Sum256([]byte(msg.ID))
	data, err := protectJSON(key[:], msg)
	check(t, err)
	_, err = s.db.Exec("INSERT INTO messages(key,payload,ahead) VALUES(?,?,0)", key[:], data)
	check(t, err)
	j, err := s.head()
	if err != nil || j == nil || j.Msg != msg || !j.ReceivedAt.IsZero() {
		t.Fatalf("legacy payload: %+v, %v", j, err)
	}
}

func TestStorePollRollback(t *testing.T) {
	s := testStoreOpen(t, t.TempDir())
	if _, err := s.enqueue(nil, "cursor-1"); err != nil {
		t.Fatal(err)
	}
	m := ilink.Message{ID: "a", Context: "reply", Text: "msg"}
	if _, err := s.enqueue([]ilink.Message{m, {}}, "cursor-2"); err == nil {
		t.Fatal("bad batch succeeded")
	}
	if n, err := s.count(); err != nil || n != 0 {
		t.Fatalf("partial batch: %d, %v", n, err)
	}
	if _, _, cursor, _, err := s.load(); err != nil || cursor != "cursor-1" {
		t.Fatal("cursor advanced past bad poll", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.enqueue([]ilink.Message{m}, ""); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n, err := s.count(); err != nil || n != 1 {
		t.Fatalf("duplicate jobs: %d, %v", n, err)
	}
	if _, _, cursor, _, err := s.load(); err != nil || cursor != "cursor-1" {
		t.Fatal("empty cursor overwrote previous", err)
	}
	if _, err := s.db.Exec("UPDATE messages SET payload=(SELECT cursor FROM settings)"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.head(); err == nil {
		t.Fatal("accepted a ciphertext for a different purpose")
	}
}
