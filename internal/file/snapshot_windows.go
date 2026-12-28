package file

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	w "golang.org/x/sys/windows"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	a, e := w.GetFileAttributes(ptr(dir))
	if e != nil || a&w.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrDenied
	}
	user, e := w.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		return e
	}
	sd, e := w.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if e != nil {
		return e
	}
	acl, _, e := sd.DACL()
	if e != nil {
		return e
	}
	return w.SetNamedSecurityInfo(dir, w.SE_FILE_OBJECT, w.DACL_SECURITY_INFORMATION|w.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
func snapshotName(c Config, v volume) string {
	return filepath.Join(c.CacheDir, fmt.Sprintf("%x.ffi", sha256.Sum256([]byte(v.GUID))))
}
func digest(c Config, v volume) [32]byte {
	b, _ := json.Marshal([]any{v, c.Index, c.Search, c.Send, c.Deny})
	return sha256.Sum256(b)
}

type section struct {
	Offset, Length uint64
	Count, CRC     uint32
}
type header struct {
	Magic                     [4]byte
	Format, Endian, Normalize uint32
	Identity                  [32]byte
	Generation, Journal, Next uint64
	Parts                     [5]section
	CRC                       uint32
}

func checksum(h header) uint32 {
	h.CRC = 0
	b, _ := binary.Append(nil, le, h)
	return crc32.ChecksumIEEE(b)
}
func pack(t *table, h *header) [5][]byte {
	var data [5][]byte
	add := func(i int, b []byte) { data[i] = append(data[i], b...); h.Parts[i].Count++ }
	name := func(s string) []byte {
		off := len(data[0])
		add(0, []byte(s))
		return le.AppendUint32(le.AppendUint32(nil, uint32(off)), uint32(len(s)))
	}
	dirs := map[*directory]uint32{}
	entities := map[id]uint32{}
	for _, d := range t.dirs {
		dirs[d] = uint32(len(dirs))
		b := append(d.ID[:16:16], d.Parent[:]...)
		add(1, append(le.AppendUint32(b, d.Attr), name(d.Path)...))
	}
	for _, l := range t.rows {
		i, ok := entities[l.File.ID]
		if !ok {
			i = uint32(len(entities))
			entities[l.File.ID] = i
			b, _ := binary.Append(nil, le, *l.File)
			add(2, b)
		}
		add(3, append(le.AppendUint32(le.AppendUint32(nil, dirs[l.Dir]), i), name(l.Name)...))
	}
	for g, p := range t.grams {
		add(4, append(le.AppendUint32(le.AppendUint16(nil, g), uint32(len(p))), p...))
	}
	return data
}
func save(c Config, v *version) error {
	if v == nil || v.status.State != "ready" {
		return nil
	}
	h := header{Magic: [4]byte{'F', 'F', 'I', '2'}, Format: 2, Endian: 0x12345678, Normalize: 1, Identity: digest(c, v.vol), Generation: v.status.Generation, Journal: v.status.JournalID, Next: v.status.NextUSN}
	data := pack(v.compact(), &h)
	off := uint64(binary.Size(h))
	for i, b := range data {
		p := &h.Parts[i]
		p.Offset = off
		p.Length = uint64(len(b))
		p.CRC = crc32.ChecksumIEEE(b)
		off += p.Length
	}
	h.CRC = checksum(h)
	path := snapshotName(c, v.vol)
	f, e := os.CreateTemp(c.CacheDir, "snapshot-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = binary.Write(f, le, h); e != nil {
		return e
	}
	for _, b := range data {
		if _, e = f.Write(b); e != nil {
			return e
		}
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if _, e = loadOne(c, v.vol, path, false); e == nil {
		// Preserve a valid previous version without removing the current name.
		backup, err := os.CreateTemp(c.CacheDir, "previous-*")
		if err != nil {
			return err
		}
		defer os.Remove(backup.Name())
		src, err := os.Open(path)
		if err != nil {
			backup.Close()
			return err
		}
		_, err = io.Copy(backup, src)
		src.Close()
		if err == nil {
			err = backup.Sync()
		}
		closeErr := backup.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if err = os.Rename(backup.Name(), path+".prev"); err != nil {
			return err
		}
	}
	return os.Rename(f.Name(), path)
}
func load(c Config, vol volume) *version {
	path := snapshotName(c, vol)
	for _, p := range []string{path, path + ".prev"} {
		if v, e := loadOne(c, vol, p, true); e == nil {
			return v
		}
	}
	return nil
}
func loadOne(c Config, vol volume, path string, decode bool) (*version, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return nil, e
	}
	var h header
	if binary.Read(f, le, &h) != nil || string(h.Magic[:]) != "FFI2" || h.Format != 2 || h.Endian != 0x12345678 || h.Normalize != 1 || h.Identity != digest(c, vol) || checksum(h) != h.CRC {
		return nil, ErrInvalid
	}
	off := uint64(binary.Size(h))
	for i, p := range h.Parts {
		if p.Offset != off || p.Length > 512<<20 || p.Count > 12000000 || i == 4 && p.Count > 65536 {
			return nil, ErrInvalid
		}
		if width := []uint64{0, 44, 36, 16, 0}[i]; width != 0 && p.Length != width*uint64(p.Count) {
			return nil, ErrInvalid
		}
		off += p.Length
	}
	if off != uint64(st.Size()) || off > 1<<30 {
		return nil, ErrInvalid
	}
	if h.Parts[0].Count != h.Parts[1].Count+h.Parts[3].Count || h.Parts[2].Count > h.Parts[3].Count {
		return nil, ErrInvalid
	}
	var data [5][]byte
	for i, p := range h.Parts {
		if !decode {
			hash := crc32.NewIEEE()
			if _, e = io.CopyN(hash, f, int64(p.Length)); e != nil || hash.Sum32() != p.CRC {
				return nil, ErrInvalid
			}
			continue
		}
		b := make([]byte, p.Length)
		if _, e = io.ReadFull(f, b); e != nil || crc32.ChecksumIEEE(b) != p.CRC {
			return nil, ErrInvalid
		}
		data[i] = b
	}
	if !decode {
		return nil, nil
	}
	return unpack(c, vol, h, data)
}
func unpack(c Config, vol volume, h header, data [5][]byte) (*version, error) {
	names := string(data[0])
	name := func(b []byte) string {
		start, n := int(le.Uint32(b)), int(le.Uint32(b[4:]))
		if start < 0 || n < 0 || start > len(names) || n > len(names)-start || n > 131072 {
			return ""
		}
		s := names[start : start+n]
		if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return ""
		}
		return s
	}
	t := &table{dirs: map[string]*directory{}, grams: map[uint16][]byte{}}
	roots := rootPaths(c, vol.Drive)
	var dirs []*directory
	for b := data[1]; len(b) > 0; b = b[44:] {
		d := &directory{Path: name(b[36:]), Attr: le.Uint32(b[32:])}
		copy(d.ID[:], b)
		copy(d.Parent[:], b[16:])
		if d.ID == (id{}) || !under(d.Path, roots) || filepath.Clean(d.Path) != d.Path || t.dirs[d.Path] != nil {
			return nil, ErrInvalid
		}
		t.dirs[d.Path] = d
		dirs = append(dirs, d)
	}
	for _, d := range dirs {
		if d.Parent == (id{}) {
			if !contains(roots, d.Path) {
				return nil, ErrInvalid
			}
		} else if p := t.dirs[filepath.Dir(d.Path)]; p == nil || p.ID != d.Parent || p == d {
			return nil, ErrInvalid
		}
	}
	records := make([]record, h.Parts[2].Count)
	if e := binary.Read(bytes.NewReader(data[2]), le, records); e != nil {
		return nil, e
	}
	t.rows = make([]link, 0, h.Parts[3].Count)
	for b := data[3]; len(b) > 0; b = b[16:] {
		d, r := int(le.Uint32(b)), int(le.Uint32(b[4:]))
		s := name(b[8:])
		if d >= len(dirs) || r >= len(records) || records[r].ID == (id{}) || s == "" || s == "." || s == ".." || strings.ContainsAny(s, `\/:`) {
			return nil, ErrInvalid
		}
		t.rows = append(t.rows, link{dirs[d], s, strings.ToLower(s), &records[r]})
	}
	for b := data[4]; len(b) > 0; {
		if len(b) < 6 {
			return nil, ErrInvalid
		}
		g, n := le.Uint16(b), int(le.Uint32(b[2:]))
		b = b[6:]
		if n == 0 || n > len(b) || t.grams[g] != nil {
			return nil, ErrInvalid
		}
		t.grams[g] = b[:n:n]
		var pos uint64
		for p := b[:n]; len(p) > 0; {
			diff, k := binary.Uvarint(p)
			if k <= 0 || diff == 0 || diff > uint64(len(t.rows))-pos {
				return nil, ErrInvalid
			}
			pos += diff
			p = p[k:]
		}
		b = b[n:]
	}
	if len(t.grams) != int(h.Parts[4].Count) {
		return nil, errors.New("invalid gram count")
	}
	v := &version{vol: vol, base: t, gaps: map[string]string{}, status: Status{GUID: vol.GUID, Drive: vol.Drive, Serial: vol.Serial, Filesystem: vol.FS, Mode: "directory", State: "building", Generation: h.Generation, JournalID: h.Journal, NextUSN: h.Next, Files: len(records), Paths: len(t.rows), Directories: len(dirs), Restored: true}}
	v.initCounts()
	return v, nil
}
