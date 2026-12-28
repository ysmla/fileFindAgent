package file

import (
	"context"
	w "golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAliasUpdates(t *testing.T) {
	c, p := setup(t)
	a := filepath.Join(p, "a", "report.pdf")
	put(t, a)
	b := filepath.Join(p, "b", "版本.txt")
	must(t, os.Mkdir(filepath.Dir(b), 0700))
	must(t, os.Link(a, b))
	s := startTest(t, c)
	must(t, os.WriteFile(a, []byte("different"), 0600))
	wait(t, s, func() bool {
		r := search(t, s, Query{Extensions: []string{"txt"}})
		return r.Total == 1 && r.Items[0].Size == 9
	})
	st := s.Status()[0]
	if st.Files != 1 || st.Paths != 2 {
		t.Fatal(st)
	}
	must(t, os.Remove(a))
	wait(t, s, func() bool { return s.Status()[0].Paths == 1 })
	if search(t, s, Query{}).Total != 1 {
		t.Fatal("surviving alias")
	}
}
func TestReplacementAndBusy(t *testing.T) {
	c, p := setup(t)
	a := filepath.Join(p, "sample")
	put(t, a)
	s := startTest(t, c)
	item := search(t, s, Query{}).Items[0]
	h, e := handle(a, w.GENERIC_WRITE, shared, 0)
	must(t, e)
	_, e = s.OpenForSend(ctx, scope.Session, item.Ref)
	w.CloseHandle(h)
	if e != ErrBusy {
		t.Fatal(e)
	}
	must(t, os.Rename(a, a+".old"))
	put(t, a)
	must(t, os.Chtimes(a, item.ModifiedAt, item.ModifiedAt))
	if _, e = s.OpenForSend(ctx, scope.Session, item.Ref); e != ErrStale {
		t.Fatal(e)
	}
}
func TestNarrowingAndFallback(t *testing.T) {
	c, p := setup(t)
	put(t, filepath.Join(p, "a", "a.txt"))
	put(t, filepath.Join(p, "b", "b.txt"))
	c.Send = []string{filepath.Join(p, "a")}
	c.Services = map[string]string{p[:2]: "absent-test-service"}
	c.RefTTL = time.Millisecond
	s := startTest(t, c)
	r := search(t, s, Query{})
	if r.Total != 1 || r.Items[0].Name != "a.txt" || s.Status()[0].Mode != "directory" {
		t.Fatal(r)
	}
	time.Sleep(5 * time.Millisecond)
	if _, e := s.GetFileInfo(ctx, scope.Session, r.Items[0].Ref); e != ErrStale {
		t.Fatal(e)
	}
	if search(t, s, Query{RootIDs: []string{"unknown"}}).Total != 0 {
		t.Fatal("scope")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	r, e := s.Search(canceled, Query{}, scope)
	must(t, e)
	if r.Complete {
		t.Fatal("canceled")
	}
	var b batch
	b.notify(p, nil, c)
	_, overflow, _ := b.drain()
	if !overflow {
		t.Fatal("lost overflow")
	}
	must(t, s.Rebuild(p[:2]))
	wait(t, s, func() bool { return s.Status()[0].State == "ready" })
}
func TestConcurrentLifecycle(t *testing.T) {
	c, p := setup(t)
	put(t, filepath.Join(p, "a.txt"))
	s := startTest(t, c)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 60 {
				_, _ = s.Search(ctx, Query{}, scope)
				s.Status()
				time.Sleep(3 * time.Millisecond)
			}
		})
	}
	for i := range 3 {
		put(t, filepath.Join(p, string(rune('a'+i))))
		time.Sleep(60 * time.Millisecond)
	}
	must(t, s.UpdateConfig(c))
	wg.Wait()
	must(t, s.Close())
	if _, e := s.Search(ctx, Query{}, scope); e != ErrClosed {
		t.Fatal(e)
	}
}
