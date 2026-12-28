package file

import (
	"context"
	"encoding/binary"
	w "golang.org/x/sys/windows"
	"maps"
	"math/bits"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type table struct {
	dirs  map[string]*directory
	rows  []link
	grams map[uint16][]byte
	// Each scan emits one contiguous run per directory.
	runs map[*directory]span
}
type version struct {
	revision    *uint64
	vol         volume
	base, delta *table
	hidden      map[*directory]bool
	latest      map[id]*record
	// Only the volume writer touches counts. Readers use the frozen Status.
	counts *linkCounts
	gaps   map[string]string
	status Status
}

func (t *table) group() {
	t.runs = make(map[*directory]span, len(t.dirs))
	for i := 0; i < len(t.rows); {
		end := i + 1
		for end < len(t.rows) && t.rows[end].Dir == t.rows[i].Dir {
			end++
		}
		t.runs[t.rows[i].Dir] = span{uint32(i), uint32(end)}
		i = end
	}
}

type span struct{ start, end uint32 }

func (t *table) run(d *directory) []link { r := t.runs[d]; return t.rows[r.start:r.end] }

// The base already holds each 128-bit ID. Store 1-based row numbers in
// open-addressed slots, and only keep explicit counts for aliases and changes.
type linkCounts struct {
	slots      []uint32
	exceptions map[id]int
	total      int
}

func (c *linkCounts) slot(t *table, k id) int {
	hash := le.Uint64(k[:]) ^ bits.RotateLeft64(le.Uint64(k[8:]), 27)
	hash ^= hash >> 33
	hash *= 0xff51afd7ed558ccd
	hash ^= hash >> 33
	mask := len(c.slots) - 1
	i := int(hash) & mask
	for c.slots[i] != 0 && t.rows[c.slots[i]-1].File.ID != k {
		i = (i + 1) & mask
	}
	return i
}
func (c *linkCounts) add(t *table, k id, delta int) {
	base := 0
	if c.slots[c.slot(t, k)] != 0 {
		base = 1
	}
	count, ok := c.exceptions[k]
	if !ok {
		count = base
	}
	if count == 0 {
		c.total++
	}
	count += delta
	if count == 0 {
		c.total--
	}
	if count == base {
		delete(c.exceptions, k)
	} else {
		c.exceptions[k] = count
	}
}
func (v *version) initCounts() {
	t := v.base
	t.group()
	c := &linkCounts{slots: make([]uint32, 1<<bits.Len(uint(len(t.rows)*4/3))), exceptions: map[id]int{}}
	for i, l := range t.rows {
		k := l.File.ID
		slot := c.slot(t, k)
		if c.slots[slot] == 0 {
			c.slots[slot] = uint32(i + 1)
			c.total++
		} else {
			t.rows[i].File = t.rows[c.slots[slot]-1].File
			c.add(t, k, 1)
		}
	}
	v.counts = c
	v.status.Files = c.total
}
func (v *version) current(l link) link {
	if r := v.latest[l.File.ID]; r != nil {
		l.File = r
	}
	return l
}
func (v *version) each(fn func(link)) {
	for _, l := range v.base.rows {
		if !v.hidden[l.Dir] {
			fn(v.current(l))
		}
	}
	if v.delta != nil {
		for _, l := range v.delta.rows {
			fn(v.current(l))
		}
	}
}
func (v *version) directories() map[string]*directory {
	out := make(map[string]*directory, len(v.base.dirs))
	for path, d := range v.base.dirs {
		if !v.hidden[d] {
			out[path] = d
		}
	}
	if v.delta != nil {
		for path, d := range v.delta.dirs {
			out[path] = d
		}
	}
	return out
}
func (v *version) compact() *table {
	if v.delta == nil {
		return v.base
	}
	t := &table{dirs: v.directories(), rows: make([]link, 0, v.status.Paths)}
	v.each(func(l link) { t.rows = append(t.rows, l) })
	t.invert()
	return t
}
func gram(s string, i int) uint16 { return uint16(s[i])<<8 | uint16(s[i+1]) }
func (t *table) invert() {
	t.grams = map[uint16][]byte{}
	if len(t.rows) == 0 {
		return
	}
	last := make([]uint32, 65536)
	// A dense scratch dictionary avoids hashing each byte pair on large builds.
	var lists [][]byte
	if len(t.rows) >= 4096 {
		lists = make([][]byte, 65536)
	}
	for i, l := range t.rows {
		cur := uint32(i + 1)
		for j := 0; j+1 < len(l.Key); j++ {
			g := gram(l.Key, j)
			if last[g] == cur {
				continue
			}
			if lists != nil {
				lists[g] = binary.AppendUvarint(lists[g], uint64(cur-last[g]))
			} else {
				t.grams[g] = binary.AppendUvarint(t.grams[g], uint64(cur-last[g]))
			}
			last[g] = cur
		}
	}
	for g, p := range lists {
		if len(p) > 0 {
			t.grams[uint16(g)] = p
		}
	}
}
func (t *table) candidates(terms []string, any bool, fn func(link) bool) {
	var sets [][]byte
	linear := len(terms) == 0
	for _, word := range terms {
		if len(word) < 2 {
			if any {
				linear = true
			}
			continue
		}
		best := t.grams[gram(word, 0)]
		for i := 1; i+1 < len(word); i++ {
			if p := t.grams[gram(word, i)]; len(p) < len(best) {
				best = p
			}
		}
		if any {
			sets = append(sets, best)
		} else if len(sets) == 0 || len(best) < len(sets[0]) {
			sets = [][]byte{best}
		}
	}
	if linear || len(sets) == 0 {
		for _, l := range t.rows {
			if !fn(l) {
				return
			}
		}
		return
	}
	var seen map[uint64]bool
	if len(sets) > 1 {
		seen = map[uint64]bool{}
	}
	for _, p := range sets {
		var n uint64
		for len(p) > 0 {
			diff, k := binary.Uvarint(p)
			n += diff
			p = p[k:]
			if seen != nil {
				if seen[n] {
					continue
				}
				seen[n] = true
			}
			if !fn(t.rows[n-1]) {
				return
			}
		}
	}
}

type scanTask struct {
	path   string
	parent id
}
type listing struct {
	task     scanTask
	dir      *directory
	rows     []link
	children []scanTask
	skipped  int
	gap      string
}

func directoryReason(err error) string {
	switch err {
	case w.ERROR_ACCESS_DENIED, w.ERROR_PRIVILEGE_NOT_HELD:
		return "当前账户无权读取"
	case w.ERROR_FILE_NOT_FOUND, w.ERROR_PATH_NOT_FOUND:
		return "目录不存在或已移动"
	case w.ERROR_SHARING_VIOLATION, w.ERROR_LOCK_VIOLATION:
		return "目录被占用"
	default:
		return "无法完整读取目录"
	}
}

func listDirectory(ctx context.Context, c Config, vol volume, task scanTask, recursive bool, buf []byte) listing {
	out := listing{task: task}
	path := task.path
	if ctx.Err() != nil || sensitive(path, c) {
		return out
	}
	h, e := handle(path, w.FILE_LIST_DIRECTORY|w.FILE_READ_ATTRIBUTES, shared, w.FILE_FLAG_BACKUP_SEMANTICS)
	if e != nil {
		out.gap = directoryReason(e)
		return out
	}
	defer w.CloseHandle(h)
	r, _, e := inspect(h)
	if e != nil || !trusted(h, vol, path) || r.Attr&w.FILE_ATTRIBUTE_DIRECTORY == 0 {
		out.gap = "目录身份或路径校验未通过"
		return out
	}
	out.dir = &directory{ID: r.ID, Parent: task.parent, Path: path, Attr: r.Attr}
	e = entries(ctx, h, path, buf, func(name string, r record) {
		if r.Attr&skipAttr != 0 || r.ID == (id{}) {
			out.skipped++
			return
		}
		if r.Attr&w.FILE_ATTRIBUTE_DIRECTORY != 0 {
			if recursive {
				out.children = append(out.children, scanTask{filepath.Join(path, name), out.dir.ID})
			}
			return
		}
		if sensitive(filepath.Join(path, name), c) {
			out.skipped++
			return
		}
		out.rows = append(out.rows, link{out.dir, name, strings.ToLower(name), &r})
	})
	if e != nil {
		// No partial rows from a directory whose enumeration was interrupted.
		return listing{task: task, gap: directoryReason(e)}
	}
	return out
}

// Workers only read directory handles. The volume writer owns the queue,
// directory map and contiguous runs, including during subtree repair.
func (v *version) walk(ctx context.Context, c Config, t *table, tasks []scanTask, recursive bool, progress func(Status)) {
	if len(tasks) == 0 {
		return
	}
	merge := func(out listing) {
		if out.gap != "" {
			v.gaps[out.task.path] = out.gap
			v.status.Errors++
		}
		v.status.Skipped += out.skipped
		if out.dir == nil {
			return
		}
		t.dirs[out.task.path] = out.dir
		t.rows = append(t.rows, out.rows...)
		tasks = append(tasks, out.children...)
		if progress != nil && len(t.dirs)%256 == 0 {
			st := v.status
			st.Paths = len(t.rows)
			st.Directories = len(t.dirs)
			progress(st)
		}
	}
	if !recursive && len(tasks) < 8 {
		buf := make([]byte, 64<<10)
		for _, task := range tasks {
			merge(listDirectory(ctx, c, v.vol, task, false, buf))
		}
		return
	}
	jobs := make(chan scanTask)
	results := make(chan listing, 8)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			buf := make([]byte, 64<<10)
			for task := range jobs {
				results <- listDirectory(ctx, c, v.vol, task, recursive, buf)
			}
		})
	}
	active := 0
	for len(tasks) > 0 || active > 0 {
		if ctx.Err() != nil {
			tasks = nil
			if active == 0 {
				break
			}
		}
		var send chan scanTask
		var next scanTask
		if n := len(tasks); n > 0 {
			send = jobs
			next = tasks[n-1]
		}
		select {
		case send <- next:
			tasks = tasks[:len(tasks)-1]
			active++
		case out := <-results:
			active--
			merge(out)
		}
	}
	close(jobs)
	workers.Wait()
}
func scan(ctx context.Context, c Config, vol volume, roots []string, progress func(Status)) *version {
	return scanSized(ctx, c, vol, roots, progress, 0)
}
func scanSized(ctx context.Context, c Config, vol volume, roots []string, progress func(Status), estimate int) *version {
	t := &table{dirs: map[string]*directory{}, rows: make([]link, 0, estimate)}
	v := &version{vol: vol, base: t, gaps: map[string]string{}, status: Status{Drive: vol.Drive, GUID: vol.GUID, Serial: vol.Serial, Filesystem: vol.FS, Mode: "directory", State: "building"}}
	var tasks []scanTask
	for _, p := range roots {
		tasks = append(tasks, scanTask{path: p})
	}
	v.walk(ctx, c, t, tasks, true, progress)
	if ctx.Err() != nil {
		return v
	}
	t.invert()
	v.status.Paths = len(t.rows)
	v.status.Directories = len(t.dirs)
	v.initCounts()
	v.finish()
	return v
}
func (v *version) finish() {
	v.status.State = "ready"
	v.status.setIssues(v.gaps)
	if len(v.gaps) > 0 {
		v.status.State = "partial"
	}
	v.status.LastSync = time.Now()
	v.status.Generation++
	v.revision = new(uint64)
}
func (st *Status) setIssues(gaps map[string]string) {
	st.Issues = nil
	st.IssueCount = len(gaps)
	st.Errors = len(gaps)
	if len(gaps) > 0 {
		// Immutable once published. Stable order keeps the UI from jumping
		// around as other directories change.
		paths := slices.Sorted(maps.Keys(gaps))
		for _, p := range paths[:min(200, len(paths))] {
			st.Issues = append(st.Issues, DirectoryIssue{Path: p, Reason: gaps[p]})
		}
	}
}

// Each batch replaces all entries of affected parents. Directory changes also
// invalidate the old subtree. No reader observes half of a rename.
func (v *version) refresh(ctx context.Context, c Config, changes map[string]bool) *version {
	return v.reconcile(ctx, c, changes, nil)
}
func (v *version) lookup(p string) *directory {
	if v.delta != nil && v.delta.dirs[p] != nil {
		return v.delta.dirs[p]
	}
	d := v.base.dirs[p]
	if v.hidden[d] {
		return nil
	}
	return d
}

// USN can identify a changed parent without identifying the old name.
// Diff direct child IDs so renaming a folder in e.g. Users does not rebuild
// every other profile. A failed listing falls back to a full subtree repair.
func (v *version) diffChildren(ctx context.Context, c Config, parents map[string]bool, dirty map[string]bool) {
	if len(dirty) == 0 {
		return
	}
	watch := make(map[id]bool)
	present := make(map[string]bool)
	buf := make([]byte, 64<<10)
	for p := range dirty {
		if parents[p] || ctx.Err() != nil {
			continue
		}
		old := v.lookup(p)
		if old == nil {
			continue
		}
		h, err := handle(p, w.FILE_LIST_DIRECTORY|w.FILE_READ_ATTRIBUTES, shared, w.FILE_FLAG_BACKUP_SEMANTICS)
		if err != nil {
			parents[p] = true
			continue
		}
		r, _, err := inspect(h)
		if err != nil || r.ID != old.ID || !trusted(h, v.vol, p) {
			w.CloseHandle(h)
			parents[p] = true
			continue
		}
		err = entries(ctx, h, p, buf, func(name string, r record) {
			if r.Attr&w.FILE_ATTRIBUTE_DIRECTORY == 0 || r.Attr&skipAttr != 0 {
				return
			}
			child := filepath.Join(p, name)
			if sensitive(child, c) {
				return
			}
			present[child] = true
			prior := v.lookup(child)
			if prior == nil && v.gaps[child] == "" || prior != nil && prior.ID != r.ID {
				parents[child] = true
			}
		})
		w.CloseHandle(h)
		if err != nil {
			parents[p] = true
			continue
		}
		watch[old.ID] = true
	}
	if len(watch) == 0 {
		return
	}
	for _, t := range []*table{v.base, v.delta} {
		if t == nil {
			continue
		}
		for path, d := range t.dirs {
			if watch[d.Parent] && !v.hidden[d] && !present[path] {
				parents[path] = true
			}
		}
	}
}
func (v *version) reconcile(ctx context.Context, c Config, changes map[string]bool, repairs []string) *version {
	u := *v
	u.hidden = map[*directory]bool{}
	for d := range v.hidden {
		u.hidden[d] = true
	}
	u.gaps = map[string]string{}
	for k, r := range v.gaps {
		u.gaps[k] = r
	}
	u.delta = &table{dirs: map[string]*directory{}}
	lookup := v.lookup
	parents := map[string]bool{}
	for _, p := range repairs {
		parents[p] = true
	}
	dirty := map[string]bool{}
	for path, deep := range changes {
		p := filepath.Dir(path)
		if sensitive(p, c) {
			continue
		}
		if lookup(p) == nil {
			// Find the highest new/missing component, not its existing siblings.
			child := p
			for lookup(p) == nil && filepath.Dir(p) != p {
				child = p
				p = filepath.Dir(p)
			}
			if lookup(p) != nil && v.gaps[child] == "" {
				parents[child] = true
			}
			continue
		}
		if _, ok := parents[p]; !ok {
			parents[p] = false
		}
		if deep {
			dirty[p] = true
			continue
		}
		if lookup(path) != nil || isDir(path) {
			dirty[p] = true
			if lookup(path) != nil {
				if _, ok := parents[path]; !ok {
					parents[path] = false
				}
			}
		}
	}
	v.diffChildren(ctx, c, parents, dirty)
	var keys []string
	for p := range parents {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	var deep []string
	replaced := map[*directory]bool{}
	var shallow, recursive []scanTask
	for _, p := range keys {
		if under(p, deep) {
			continue
		}
		if parents[p] {
			deep = append(deep, p)
			for k := range u.gaps {
				if within(k, p) {
					delete(u.gaps, k)
				}
			}
		}
		delete(u.gaps, p)
		task := scanTask{path: p}
		if old := lookup(p); old != nil {
			replaced[old] = true
			task.parent = old.Parent
		} else if parent := lookup(filepath.Dir(p)); parent != nil {
			task.parent = parent.ID
		} else if !contains(rootPaths(c, v.vol.Drive), p) {
			continue
		}
		// A removed directory has no replacement. Distinguish absence from
		// access failures, which must stay visible as coverage gaps.
		if parents[p] {
			attrs, e := w.GetFileAttributes(ptr(`\\?\` + p))
			if e == w.ERROR_FILE_NOT_FOUND || e == w.ERROR_PATH_NOT_FOUND || e == nil && (attrs&w.FILE_ATTRIBUTE_DIRECTORY == 0 || attrs&skipAttr != 0) {
				continue
			}
		}
		if parents[p] {
			recursive = append(recursive, task)
		} else {
			shallow = append(shallow, task)
		}
	}
	u.walk(ctx, c, u.delta, shallow, false, nil)
	// A previously readable directory became inaccessible. Retire its
	// descendants as well, even if only a shallow rescan was requested.
	for _, task := range shallow {
		if u.gaps[task.path] != "" {
			deep = append(deep, task.path)
		}
	}
	u.walk(ctx, c, u.delta, recursive, true, nil)
	if ctx.Err() != nil {
		return v
	}
	if len(deep) > 0 {
		for _, tab := range []*table{v.base, v.delta} {
			if tab == nil {
				continue
			}
			for p, d := range tab.dirs {
				if !v.hidden[d] && under(p, deep) {
					replaced[d] = true
				}
			}
		}
	}
	for d := range replaced {
		rows := v.base.run(d)
		if v.base.dirs[d.Path] == d {
			u.hidden[d] = true
		} else {
			rows = v.delta.run(d)
		}
		for _, l := range rows {
			k := l.File.ID
			u.counts.add(u.base, k, -1)
		}
		u.status.Paths -= len(rows)
		u.status.Directories--
	}
	u.status.Directories += len(u.delta.dirs)
	u.status.Paths += len(u.delta.rows)
	u.latest = maps.Clone(v.latest)
	if u.latest == nil {
		u.latest = map[id]*record{}
	}
	for _, l := range u.delta.rows {
		u.counts.add(u.base, l.File.ID, 1)
		u.latest[l.File.ID] = l.File
	}
	if v.delta != nil {
		for p, d := range v.delta.dirs {
			if !replaced[d] {
				u.delta.dirs[p] = d
			}
		}
		for _, l := range v.delta.rows {
			if !replaced[l.Dir] {
				u.delta.rows = append(u.delta.rows, l)
			}
		}
	}
	u.delta.invert()
	u.delta.group()
	u.status.Files = u.counts.total
	if len(u.delta.rows) > max(8192, len(u.base.rows)/8) || len(u.hidden) > 2048 || len(u.latest) > 32768 {
		u.base = u.compact()
		u.initCounts()
		u.delta = nil
		u.hidden = nil
		u.latest = nil
	}
	u.finish()
	return &u
}
func isDir(path string) bool {
	a, e := w.GetFileAttributes(ptr(`\\?\` + path))
	return e == nil && a&w.FILE_ATTRIBUTE_DIRECTORY != 0
}
