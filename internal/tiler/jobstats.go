package tiler

import (
	"fmt"
	"io"
	"sort"
	"time"
)

// A tile stage is a list of jobs spread over a fixed number of workers. When a
// few jobs are much bigger than the rest, the workers that finish early sit idle
// while the big ones run, and the stage takes as long as the slowest job. The
// records below let a run report how well the work was balanced, and which jobs
// were the long ones.

// jobRecord describes one finished job.
type jobRecord struct {
	desc     string
	start    time.Duration // since the stage began
	dur      time.Duration
	features int // features in the job's list
	pairs    int64
	tiles    int
}

func (r jobRecord) end() time.Duration { return r.start + r.dur }

// jobSummary is how a stage's work was balanced.
type jobSummary struct {
	jobs     int
	workers  int
	wall     time.Duration
	busy     float64       // fraction of worker time spent in jobs
	idle     time.Duration // total idle worker time
	fullTo   time.Duration // the last moment every worker was busy
	slowest  []jobRecord   // longest first
	rampDown time.Duration // wall - fullTo: time spent with some workers idle
}

// summarizeJobs works out how busy the workers were. wall is the stage's length.
func summarizeJobs(recs []jobRecord, workers int, wall time.Duration) jobSummary {
	s := jobSummary{jobs: len(recs), workers: workers, wall: wall}
	if len(recs) == 0 || workers <= 0 || wall <= 0 {
		return s
	}
	var busy time.Duration
	type event struct {
		at    time.Duration
		delta int
	}
	events := make([]event, 0, 2*len(recs))
	for _, r := range recs {
		busy += r.dur
		events = append(events, event{r.start, +1}, event{r.end(), -1})
	}
	s.busy = float64(busy) / (float64(workers) * float64(wall))
	s.idle = time.Duration(workers)*wall - busy

	// Sweep the start and end events to find the last moment all workers were busy.
	sort.Slice(events, func(i, j int) bool {
		if events[i].at != events[j].at {
			return events[i].at < events[j].at
		}
		return events[i].delta < events[j].delta // ends before starts at the same instant
	})
	active := 0
	for _, e := range events {
		if active >= workers && e.delta < 0 {
			s.fullTo = e.at // every worker was busy until a job ended here
		}
		active += e.delta
	}
	s.rampDown = max(0, wall-s.fullTo)

	sorted := append([]jobRecord(nil), recs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].dur > sorted[j].dur })
	s.slowest = sorted[:min(3, len(sorted))]
	return s
}

func count(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.0fK", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func secs(d time.Duration) string {
	if d >= time.Minute {
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

// report writes the summary as a few indented lines.
func (s jobSummary) report(w io.Writer) {
	if s.jobs == 0 {
		return
	}
	fmt.Fprintf(w, "    load balance: %d workers busy %.0f%% of the stage (%s of idle worker time); the last %s ran with some idle\n",
		s.workers, 100*s.busy, secs(s.idle), secs(s.rampDown))
	for i, r := range s.slowest {
		label := "slowest"
		if i > 0 {
			label = "       "
		}
		fmt.Fprintf(w, "    %s: %s took %s (from %s): %s features, %s pairs, %s tiles\n",
			label, r.desc, secs(r.dur), secs(r.start), count(int64(r.features)), count(r.pairs), count(int64(r.tiles)))
	}
}
