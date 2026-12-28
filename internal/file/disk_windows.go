package file

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	w "golang.org/x/sys/windows"
)

var le = binary.LittleEndian

type volume struct {
	Drive, GUID, FS string
	Serial          uint32
}
type id [16]byte
type record struct {
	ID          id
	Size, Write int64
	Attr        uint32
}
type directory struct {
	ID, Parent id
	Path       string
	Attr       uint32
}
type link struct {
	Dir       *directory
	Name, Key string
	File      *record
}

func (l link) path() string { return filepath.Join(l.Dir.Path, l.Name) }
func (r record) modified() time.Time {
	return time.Unix(r.Write/1e7-11644473600, r.Write%1e7*100).UTC()
}

func ptr(s string) *uint16 { p, _ := w.UTF16PtrFromString(s); return p }
func identify(drive string) (v volume, err error) {
	root := ptr(drive + "\\")
	if w.GetDriveType(root) != w.DRIVE_FIXED && w.GetDriveType(root) != w.DRIVE_REMOVABLE {
		return v, ErrDenied
	}
	var guid, fs [128]uint16
	if err = w.GetVolumeNameForVolumeMountPoint(root, &guid[0], 128); err != nil {
		return
	}
	if err = w.GetVolumeInformation(root, nil, 0, &v.Serial, nil, nil, &fs[0], 128); err != nil {
		return
	}
	v.Drive = drive
	v.GUID = w.UTF16ToString(guid[:])
	v.FS = w.UTF16ToString(fs[:])
	return
}

const skipAttr = w.FILE_ATTRIBUTE_REPARSE_POINT | w.FILE_ATTRIBUTE_OFFLINE | 0x40000 | 0x400000
const shared = w.FILE_SHARE_READ | w.FILE_SHARE_WRITE | w.FILE_SHARE_DELETE

func handle(path string, access, share, flags uint32) (w.Handle, error) {
	p, e := w.UTF16PtrFromString(`\\?\` + path)
	if e != nil {
		return 0, e
	}
	return w.CreateFile(p, access, share, nil, w.OPEN_EXISTING, flags|w.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}
func finalName(h w.Handle, flags uint32) (string, error) {
	b := make([]uint16, 512)
	for {
		n, e := w.GetFinalPathNameByHandle(h, &b[0], uint32(len(b)), flags)
		if e != nil {
			return "", e
		}
		if n < uint32(len(b)) {
			return w.UTF16ToString(b[:n]), nil
		}
		if n > 32768 {
			return "", ErrDenied
		}
		b = make([]uint16, n+1)
	}
}
func inspect(h w.Handle) (r record, links uint32, err error) {
	var info w.ByHandleFileInformation
	if err = w.GetFileInformationByHandle(h, &info); err != nil {
		return
	}
	if info.FileAttributes&skipAttr != 0 {
		return r, 0, ErrDenied
	}
	var fid [24]byte
	if e := w.GetFileInformationByHandleEx(h, w.FileIdInfo, &fid[0], 24); e == nil {
		copy(r.ID[:], fid[8:])
	} else {
		le.PutUint32(r.ID[:], info.FileIndexLow)
		le.PutUint32(r.ID[4:], info.FileIndexHigh)
	}
	if r.ID == (id{}) {
		return r, 0, ErrDenied
	}
	r.Attr = info.FileAttributes
	r.Size = int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	r.Write = int64(info.LastWriteTime.HighDateTime)<<32 | int64(info.LastWriteTime.LowDateTime)
	return r, info.NumberOfLinks, nil
}
func trusted(h w.Handle, v volume, path string) bool {
	name, e := finalName(h, 1)
	return e == nil && name == v.GUID+path[3:]
}
func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "\\")+"\\")
}
func under(path string, roots []string) bool {
	for _, r := range roots {
		if within(path, r) {
			return true
		}
	}
	return false
}
func sensitive(path string, c Config) bool {
	p := strings.ToLower(path)
	for _, r := range c.Deny {
		if within(p, strings.ToLower(r)) {
			return true
		}
	}
	for part := range strings.SplitSeq(p, "\\") {
		switch part {
		case ".ssh", ".aws", ".gnupg", ".azure", ".kube", ".codex", ".git", "credentials", "credentials.json", "id_rsa", "id_ed25519", "id_dsa", "id_ecdsa", ".netrc", ".npmrc", "login data", "cookies", "secrets.json", "ntuser.dat":
			return true
		}
		if part == ".env" || strings.HasPrefix(part, ".env.") {
			return true
		}
		switch filepath.Ext(part) {
		case ".key", ".pem", ".pfx", ".p12", ".ppk", ".kdbx":
			return true
		}
	}
	return false
}
func allowed(path string, c Config) bool {
	return under(path, c.Search) && under(path, c.Send) && !sensitive(path, c)
}

var kernel = w.NewLazySystemDLL("kernel32.dll")
var firstName = kernel.NewProc("FindFirstFileNameW")
var nextName = kernel.NewProc("FindNextFileNameW")

var aliasBuffers = sync.Pool{New: func() any { return new([32768]uint16) }}

// Check aliases outside indexed roots too. An incomplete enumeration fails closed.
func safeAliases(path string, count uint32, c Config) bool {
	if count == 1 {
		return true
	}
	storage := aliasBuffers.Get().(*[32768]uint16)
	defer aliasBuffers.Put(storage)
	b := storage[:]
	n := uint32(len(b))
	raw, _, _ := firstName.Call(uintptr(unsafe.Pointer(ptr(`\\?\`+path))), 0, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&b[0])))
	if w.Handle(raw) == w.InvalidHandle {
		return false
	}
	defer w.FindClose(w.Handle(raw))
	var seen uint32
	for {
		if sensitive(path[:2]+w.UTF16ToString(b), c) {
			return false
		}
		seen++
		n = uint32(len(b))
		ok, _, err := nextName.Call(raw, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&b[0])))
		if ok == 0 {
			return err == w.ERROR_HANDLE_EOF && seen == count
		}
	}
}
func classify(e error) error {
	switch {
	case errors.Is(e, w.ERROR_SHARING_VIOLATION), errors.Is(e, w.ERROR_LOCK_VIOLATION):
		return ErrBusy
	case errors.Is(e, os.ErrNotExist), errors.Is(e, w.ERROR_NOT_READY):
		return ErrStale
	}
	return ErrDenied
}
func checkedHandle(c Config, v volume, l link, send bool) (w.Handle, error) {
	path := l.path()
	if !allowed(path, c) {
		return w.InvalidHandle, ErrDenied
	}
	share := uint32(shared)
	if send {
		share = w.FILE_SHARE_READ
	}
	h, e := handle(path, w.GENERIC_READ, share, 0)
	if e != nil {
		return w.InvalidHandle, classify(e)
	}

	r, n, e := inspect(h)
	if e != nil || !trusted(h, v, path) || r.ID != l.File.ID || r.Size != l.File.Size || r.Write != l.File.Write {
		w.CloseHandle(h)
		return w.InvalidHandle, ErrStale
	}
	if !safeAliases(path, n, c) {
		w.CloseHandle(h)
		return w.InvalidHandle, ErrDenied
	}
	return h, nil
}

func checked(c Config, v volume, l link, send bool) (*os.File, error) {
	h, e := checkedHandle(c, v, l, send)
	if e != nil {
		return nil, e
	}
	return os.NewFile(uintptr(h), l.path()), nil
}

// FILE_ID_EXTD_DIR_INFO yields full IDs and timestamps in a single directory read.
func entries(ctx context.Context, h w.Handle, dir string, buf []byte, visit func(string, record)) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e := w.GetFileInformationByHandleEx(h, w.FileIdExtdDirectoryInfo, &buf[0], uint32(len(buf)))
		if e == w.ERROR_NO_MORE_FILES {
			return nil
		}
		if e == w.ERROR_INVALID_PARAMETER || e == w.ERROR_NOT_SUPPORTED || e == w.ERROR_INVALID_FUNCTION {
			return basicEntries(ctx, dir, visit)
		}
		if e != nil {
			return e
		}
		for b := buf; ; {
			if len(b) < 88 {
				return ErrInvalid
			}
			next, size := int(le.Uint32(b)), int(le.Uint32(b[60:]))
			if size%2 != 0 || size < 2 || size > len(b)-88 || next != 0 && (next < 88+size || next > len(b)) {
				return ErrInvalid
			}
			name := w.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&b[88])), size/2))
			if name != "." && name != ".." {
				r := record{Size: int64(le.Uint64(b[40:])), Write: int64(le.Uint64(b[24:])), Attr: le.Uint32(b[56:])}
				copy(r.ID[:], b[72:88])
				visit(name, r)
			}
			if next == 0 {
				break
			}
			b = b[next:]
		}
	}
}
func basicEntries(ctx context.Context, dir string, visit func(string, record)) error {
	list, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var gap error
	for _, de := range list {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		h, e := handle(filepath.Join(dir, de.Name()), w.FILE_READ_ATTRIBUTES, shared, w.FILE_FLAG_BACKUP_SEMANTICS)
		if e != nil {
			gap = e
			continue
		}
		r, _, e := inspect(h)
		w.CloseHandle(h)
		if e != nil {
			if e != ErrDenied {
				gap = e
			}
			continue
		}
		visit(de.Name(), r)
	}
	return gap
}

func sameDirectory(v volume, d *directory) bool {
	h, e := handle(d.Path, w.FILE_READ_ATTRIBUTES, shared, w.FILE_FLAG_BACKUP_SEMANTICS)
	if e != nil {
		return false
	}
	defer w.CloseHandle(h)
	r, _, e := inspect(h)
	return e == nil && r.ID == d.ID && trusted(h, v, d.Path)
}
