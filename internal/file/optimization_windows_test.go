package file

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCompactEntityCounts(t *testing.T) {
	var a, b id
	a[0] = 1
	b = a
	b[15] = 1
	v := version{base: &table{rows: []link{{File: &record{ID: a}}, {File: &record{ID: a}}, {File: &record{ID: b}}}}}
	v.initCounts()
	if v.status.Files != 2 || v.base.rows[0].File != v.base.rows[1].File {
		t.Fatal("full IDs and hard link aliases")
	}
	for _, op := range []struct {
		k             id
		change, total int
	}{{a, -1, 2}, {a, -1, 1}, {b, -1, 0}, {a, 1, 1}, {b, 1, 2}, {a, 1, 2}} {
		v.counts.add(v.base, op.k, op.change)
		if v.counts.total != op.total {
			t.Fatal(op)
		}
	}
}
func TestGapRepairKeepsOtherRoot(t *testing.T) {
	c, root := setup(t)
	put(t, filepath.Join(root, "kept.txt"))
	other := filepath.Join(filepath.Dir(root), "delayed")
	c.Index["other"] = other
	c.Search = append(c.Search, other)
	c.Send = append(c.Send, other)
	s := startPartial(t, c)
	drive := root[:2]
	s.mu.RLock()
	original := s.workers[drive].current.base
	s.mu.RUnlock()
	put(t, filepath.Join(other, "new.txt"))
	wait(t, s, func() bool {
		r := search(t, s, Query{})
		if r.Total == 0 {
			t.Fatal("published empty results during repair")
		}
		return r.Complete && r.Total == 2
	})
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.workers[drive].current.base != original {
		t.Fatal("unaffected root was rebuilt")
	}
}
func startPartial(t *testing.T, c Config) *Service {
	s, e := New(c)
	must(t, e)
	t.Cleanup(func() { s.Close() })
	wait(t, s, func() bool { return s.Status()[0].State == "partial" })
	return s
}
func TestParallelChecksFailClosed(t *testing.T) {
	c, root := setup(t)
	p := filepath.Join(root, "test.txt")
	put(t, p)
	vol, e := identify(root[:2])
	must(t, e)
	v := scan(ctx, c, vol, []string{root}, nil)
	batch := make([]candidateCheck, 64)
	for i := range batch {
		batch[i] = candidateCheck{hit{v, v.base.rows[0], 1}, context.Canceled}
	}
	cancelCtx, cancel := context.WithTimeout(ctx, time.Millisecond)
	cancel()
	verifyCandidates(cancelCtx, c, batch)
	for _, item := range batch {
		if item.err == nil {
			t.Fatal("unchecked file authorized")
		}
	}
	verifyCandidates(ctx, c, batch)
	for _, item := range batch {
		must(t, item.err)
	}
	must(t, os.Remove(p))
	verifyCandidates(ctx, c, batch)
	for _, item := range batch {
		if item.err != ErrStale {
			t.Fatal(item.err)
		}
	}
}

func TestJournalReconcilesOnlyChangedChildren(t *testing.T) {
	c, root := setup(t)
	keep := filepath.Join(root, "unrelated")
	old := filepath.Join(root, "old")
	newName := filepath.Join(root, "new")
	put(t, filepath.Join(keep, "leaf.txt"))
	put(t, filepath.Join(old, "moved.txt"))
	vol, e := identify(root[:2])
	must(t, e)
	v := scan(ctx, c, vol, []string{root}, nil)
	original := v.lookup(keep)
	must(t, os.Rename(old, newName))
	u := v.refresh(ctx, c, map[string]bool{filepath.Join(root, "<usn>"): true})
	if original == nil || u.lookup(keep) != original || u.lookup(old) != nil || u.lookup(newName) == nil || u.status.Paths != 2 || u.status.Files != 2 || len(u.gaps) != 0 {
		t.Fatal(u.status)
	}
	u = u.refresh(ctx, c, map[string]bool{filepath.Join(root, "<usn>"): true})
	if u.lookup(keep) != original || u.status.Paths != 2 || u.status.Files != 2 {
		t.Fatal("repeated batch")
	}
}
