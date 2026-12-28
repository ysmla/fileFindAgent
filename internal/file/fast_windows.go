package file

import (
	"context"
	"filefindagent/internal/ntfs"
	w "golang.org/x/sys/windows"
	"path/filepath"
	"strings"
)

func hydrate(c Config, v volume, l link) (link, bool) {
	path := l.path()
	if !allowed(path, c) {
		return l, false
	}
	h, e := handle(path, w.FILE_READ_ATTRIBUTES, shared, 0)
	if e != nil {
		return l, false
	}
	defer w.CloseHandle(h)
	r, _, e := inspect(h)
	if e != nil || !trusted(h, v, path) || r.ID != l.File.ID {
		return l, false
	}
	l.File = &r
	return l, true
}
func hints(c Config, vol volume, r ntfs.Reply) *version {
	tab := &table{dirs: map[string]*directory{}, rows: make([]link, 0, len(r.Hints))}
	roots := rootPaths(c, vol.Drive)
	for _, h := range r.Hints {
		path := r.Directories[h.Parent]
		if !under(path, roots) || h.Name == "." || h.Name == ".." || strings.ContainsAny(h.Name, `\/:`) || sensitive(filepath.Join(path, h.Name), c) {
			continue
		}
		d := tab.dirs[path]
		if d == nil {
			d = &directory{Path: path}
			le.PutUint64(d.ID[:], h.Parent)
			tab.dirs[path] = d
		}
		rec := &record{Size: -1}
		le.PutUint64(rec.ID[:], h.ID)
		tab.rows = append(tab.rows, link{d, h.Name, strings.ToLower(h.Name), rec})
	}
	tab.invert()
	return &version{vol: vol, base: tab, status: Status{Drive: vol.Drive, Filesystem: vol.FS, GUID: vol.GUID, Serial: vol.Serial, State: "building", Mode: "ntfs", JournalID: r.Cursor.Journal, NextUSN: r.Cursor.Next, Paths: len(tab.rows), Directories: len(tab.dirs)}}
}
func request(ctx context.Context, c Config, vol volume, cursor ntfs.Cursor) (ntfs.Reply, error) {
	r, e := ntfs.Request(ctx, c.Services[vol.Drive], cursor)
	if e != nil || r.GUID != vol.GUID {
		return r, ErrInvalid
	}
	for _, p := range rootPaths(c, vol.Drive) {
		if !under(p, r.Roots) {
			return r, ErrInvalid
		}
	}
	return r, nil
}
func replay(ctx context.Context, c Config, v *version, cursor ntfs.Cursor, changes map[string]bool) (ntfs.Cursor, error) {
	r, e := request(ctx, c, v.vol, cursor)
	if e != nil || cursor.Journal != r.Cursor.Journal || cursor.Next > r.Cursor.Next {
		return cursor, ErrInvalid
	}
	for id, p := range r.Directories {
		// Synthetic child selects the parent for shallow reconciliation. Directory
		// USNs also trigger a child-ID diff to recover both sides of moves.
		if under(p, rootPaths(c, v.vol.Drive)) && !sensitive(p, c) {
			changes[filepath.Join(p, "<usn>")] = r.Deep[id]
		}
	}
	return r.Cursor, nil
}
