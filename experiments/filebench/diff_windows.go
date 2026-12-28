//go:build ignore

// One-off C: coverage audit. Build explicitly with go build diff_windows.go.
// Pass "walk" as a standard user, then "compare" elevated in the same directory.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"unsafe"
)

const root = "C:\\"

var le = binary.LittleEndian

type row struct {
	ID, Parent, Name uint64
	Group            byte
}

var groups = []string{"other", "Windows", "WinSxS", "System32", "SysWOW64", "Users", "Program Files", "Program Files (x86)", "ProgramData", "System Volume Information", "$Recycle.Bin", "WindowsApps", "Installer", "DriverStore"}

func group(parent byte, name string) byte {
	for i, s := range groups[1:] {
		if strings.EqualFold(name, s) {
			return byte(i + 1)
		}
	}
	return parent
}
func hash(name string) uint64 { h := sha256.Sum256([]byte(name)); return le.Uint64(h[:]) }
func check(err error) {
	if err != nil {
		panic(err)
	}
}
func rootID() uint64 {
	f, err := os.Open(root)
	check(err)
	defer f.Close()
	var i syscall.ByHandleFileInformation
	check(syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &i))
	return uint64(i.FileIndexHigh)<<32 | uint64(i.FileIndexLow)
}
func elevated() bool {
	tok, err := syscall.OpenCurrentProcessToken()
	check(err)
	defer tok.Close()
	var e, n uint32
	check(syscall.GetTokenInformation(tok, syscall.TokenElevation, (*byte)(unsafe.Pointer(&e)), 4, &n))
	return e != 0
}
func main() {
	base, err := os.Executable()
	check(err)
	path := filepath.Join(filepath.Dir(base), "fileids.tmp")
	if len(os.Args) != 2 {
		panic("walk or compare")
	}
	if os.Args[1] == "users" && !elevated() {
		userGroups(path)
		return
	}
	if os.Args[1] == "walk" && !elevated() {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		check(err)
		w := bufio.NewWriterSize(f, 1<<20)
		dirs, files, skipped, failed := 0, 0, 0, 0
		var walk func(string, uint64, byte)
		walk = func(path string, parent uint64, g byte) {
			d, err := os.Open(path)
			var entries []os.FileInfo
			if err == nil {
				dirs++
				entries, err = d.Readdir(-1)
				d.Close()
			}
			if err != nil {
				failed++
				check(binary.Write(w, le, row{ID: parent, Group: 255}))
			}
			for _, e := range entries {
				if e.Sys().(*syscall.Win32FileAttributeData).FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
					skipped++
					continue
				}
				// Go 1.26 Windows Readdir populates these via FILE_ID_BOTH_DIR_INFO.
				v := reflect.ValueOf(e).Elem()
				id := v.FieldByName("idxhi").Uint()<<32 | v.FieldByName("idxlo").Uint()
				if id == 0 {
					panic("directory reader lacks NTFS ID")
				}
				if e.IsDir() {
					walk(filepath.Join(path, e.Name()), id, group(g, e.Name()))
				} else if e.Mode().IsRegular() {
					check(binary.Write(w, le, row{id, parent, hash(e.Name()), g}))
					files++
				}
			}
		}
		walk(root, rootID(), 0)
		check(w.Flush())
		check(f.Close())
		fmt.Printf("ordinary files=%d dirs=%d errors=%d skipped=%d\n", files, dirs, failed, skipped)
		return
	}
	if os.Args[1] != "compare" || !elevated() {
		panic("compare requires admin")
	}
	log, err := os.CreateTemp(filepath.Dir(base), "coverage-*.log")
	check(err)
	defer log.Close()
	defer func() {
		if v := recover(); v != nil {
			fmt.Fprintln(log, "ERROR", v)
			panic(v)
		}
	}()
	compare(path, log)
}

type folder struct {
	parent uint64
	name   string
	skip   bool
}
type stats struct{ Paths, ExtraPaths, WalkOnlyPaths, AliasMismatch, MFTOnly, UnderError, Disconnected, MultiLinkPaths int }

func compare(path string, log *os.File) {
	data, err := os.ReadFile(path)
	check(err)
	if len(data)%25 != 0 {
		panic("partial walk")
	}
	denied := map[uint64]bool{}
	rows := make([]row, 0, len(data)/25)
	counts := make(map[uint64]int, len(data)/25)
	for len(data) > 0 {
		r := row{le.Uint64(data), le.Uint64(data[8:]), le.Uint64(data[16:]), data[24]}
		data = data[25:]
		if r.Group == 255 {
			denied[r.ID] = true
			continue
		}
		if int(r.Group) >= len(groups) {
			panic("bad group")
		}
		rows = append(rows, r)
		counts[r.ID]++
	}
	fmt.Fprintln(log, "walk paths,unique,extras,errors", len(rows), len(counts), len(rows)-len(counts), len(denied))
	p, err := syscall.UTF16PtrFromString("\\\\.\\C:")
	check(err)
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	check(err)
	defer syscall.CloseHandle(h)
	var in [3]uint64
	in[2] = 1<<63 - 1
	out := make([]byte, 1<<20)
	dirs := map[uint64]folder{}
	files := make(map[uint64]row, len(counts))
	skipped := map[uint64]bool{}
	dup, skipDirs := 0, 0
	for {
		var n uint32
		err = syscall.DeviceIoControl(h, 0x900b3, (*byte)(unsafe.Pointer(&in[0])), 24, &out[0], uint32(len(out)), &n, nil)
		if err == syscall.ERROR_HANDLE_EOF {
			break
		}
		check(err)
		if n < 8 || le.Uint64(out) <= in[0] {
			panic("cursor")
		}
		in[0] = le.Uint64(out)
		for b := out[8:n]; len(b) > 0; {
			if len(b) < 60 || le.Uint16(b[4:]) != 2 {
				panic("bad record")
			}
			length, off, size := int(le.Uint32(b)), int(le.Uint16(b[58:])), int(le.Uint16(b[56:]))
			if length > len(b) || off < 60 || size%2 != 0 || off+size > length {
				panic("bad size")
			}
			r := b[:length]
			b = b[length:]
			u := make([]uint16, size/2)
			for i := range u {
				u[i] = le.Uint16(r[off+i*2:])
			}
			name := syscall.UTF16ToString(u)
			id, pid := le.Uint64(r[8:]), le.Uint64(r[16:])
			attr := le.Uint32(r[52:])
			skip := attr&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
			if attr&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
				dirs[id] = folder{pid, name, skip}
				if skip {
					skipDirs++
				}
			} else if skip {
				skipped[id] = true
			} else {
				if _, ok := files[id]; ok {
					dup++
				}
				files[id] = row{id, pid, hash(name), 0}
			}
		}
	}
	fmt.Fprintln(log, "MFT raw file records,duplicate IDs,skipped files,skipped dirs,dirs incl skipped", len(files)+dup+len(skipped), dup, len(skipped), skipDirs, len(dirs))
	type chain struct {
		g       byte
		blocked bool
		invalid int
	}
	memo := map[uint64]chain{rootID(): {}}
	var trace func(uint64) chain
	trace = func(id uint64) chain {
		if c, ok := memo[id]; ok {
			return c
		}
		d, ok := dirs[id]
		if !ok {
			return chain{invalid: 1}
		}
		memo[id] = chain{invalid: 3}
		c := trace(d.parent)
		if d.skip {
			c.invalid = 2
		}
		c.blocked = c.blocked || denied[id]
		c.g = group(c.g, d.name)
		memo[id] = c
		return c
	}
	var stat [256]stats
	invalid := [4]int{}
	restored := map[uint64]bool{}
	mftOnly, underErr := 0, 0
	for id, r := range files {
		c := trace(r.Parent)
		invalid[c.invalid]++
		if c.invalid != 0 {
			stat[c.g].Disconnected++
			delete(files, id)
			if counts[id] > 0 {
				restored[id] = true
			}
			continue
		}
		if counts[id] == 0 {
			mftOnly++
			stat[c.g].MFTOnly++
			if c.blocked {
				underErr++
				stat[c.g].UnderError++
			}
		}
	}
	fmt.Fprintln(log, "MFT kept,missing-parent,reparse-parent,cycle", invalid)
	matched := map[uint64]bool{}
	for _, r := range rows {
		if m, ok := files[r.ID]; ok && m.Parent == r.Parent && m.Name == r.Name {
			matched[r.ID] = true
		}
	}
	seen := map[uint64]bool{}
	walkOnly, alias, extra, links, skipOverlap, winLinks := 0, 0, 0, 0, 0, 0
	winIDs := map[uint64]bool{}
	for _, r := range rows {
		st := &stat[r.Group]
		st.Paths++
		m, ok := files[r.ID]
		if counts[r.ID] > 1 {
			st.MultiLinkPaths++
			if !seen[r.ID] {
				links++
			}
			if r.Group == 2 {
				winIDs[r.ID] = true
			}
		}
		if matched[r.ID] && (m.Parent != r.Parent || m.Name != r.Name) || !matched[r.ID] && seen[r.ID] {
			extra++
			st.ExtraPaths++
		} else if !ok {
			walkOnly++
			st.WalkOnlyPaths++
			if skipped[r.ID] {
				skipOverlap++
			}
		} else if !matched[r.ID] {
			alias++
			st.AliasMismatch++
		}
		seen[r.ID] = true
	}
	for id := range winIDs {
		winLinks += counts[id] - 1
	}
	fmt.Fprintln(log, "shared IDs,exact path hits,alias-only IDs,walk-only IDs,MFT-only IDs,under walk errors", len(counts)-walkOnly, len(matched), alias, walkOnly, mftOnly, underErr)
	fmt.Fprintln(log, "walk-only IDs in discarded chain,skipped files", len(restored), skipOverlap)
	fmt.Fprintln(log, "multi-link IDs,extra paths,extra associated with WinSxS,delta", links, extra, winLinks, len(rows)-len(files))
	for i, g := range groups {
		fmt.Fprintf(log, "%s %+v\n", g, stat[i])
	}
	if extra+walkOnly-mftOnly != len(rows)-len(files) || len(matched)+alias+walkOnly != len(counts) {
		panic("reconciliation")
	}
	fmt.Fprintln(log, "reconciled")
}

// Count extra paths within each user cache independently. Do not log custom folder names.
func userGroups(path string) {
	data, err := os.ReadFile(path)
	check(err)
	ids := map[uint64]int{}
	for len(data) > 0 {
		if data[24] == 5 {
			ids[le.Uint64(data)]++
		}
		data = data[25:]
	}
	type count struct {
		n    int
		seen map[uint64]bool
	}
	by := map[string]*count{}
	var walk func(string, string)
	walk = func(p, g string) {
		f, err := os.Open(p)
		if err != nil {
			return
		}
		list, _ := f.Readdir(-1)
		f.Close()
		for _, e := range list {
			if e.Sys().(*syscall.Win32FileAttributeData).FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
				continue
			}
			if e.IsDir() {
				next := g
				switch s := strings.ToLower(e.Name()); s {
				case "appdata", "local", "roaming", "packages", "anaconda3", "miniconda3", "miniforge3", ".conda", ".cache", ".codex", ".vscode", ".cursor", "go", "pip", "uv", "pnpm", "node_modules", "npm-cache", "yarn", "rustup", ".rustup", ".cargo", "ms-playwright", "microsoft", "google", "jetbrains", "nvidia", "go-build", "temp", "pipx", "onedrive", "windowsapps", "python", "programs", "huggingface", "electron", "scoop", "nvm", "pnpm-store", "wsl", "zotero", "claude", "docker", ".venv", "venv", "site-packages":
					if g == "users" || g == "appdata" || g == "local" || g == "roaming" || g == "programs" || g == ".cache" {
						next = s
					}
				}
				walk(filepath.Join(p, e.Name()), next)
				continue
			}
			v := reflect.ValueOf(e).Elem()
			id := v.FieldByName("idxhi").Uint()<<32 | v.FieldByName("idxlo").Uint()
			if ids[id] < 2 {
				continue
			}
			if by[g] == nil {
				by[g] = &count{seen: map[uint64]bool{}}
			}
			by[g].n++
			by[g].seen[id] = true
		}
	}
	walk("C:\\Users", "users")
	for g, c := range by {
		if c.n >= 100 {
			fmt.Printf("%s sharedPaths=%d IDs=%d withinGroupExtras=%d\n", g, c.n, len(c.seen), c.n-len(c.seen))
		}
	}
}
