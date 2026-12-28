package file

import (
	"context"
	"filefindagent/internal/ntfs"
	w "golang.org/x/sys/windows"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type worker struct {
	cancel    context.CancelFunc
	done      chan struct{}
	current   *version
	status    Status
	extra     map[string]*supplement
	fixed     bool
	rebuildID uint64
}
type Service struct {
	admin     sync.Mutex
	mu        sync.RWMutex
	cfg       Config
	workers   map[string]*worker
	epoch     uint64
	pageEpoch uint64
	refs      map[Ref]ticket
	pages     map[string]page
	closed    bool
}

func contains(ss []string, s string) bool { return slices.Contains(ss, s) }
func rootPaths(c Config, drive string) []string {
	var out []string
	for _, p := range c.Index {
		if p[:2] == drive {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}
func normalize(p string) (string, error) {
	if !filepath.IsAbs(p) || len(filepath.VolumeName(p)) != 2 || strings.ContainsAny(p[2:], ":\x00") {
		return "", ErrInvalid
	}
	return strings.ToUpper(p[:2]) + filepath.Clean(p)[2:], nil
}
func configure(c Config) (Config, error) {
	c.Index = maps.Clone(c.Index)
	c.Services = maps.Clone(c.Services)
	var roots []string
	for k, p := range c.Index {
		p, e := normalize(p)
		if k == "" || e != nil {
			return c, ErrInvalid
		}
		for _, other := range roots {
			if within(strings.ToLower(p), other) || within(other, strings.ToLower(p)) {
				return c, ErrInvalid
			}
		}
		roots = append(roots, strings.ToLower(p))
		c.Index[k] = p
	}
	if c.RefTTL <= 0 {
		c.RefTTL = 15 * time.Minute
	}
	if c.CacheDir == "" {
		base, e := os.UserCacheDir()
		if e != nil {
			return c, e
		}
		c.CacheDir = filepath.Join(base, "FileFindAgent")
	}
	cache, e := normalize(c.CacheDir)
	if e != nil {
		return c, e
	}
	c.CacheDir = filepath.Join(cache, "index-v2")
	for _, list := range []*[]string{&c.Search, &c.Send, &c.Deny} {
		*list = slices.Clone(*list)
		for i, p := range *list {
			p, e = normalize(p)
			if e != nil {
				return c, e
			}
			(*list)[i] = p
		}
	}
	c.Deny = append(c.Deny, cache)
	return c, privateDir(c.CacheDir)
}
func New(c Config) (*Service, error) {
	s := &Service{}
	if e := s.UpdateConfig(c); e != nil {
		return nil, e
	}
	return s, nil
}
func (s *Service) UpdateConfig(c Config) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	if s.closed {
		return ErrClosed
	}
	c, e := configure(c)
	if e != nil {
		return e
	}
	s.mu.Lock()
	old := s.workers
	s.cfg = c
	s.epoch++
	if s.refs == nil {
		s.refs = map[Ref]ticket{}
	} else {
		for k, t := range s.refs {
			if !time.Now().Before(t.expires) {
				delete(s.refs, k)
			}
		}
	}
	s.pages = map[string]page{}
	s.workers = map[string]*worker{}
	for _, p := range c.Index {
		s.workers[p[:2]] = &worker{status: Status{Drive: p[:2], State: "building"}}
	}
	s.mu.Unlock()
	for _, job := range old {
		job.cancel()
		<-job.done
	}
	for drive, job := range s.workers {
		s.start(drive, job, true)
	}
	return nil
}
func (s *Service) Rebuild(drive string) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	if s.closed {
		return ErrClosed
	}
	drive = strings.ToUpper(drive)
	old := s.workers[drive]
	if old == nil {
		return ErrInvalid
	}
	old.cancel()
	<-old.done
	job := &worker{status: Status{Drive: drive, State: "building"}}
	s.mu.Lock()
	s.workers[drive] = job
	s.epoch++
	s.mu.Unlock()
	s.start(drive, job, false)
	return nil
}
func (s *Service) Status() []Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Status
	for _, k := range slices.Sorted(maps.Keys(s.workers)) {
		st := s.workers[k].localStatus(s.cfg)
		st.Issues = slices.Clone(st.Issues)
		out = append(out, st)
	}
	return out
}
func (s *Service) Close() error { return s.CloseContext(context.Background()) }

// CloseContext bounds the caller's wait. A subsequent Close can join the
// workers if a deadline elapsed while the last snapshot was being flushed.
func (s *Service) CloseContext(ctx context.Context) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	s.mu.Lock()
	s.closed = true
	s.epoch++
	s.refs = nil
	s.pages = nil
	s.mu.Unlock()
	for _, job := range s.workers {
		job.cancel()
	}
	for _, job := range s.workers {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-job.done:
		}
	}
	return nil
}
func (s *Service) start(drive string, job *worker, restore bool) {
	ctx, cancel := context.WithCancel(context.Background())
	job.cancel = cancel
	job.done = make(chan struct{})
	c := s.cfg
	roots := rootPaths(c, drive)
	go func() {
		defer close(job.done)
		for ctx.Err() == nil {
			vol, e := identify(drive)
			if e != nil {
				s.publish(job, nil, Status{Drive: drive, State: "offline"})
			} else {
				s.run(ctx, c, vol, roots, job, restore)
				restore = false
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
}
func (s *Service) publish(job *worker, v *version, st Status) {
	s.mu.Lock()
	if st.State == "building" || st.State == "offline" {
		job.extra = nil
		job.rebuildID++
	}
	if v != nil {
		for p := range job.extra {
			if v.gaps[p] == "" {
				delete(job.extra, p)
			}
		}
	}
	if st.State == "partial" && v != nil {
		st.State = "unavailable"
		for _, root := range s.cfg.Index {
			if root[:2] == st.Drive && v.gaps[root] == "" {
				st.State = "partial"
				break
			}
		}
	}
	job.current = v
	job.status = st
	s.mu.Unlock()
}
func (s *Service) run(ctx context.Context, c Config, vol volume, roots []string, job *worker, restore bool) {
	s.mu.Lock()
	job.fixed = w.GetDriveType(ptr(vol.Drive+"\\")) == w.DRIVE_FIXED
	s.mu.Unlock()
	ctx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()
	events := &batch{}
	failed := map[string]bool{}
	for _, p := range roots {
		if watch(ctx, &wg, p, vol, c, events) != nil {
			failed[p] = true
		}
	}
	var v *version
	// Retain the previous version for sizing the rebuild only. Searches
	// skip building roots, including after a watcher failure or overflow.
	if job.current != nil && job.current.vol == vol {
		v = job.current
	}
	if restore {
		v = load(c, vol)
	}
	if v != nil {
		st := v.status
		st.State = "building"
		s.publish(job, v, st)
	}
	var cursor ntfs.Cursor
	fast := vol.FS == "NTFS" && c.Services[vol.Drive] != ""
	if fast {
		if v != nil && v.status.JournalID != 0 {
			cursor = ntfs.Cursor{Journal: v.status.JournalID, Next: v.status.NextUSN}
		} else if initial, e := request(ctx, c, vol, ntfs.Cursor{}); e == nil {
			cursor = initial.Cursor
			if v == nil {
				v = hints(c, vol, initial)
				s.publish(job, v, v.status)
			}
		} else {
			fast = false
		}
	}
	var saved uint64
	persist := func() {
		if v == nil || v.status.Generation == saved || v.status.State != "ready" {
			return
		}
		if save(c, v) == nil {
			saved = v.status.Generation
		} else {
			s.mu.Lock()
			job.status.Errors++
			s.mu.Unlock()
		}
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	lastSave, lastCheck, lastRetry := time.Now(), time.Now(), time.Now()
	rebuild := true
	var lastPoll time.Time
	if restore && fast && v != nil && v.status.Restored && v.status.JournalID != 0 {
		changes := map[string]bool{}
		if next, e := replay(ctx, c, v, cursor, changes); e == nil {
			cursor = next
			if len(changes) > 0 {
				v = v.refresh(ctx, c, changes)
			}
			// Recheck the root identities, including replacements while offline.
			rebuild = false
			for _, p := range roots {
				d := v.base.dirs[p]
				if d == nil || !sameDirectory(vol, d) {
					rebuild = true
				}
			}
		} else {
			fast = false
		}
	}
	for {
		if rebuild {
			prev := v
			st := Status{Drive: vol.Drive, GUID: vol.GUID, Filesystem: vol.FS, Mode: "directory", State: "building"}
			if fast {
				st.Mode = "ntfs"
			}
			s.publish(job, prev, st)
			estimate := 0
			if prev != nil {
				estimate = prev.status.Paths + prev.status.Paths/6
			}
			fresh := scanSized(ctx, c, vol, roots, func(st Status) {
				if fast {
					st.Mode = "ntfs"
				}
				s.publish(job, prev, st)
			}, estimate)
			if ctx.Err() != nil {
				return
			}
			if prev != nil {
				fresh.status.Generation = prev.status.Generation + 1
				fresh.status.Restored = prev.status.Restored
			}
			for p := range failed {
				if fresh.gaps[p] == "" {
					fresh.gaps[p] = "目录监听不可用，正在重试"
				}
			}
			if fast {
				fresh.status.Mode = "ntfs"
			}
			fresh.finish()
			v = fresh
			rebuild = false
			lastCheck = time.Now()
			lastRetry = lastCheck
		}
		changes, overflow, dead := events.drain()
		if dead || overflow {
			st := v.status
			st.State = "building"
			st.Errors++
			s.publish(job, v, st)
			if dead {
				return
			}
			rebuild = true
			continue
		}
		if fast && time.Since(lastPoll) >= 500*time.Millisecond {
			if changes == nil {
				changes = map[string]bool{}
			}
			next, e := replay(ctx, c, v, cursor, changes)
			if e != nil {
				fast = false
				rebuild = true
				continue
			}
			cursor = next
			lastPoll = time.Now()
		}
		if len(changes) > 0 {
			s.invalidateSupplement(job, changes)
			st := v.status
			st.Pending = len(changes)
			st.State = "catching_up"
			s.publish(job, v, st)
			v = v.refresh(ctx, c, changes)
			if ctx.Err() != nil {
				return
			}
		}
		if fast && (v.status.Mode != "ntfs" || v.status.NextUSN != cursor.Next || v.status.State == "building") {
			u := *v
			u.status.Mode = "ntfs"
			u.status.JournalID = cursor.Journal
			u.status.NextUSN = cursor.Next
			if u.status.State == "building" || u.revision == nil {
				u.finish()
			} else {
				u.status.Generation++
				u.status.LastSync = time.Now()
			}
			v = &u
		}
		s.publish(job, v, v.status)
		if time.Since(lastSave) > time.Minute {
			persist()
			lastSave = time.Now()
		}
		select {
		case <-ctx.Done():
			persist()
			return
		case <-tick.C:
			if time.Since(lastCheck) > time.Second {
				now, e := identify(vol.Drive)
				if e != nil || now != vol {
					s.publish(job, nil, Status{Drive: vol.Drive, State: "offline"})
					return
				}
				lastCheck = time.Now()
				var repairs []string
				for _, p := range roots {
					if failed[p] {
						if watch(ctx, &wg, p, vol, c, events) == nil {
							delete(failed, p)
							repairs = append(repairs, p)
						}
						continue
					}
					if d := v.lookup(p); d != nil && !sameDirectory(vol, d) {
						st := v.status
						st.State = "building"
						s.publish(job, v, st)
						return
					}
				}
				// Persistent access denials are local gaps. Probe them periodically,
				// and only queue subtrees that have become readable.
				if time.Since(lastRetry) >= 10*time.Second {
					lastRetry = time.Now()
					for p := range v.gaps {
						if failed[p] || ctx.Err() != nil {
							continue
						}
						h, e := handle(p, w.FILE_LIST_DIRECTORY|w.FILE_READ_ATTRIBUTES, shared, w.FILE_FLAG_BACKUP_SEMANTICS)
						if e == nil {
							r, _, err := inspect(h)
							readable := err == nil && r.Attr&w.FILE_ATTRIBUTE_DIRECTORY != 0 && trusted(h, vol, p)
							w.CloseHandle(h)
							if readable {
								repairs = append(repairs, p)
							}
						} else if !contains(roots, p) && (e == w.ERROR_FILE_NOT_FOUND || e == w.ERROR_PATH_NOT_FOUND) {
							repairs = append(repairs, p)
						}
					}
				}
				if len(repairs) > 0 {
					v = v.reconcile(ctx, c, nil, repairs)
				}
			}
		}
	}
}
