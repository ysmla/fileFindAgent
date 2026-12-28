package file

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"path/filepath"
	"strings"

	w "golang.org/x/sys/windows"
)

// A supplement belongs to exactly one gap in the ordinary, watched version.
// It is deliberately outside version and therefore never enters a snapshot.
type supplement struct {
	files table
	gaps  map[string]string
}

type target struct{ Root, Path string }
type supplementRequest struct {
	Volume  volume
	Targets []target
	Deny    []string
}
type extraFile struct {
	Name string
	Info record
}
type extraListing struct {
	Target   int
	Path     string
	Readable bool
	Files    []extraFile
}

const (
	maxRequest = 4 << 20
	maxReply   = 256 << 20
)

var errSupplementLimit = errors.New("补充扫描数据过大，请缩小目录范围")

// Called with Service.mu held. A failed root, a policy exclusion or a
// reparse point never becomes an elevation target.
func (j *worker) targets(c Config) []target {
	if !j.fixed || j.current == nil || (j.status.State != "partial" && j.status.State != "catching_up") {
		return nil
	}
	var out []target
	for _, root := range c.Index {
		if !strings.HasPrefix(root, j.status.Drive) || j.current.gaps[root] != "" {
			continue
		}
		for path, reason := range j.current.gaps {
			if path == root || !within(path, root) || j.extra[path] != nil || !allowed(path, c) || reason == "目录身份或路径校验未通过" {
				continue
			}
			out = append(out, target{root, path})
		}
	}
	return out
}

func (j *worker) localStatus(c Config) Status {
	st := j.status
	st.CanSupplement = len(j.targets(c)) > 0
	if len(j.extra) == 0 {
		return st
	}
	gaps := maps.Clone(j.current.gaps)
	for path, extra := range j.extra {
		delete(gaps, path)
		maps.Copy(gaps, extra.gaps)
		st.Supplemented += len(extra.files.rows)
	}
	st.setIssues(gaps)
	if len(gaps) == 0 && st.State == "partial" {
		st.State = "ready"
	}
	return st
}

// A one-shot scan cannot be trusted to describe a changed subtree. Retire
// just that supplement. Ordinary re-probes and the watcher remain active.
func (s *Service) invalidateSupplement(j *worker, changes map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for root := range j.extra {
		for path := range changes {
			if within(path, root) || within(root, path) {
				delete(j.extra, root)
				s.pageEpoch++
				clear(s.pages)
				break
			}
		}
	}
}

func validLocalPath(p, drive string) bool {
	cleaned, err := normalize(p)
	return err == nil && cleaned == p && strings.HasPrefix(p, drive+"\\") && len(p) < 32768
}

func (r supplementRequest) validate() (Config, error) {
	drive := r.Volume.Drive
	if len(drive) != 2 || drive[0] < 'A' || drive[0] > 'Z' || drive[1] != ':' || len(r.Targets) == 0 ||
		w.GetDriveType(ptr(drive+"\\")) != w.DRIVE_FIXED {
		return Config{}, ErrDenied
	}
	c := Config{Deny: r.Deny}
	for _, p := range r.Deny {
		if !validLocalPath(p, drive) {
			return Config{}, ErrDenied
		}
	}
	for _, t := range r.Targets {
		if !validLocalPath(t.Root, drive) || !validLocalPath(t.Path, drive) || t.Root == t.Path || !within(t.Path, t.Root) || sensitive(t.Path, c) {
			return Config{}, ErrDenied
		}
	}
	if v, err := identify(drive); err != nil || v != r.Volume {
		return Config{}, ErrDenied
	}
	return c, nil
}

// Reject junctions in ancestors before attempting to enumerate the target.
// The final handle is also verified by listDirectory against the volume GUID.
func plainDirectory(path string) bool {
	prefix := path[:3]
	for part := range strings.SplitSeq(path[3:], "\\") {
		prefix = filepath.Join(prefix, part)
		a, err := w.GetFileAttributes(ptr(`\\?\` + prefix))
		if err != nil || a&skipAttr != 0 || a&w.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return false
		}
	}
	return true
}

// ScanSupplement is the only operation offered by the one-shot helper. It
// enumerates directory metadata and neither opens file contents nor writes
// user state. All resulting candidates require normal-user revalidation.
func ScanSupplement(ctx context.Context, input []byte) ([]byte, error) {
	if len(input) > maxRequest {
		return nil, errSupplementLimit
	}
	var r supplementRequest
	if json.Unmarshal(input, &r) != nil {
		return nil, ErrInvalid
	}
	c, err := r.validate()
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	buf := make([]byte, 64<<10)
	for i, t := range r.Targets {
		stack := []scanTask{{path: t.Path}}
		for len(stack) > 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			task := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !within(task.path, t.Path) || sensitive(task.path, c) {
				continue
			}
			row := extraListing{Target: i, Path: task.path}
			if plainDirectory(task.path) {
				found := listDirectory(ctx, c, r.Volume, task, true, buf)
				if found.dir != nil {
					row.Readable = true
					for _, l := range found.rows {
						row.Files = append(row.Files, extraFile{l.Name, *l.File})
					}
					stack = append(stack, found.children...)
				}
			}
			if err := enc.Encode(row); err != nil {
				return nil, err
			}
			if out.Len() > maxReply {
				return nil, errSupplementLimit
			}
		}
	}
	return out.Bytes(), ctx.Err()
}

func decodeSupplement(ctx context.Context, c Config, r supplementRequest, raw []byte) (map[string]*supplement, error) {
	if len(raw) > maxReply {
		return nil, errSupplementLimit
	}
	results := map[string]*supplement{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	seen := make(map[string]bool)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var row extraListing
		err := dec.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil || row.Target < 0 || row.Target >= len(r.Targets) {
			return nil, ErrInvalid
		}
		p := row.Path
		root := r.Targets[row.Target].Path
		if !validLocalPath(p, r.Volume.Drive) || !within(p, root) || !allowed(p, c) || seen[p] {
			return nil, ErrDenied
		}
		seen[p] = true
		if p == root && row.Readable {
			results[root] = &supplement{gaps: map[string]string{}}
		}
		extra := results[root]
		if !row.Readable {
			if len(row.Files) != 0 {
				return nil, ErrInvalid
			}
			if extra != nil {
				extra.gaps[p] = "补充扫描仍无法读取"
			}
			continue
		}
		if extra == nil {
			return nil, ErrInvalid
		}
		d := &directory{Path: p}
		for k := range row.Files {
			item := &row.Files[k]
			name := item.Name
			if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "\\/:\x00") ||
				item.Info.ID == (id{}) || item.Info.Size < 0 || item.Info.Attr&(skipAttr|w.FILE_ATTRIBUTE_DIRECTORY) != 0 || !allowed(filepath.Join(p, name), c) {
				return nil, ErrDenied
			}
			extra.files.rows = append(extra.files.rows, link{d, name, strings.ToLower(name), &item.Info})
		}
	}
	for _, t := range r.Targets {
		if !seen[t.Path] {
			return nil, ErrInvalid
		}
	}
	for _, extra := range results {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		extra.files.invert()
	}
	return results, nil
}

// Supplement requests one bounded exchange without holding service locks over
// the UAC prompt or I/O, then checks version identity before publishing.
func (s *Service) Supplement(ctx context.Context, drive string, exchange func(context.Context, []byte) ([]byte, error)) (int, error) {
	drive = strings.ToUpper(drive)
	s.mu.RLock()
	j, c := s.workers[drive], s.cfg
	if s.closed || j == nil || exchange == nil {
		s.mu.RUnlock()
		return 0, ErrInvalid
	}
	targets := j.targets(c)
	if len(targets) == 0 {
		s.mu.RUnlock()
		return 0, ErrNoSupplement
	}
	token := j.rebuildID
	r := supplementRequest{Volume: j.current.vol, Targets: targets}
	s.mu.RUnlock()
	for _, p := range c.Deny {
		if strings.HasPrefix(p, drive) {
			r.Deny = append(r.Deny, p)
		}
	}
	input, err := json.Marshal(r)
	if err != nil {
		return 0, err
	}
	if len(input) > maxRequest {
		return 0, errSupplementLimit
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	reply, err := exchange(ctx, input)
	if err != nil {
		return 0, err
	}
	results, err := decodeSupplement(ctx, c, r, reply)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if s.closed || s.workers[drive] != j || token != j.rebuildID || j.current == nil || r.Volume != j.current.vol {
		return 0, ErrDenied
	}
	if j.extra == nil {
		j.extra = map[string]*supplement{}
	}
	now := map[target]bool{}
	for _, t := range j.targets(c) {
		now[t] = true
	}
	total := 0
	for _, t := range targets {
		if extra := results[t.Path]; extra != nil && now[t] {
			j.extra[t.Path] = extra
			total += len(extra.files.rows)
		}
	}
	// Existing pagination offsets were calculated without the new results.
	// Don't abort a normal search which was already checking candidates.
	clear(s.pages)
	s.pageEpoch++
	return total, nil
}
