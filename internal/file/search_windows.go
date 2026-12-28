package file

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	w "golang.org/x/sys/windows"
)

type ticket struct {
	session string
	expires time.Time
	vol     volume
	l       link
}
type page struct {
	key      [32]byte
	offset   int
	expires  time.Time
	versions map[string]*uint64
}
type hit struct {
	v     *version
	l     link
	score int
}
type entity struct {
	guid string
	id   id
}

func (l link) item(v volume, ref Ref) Item {
	parent := filepath.Base(l.Dir.Path)
	if len(l.Dir.Path) <= 3 {
		parent = ""
	}
	return Item{ref, l.Name, parent, l.File.Size, l.File.modified(), fmt.Sprintf("%x", sha256.Sum256(append([]byte(v.GUID), l.File.ID[:]...)))}
}
func lower(words []string) []string {
	out := make([]string, 0, len(words))
	for _, s := range words {
		if s != "" {
			out = append(out, strings.ToLower(s))
		}
	}
	return out
}
func match(key string, words []string, any bool) int {
	if len(words) == 0 {
		return 1
	}
	score := 0
	for _, s := range words {
		switch {
		case key == s:
			score += 8
		case strings.HasPrefix(key, s):
			score += 4
		case strings.Contains(key, s):
			score++
		case !any:
			return 0
		}
	}
	return score
}
func (q Query) better(a, b hit) bool {
	if q.Sort != "" && q.Sort != "relevance" && a.l.File.Write != b.l.File.Write {
		if q.Sort == "modified_asc" {
			return a.l.File.Write < b.l.File.Write
		}
		return a.l.File.Write > b.l.File.Write
	}
	if a.score != b.score {
		return a.score > b.score
	}
	if a.l.Name != b.l.Name {
		return a.l.Name < b.l.Name
	}
	return a.l.Dir.Path < b.l.Dir.Path
}

// Bound both temporary storage and concurrent filesystem requests. Only
// the query goroutine reduces the results, so ties never depend on IO order.
const checkBatch = 1024

var checkSlots = make(chan struct{}, 16)

type candidateCheck struct {
	h   hit
	err error
}

func verifyCandidates(ctx context.Context, c Config, batch []candidateCheck) {
	var next atomic.Int32
	work := func() {
		select {
		case checkSlots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		defer func() { <-checkSlots }()
		for ctx.Err() == nil {
			i := int(next.Add(1)) - 1
			if i >= len(batch) {
				return
			}
			item := &batch[i]
			h, err := checkedHandle(c, item.h.v.vol, item.h.l, false)
			if err == nil {
				w.CloseHandle(h)
			}
			item.err = err
		}
	}
	var wg sync.WaitGroup
	n := min(cap(checkSlots), runtime.GOMAXPROCS(0), (len(batch)+3)/4)
	for i := 1; i < n; i++ {
		wg.Go(work)
	}
	work()
	wg.Wait()
}
func (s *Service) Search(ctx context.Context, q Query, scope Scope) (Result, error) {
	out := Result{Items: []Item{}, Complete: true, Reasons: []string{}}
	if scope.Session == "" {
		return out, ErrDenied
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	if q.Limit < 1 || q.Limit > 100 || !contains([]string{"", "all", "any"}, q.MatchMode) || !contains([]string{"", "relevance", "modified_desc", "modified_asc"}, q.Sort) {
		return out, ErrInvalid
	}
	cursor := q.Cursor
	q.Cursor = ""
	raw, e := json.Marshal([]any{scope, q})
	if e != nil {
		return out, ErrInvalid
	}
	key := sha256.Sum256(raw)
	q.Keywords = lower(q.Keywords)
	q.ParentKeywords = lower(q.ParentKeywords)
	q.Extensions = lower(q.Extensions)
	for i, k := range q.Extensions {
		q.Extensions[i] = strings.TrimPrefix(k, ".")
	}
	any := q.MatchMode == "any"
	skip := func(r string) {
		out.Skipped = true
		if !contains(out.Reasons, r) {
			out.Reasons = append(out.Reasons, r)
		}
	}
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return out, ErrClosed
	}
	c, epoch, pageEpoch := s.cfg, s.epoch, s.pageEpoch
	pg := s.pages[cursor]
	var roots []string
	versions := map[string]*version{}
	supplements := map[string][]*table{}
	revisions := map[string]*uint64{}
	for k, p := range c.Index {
		if scope.RootIDs != nil && !contains(scope.RootIDs, k) || len(q.RootIDs) > 0 && !contains(q.RootIDs, k) {
			continue
		}
		if !overlap(p, c.Search, c.Send) || sensitive(p, c) {
			continue
		}
		job := s.workers[p[:2]]
		v := job.current
		switch job.status.State {
		case "offline":
			skip("offline")
			continue
		case "building":
			skip("building")
			continue
		case "ready", "partial", "catching_up":
			// Incremental synchronization publishes only immutable, previously
			// checked versions. Lost events force a separate building state.
		default:
			skip("coverage_gap")
			continue
		}
		if v == nil || v.revision == nil {
			skip("building")
			continue
		}
		if v.gaps[p] != "" {
			skip("coverage_gap")
			continue
		}
		for dir := range v.gaps {
			if within(dir, p) && overlap(dir, c.Search, c.Send) {
				if extra := job.extra[dir]; extra != nil {
					supplements[p[:2]] = append(supplements[p[:2]], &extra.files)
					if len(extra.gaps) == 0 {
						continue
					}
				}
				skip("coverage_gap")
			}
		}
		roots = append(roots, p)
		versions[p[:2]] = v
		revisions[p[:2]] = v.revision
	}
	s.mu.RUnlock()
	for drive, v := range versions {
		if current, e := identify(drive); e != nil || current != v.vol {
			skip("offline")
			delete(versions, drive)
			delete(revisions, drive)
		}
	}
	// Empty authorization is still an ordinary empty result. A request for
	// unavailable roots only, however, must not look like zero matches.
	if len(versions) == 0 && out.Skipped {
		out.Complete = false
	}
	offset := 0
	if cursor != "" {
		if pg.key != key || time.Now().After(pg.expires) || len(pg.versions) != len(versions) {
			return out, ErrCursor
		}
		for d, v := range versions {
			if v == nil || pg.versions[d] != v.revision {
				return out, ErrCursor
			}
		}
		offset = pg.offset
	}
	hits := map[entity]hit{}
	for drive, v := range versions {
		batch := make([]candidateCheck, 0, 64)
		flush := func() {
			if len(batch) == 0 {
				return
			}
			verifyCandidates(ctx, c, batch)
			for _, item := range batch {
				if item.err != nil {
					// Policy exclusions are silent. Reporting a hidden match would
					// disclose its existence to a caller outside the allowed scope.
					if item.err != context.Canceled && item.err != ErrDenied {
						skip("candidate_unavailable")
					}
					continue
				}
				candidate := item.h
				k := entity{v.vol.GUID, candidate.l.File.ID}
				if prior, ok := hits[k]; !ok || q.better(candidate, prior) {
					hits[k] = candidate
				}
			}
			batch = batch[:0]
		}
		visit := func(l link) bool {
			if ctx.Err() != nil {
				return false
			}
			if v.hidden[l.Dir] || !under(l.Dir.Path, roots) {
				return true
			}
			score := match(l.Key, q.Keywords, any)
			if score == 0 {
				return true
			}
			if len(q.Extensions) > 0 && !contains(q.Extensions, strings.TrimPrefix(filepath.Ext(l.Key), ".")) {
				return true
			}
			if len(q.ParentKeywords) > 0 && (len(l.Dir.Path) <= 3 || match(strings.ToLower(filepath.Base(l.Dir.Path)), q.ParentKeywords, any) == 0) {
				return true
			}
			l = v.current(l)
			if l.File.Size < 0 {
				var ok bool
				l, ok = hydrate(c, v.vol, l)
				if !ok {
					skip("candidate_unavailable")
					return true
				}
			}
			r := l.File
			if q.MinSize != nil && r.Size < *q.MinSize || q.MaxSize != nil && r.Size > *q.MaxSize || q.ModifiedFrom != nil && r.modified().Before(*q.ModifiedFrom) || q.ModifiedBefore != nil && !r.modified().Before(*q.ModifiedBefore) {
				return true
			}
			candidate := hit{v, l, score}
			k := entity{v.vol.GUID, r.ID}
			if prev, ok := hits[k]; ok && !q.better(candidate, prev) {
				return true
			}
			// Unprocessed entries must fail closed if cancellation interrupts a batch.
			batch = append(batch, candidateCheck{candidate, context.Canceled})
			if len(batch) == checkBatch {
				flush()
			}
			return true
		}
		v.base.candidates(q.Keywords, any, visit)
		if v.delta != nil {
			v.delta.candidates(q.Keywords, any, visit)
		}
		for _, extra := range supplements[drive] {
			extra.candidates(q.Keywords, any, visit)
		}
		flush()
	}
	if ctx.Err() != nil {
		out.Complete = false
		out.Reasons = append(out.Reasons, "timeout")
	}
	ordered := make([]hit, 0, len(hits))
	for _, h := range hits {
		ordered = append(ordered, h)
	}
	sort.Slice(ordered, func(i, j int) bool { return q.better(ordered[i], ordered[j]) })
	out.Total = len(ordered)
	slices.Sort(out.Reasons)
	if offset > out.Total {
		return Result{}, ErrCursor
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || epoch != s.epoch {
		return Result{}, ErrDenied
	}
	now := time.Now()
	for k, t := range s.refs {
		if !now.Before(t.expires) {
			delete(s.refs, k)
		}
	}
	for k, p := range s.pages {
		if !now.Before(p.expires) {
			delete(s.pages, k)
		}
	}
	end := min(out.Total, offset+q.Limit)
	for _, h := range ordered[offset:end] {
		ref := Ref("f_" + rand.Text())
		s.refs[ref] = ticket{scope.Session, now.Add(c.RefTTL), h.v.vol, h.l}
		out.Items = append(out.Items, h.l.item(h.v.vol, ref))
	}
	if end < out.Total && out.Complete && pageEpoch == s.pageEpoch {
		next := "p_" + rand.Text()
		s.pages[next] = page{key, end, now.Add(c.RefTTL), revisions}
		out.NextCursor = &next
	}
	return out, nil
}
func overlap(p string, a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if (within(x, y) || within(y, x)) && (within(p, x) || within(x, p)) && (within(p, y) || within(y, p)) {
				return true
			}
		}
	}
	return false
}
func (s *Service) resolve(ctx context.Context, session string, ref Ref, send bool) (Item, *os.File, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return Item{}, nil, ErrClosed
	}
	t, ok := s.refs[ref]
	if !ok || time.Now().After(t.expires) {
		return Item{}, nil, ErrStale
	}
	if session == "" || session != t.session {
		return Item{}, nil, ErrDenied
	}
	if !under(t.l.Dir.Path, rootPaths(s.cfg, t.vol.Drive)) || !allowed(t.l.path(), s.cfg) {
		return Item{}, nil, ErrDenied
	}
	if ctx.Err() != nil {
		return Item{}, nil, ctx.Err()
	}
	vol, e := identify(t.vol.Drive)
	if e != nil || vol != t.vol {
		return Item{}, nil, ErrStale
	}
	f, e := checked(s.cfg, vol, t.l, send)
	if e != nil {
		return Item{}, nil, e
	}
	return t.l.item(vol, ref), f, nil
}
func (s *Service) GetFileInfo(ctx context.Context, session string, ref Ref) (Item, error) {
	i, f, e := s.resolve(ctx, session, ref, false)
	if f != nil {
		f.Close()
	}
	return i, e
}

// PathForOwner is for direct replies to the bound owner only. The path stays
// out of Item and must never be passed to the model or used as a send token.
func (s *Service) PathForOwner(ctx context.Context, session string, ref Ref) (string, error) {
	_, f, err := s.resolve(ctx, session, ref, false)
	if err != nil {
		return "", err
	}
	defer f.Close()
	// checked opens the exact link from the ticket and verifies its final path.
	return f.Name(), nil
}

func (s *Service) OpenForSend(ctx context.Context, session string, ref Ref) (*Attachment, error) {
	item, f, err := s.resolve(ctx, session, ref, true)
	if err != nil {
		return nil, err
	}
	return &Attachment{f, item.Name, item.Size}, nil
}
