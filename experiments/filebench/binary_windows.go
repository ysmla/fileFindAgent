package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var kernel = syscall.NewLazyDLL("kernel32.dll")
var counter = kernel.NewProc("QueryPerformanceCounter")
var frequency = readClock(kernel.NewProc("QueryPerformanceFrequency"))

func readClock(proc *syscall.LazyProc) int64 {
	var ticks int64
	if ok, _, err := proc.Call(uintptr(unsafe.Pointer(&ticks))); ok == 0 {
		panic(err)
	}
	return ticks
}

type postings [65536][]byte

func gram(s string, i int) uint16 { return uint16(s[i])<<8 | uint16(s[i+1]) }
func invert(rows []entry) *postings {
	p := new(postings)
	var last [65536]uint32
	for i, e := range rows {
		id := uint32(i + 1)
		for j := 1; j < len(e.name); j++ {
			g := gram(e.name, j-1)
			if last[g] != id {
				p[g] = binary.AppendUvarint(p[g], uint64(id-last[g]))
				last[g] = id
			}
		}
	}
	return p
}

type query struct {
	term   string
	cutoff int64
}

func (q query) match(e *entry) bool {
	if q.cutoff != 0 {
		return e.size >= 10240 && e.modified >= q.cutoff && strings.HasSuffix(e.name, q.term)
	}
	return strings.Contains(e.name, q.term)
}

// Use the shortest encoded list, then verify the full substring.
func (q query) search(rows []entry, p *postings, ids *[]int) int {
	hits := 0
	if p == nil || len(q.term) < 2 {
		for i := range rows {
			if q.match(&rows[i]) {
				hits++
				if ids != nil {
					*ids = append(*ids, i)
				}
			}
		}
		return hits
	}
	b := p[gram(q.term, 0)]
	for j := 1; j+1 < len(q.term); j++ {
		if v := p[gram(q.term, j)]; len(v) < len(b) {
			b = v
		}
	}
	id := -1
	for len(b) > 0 {
		delta, n := binary.Uvarint(b)
		if n <= 0 || delta == 0 {
			panic("invalid posting")
		}
		b = b[n:]
		id += int(delta)
		if q.match(&rows[id]) {
			hits++
			if ids != nil {
				*ids = append(*ids, id)
			}
		}
	}
	return hits
}

// Private, temporary snapshot. Only decode bytes produced in this run.
func encode(rows []entry, p *postings) []byte {
	buf := append([]byte{}, "FFB1"...)
	put := func(v int) { buf = binary.AppendUvarint(buf, uint64(v)) }
	str := func(s string) { put(len(s)); buf = append(buf, s...) }
	ids := map[*dir]int{nil: 0}
	var dirs []*dir
	var add func(*dir)
	add = func(d *dir) {
		if _, ok := ids[d]; ok {
			return
		}
		add(d.parent)
		dirs = append(dirs, d)
		ids[d] = len(dirs)
	}
	for _, e := range rows {
		add(e.parent)
	}
	put(len(dirs))
	for _, d := range dirs {
		put(ids[d.parent])
		str(d.name)
	}
	put(len(rows))
	for _, e := range rows {
		put(ids[e.parent])
		str(e.name)
		buf = binary.AppendVarint(buf, e.size)
		buf = binary.AppendVarint(buf, e.modified)
	}
	for _, b := range p {
		put(len(b))
		buf = append(buf, b...)
	}
	return buf
}
func decode(buf []byte) ([]entry, *postings) {
	if !bytes.HasPrefix(buf, []byte("FFB1")) {
		panic("bad snapshot")
	}
	buf = buf[4:]
	get := func() int {
		v, n := binary.Uvarint(buf)
		if n <= 0 {
			panic("bad length")
		}
		buf = buf[n:]
		return int(v)
	}
	number := func() int64 {
		v, n := binary.Varint(buf)
		if n <= 0 {
			panic("bad number")
		}
		buf = buf[n:]
		return v
	}
	str := func() string { n := get(); s := string(buf[:n]); buf = buf[n:]; return s }
	dirs := make([]*dir, get()+1)
	for i := 1; i < len(dirs); i++ {
		parent := dirs[get()]
		dirs[i] = &dir{str(), parent}
	}
	rows := make([]entry, get())
	for i := range rows {
		parent := dirs[get()]
		rows[i] = entry{str(), parent, number(), number()}
	}
	p := new(postings)
	for i := range p {
		n := get()
		p[i] = bytes.Clone(buf[:n])
		buf = buf[n:]
	}
	if len(buf) != 0 {
		panic("trailing bytes")
	}
	return rows, p
}
func must(err error) {
	if err != nil {
		panic(err)
	}
}
func benchmark(rows []entry, rounds int, fast bool, base int64) {
	t := time.Now()
	p := invert(rows)
	elapsed := time.Since(t)
	fmt.Printf("inversion=%v heapWithPostings=%.2f MiB\n", elapsed, float64(heap()-base)/(1<<20))
	f, err := os.CreateTemp("", "filebench-*.bin")
	must(err)
	defer func() { must(os.Remove(f.Name())) }()
	defer f.Close()
	t = time.Now()
	data := encode(rows, p)
	_, err = f.Write(data)
	must(err)
	must(f.Sync())
	must(f.Close())
	fmt.Printf("encode+write+sync=%v binary=%.2f MiB\n", time.Since(t), float64(len(data))/(1<<20))
	rows = nil
	p = nil
	runtime.GC()
	t = time.Now()
	raw, err := os.ReadFile(f.Name())
	must(err)
	rows, p = decode(raw)
	load := time.Since(t)
	if !bytes.Equal(data, raw) || !bytes.Equal(data, encode(rows, p)) {
		panic("round trip mismatch")
	}
	fmt.Printf("read+decode=%v restoredHeap=%.2f MiB roundtrip=OK\n", load, float64(heap()-base)/(1<<20))
	qs := []query{{"report", 0}, {"论文", 0}, {"文", 0}, {"config", 0}, {".go", 0}, {".", 0}}
	if !fast {
		qs = append(qs, query{".pdf", time.Now().AddDate(0, -6, 0).Unix()})
	}
	for _, q := range qs {
		var a, b []int
		q.search(rows, nil, &a)
		q.search(rows, p, &b)
		if !slices.Equal(a, b) {
			panic("different result IDs")
		}
		measure := func(idx *postings) time.Duration {
			times := make([]time.Duration, rounds)
			for i := range times {
				start := readClock(counter)
				hits := q.search(rows, idx, nil)
				times[i] = time.Duration((readClock(counter) - start) * 1e9 / frequency)
				if hits != len(a) {
					panic("count mismatch")
				}
			}
			sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
			return times[(rounds*95-1)/100]
		}
		fmt.Printf("term=%s hits=%d IDs=OK linearP95=%v indexP95=%v\n", q.term, len(a), measure(nil), measure(p))
	}
	runtime.KeepAlive(rows)
	runtime.KeepAlive(p)
}
