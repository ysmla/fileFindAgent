package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"
	"unsafe"
)

func runAdmin() {
	exe, err := os.Executable()
	must(err)
	base := filepath.Dir(exe)
	log, err := os.CreateTemp(base, "ntfs-*.log")
	must(err)
	defer log.Close()
	defer func() {
		if v := recover(); v != nil {
			fmt.Fprintln(log, "ERROR:", v)
			panic(v)
		}
	}()
	tok, err := syscall.OpenCurrentProcessToken()
	must(err)
	defer tok.Close()
	var elevated uint32
	var n uint32
	must(syscall.GetTokenInformation(tok, syscall.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &n))
	fmt.Fprintln(log, "elevated", elevated)
	if elevated == 0 {
		panic("requires elevation")
	}
	for _, root := range []string{"D:\\", "C:\\"} {
		for i := 1; i <= 3; i++ {
			runtime.GC()
			var x index
			start := time.Now()
			err := x.mft(root)
			fmt.Fprintf(log, "%s pass=%d elapsed=%v files=%d dirs=%d skipped=%d err=%v\n", root, i, time.Since(start), x.count, x.dirs, x.skipped, err)
			if err != nil {
				break
			}
		}
	}
	runtime.GC()
	journalBench(log, base)
	fmt.Fprintln(log, "complete")
}

func dirID(path string) uint64 {
	id, err := directoryID(path)
	must(err)
	return id
}
func directoryID(path string) (uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var info syscall.ByHandleFileInformation
	err = syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info)
	return uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow), err
}

type location struct {
	parent uint64
	name   string
}
type journal struct {
	h              syscall.Handle
	input          [40]byte
	out            []byte
	left, right    uint64
	files          map[location]uint64
	records, reads int
}

func (j *journal) read() {
	var n uint32
	must(syscall.DeviceIoControl(j.h, 0x900bb, &j.input[0], 40, &j.out[0], uint32(len(j.out)), &n, nil))
	j.reads++
	if n < 8 {
		panic("short USN cursor")
	}
	copy(j.input[:8], j.out[:8])
	for b := j.out[8:n]; len(b) > 0; {
		if len(b) < 60 || le.Uint16(b[4:]) != 2 {
			panic("invalid USN version")
		}
		length, off, size := int(le.Uint32(b)), int(le.Uint16(b[58:])), int(le.Uint16(b[56:]))
		if length > len(b) || off < 60 || size%2 != 0 || off+size > length {
			panic("invalid USN size")
		}
		r := b[:length]
		b = b[length:]
		parent := le.Uint64(r[16:])
		if parent != j.left && parent != j.right {
			continue
		}
		u := make([]uint16, size/2)
		for i := range u {
			u[i] = le.Uint16(r[off+2*i:])
		}
		key := location{parent, syscall.UTF16ToString(u)}
		reason := le.Uint32(r[40:])
		j.records++
		if reason&(0x200|0x1000) != 0 {
			delete(j.files, key)
		} else if reason&(0x100|0x2000) != 0 {
			j.files[key] = le.Uint64(r[8:])
		}
	}
}

func journalBench(log *os.File, base string) {
	root, err := os.MkdirTemp(base, "usn-sample-")
	must(err)
	defer func() {
		if err := os.Remove(root); err != nil {
			fmt.Fprintln(log, "cleanup failed", err)
		}
	}()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	must(os.Mkdir(a, 0700))
	must(os.Mkdir(b, 0700))
	defer os.Remove(a)
	defer os.Remove(b)
	defer func() {
		for _, d := range []string{a, b} {
			entries, err := os.ReadDir(d)
			if err == nil {
				for _, e := range entries {
					if e.Type().IsRegular() {
						os.Remove(filepath.Join(d, e.Name()))
					}
				}
			}
		}
	}()
	p, err := syscall.UTF16PtrFromString("\\\\.\\" + filepath.VolumeName(base))
	must(err)
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	must(err)
	defer syscall.CloseHandle(h)
	j := journal{h: h, out: make([]byte, 1<<20), left: dirID(a), right: dirID(b), files: make(map[location]uint64)}
	var info [128]byte
	var n uint32
	must(syscall.DeviceIoControl(h, 0x900f4, nil, 0, &info[0], 128, &n, nil))
	if n < 24 {
		panic("short journal data")
	}
	copy(j.input[:8], info[16:24])
	copy(j.input[32:], info[:8])
	le.PutUint32(j.input[8:], 0x3300)
	fmt.Fprintln(log, "USN", filepath.VolumeName(base), "ready")
	const count = 100
	var lat [4][]int64
	var total [4][]int64
	create := func(path string) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		must(err)
		must(f.Close())
	}
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("bench-%d", i)
		x, y, z := filepath.Join(a, name), filepath.Join(a, name+"r"), filepath.Join(b, name+"r")
		var id uint64
		for k, key := range []location{{j.left, name}, {j.left, name + "r"}, {j.right, name + "r"}, {}} {
			start := readClock(counter)
			switch k {
			case 0:
				create(x)
			case 1:
				must(os.Rename(x, y))
			case 2:
				must(os.Rename(y, z))
			case 3:
				must(os.Remove(z))
			}
			done := readClock(counter)
			for {
				j.read()
				if k == 0 {
					id = j.files[key]
				}
				if (k == 3 && len(j.files) == 0) || (k < 3 && id != 0 && len(j.files) == 1 && j.files[key] == id) {
					break
				}
				if readClock(counter)-done > frequency*3 {
					panic(fmt.Sprintf("USN timeout step=%d sample=%d records=%d", k, i, j.records))
				}
				time.Sleep(time.Millisecond)
			}
			end := readClock(counter)
			lat[k] = append(lat[k], end-done)
			total[k] = append(total[k], end-start)
		}
	}
	us := func(t int64) float64 { return float64(t) * 1e6 / float64(frequency) }
	for i, label := range []string{"create", "rename", "move", "delete"} {
		s := lat[i]
		slices.Sort(s)
		slices.Sort(total[i])
		fmt.Fprintf(log, "%s n=%d post-op-us median=%.2f p95=%.2f max=%.2f inclusive-p95-us=%.2f\n", label, count, us(s[49]), us(s[94]), us(s[99]), us(total[i][94]))
	}
	fmt.Fprintf(log, "verified=400 records=%d reads=%d\n", j.records, j.reads)
	const batch = 1000
	for i := 0; i < batch; i++ {
		create(filepath.Join(a, fmt.Sprint(i)))
	}
	for _, target := range []int{batch, 0} {
		if target == 0 {
			for i := 0; i < batch; i++ {
				must(os.Remove(filepath.Join(a, fmt.Sprint(i))))
			}
		}
		before := j.records
		start := readClock(counter)
		for len(j.files) != target {
			j.read()
			if readClock(counter)-start > 3*frequency {
				panic("batch timeout")
			}
		}
		elapsed := us(readClock(counter) - start)
		for i := 0; i < target; i++ {
			if j.files[location{j.left, fmt.Sprint(i)}] == 0 {
				panic("missing batch ID")
			}
		}
		fmt.Fprintf(log, "batch target=%d changes=%d records=%d apply-us=%.2f\n", target, batch, j.records-before, elapsed)
	}
}
