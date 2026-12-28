package file

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var scope = Scope{Session: "alice"}
var ctx = context.Background()

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func put(t *testing.T, name string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(name), 0700))
	must(t, os.WriteFile(name, []byte("test"), 0600))
}
func setup(t *testing.T) (Config, string) {
	base := t.TempDir()
	root := filepath.Join(base, "测试")
	must(t, os.Mkdir(root, 0700))
	return Config{Index: map[string]string{"papers": root}, Search: []string{root}, Send: []string{root}, Deny: []string{filepath.Join(root, "hidden")}, CacheDir: filepath.Join(base, "cache")}, root
}
func wait(t *testing.T, s *Service, fn func() bool) {
	t.Helper()
	for until := time.Now().Add(6 * time.Second); time.Now().Before(until); {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout %+v", s.Status())
}
func startTest(t *testing.T, c Config) *Service {
	s, e := New(c)
	must(t, e)
	t.Cleanup(func() { must(t, s.Close()) })
	wait(t, s, func() bool { return s.Status()[0].State == "ready" })
	return s
}
func search(t *testing.T, s *Service, q Query) Result {
	t.Helper()
	r, e := s.Search(ctx, q, scope)
	must(t, e)
	return r
}
func TestSearchAndSend(t *testing.T) {
	c, p := setup(t)
	a := filepath.Join(p, "论文", "Omni多模态.PDF")
	alias := filepath.Join(p, "投稿.docx")
	put(t, a)
	must(t, os.Link(a, alias))
	put(t, filepath.Join(p, "其他", "Omni多模态.PDF"))
	put(t, filepath.Join(p, "hidden", "X.pdf"))
	put(t, filepath.Join(p, ".env"))
	secret := filepath.Join(p, "hidden", "id_rsa")
	put(t, secret)
	must(t, os.Link(secret, filepath.Join(p, "public.txt")))
	s := startTest(t, c)
	r := search(t, s, Query{})
	if !r.Complete || r.Total != 2 {
		t.Fatalf("%+v %+v", r, s.Status())
	}
	size := int64(4)
	q := Query{Keywords: []string{"oMnI", "模态"}, Extensions: []string{".PDF"}, ParentKeywords: []string{"论文"}, MinSize: &size, MaxSize: &size}
	r = search(t, s, q)
	if r.Total != 1 {
		t.Fatal(r)
	}
	before := r.Items[0].ModifiedAt
	q.ModifiedBefore = &before
	if search(t, s, q).Total != 0 {
		t.Fatal("exclusive end")
	}
	q.ModifiedBefore = nil
	q.ModifiedFrom = &before
	if search(t, s, q).Total != 1 {
		t.Fatal("inclusive start")
	}
	q.Keywords = []string{"投稿"}
	if search(t, s, q).Total != 0 {
		t.Fatal("mixed alias conditions")
	}
	r = search(t, s, Query{Keywords: []string{"投稿"}})
	if r.Total != 1 {
		t.Fatal(r)
	}
	ref := r.Items[0].Ref
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), ":\\") || strings.Contains(string(b), r.Items[0].Entity) {
		t.Fatal("private data")
	}
	if _, e := s.OpenForSend(ctx, "bob", ref); e != ErrDenied {
		t.Fatal(e)
	}
	f, e := s.OpenForSend(ctx, "alice", ref)
	must(t, e)
	data, e := io.ReadAll(f)
	must(t, e)
	must(t, f.Close())
	if string(data) != "test" {
		t.Fatal("content")
	}
	must(t, os.Remove(alias))
	if _, e = s.OpenForSend(ctx, "alice", ref); e != ErrStale {
		t.Fatal(e)
	}
}
func TestPathForOwner(t *testing.T) {
	c, root := setup(t)
	path := filepath.Join(root, "个人资料", "简历.pdf")
	alias := filepath.Join(root, "备用.pdf")
	put(t, path)
	must(t, os.Link(path, alias))
	s := startTest(t, c)
	result := search(t, s, Query{Keywords: []string{"简历"}})
	if len(result.Items) != 1 {
		t.Fatal(result)
	}
	ref := result.Items[0].Ref
	if got, err := s.PathForOwner(ctx, scope.Session, ref); err != nil || got != path {
		t.Fatalf("wrong original link %q, %v", got, err)
	}
	deny := func(session string, ref Ref, want error) {
		t.Helper()
		if got, err := s.PathForOwner(ctx, session, ref); got != "" || err != want {
			t.Fatalf("got %q, %v, want empty path and %v", got, err, want)
		}
	}
	deny("bob", ref, ErrDenied)
	deny("", ref, ErrDenied)
	deny(scope.Session, "unknown", ErrStale)
	// Retain the original file via a hard link. A replacement with identical
	// content at the requested path must not cause either path to be returned.
	must(t, os.Remove(path))
	put(t, path)
	deny(scope.Session, ref, ErrStale)
	other := search(t, s, Query{Keywords: []string{"备用"}})
	if len(other.Items) != 1 {
		t.Fatal(other)
	}
	c.Send = nil
	must(t, s.UpdateConfig(c))
	deny(scope.Session, other.Items[0].Ref, ErrDenied)
}

func TestChangesAndCursor(t *testing.T) {
	c, p := setup(t)
	a := filepath.Join(p, "A.txt")
	b := filepath.Join(p, "B.txt")
	put(t, a)
	put(t, b)
	s := startTest(t, c)
	q := Query{Limit: 1}
	r := search(t, s, q)
	if r.NextCursor == nil || r.Items[0].Name != "A.txt" {
		t.Fatal(r)
	}
	q.Cursor = *r.NextCursor
	if search(t, s, q).Items[0].Name != "B.txt" {
		t.Fatal("wrong page")
	}
	q.Keywords = []string{"b"}
	if _, e := s.Search(ctx, q, scope); e != ErrCursor {
		t.Fatal(e)
	}
	q.Keywords = nil
	must(t, os.Rename(a, filepath.Join(p, "C.txt")))
	wait(t, s, func() bool { return search(t, s, Query{Keywords: []string{"C."}}).Total == 1 })
	if _, e := s.Search(ctx, q, scope); e != ErrCursor {
		t.Fatal(e)
	}
	put(t, filepath.Join(p, "new", "新增.md"))
	wait(t, s, func() bool { return search(t, s, Query{}).Total == 3 })
	must(t, os.Rename(filepath.Join(p, "new"), filepath.Join(filepath.Dir(p), "gone")))
	wait(t, s, func() bool { r := search(t, s, Query{}); return r.Complete && r.Total == 2 })
	ref := search(t, s, Query{Keywords: []string{"B."}}).Items[0].Ref
	must(t, os.WriteFile(b, []byte("changed"), 0600))
	if _, e := s.GetFileInfo(ctx, "alice", ref); e != ErrStale {
		t.Fatal(e)
	}
	wait(t, s, func() bool { r := search(t, s, Query{}); return r.Complete && r.Total == 2 })
	ref = search(t, s, Query{}).Items[0].Ref
	c.Send = nil
	must(t, s.UpdateConfig(c))
	if search(t, s, Query{}).Total != 0 {
		t.Fatal("policy")
	}
	if _, e := s.OpenForSend(ctx, "alice", ref); e == nil {
		t.Fatal("revoked")
	}
}
func TestSnapshot(t *testing.T) {
	c, p := setup(t)
	put(t, filepath.Join(p, "子目录", "Example.pdf"))
	s := startTest(t, c)
	must(t, s.Close())
	cfg := s.cfg
	vol, e := identify(p[:2])
	must(t, e)
	path := snapshotName(cfg, vol)
	v := load(cfg, vol)
	if v == nil || len(v.base.rows) != 1 {
		t.Fatal("restore")
	}
	v.finish()
	must(t, save(cfg, v))
	valid, e := os.ReadFile(path)
	must(t, e)
	for _, bad := range [][]byte{[]byte("FFB1"), valid[:len(valid)-1], append(slices.Clone(valid), 1)} {
		must(t, os.WriteFile(path, bad, 0600))
		if _, e = loadOne(cfg, vol, path, true); e == nil {
			t.Fatal("bad snapshot")
		}
		if load(cfg, vol) == nil {
			t.Fatal("backup")
		}
	}
	cfg.Send = nil
	if load(cfg, vol) != nil {
		t.Fatal("wrong policy")
	}
	s = startTest(t, c)
	if !s.Status()[0].Restored {
		t.Fatal("did not use snapshot")
	}
}
func TestBigram(t *testing.T) {
	tab := table{}
	for _, k := range []string{"aa", "aaaa", "ab", "测试", "测试abc", "论文a", "abcabc", "xy"} {
		tab.rows = append(tab.rows, link{Key: k})
	}
	tab.invert()
	for _, terms := range [][]string{nil, {"a"}, {"aa"}, {"测", "b"}, {"a", "ab"}, {"abc", "测试"}, {"文", "xy"}, {"missing"}} {
		for _, any := range []bool{true, false} {
			var want, got []string
			for _, l := range tab.rows {
				if match(l.Key, terms, any) > 0 {
					want = append(want, l.Key)
				}
			}
			tab.candidates(terms, any, func(l link) bool {
				if match(l.Key, terms, any) > 0 {
					got = append(got, l.Key)
				}
				return true
			})
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatal(terms, any, want, got)
			}
		}
	}
}
