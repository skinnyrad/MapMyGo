// Package progress reports how far a long-running stage has got.
package progress

import (
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Interval is how often a running stage prints a status line.
var Interval = 2 * time.Second

// Stage tracks one step of work. Add counts completed units. A stage with a
// known total prints a percentage and an ETA; one without prints a count.
type Stage struct {
	name  string
	unit  string
	total atomic.Int64
	done  atomic.Int64
	start time.Time
	cpu0  time.Duration // process CPU time when the stage began
	out   io.Writer
	stop  chan struct{}
	wg    sync.WaitGroup
	once  sync.Once
}

// Start begins a stage and prints its heading. total is the number of units
// expected, or 0 when unknown.
func Start(name, unit string, total int64) *Stage {
	return startTo(os.Stderr, name, unit, total)
}

func startTo(out io.Writer, name, unit string, total int64) *Stage {
	s := &Stage{name: name, unit: unit, start: time.Now(), cpu0: CPUTime(), out: out, stop: make(chan struct{})}
	s.total.Store(total)
	if total > 0 {
		fmt.Fprintf(s.out, "==> %s (%s %s)\n", name, humanCount(total), unit)
	} else {
		fmt.Fprintf(s.out, "==> %s\n", name)
	}
	s.wg.Add(1)
	go s.report()
	return s
}

// Add records n completed units.
func (s *Stage) Add(n int64) {
	if s != nil {
		s.done.Add(n)
	}
}

// SetTotal changes the expected number of units, for a stage that only learns
// its amount of work after it has started.
func (s *Stage) SetTotal(n int64) {
	if s != nil {
		s.total.Store(n)
	}
}

// Set sets the completed units to an absolute value.
func (s *Stage) Set(n int64) {
	s.done.Store(n)
}

// Finish stops reporting and prints the final line.
func (s *Stage) Finish() {
	s.once.Do(func() {
		close(s.stop)
		s.wg.Wait()
		done := s.done.Load()
		wall := time.Since(s.start)
		elapsed := wall.Round(time.Millisecond)
		if total := s.total.Load(); total > 0 {
			done = max(done, total)
		}
		fmt.Fprintf(s.out, "    done: %s %s in %s%s\n", humanCount(done), s.unit, elapsed, Cores(CPUTime()-s.cpu0, wall))
	})
}

func (s *Stage) report() {
	defer s.wg.Done()
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.print()
		}
	}
}

func (s *Stage) print() {
	done := s.done.Load()
	elapsed := time.Since(s.start)
	rate := float64(done) / elapsed.Seconds()
	if total := s.total.Load(); total > 0 {
		pct := 100 * float64(done) / float64(total)
		eta := "?"
		if rate > 0 && done < total {
			eta = fmtDuration(time.Duration(float64(total-done) / rate * float64(time.Second)))
		}
		fmt.Fprintf(s.out, "    %5.1f%%  %s / %s %s  %s/s  elapsed %s  eta %s\n",
			pct, humanCount(done), humanCount(total), s.unit, humanCount(int64(rate)), fmtDuration(elapsed), eta)
		return
	}
	fmt.Fprintf(s.out, "    %s %s  %s/s  elapsed %s\n", humanCount(done), s.unit, humanCount(int64(rate)), fmtDuration(elapsed))
}

// humanCount formats a number with K, M, or G suffixes.
func humanCount(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.2fG", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func fmtDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h := d / time.Hour
	m := (d % time.Hour) / time.Minute
	s := (d % time.Minute) / time.Second
	if h > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// Reader wraps an io.Reader and adds every byte read to a stage.
type Reader struct {
	R     io.Reader
	Stage *Stage
}

func (r *Reader) Read(p []byte) (int, error) {
	n, err := r.R.Read(p)
	r.Stage.Add(int64(n))
	return n, err
}

// Cores formats how many processor cores were busy on average: the CPU time used
// divided by the wall time it took. It returns "" when the figure is unknown or
// the interval is too short to mean anything. A stage that should use every core
// shows a figure near the core count; one that leaves cores idle shows less.
func Cores(cpu, wall time.Duration) string {
	if cpu <= 0 || wall < 500*time.Millisecond {
		return ""
	}
	return fmt.Sprintf(" (avg %.1f cores busy)", cpu.Seconds()/wall.Seconds())
}
