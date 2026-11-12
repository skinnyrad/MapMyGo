package progress

import (
	"bytes"
	"regexp"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestCoresFormatting(t *testing.T) {
	if got := Cores(0, 5*time.Second); got != "" {
		t.Errorf("unknown cpu time gave %q", got)
	}
	if got := Cores(time.Second, 100*time.Millisecond); got != "" {
		t.Errorf("a very short stage gave %q", got)
	}
	if got := Cores(30*time.Second, 10*time.Second); got != " (avg 3.0 cores busy)" {
		t.Errorf("Cores = %q", got)
	}
}

func TestFinishReportsBusyCores(t *testing.T) {
	if CPUTime() == 0 {
		t.Skip("no CPU time on this platform")
	}
	if runtime.NumCPU() < 4 {
		t.Skip("needs at least 4 cores to tell parallel from serial")
	}
	var out bytes.Buffer
	st := startTo(&out, "spin", "things", 0)
	var wg sync.WaitGroup
	end := time.Now().Add(700 * time.Millisecond)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := 0
			for time.Now().Before(end) {
				x++
			}
			_ = x
		}()
	}
	wg.Wait()
	st.Finish()

	m := regexp.MustCompile(`avg ([0-9.]+) cores busy`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("no cores figure in %q", out.String())
	}
	cores, _ := strconv.ParseFloat(m[1], 64)
	if cores < 2.5 || cores > float64(runtime.NumCPU())+0.5 {
		t.Errorf("4 busy goroutines reported %.1f cores", cores)
	}
}
