package create

import (
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"

	"mapmygo/internal/config"
	"mapmygo/internal/feature"
	"mapmygo/internal/inputs"
	"mapmygo/internal/osm"
	"mapmygo/internal/progress"
	"mapmygo/internal/tiler"
)

// Job describes the shared part of create and add: read PBF files and ocean
// polygons, and generate tiles from them. What happens to the tiles is up to the
// caller, through Begin, the emit function given to Process, and Finish.
type Job struct {
	Inputs []string // PBF files and ocean polygon files, detected by content
	Config config.Config

	// TempPrefix names the temporary directory ("mmg-create-", "mmg-add-").
	TempPrefix         string
	KeepTemp           bool
	IgnoreStorageLimit bool

	// OceanArea, in degrees (west, south, east, north), limits ocean polygons when
	// no PBF file is given. Without it they cover the whole world.
	OceanArea *[4]float64

	// Region, in degrees (west, south, east, north), limits the tiles above
	// RegionZoom to those that touch it (see tiler.Options.Region).
	Region     *[4]float64
	RegionZoom int

	// Begin is called once the data is read, just before tiles are generated. After
	// it returns, OnAbort is called if the run ends before Finish succeeds.
	Begin func(Result) error
	// OnAbort cleans up after a run that ended, by error or interrupt, between
	// Begin and a successful Finish.
	OnAbort func()
	// Finish is called after the last tile was emitted, while the interrupt
	// handler is still in place.
	Finish func(Result) error
}

// Result describes what was read.
type Result struct {
	Bounds    [4]float64 // of the PBF input, in degrees
	HasBounds bool
	Oceans    int // ocean polygon files read

	// Enabled and MinZoom are the per-kind settings in force, indexed like
	// classify.Kinds.
	Enabled []bool
	MinZoom []int
}

// Process runs the pipeline and calls emit, from one goroutine, for every tile.
func Process(job Job, emit func(tiler.Tile) error) error {
	cfg := job.Config
	workers := cfg.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
	}

	// The memory limit is a soft target: the garbage collector works harder as
	// the heap nears it. Node and reference data live in memory-mapped files, so
	// they are paged by the operating system rather than held in the heap.
	limit := cfg.MemoryLimitGB
	if limit <= 0 {
		limit = config.Default().MemoryLimitGB
	}
	debug.SetMemoryLimit(int64(limit) << 30)

	var pbfs, oceans []string
	for _, p := range job.Inputs {
		k, err := inputs.Detect(p)
		if err != nil {
			return err
		}
		switch k {
		case inputs.PBF:
			pbfs = append(pbfs, p)
		case inputs.Shapefile:
			oceans = append(oceans, p)
		default:
			return fmt.Errorf("%s: %s is not a valid input", p, k)
		}
	}
	if len(pbfs) == 0 && len(oceans) == 0 {
		return fmt.Errorf("no inputs given")
	}

	parent, err := planDisk(cfg, pbfs, job.IgnoreStorageLimit)
	if err != nil {
		return err
	}

	// Whatever way the run ends (success, error, panic on this goroutine, Ctrl-C,
	// terminal closed, SIGTERM), the temporary files are removed, and so is what
	// the caller asked to be cleaned up. Only a kill -9 or a power cut can leave them.
	begun, finished := false, false
	var mu sync.Mutex
	var once sync.Once
	var tempDir string
	abort := func() {
		once.Do(func() {
			if tempDir != "" {
				if job.KeepTemp {
					fmt.Fprintf(os.Stderr, "leaving temporary files in %s\n", tempDir)
				} else {
					removeAll(tempDir)
				}
			}
			mu.Lock()
			needed := begun && !finished
			mu.Unlock()
			if needed && job.OnAbort != nil {
				job.OnAbort()
			}
		})
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(interrupts)
	prefix := job.TempPrefix
	if prefix == "" {
		prefix = "mmg-create-"
	}
	tempDir, err = os.MkdirTemp(parent, prefix)
	if err != nil {
		return err
	}
	defer abort()
	go func() {
		if sig, ok := <-interrupts; ok {
			fmt.Fprintf(os.Stderr, "\ninterrupted (%v), cleaning up\n", sig)
			abort()
			code := 130
			if s, ok := sig.(syscall.Signal); ok {
				code = 128 + int(s)
			}
			os.Exit(code)
		}
	}()
	fmt.Fprintf(os.Stderr, "temporary files: %s\nmemory limit: %d GB, workers: %d\n", tempDir, limit, workers)

	data, err := osm.NewData(tempDir, workers)
	if err != nil {
		return err
	}
	data.SetMemoryBudget(int64(limit) << 30)
	defer data.Close()
	if job.OceanArea != nil {
		data.SetOceanArea(*job.OceanArea)
	}

	// Unzipping the ocean polygons is serial and I/O-bound, so it runs alongside
	// the PBF reads instead of after them.
	for _, p := range oceans {
		data.PrepareOcean(p)
	}

	// Every input's nodes are read before any input's ways, so a way can use
	// nodes from a neighbouring file.
	for _, pass := range []struct {
		name string
		fn   func(*osm.Data, string, *progress.Stage) error
	}{
		{"pass 1 of 3: relations", (*osm.Data).ReadRelations},
		{"pass 2 of 3: nodes", (*osm.Data).ReadNodes},
		{"pass 3 of 3: ways", (*osm.Data).ReadWays},
	} {
		for _, p := range pbfs {
			if err := readPass(data, p, pass.name, pass.fn); err != nil {
				return err
			}
		}
	}
	st := progress.Start("finishing reads", "items", 0)
	if err := data.Finalize(); err != nil {
		st.Finish()
		return err
	}
	st.Finish()
	// Node ids become positions here, either by sweeping the node files or, when
	// they were looked up while reading, by checking the result. The node files
	// are not needed after that, so their disk space is returned before the tiles
	// are written.
	if err := data.Resolve(progress.Start); err != nil {
		return err
	}
	if err := data.ReleaseNodes(); err != nil {
		return err
	}
	// Drawing reads each way's references from wherever they are in the file. When
	// the file is too big for memory, put them in location order first.
	if err := data.Reorder(progress.Start); err != nil {
		return err
	}

	for _, p := range oceans {
		n, err := data.ReadOcean(p, progress.Start)
		fmt.Fprintf(os.Stderr, "    %d polygons overlap the input area\n", n)
		if err != nil {
			return err
		}
	}

	st = progress.Start("assembling multipolygons", "relations", int64(data.RelationCount()))
	if err := data.BuildRelations(st); err != nil {
		st.Finish()
		return err
	}
	st.Finish()

	enabled, minZoom, floor, area := kindOptions(cfg)
	res := Result{Bounds: data.Bounds, HasBounds: data.HasBounds(), Oceans: len(oceans), Enabled: enabled, MinZoom: minZoom}
	if job.Begin != nil {
		mu.Lock()
		begun = true
		mu.Unlock()
		if err := job.Begin(res); err != nil {
			return err
		}
	}

	var region *[4]float64
	if r := job.Region; r != nil {
		nw, se := feature.LonLatToWorld(r[0], r[3]), feature.LonLatToWorld(r[2], r[1])
		region = &[4]float64{min(nw[0], se[0]), min(nw[1], se[1]), max(nw[0], se[0]), max(nw[1], se[1])}
	}
	_, err = tiler.Generate(data, tiler.Options{
		Region:      region,
		RegionZoom:  job.RegionZoom,
		MinZoom:     cfg.MinZoom,
		MaxZoom:     cfg.MaxZoom,
		Workers:     workers,
		KindEnabled: enabled,
		KindMinZoom: minZoom,
		KindFloor:   floor,
		KindArea:    area,
		StartStage: func(total int64) *progress.Stage {
			return progress.Start("writing tiles", "jobs", total)
		},
		Report: os.Stderr,
	}, emit)
	if err != nil {
		return err
	}
	if job.Finish != nil {
		if err := job.Finish(res); err != nil {
			return err
		}
	}
	mu.Lock()
	finished = true
	mu.Unlock()
	return nil
}
