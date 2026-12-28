package main

import (
	"encoding/binary"
	"errors"
	"path/filepath"
	"syscall"
	"unsafe"
)

var le = binary.LittleEndian

// Full-volume name-only mode. No file contents or journal modifications.
func (x *index) mft(root string) error {
	p, err := syscall.UTF16PtrFromString("\\\\.\\" + filepath.VolumeName(root))
	if err != nil {
		return err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	var in [3]uint64
	in[2] = 1<<63 - 1
	out := make([]byte, 1<<20)
	dirs := map[uint64]*dir{}
	lookup := func(id uint64) *dir {
		if dirs[id] == nil {
			dirs[id] = &dir{}
		}
		return dirs[id]
	}
	rootID, err := directoryID(root)
	if err != nil {
		return err
	}
	top := lookup(rootID)
	top.name = root
	for {
		var n uint32
		err = syscall.DeviceIoControl(h, 0x900b3, (*byte)(unsafe.Pointer(&in[0])), 24, &out[0], uint32(len(out)), &n, nil)
		if err == syscall.ERROR_HANDLE_EOF {
			break
		}
		if err != nil {
			return err
		}
		if n < 8 || le.Uint64(out) <= in[0] {
			return errors.New("invalid MFT cursor")
		}
		in[0] = le.Uint64(out)
		var files []entry
		for b := out[8:n]; len(b) > 0; {
			if len(b) < 60 || le.Uint16(b[4:]) != 2 {
				return errors.New("unsupported USN record")
			}
			length, off, size := int(le.Uint32(b)), int(le.Uint16(b[58:])), int(le.Uint16(b[56:]))
			if length > len(b) || off < 60 || size%2 != 0 || off+size > length {
				return errors.New("invalid USN record")
			}
			r := b[:length]
			b = b[length:]
			attr := le.Uint32(r[52:])
			if attr&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
				x.skipped++
				continue
			}
			u := make([]uint16, size/2)
			for i := range u {
				u[i] = le.Uint16(r[off+2*i:])
			}
			name := syscall.UTF16ToString(u)
			id, pid := le.Uint64(r[8:]), le.Uint64(r[16:])
			if attr&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
				d := lookup(id)
				d.name = name
				if id == rootID {
					top = d
					d.name = root
				} else {
					d.parent = lookup(pid)
				}
				x.dirs++
			} else {
				files = append(files, entry{name: name, parent: lookup(pid)})
			}
		}
		x.blocks = append(x.blocks, files)
	}
	if len(dirs) == 1 {
		return errors.New("MFT root missing")
	}
	valid := map[*dir]bool{top: true, nil: false}
	var check func(*dir) bool
	check = func(d *dir) bool {
		if v, ok := valid[d]; ok {
			return v
		}
		valid[d] = false
		valid[d] = check(d.parent)
		return valid[d]
	}
	for i, b := range x.blocks {
		keep := b[:0]
		for _, e := range b {
			if check(e.parent) {
				keep = append(keep, e)
			}
		}
		x.blocks[i] = keep
		x.count += len(keep)
	}
	return nil
}
