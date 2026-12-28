package file

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	w "golang.org/x/sys/windows"
)

// A frozen scan lets us test the interval between a file mutation and the
// corresponding watcher notification deterministically.
func frozenScan(t *testing.T, cfg Config, root string) (*Service, *version) {
	t.Helper()
	c, err := configure(cfg)
	must(t, err)
	vol, err := identify(root[:2])
	must(t, err)
	v := scan(ctx, c, vol, []string{root}, nil)
	s := &Service{cfg: c, workers: map[string]*worker{vol.Drive: {}}, refs: map[Ref]ticket{}, pages: map[string]page{}}
	s.publish(s.workers[vol.Drive], v, v.status)
	return s, v
}

func TestSubdirectoryIssueDoesNotBlockReadableFiles(t *testing.T) {
	c, root := setup(t)
	blocked := filepath.Join(root, "hidden-by-sharing")
	put(t, filepath.Join(blocked, "unreachable.txt"))
	put(t, filepath.Join(root, "safe.txt"))
	h, err := handle(blocked, w.FILE_LIST_DIRECTORY, 0, w.FILE_FLAG_BACKUP_SEMANTICS)
	must(t, err)
	defer func() {
		if h != w.InvalidHandle {
			w.CloseHandle(h)
		}
	}()
	s, v := frozenScan(t, c, root)
	st := s.Status()[0]
	if st.State != "partial" || st.IssueCount != 1 || len(st.Issues) != 1 || st.Issues[0].Path != blocked || st.Issues[0].Reason == "" {
		t.Fatal(st)
	}
	st.Issues[0].Path = "mutated"
	if s.Status()[0].Issues[0].Path != blocked {
		t.Fatal("mutable diagnostic slice")
	}
	r := search(t, s, Query{})
	if !r.Complete || !r.Skipped || r.Total != 1 || r.Items[0].Name != "safe.txt" {
		t.Fatal(r)
	}
	data, err := json.Marshal(r)
	must(t, err)
	if strings.Contains(string(data), "hidden-by-sharing") {
		t.Fatal("directory details exposed")
	}
	f, err := s.OpenForSend(ctx, scope.Session, r.Items[0].Ref)
	must(t, err)
	must(t, f.Close())
	// No partial version is marked usable for fast journal replay.
	must(t, save(s.cfg, v))
	if load(s.cfg, v.vol) != nil {
		t.Fatal("incomplete index persisted as complete")
	}
	must(t, w.CloseHandle(h))
	h = w.InvalidHandle
	next := v.reconcile(ctx, s.cfg, nil, []string{blocked})
	s.publish(s.workers[v.vol.Drive], next, next.status)
	if st := s.Status()[0]; st.State != "ready" || st.IssueCount != 0 || len(st.Issues) != 0 || st.Errors != 0 {
		t.Fatal(st)
	}
	if r := search(t, s, Query{}); !r.Complete || r.Skipped || r.Total != 2 {
		t.Fatal(r)
	}
}

func TestUnavailableRootAndLivePublication(t *testing.T) {
	c, root := setup(t)
	must(t, os.Remove(root))
	s, v := frozenScan(t, c, root)
	if st := s.Status()[0]; st.State != "unavailable" || st.IssueCount != 1 {
		t.Fatal(st)
	}
	if r := search(t, s, Query{}); r.Complete || !slices.Contains(r.Reasons, "coverage_gap") {
		t.Fatal(r)
	}
	put(t, filepath.Join(root, "visible.txt"))
	v = v.reconcile(ctx, s.cfg, nil, []string{root})
	for _, state := range []string{"building", "offline", "catching_up", "ready"} {
		st := v.status
		st.State = state
		s.publish(s.workers[v.vol.Drive], v, st)
		r := search(t, s, Query{})
		if state == "catching_up" || state == "ready" {
			if !r.Complete || r.Total != 1 {
				t.Fatal(state, r)
			}
		} else if r.Complete || r.Total != 0 || !r.Skipped {
			t.Fatal(state, r)
		}
	}
}

func TestUnavailableCandidatesAreNotReturned(t *testing.T) {
	c, root := setup(t)
	busy := filepath.Join(root, "busy.txt")
	stale := filepath.Join(root, "stale.txt")
	for _, p := range []string{busy, stale, filepath.Join(root, "ok.txt")} {
		put(t, p)
	}
	s, _ := frozenScan(t, c, root)
	before := search(t, s, Query{})
	if before.Total != 3 {
		t.Fatal(before)
	}
	must(t, os.Remove(stale))
	h, err := handle(busy, w.GENERIC_READ, 0, 0)
	must(t, err)
	defer w.CloseHandle(h)
	r := search(t, s, Query{})
	if !r.Complete || !r.Skipped || r.Total != 1 || r.Items[0].Name != "ok.txt" {
		t.Fatal(r)
	}
	for _, i := range before.Items {
		if i.Name == "ok.txt" {
			continue
		}
		if f, err := s.OpenForSend(ctx, scope.Session, i.Ref); err == nil {
			f.Close()
			t.Fatal("stale or busy file opened")
		}
	}
}

func TestDiagnosticLimitAndOrdering(t *testing.T) {
	v := &version{gaps: map[string]string{}}
	for i := range 257 {
		v.gaps[fmt.Sprintf("folder-%03d", i)] = "权限不足"
	}
	v.finish()
	st := v.status
	if st.IssueCount != 257 || len(st.Issues) != 200 || st.Issues[0].Path != "folder-000" || st.Issues[199].Path != "folder-199" {
		t.Fatal(st.IssueCount, len(st.Issues))
	}
}
