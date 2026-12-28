// Package ntfs implements the read-only metadata protocol of the optional
// Windows service. Drive, roots and SID are installation settings, never RPC inputs.
package ntfs

import (
	"context"
	"encoding/binary"
	"errors"
	w "golang.org/x/sys/windows"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

var le = binary.LittleEndian
var invalid = errors.New("unusable NTFS history")

type Cursor struct{ Journal, Next uint64 }
type Hint struct {
	ID, Parent uint64
	Name       string
}
type Reply struct {
	GUID        string
	Roots       []string
	Cursor      Cursor
	Directories map[uint64]string
	Hints       []Hint
	Deep        map[uint64]bool
	Skipped     int
}
type row struct {
	Hint
	attr, reason uint32
}

func parse(b []byte, visit func(row)) error {
	for len(b) > 0 {
		if len(b) < 60 || le.Uint16(b[4:]) != 2 {
			return invalid
		}
		n, off, size := int(le.Uint32(b)), int(le.Uint16(b[58:])), int(le.Uint16(b[56:]))
		if n > len(b) || off < 60 || size == 0 || size%2 != 0 || off+size > n {
			return invalid
		}
		u := make([]uint16, size/2)
		for i := range u {
			u[i] = le.Uint16(b[off+2*i:])
		}
		name := w.UTF16ToString(u)
		if strings.ContainsAny(name, `\/:`) || len(w.StringToUTF16(name)) != len(u)+1 {
			return invalid
		}
		visit(row{Hint{le.Uint64(b[8:]), le.Uint64(b[16:]), name}, le.Uint32(b[52:]), le.Uint32(b[40:])})
		b = b[n:]
	}
	return nil
}
func ioctl(h w.Handle, code uint32, in, out []byte) ([]byte, error) {
	var n uint32
	e := w.DeviceIoControl(h, code, unsafe.SliceData(in), uint32(len(in)), &out[0], uint32(len(out)), &n, nil)
	if e != nil {
		return nil, e
	}
	if n < 8 {
		return nil, invalid
	}
	return out[:n], nil
}
func valid(c Cursor, id, first, end uint64) bool {
	return c.Journal == id && c.Next >= first && c.Next <= end
}
func collect(ctx context.Context, h w.Handle, c Cursor) (Reply, error) {
	return readJournal(ctx, c, func(code uint32, in, out []byte) ([]byte, error) { return ioctl(h, code, in, out) })
}
func readJournal(ctx context.Context, c Cursor, read func(uint32, []byte, []byte) ([]byte, error)) (Reply, error) {
	r := Reply{Directories: map[uint64]string{}, Deep: map[uint64]bool{}}
	buf := make([]byte, 128)
	info, e := read(0x900f4, nil, buf)
	if e != nil || len(info) < 24 {
		return r, invalid
	}
	r.Cursor = Cursor{le.Uint64(info), le.Uint64(info[16:])}
	if c == (Cursor{}) {
		buf = make([]byte, 1<<20)
		// Only file hints leave this pass. Parent paths are obtained independently
		// through live directory handles under the caller's token, never guessed.
		in := make([]byte, 24)
		le.PutUint64(in[16:], 1<<63-1)
		for ctx.Err() == nil {
			data, e := read(0x900b3, in, buf)
			if e == w.ERROR_HANDLE_EOF {
				return r, nil
			}
			if e != nil || le.Uint64(data) <= le.Uint64(in) {
				return r, invalid
			}
			copy(in, data[:8])
			e = parse(data[8:], func(x row) {
				if x.attr&(w.FILE_ATTRIBUTE_DIRECTORY|w.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
					return
				}
				r.Hints = append(r.Hints, x.Hint)
				r.Directories[x.Parent] = ""
			})
			if e != nil {
				return r, e
			}
		}
		return r, ctx.Err()
	}
	if !valid(c, r.Cursor.Journal, le.Uint64(info[8:]), r.Cursor.Next) {
		return r, invalid
	}
	if c.Next == r.Cursor.Next {
		return r, nil
	}
	buf = make([]byte, 1<<17)
	in := make([]byte, 40)
	le.PutUint64(in, c.Next)
	le.PutUint32(in[8:], 0xffffffff)
	le.PutUint64(in[32:], c.Journal)
	for le.Uint64(in) < r.Cursor.Next {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		data, e := read(0x900bb, in, buf)
		if e != nil || le.Uint64(data) <= le.Uint64(in) {
			return r, invalid
		}
		copy(in, data[:8])
		e = parse(data[8:], func(x row) {
			r.Directories[x.Parent] = ""
			if x.attr&w.FILE_ATTRIBUTE_DIRECTORY != 0 {
				r.Deep[x.Parent] = true
			}
		})
		if e != nil {
			return r, e
		}
	}
	r.Cursor.Next = le.Uint64(in)
	return r, nil
}

var dll = w.NewLazySystemDLL("kernel32.dll")
var byID = dll.NewProc("OpenFileById")

func directory(root w.Handle, id uint64) string {
	descriptor := [3]uint64{24, id, 0}
	raw, _, _ := byID.Call(uintptr(root), uintptr(unsafe.Pointer(&descriptor)), w.FILE_LIST_DIRECTORY|w.FILE_READ_ATTRIBUTES, 7, 0, w.FILE_FLAG_BACKUP_SEMANTICS|w.FILE_FLAG_OPEN_REPARSE_POINT)
	h := w.Handle(raw)
	if h == w.InvalidHandle {
		return ""
	}
	defer w.CloseHandle(h)
	var stat w.ByHandleFileInformation
	if w.GetFileInformationByHandle(h, &stat) != nil || stat.FileAttributes&(w.FILE_ATTRIBUTE_DIRECTORY|w.FILE_ATTRIBUTE_REPARSE_POINT) != w.FILE_ATTRIBUTE_DIRECTORY {
		return ""
	}
	b := make([]uint16, 512)
	n, e := w.GetFinalPathNameByHandle(h, &b[0], 512, 0)
	if e != nil || n >= 512 {
		return ""
	}
	return strings.TrimPrefix(w.UTF16ToString(b), `\\?\`)
}
func allowed(p string, roots []string) bool {
	for _, root := range roots {
		if p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "\\")+"\\") {
			return true
		}
	}
	return false
}
func filter(ctx context.Context, r *Reply, roots []string) error {
	return filterWorkers(ctx, r, roots, nil)
}

// Each parallel directory lookup must independently impersonate the caller.
// Never transfer the service thread's ambient privileges to a worker.
func filterWorkers(ctx context.Context, r *Reply, roots []string, impersonate func(func() error) error) error {
	base := filepath.VolumeName(roots[0]) + "\\"
	h, e := w.CreateFile(w.StringToUTF16Ptr(base), w.FILE_READ_ATTRIBUTES, 7, nil, w.OPEN_EXISTING, w.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if e != nil {
		return e
	}
	defer w.CloseHandle(h)
	var guid [128]uint16
	if e := w.GetVolumeNameForVolumeMountPoint(w.StringToUTF16Ptr(base), &guid[0], 128); e != nil {
		return e
	}
	r.GUID = w.UTF16ToString(guid[:])
	r.Roots = roots
	ids := make([]uint64, 0, len(r.Directories))
	for id := range r.Directories {
		ids = append(ids, id)
	}
	paths := make([]string, len(ids))
	var next atomic.Int64
	resolve := func() error {
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			i := int(next.Add(1)) - 1
			if i >= len(ids) {
				return nil
			}
			paths[i] = directory(h, ids[i])
		}
	}
	if impersonate == nil || len(ids) < 128 {
		if e := resolve(); e != nil {
			return e
		}
	} else {
		var wg sync.WaitGroup
		var failures [8]error
		for i := range failures {
			wg.Go(func() { failures[i] = impersonate(resolve) })
		}
		wg.Wait()
		for _, err := range failures {
			if err != nil {
				return err
			}
		}
	}
	for i, id := range ids {
		if !allowed(paths[i], roots) {
			delete(r.Directories, id)
			delete(r.Deep, id)
			continue
		}
		r.Directories[id] = paths[i]
	}
	keep := r.Hints[:0]
	for _, hint := range r.Hints {
		if r.Directories[hint.Parent] != "" {
			keep = append(keep, hint)
		}
	}
	r.Hints = keep
	return nil
}
