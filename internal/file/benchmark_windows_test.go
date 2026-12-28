package file

import (
	"fmt"
	w "golang.org/x/sys/windows"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// This isolates the candidate engine. It deliberately never opens user files.
func BenchmarkMillionCandidates(b *testing.B) {
	tab := &table{rows: make([]link, 1_000_000)}
	for i := range tab.rows {
		name := fmt.Sprintf("document-%07d.pdf", i)
		if i%1000 == 0 {
			name = fmt.Sprintf("Omni-研究报告-%07d.pdf", i)
		}
		tab.rows[i] = link{Name: name, Key: strings.ToLower(name)}
	}
	start := time.Now()
	tab.invert()
	elapsed := time.Since(start)
	var size int
	for _, p := range tab.grams {
		size += len(p)
	}
	terms := []string{"omni", "报告"}
	counter := kernel.NewProc("QueryPerformanceCounter")
	read := func(proc *w.LazyProc) int64 {
		var value int64
		if ok, _, e := proc.Call(uintptr(unsafe.Pointer(&value))); ok == 0 {
			b.Fatal(e)
		}
		return value
	}
	freq := read(kernel.NewProc("QueryPerformanceFrequency"))
	samples := make([]int64, 0, b.N)
	b.ResetTimer()
	for range b.N {
		ticks := read(counter)
		n := 0
		tab.candidates(terms, false, func(l link) bool {
			if match(l.Key, terms, false) > 0 {
				n++
			}
			return true
		})
		samples = append(samples, read(counter)-ticks)
		if n != 1000 {
			b.Fatal(n)
		}
	}
	b.StopTimer()
	slices.Sort(samples)
	b.ReportMetric(float64(samples[(len(samples)*95-1)/100])*1e6/float64(freq), "p95-us")
	b.ReportMetric(float64(elapsed.Milliseconds()), "invert-ms")
	b.ReportMetric(float64(size)/(1<<20), "postings-MiB")
	runtime.KeepAlive(tab)
}
