package file

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	w "golang.org/x/sys/windows"
)

func supplementFixture(t *testing.T) (*Service, *worker, string) {
	t.Helper()
	c, root := setup(t)
	target := filepath.Join(root, "restricted")
	denied := filepath.Join(target, "excluded")
	c.Deny = append(c.Deny, denied)
	put(t, filepath.Join(root, "unrelated.txt"))
	put(t, filepath.Join(target, "test.txt"))
	put(t, filepath.Join(target, "child", "other.txt"))
	put(t, filepath.Join(target, ".env"))
	put(t, filepath.Join(denied, "never-read.txt"))
	h, err := handle(target, w.FILE_LIST_DIRECTORY, 0, w.FILE_FLAG_BACKUP_SEMANTICS)
	must(t, err)
	defer w.CloseHandle(h)
	s, v := frozenScan(t, c, root)
	j := s.workers[v.vol.Drive]
	j.fixed = true
	if !s.Status()[0].CanSupplement {
		t.Fatal("expected blocked child", s.Status())
	}
	return s, j, target
}

func TestSupplementMetadataIsolationAndRecovery(t *testing.T) {
	s, j, target := supplementFixture(t)
	scan := func(ctx context.Context, b []byte) ([]byte, error) {
		var req supplementRequest
		must(t, json.Unmarshal(b, &req))
		if len(req.Targets) != 1 || req.Targets[0].Path != target || req.Targets[0].Root != filepath.Dir(target) {
			t.Fatal("unexpected targets", req.Targets)
		}
		raw, err := ScanSupplement(ctx, b)
		for _, s := range []string{"unrelated.txt", ".env", "never-read.txt", "excluded"} {
			if strings.Contains(string(raw), s) {
				t.Fatal("non-authorized path in helper result", s)
			}
		}
		return raw, err
	}
	n, err := s.Supplement(ctx, j.status.Drive, scan)
	must(t, err)
	if st := s.Status()[0]; n != 2 || st.Supplemented != 2 || st.IssueCount != 0 || st.CanSupplement || st.State != "ready" {
		t.Fatal(n, st)
	}
	if j.current.status.State != "partial" || len(j.current.base.rows) != 1 {
		t.Fatal("modified ordinary version")
	}
	must(t, save(s.cfg, j.current))
	if load(s.cfg, j.current.vol) != nil {
		t.Fatal("supplement appeared in snapshot")
	}
	r := search(t, s, Query{Keywords: []string{"test"}})
	if r.Total != 1 || !r.Complete || r.Skipped || r.Items[0].Name != "test.txt" {
		t.Fatal(r)
	}
	if got := search(t, s, Query{RootIDs: []string{"unauthorized"}}); got.Total != 0 {
		t.Fatal("escaped root")
	}
	a, err := s.OpenForSend(ctx, scope.Session, r.Items[0].Ref)
	must(t, err)
	must(t, a.Close())
	locked := filepath.Join(target, "test.txt")
	h, err := handle(locked, w.GENERIC_READ, 0, 0)
	must(t, err)
	if got := search(t, s, Query{Keywords: []string{"test"}}); got.Total != 0 || !got.Skipped {
		w.CloseHandle(h)
		t.Fatal(got)
	}
	if _, err := s.OpenForSend(ctx, scope.Session, r.Items[0].Ref); err != ErrBusy {
		w.CloseHandle(h)
		t.Fatal(err)
	}
	must(t, w.CloseHandle(h))
	must(t, os.Remove(locked))
	if _, err := s.OpenForSend(ctx, scope.Session, r.Items[0].Ref); err != ErrStale {
		t.Fatal(err)
	}
	s.invalidateSupplement(j, map[string]bool{locked: false})
	if st := s.Status()[0]; st.Supplemented != 0 || !st.CanSupplement {
		t.Fatal(st)
	}
	n, err = s.Supplement(ctx, j.status.Drive, scan)
	must(t, err)
	if n != 1 {
		t.Fatal(n)
	}
	next := j.current.reconcile(ctx, s.cfg, nil, []string{target})
	s.publish(j, next, next.status)
	if st := s.Status()[0]; st.Supplemented != 0 || st.State != "ready" || st.CanSupplement || st.Files != 2 {
		t.Fatal(st)
	}
}

func TestSupplementPolicyBoundaries(t *testing.T) {
	s, j, p := supplementFixture(t)
	r := supplementRequest{Volume: j.current.vol, Deny: s.cfg.Deny}
	root := filepath.Dir(p)
	for _, path := range []string{root, filepath.Join(filepath.Dir(root), "outside"), filepath.Join(p, ".ssh"), filepath.Join(p, "excluded"), p + `\..\escape`, `\\host\share\secret`, `\\?\C:\user`, p + ":stream"} {
		r.Targets = []target{{root, path}}
		raw, err := json.Marshal(r)
		must(t, err)
		if _, err = ScanSupplement(ctx, raw); err != ErrDenied {
			t.Fatal("invalid helper path", path, err)
		}
	}
	if _, err := ScanSupplement(ctx, make([]byte, maxRequest+1)); err == nil {
		t.Fatal("oversized input")
	}
	if _, err := s.Supplement(ctx, j.status.Drive, func(ctx context.Context, b []byte) ([]byte, error) {
		return json.Marshal(extraListing{Path: root, Readable: true})
	}); err != ErrDenied {
		t.Fatal("out-of-scope helper reply", err)
	}
	if _, err := s.Supplement(ctx, j.status.Drive, func(ctx context.Context, b []byte) ([]byte, error) {
		reply, e := ScanSupplement(ctx, b)
		st := j.status
		st.State = "building"
		s.publish(j, j.current, st)
		return reply, e
	}); err != ErrDenied {
		t.Fatal("old helper replied after rebuild", err)
	}
	if st := s.Status()[0]; st.CanSupplement || st.Supplemented != 0 {
		t.Fatal(st)
	}
}
