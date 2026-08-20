package main

import (
	"fmt"
	"os"
	"sync"
	"text/tabwriter"
	"time"
)

// LatencyLog prints a running console table of request outcomes.
// Paths: cache | race | single | reject

type LatencyLog struct {
	mu   sync.Mutex
	rows []latencyRow
	w    *tabwriter.Writer
}

type latencyRow struct {
	n       int
	path    string
	backend string
	ms      float64
	ok      bool
}

func NewLatencyLog() *LatencyLog {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	l := &LatencyLog{w: w}
	l.printHeader()
	return l
}

func (l *LatencyLog) printHeader() {
	fmt.Fprintln(l.w, "#\tPATH\tBACKEND\tLATENCY\tOK")
	fmt.Fprintln(l.w, "─\t────\t───────\t───────\t──")
	_ = l.w.Flush()
}

func (l *LatencyLog) Record(path, backend string, d time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	row := latencyRow{
		n:       len(l.rows) + 1,
		path:    path,
		backend: backend,
		ms:      float64(d.Microseconds()) / 1000.0,
		ok:      ok,
	}
	l.rows = append(l.rows, row)
	okStr := "yes"
	if !ok {
		okStr = "no"
	}
	fmt.Fprintf(l.w, "%d\t%s\t%s\t%.1fms\t%s\n", row.n, row.path, row.backend, row.ms, okStr)
	_ = l.w.Flush()
}

func (l *LatencyLog) Summary() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.rows) == 0 {
		return
	}
	var sum float64
	okN := 0
	byPath := map[string][]float64{}
	for _, r := range l.rows {
		if !r.ok {
			continue
		}
		okN++
		sum += r.ms
		byPath[r.path] = append(byPath[r.path], r.ms)
	}
	fmt.Fprintln(l.w, "─\t────\t───────\t───────\t──")
	avg := 0.0
	if okN > 0 {
		avg = sum / float64(okN)
	}
	fmt.Fprintf(l.w, "avg\t*\t*\t%.1fms\t%d ok / %d total\n", avg, okN, len(l.rows))
	_ = l.w.Flush()
	fmt.Println()
	for path, samples := range byPath {
		var s float64
		for _, v := range samples {
			s += v
		}
		fmt.Printf("  path %-7s  n=%d  avg=%.1fms\n", path, len(samples), s/float64(len(samples)))
	}
}
