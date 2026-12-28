package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"strings"
	"sync"
	"syscall"
	"time"
)

type dir struct {
	name   string
	parent *dir
}
type entry struct {
	name           string
	parent         *dir
	size, modified int64
}
type index struct {
	sync.Mutex
	slots                          chan struct{}
	wg                             sync.WaitGroup
	blocks                         [][]entry
	dirs, skipped, failures, count int
}

func (x *index) walk(path string, d *dir) {
	f, err := os.Open(path)
	if err != nil {
		x.Lock()
		x.failures++
		x.Unlock()
		return
	}
	items, err := f.Readdir(-1)
	f.Close()
	var children []string
	var files []entry
	skipped := 0
	for _, info := range items {
		if info.Sys().(*syscall.Win32FileAttributeData).FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			skipped++
			continue
		}
		if info.IsDir() {
			children = append(children, info.Name())
		} else if info.Mode().IsRegular() {
			files = append(files, entry{info.Name(), d, info.Size(), info.ModTime().Unix()})
		}
	}
	x.Lock()
	x.dirs++
	x.skipped += skipped
	if err != nil {
		x.failures++
	}
	if len(files) > 0 {
		x.blocks = append(x.blocks, files)
		x.count += len(files)
	}
	x.Unlock()
	for _, name := range children {
		p := filepath.Join(path, name)
		child := &dir{name, d}
		select {
		case x.slots <- struct{}{}:
			x.wg.Add(1)
			go func() { defer x.wg.Done(); x.walk(p, child); <-x.slots }()
		default:
			x.walk(p, child)
		}
	}
}

func heap() int64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func main() {
	root := flag.String("root", "", "directory to scan")
	workers := flag.Int("workers", 6, "concurrent directory readers")
	rounds := flag.Int("rounds", 50, "timed iterations per query")
	walkOnly := flag.Bool("walk", false, "force directory enumeration")
	admin := flag.Bool("admin-bench", false, "measure MFT C/D and USN in a temporary folder next to the executable")
	flag.Parse()
	if *admin {
		runAdmin()
		return
	}
	if *root == "" || *workers < 1 || *rounds < 1 {
		flag.Usage()
		os.Exit(2)
	}
	path, err := filepath.Abs(*root)
	if err != nil {
		panic(err)
	}
	fmt.Printf("volume=%s Go=%s CPUs=%d workers=%d rounds=%d\n", filepath.VolumeName(path), runtime.Version(), runtime.NumCPU(), *workers, *rounds)

	base := heap()
	x := index{slots: make(chan struct{}, *workers-1)}
	t := time.Now()
	fast := false
	if !*walkOnly && path == filepath.VolumeName(path)+"\\" {
		if err := x.mft(path); err != nil {
			fmt.Println("MFT unavailable, falling back:", err)
			x = index{slots: make(chan struct{}, *workers-1)}
		} else {
			fast = true
		}
	}
	if !fast {
		x.walk(path, &dir{name: filepath.Base(path)})
	}
	fmt.Println("MFT names only:", fast)
	x.wg.Wait()
	scan := time.Since(t)
	fmt.Printf("scan=%v files=%d dirs=%d reparseSkipped=%d directoryErrors=%d\n", scan, x.count, x.dirs, x.skipped, x.failures)
	if x.count == 0 {
		os.Exit(1)
	}
	t = time.Now()
	rows := make([]entry, 0, x.count)
	for _, b := range x.blocks {
		for _, e := range b {
			e.name = strings.ToLower(e.name)
			rows = append(rows, e)
		}
	}
	x.blocks = nil
	build := time.Since(t)
	fmt.Printf("flatten+lowercase=%v total=%v retainedGoHeap=%.2f MiB\n", build, scan+build, float64(heap()-base)/(1<<20))
	benchmark(rows, *rounds, fast, base)
}
