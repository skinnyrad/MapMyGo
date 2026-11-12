package tiler

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/paulmach/orb"
)

func rec(desc string, start, dur float64) jobRecord {
	return jobRecord{desc: desc, start: time.Duration(start * float64(time.Second)), dur: time.Duration(dur * float64(time.Second))}
}

func TestSummarizeJobsFindsTheTail(t *testing.T) {
	// Two workers. One runs A for 10 s. The other runs B, C and D for 2 s each and
	// then has nothing left: for the last 4 seconds one worker is idle.
	recs := []jobRecord{rec("A", 0, 10), rec("B", 0, 2), rec("C", 2, 2), rec("D", 4, 2)}
	s := summarizeJobs(recs, 2, 10*time.Second)

	if got, want := s.busy, 16.0/20.0; got < want-1e-9 || got > want+1e-9 {
		t.Errorf("busy = %v, want %v", got, want)
	}
	if s.idle != 4*time.Second {
		t.Errorf("idle = %v, want 4s", s.idle)
	}
	if s.fullTo != 6*time.Second || s.rampDown != 4*time.Second {
		t.Errorf("fullTo = %v, rampDown = %v; want 6s and 4s", s.fullTo, s.rampDown)
	}
	if len(s.slowest) != 3 || s.slowest[0].desc != "A" {
		t.Errorf("slowest = %+v, want A first of 3", s.slowest)
	}
}

func TestSummarizeJobsPerfectBalance(t *testing.T) {
	// Two workers, each with two back-to-back 5 s jobs: no idle time at all.
	recs := []jobRecord{rec("a", 0, 5), rec("b", 0, 5), rec("c", 5, 5), rec("d", 5, 5)}
	s := summarizeJobs(recs, 2, 10*time.Second)
	if s.busy < 0.999 || s.idle != 0 {
		t.Errorf("busy = %v, idle = %v; want 1 and 0", s.busy, s.idle)
	}
	if s.rampDown != 0 {
		t.Errorf("rampDown = %v, want 0", s.rampDown)
	}
}

func TestSummarizeJobsFewerJobsThanWorkers(t *testing.T) {
	// Three workers but one job: the workers were never all busy.
	s := summarizeJobs([]jobRecord{rec("only", 0, 6)}, 3, 6*time.Second)
	if s.fullTo != 0 || s.rampDown != 6*time.Second {
		t.Errorf("fullTo = %v, rampDown = %v; want 0 and 6s", s.fullTo, s.rampDown)
	}
	if s.busy < 0.33 || s.busy > 0.34 {
		t.Errorf("busy = %v, want 1/3", s.busy)
	}
}

func TestSummarizeJobsEmpty(t *testing.T) {
	var buf bytes.Buffer
	summarizeJobs(nil, 4, time.Second).report(&buf)
	if buf.Len() != 0 {
		t.Errorf("an empty summary printed %q", buf.String())
	}
}

func TestGenerateReportsBalance(t *testing.T) {
	road := testFeature{kind: kindOf(t, "transportation", "primary"), geom: orb.LineString{{0.25, 0.5}, {0.75, 0.5}}}
	var buf bytes.Buffer
	run(t, []testFeature{road}, Options{MinZoom: 0, MaxZoom: 8, Workers: 2, Report: &buf}, func(Tile) error { return nil })
	out := buf.String()
	for _, want := range []string{"load balance: 2 workers busy", "slowest:", "took"} {
		if !strings.Contains(out, want) {
			t.Errorf("report is missing %q:\n%s", want, out)
		}
	}
}
