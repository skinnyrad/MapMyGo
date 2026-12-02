package osm

import (
	"archive/zip"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/edsrzf/mmap-go"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/clip"
	"github.com/paulmach/orb/planar"

	"mapmygo/internal/classify"
	"mapmygo/internal/feature"
	"mapmygo/internal/progress"
)

// ReadOcean reads water polygons from a shapefile, or from a zip file that
// contains one, and adds the sea to the features for the OSM input area. Call it
// after the PBF inputs are read.
//
// Two kinds of file are understood. OSM's water polygons (and any file like
// them) hold many ordinary polygons, each a piece of sea with its islands as
// holes; each one that overlaps the input area becomes a sea feature. They have
// the coastline's full detail. Natural Earth's ocean file instead holds one
// shape: the outline of the world with every landmass as a hole. The sea inside
// the area is then the area's rectangle with the land that overlaps it cut out,
// and the area is split into zoom-6 cells so each piece stays small. That file
// is generalised for a 1:10 million map, so narrow land such as a barrier island
// is lost in it: use OSM's water polygons when the coast matters.
//
// Coordinates are read as degrees or as Web Mercator metres.
func (d *Data) ReadOcean(path string, start func(name, unit string, total int64) *progress.Stage) (int, error) {
	var shpPath string
	var cleanup func()
	var err error
	if p := d.oceanPrep[path]; p != nil {
		// PrepareOcean started the extraction while the PBF was being read.
		<-p.done
		delete(d.oceanPrep, path)
		shpPath, cleanup, err = p.shp, p.cleanup, p.err
	} else {
		shpPath, cleanup, err = locateShapefile(path, d.Dir, start)
	}
	if err != nil {
		return 0, err
	}
	defer cleanup()

	kind, ok := classify.KindIndex("water", "ocean")
	if !ok {
		return 0, fmt.Errorf("ocean kind missing from classify table")
	}

	st := start("ocean polygons: "+path, "shapes", 0)
	defer st.Finish()
	sf, err := openShapefile(shpPath)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	defer sf.close()
	st.SetTotal(int64(len(sf.offsets)))

	project := projector(sf.bbox)
	area := padBound(d.worldBox(), splitPad)

	// The shapes are decoded in parallel, in chunks. A shape outside the area is
	// rejected from its bounding box alone, without decoding its points, and the
	// chunks' results are joined in file order so the output does not depend on
	// how the work was shared.
	const chunk = 16
	type result struct {
		mem  []memFeature
		land []landRing
		err  error
	}
	results := make([]result, (len(sf.offsets)+chunk-1)/chunk)
	parallelChunks(len(sf.offsets), d.workers(), chunk, st, func(lo, hi int) {
		var r result
		for i := lo; i < hi; i++ {
			rings, err := sf.rings(i, project, area)
			if err != nil {
				r.err = fmt.Errorf("%s: %w", path, err)
				break
			}
			if len(rings) == 0 {
				continue
			}
			if isWorldOutline(rings) {
				// Natural Earth style: the first ring is the world, the rest is land.
				for _, ring := range rings[1:] {
					if intersects(ring.box, area) {
						r.land = append(r.land, ring)
					}
				}
				continue
			}
			r.mem = append(r.mem, waterPolygons(kind, rings, area)...)
		}
		results[lo/chunk] = r
	})
	var land []landRing
	direct := 0
	for _, r := range results {
		if r.err != nil {
			return 0, r.err
		}
		d.mem = append(d.mem, r.mem...)
		direct += len(r.mem)
		land = append(land, r.land...)
	}
	st.Finish()
	if len(land) == 0 {
		return direct, nil
	}
	return direct + d.addSea(kind, area, land, start), nil
}

// oceanPrep is a shapefile being extracted in the background.
type oceanPrep struct {
	done    chan struct{}
	shp     string
	cleanup func()
	err     error
}

// PrepareOcean starts extracting the shapefile in path, if it is zipped, in the
// background, so that the work overlaps with reading the PBF files. ReadOcean
// then uses the result. Call it from one goroutine only.
func (d *Data) PrepareOcean(path string) {
	if strings.HasSuffix(strings.ToLower(path), ".shp") || d.oceanPrep[path] != nil {
		return
	}
	if d.oceanPrep == nil {
		d.oceanPrep = map[string]*oceanPrep{}
	}
	p := &oceanPrep{done: make(chan struct{})}
	d.oceanPrep[path] = p
	go func() {
		defer close(p.done)
		p.shp, p.cleanup, p.err = locateShapefile(path, d.Dir, nil)
	}()
}

// shapefile is a .shp file mapped into memory, with the position of each record.
type shapefile struct {
	m       mmap.MMap
	bbox    shpBox
	offsets []int // start of each record's content
}

type shpBox struct{ minX, minY, maxX, maxY float64 }

func openShapefile(path string) (*shapefile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() // the mapping stays valid after the file is closed
	m, err := mmap.Map(f, mmap.RDONLY, 0)
	if err != nil {
		return nil, err
	}
	sf := &shapefile{m: m}
	if len(m) < 100 || binary.BigEndian.Uint32(m[0:4]) != 9994 {
		sf.close()
		return nil, fmt.Errorf("not a shapefile")
	}
	f64 := func(i int) float64 { return math.Float64frombits(binary.LittleEndian.Uint64(m[i:])) }
	sf.bbox = shpBox{f64(36), f64(44), f64(52), f64(60)}
	if sf.readIndex(path) {
		return sf, nil
	}
	// Each record is an 8-byte header (number and length in 16-bit words, big
	// endian) and its content. Walking the headers finds every record without
	// reading the content.
	for pos := 100; pos+8 <= len(m); {
		n := int(binary.BigEndian.Uint32(m[pos+4:])) * 2
		if pos+8+n > len(m) {
			break // a truncated last record
		}
		sf.offsets = append(sf.offsets, pos+8)
		pos += 8 + n
	}
	return sf, nil
}

// readIndex takes the record positions from the .shx file beside the .shp, if
// there is one that agrees with it. Each entry is 8 bytes: the record's offset
// and content length in 16-bit words, big endian.
func (sf *shapefile) readIndex(shpPath string) bool {
	idx, err := os.ReadFile(strings.TrimSuffix(shpPath, filepath.Ext(shpPath)) + ".shx")
	if err != nil || len(idx) < 100 || binary.BigEndian.Uint32(idx) != 9994 {
		return false
	}
	offsets := make([]int, 0, (len(idx)-100)/8)
	for pos := 100; pos+8 <= len(idx); pos += 8 {
		at := int(binary.BigEndian.Uint32(idx[pos:]))*2 + 8
		n := int(binary.BigEndian.Uint32(idx[pos+4:])) * 2
		if at < 108 || at+n > len(sf.m) {
			return false
		}
		offsets = append(offsets, at)
	}
	sf.offsets = offsets
	return true
}

func (sf *shapefile) close() error { return sf.m.Unmap() }

// Shape types that begin with the polygon layout: Polygon, PolygonZ, PolygonM.
// The extra Z and M values that follow the points are not used.
func isPolygonType(t uint32) bool { return t == 5 || t == 15 || t == 25 }

// rings returns the rings of record i in world coordinates, or nil when it is
// not a polygon or its bounds miss the area. Outer rings are clockwise in the
// file, which is positive here (see signedArea).
func (sf *shapefile) rings(i int, project func(x, y float64) orb.Point, area orb.Bound) ([]landRing, error) {
	end := len(sf.m)
	if i+1 < len(sf.offsets) {
		end = sf.offsets[i+1] - 8
	}
	return recordRings(sf.m[sf.offsets[i]:end], i, project, area)
}

// recordRings is rings for one record's content, which is record number i+1.
func recordRings(rec []byte, i int, project func(x, y float64) orb.Point, area orb.Bound) ([]landRing, error) {
	if len(rec) < 44 || !isPolygonType(binary.LittleEndian.Uint32(rec)) {
		return nil, nil
	}
	f64 := func(i int) float64 { return math.Float64frombits(binary.LittleEndian.Uint64(rec[i:])) }
	if !intersects(shapeBound(shpBox{f64(4), f64(12), f64(20), f64(28)}, project), area) {
		return nil, nil
	}
	nParts := int(binary.LittleEndian.Uint32(rec[36:]))
	nPoints := int(binary.LittleEndian.Uint32(rec[40:]))
	pointsAt := 44 + 4*nParts
	if nParts < 0 || nPoints < 0 || pointsAt+16*nPoints > len(rec) {
		return nil, fmt.Errorf("record %d is damaged", i+1)
	}
	var out []landRing
	for p := 0; p < nParts; p++ {
		from := int(binary.LittleEndian.Uint32(rec[44+4*p:]))
		to := nPoints
		if p+1 < nParts {
			to = int(binary.LittleEndian.Uint32(rec[44+4*(p+1):]))
		}
		if from < 0 || to > nPoints || from > to {
			return nil, fmt.Errorf("record %d is damaged", i+1)
		}
		if to-from < 4 {
			continue
		}
		ring := make([]orb.Point, 0, to-from)
		for k := from; k < to; k++ {
			at := pointsAt + 16*k
			ring = append(ring, project(f64(at), f64(at+8)))
		}
		out = append(out, landRing{pts: ring, box: orb.Ring(ring).Bound()})
	}
	return out, nil
}

// shapeBound converts a shapefile box to a world-coordinate bound.
func shapeBound(b shpBox, project func(x, y float64) orb.Point) orb.Bound {
	a, c := project(b.minX, b.minY), project(b.maxX, b.maxY)
	return orb.Bound{
		Min: orb.Point{math.Min(a[0], c[0]), math.Min(a[1], c[1])},
		Max: orb.Point{math.Max(a[0], c[0]), math.Max(a[1], c[1])},
	}
}

// isWorldOutline reports whether a shape is a world outline with land cut out:
// one outer ring that spans most of the world, and holes.
func isWorldOutline(rings []landRing) bool {
	if len(rings) < 2 || signedArea(rings[0].pts) <= 0 {
		return false
	}
	b := rings[0].box
	return b.Max[0]-b.Min[0] > 0.9 && b.Max[1]-b.Min[1] > 0.5
}

// waterPolygons returns each outer ring that overlaps area as a sea polygon,
// with the holes of the shape that lie inside it as islands.
func waterPolygons(kind uint8, rings []landRing, area orb.Bound) []memFeature {
	var out []memFeature
	for _, outer := range rings {
		if signedArea(outer.pts) <= 0 || !intersects(outer.box, area) {
			continue
		}
		poly := orb.Polygon{orb.Ring(outer.pts)}
		for _, h := range rings {
			if signedArea(h.pts) > 0 || !intersects(h.box, outer.box) || !planar.RingContains(orb.Ring(outer.pts), h.pts[0]) {
				continue
			}
			poly = append(poly, orb.Ring(h.pts))
		}
		b := outer.box
		box := [4]float32{float32(b.Min[0]), float32(b.Min[1]), float32(b.Max[0]), float32(b.Max[1])}
		out = append(out, memFeature{Kind: kind, Box: box, Geom: poly})
	}
	return out
}

// addWaterPolygons adds the polygons of waterPolygons and returns how many.
func (d *Data) addWaterPolygons(kind uint8, rings []landRing, area orb.Bound) int {
	m := waterPolygons(kind, rings, area)
	d.mem = append(d.mem, m...)
	return len(m)
}

// landRing is one land ring from the water-polygon file, with its bounds.
type landRing struct {
	pts []orb.Point
	box orb.Bound
}

// addSea adds one sea feature per zoom-6 cell that overlaps area and is not
// entirely land. It returns the number of features added. Each cell is cut
// independently, so the cells are shared among the workers.
func (d *Data) addSea(kind uint8, area orb.Bound, land []landRing, start func(name, unit string, total int64) *progress.Stage) int {
	const side = 1 << bucketZoom
	x0, x1 := int(math.Floor(area.Min[0]*side)), int(math.Floor(area.Max[0]*side))
	y0, y1 := int(math.Floor(area.Min[1]*side)), int(math.Floor(area.Max[1]*side))
	var cells []orb.Bound
	for bx := max(x0, 0); bx <= min(x1, side-1); bx++ {
		for by := max(y0, 0); by <= min(y1, side-1); by++ {
			cell := orb.Bound{
				Min: orb.Point{float64(bx)/side - splitPad, float64(by)/side - splitPad},
				Max: orb.Point{float64(bx+1)/side + splitPad, float64(by+1)/side + splitPad},
			}
			if intersects(cell, area) {
				cells = append(cells, cell)
			}
		}
	}
	st := start("ocean: cutting the sea into cells", "cells", int64(len(cells)))
	defer st.Finish()
	seas := make([]orb.Polygon, len(cells))
	parallelChunks(len(cells), d.workers(), 1, st, func(lo, hi int) {
		if sea, ok := seaInCell(cells[lo], land); ok {
			seas[lo] = sea
		}
	})
	added := 0
	for i, sea := range seas {
		if sea == nil {
			continue
		}
		cell := cells[i]
		box := [4]float32{float32(cell.Min[0]), float32(cell.Min[1]), float32(cell.Max[0]), float32(cell.Max[1])}
		d.mem = append(d.mem, memFeature{Kind: kind, Box: box, Geom: sea})
		added++
	}
	return added
}

// seaInCell returns the sea within a cell: the cell rectangle with the land
// that overlaps it cut out. ok is false when the cell is entirely land.
func seaInCell(cell orb.Bound, land []landRing) (orb.Polygon, bool) {
	rect := orb.Ring{
		{cell.Min[0], cell.Min[1]}, {cell.Max[0], cell.Min[1]},
		{cell.Max[0], cell.Max[1]}, {cell.Min[0], cell.Max[1]}, {cell.Min[0], cell.Min[1]},
	}
	cellArea := planar.Area(orb.Polygon{rect})
	poly := orb.Polygon{rect}
	for _, l := range land {
		if !intersects(l.box, cell) {
			continue
		}
		// orb's clip reuses its input as scratch space, so clip a copy and keep
		// the stored land ring intact for the other cells that need it.
		hole := clip.Ring(cell, append(orb.Ring(nil), l.pts...))
		if len(hole) < 4 {
			continue
		}
		if planar.Area(orb.Polygon{hole}) >= cellArea*0.999999 {
			return nil, false
		}
		poly = append(poly, hole)
	}
	return poly, true
}

func padBound(b orb.Bound, pad float64) orb.Bound {
	return orb.Bound{Min: orb.Point{b.Min[0] - pad, b.Min[1] - pad}, Max: orb.Point{b.Max[0] + pad, b.Max[1] + pad}}
}

func intersects(a, b orb.Bound) bool {
	return a.Min[0] <= b.Max[0] && a.Max[0] >= b.Min[0] && a.Min[1] <= b.Max[1] && a.Max[1] >= b.Min[1]
}

// worldBox returns the bounds of the PBF input in world coordinates, or an
// unbounded box when no PBF input was read.
func (d *Data) worldBox() orb.Bound {
	deg := d.Bounds
	switch {
	case d.hasBox:
	case d.hasOceanArea:
		deg = d.oceanArea
	default:
		return orb.Bound{Min: orb.Point{-1, -1}, Max: orb.Point{2, 2}}
	}
	a := feature.LonLatToWorld(deg[0], deg[3])
	b := feature.LonLatToWorld(deg[2], deg[1])
	return orb.Bound{Min: orb.Point{min(a[0], b[0]), min(a[1], b[1])}, Max: orb.Point{max(a[0], b[0]), max(a[1], b[1])}}
}

// bucketZoom is the zoom level at which large polygons are split (see tiler).
const bucketZoom = 6

// splitPad overlaps neighbouring pieces slightly so that no hairline seam shows
// where two pieces meet.
const splitPad = 1e-5

// projector returns the function that maps shapefile coordinates to world
// coordinates. Files in longitude and latitude (such as Natural Earth) have
// coordinates within [-180, 180] x [-90, 90]; anything else is taken to be
// Web Mercator metres (EPSG:3857, as in OSM's water polygons).
func projector(b shpBox) func(x, y float64) orb.Point {
	if b.minX >= -180.5 && b.maxX <= 180.5 && b.minY >= -90.5 && b.maxY <= 90.5 {
		return func(x, y float64) orb.Point { return feature.LonLatToWorld(x, y) }
	}
	return feature.MercatorToWorld
}

func signedArea(r []orb.Point) float64 {
	var a float64
	for i := 0; i+1 < len(r); i++ {
		a += r[i][0]*r[i+1][1] - r[i+1][0]*r[i][1]
	}
	return a / 2
}

// locateShapefile returns the path of a .shp file, extracting it from a zip
// when needed. The returned cleanup removes any temporary files.
func locateShapefile(path, parent string, start func(name, unit string, total int64) *progress.Stage) (string, func(), error) {
	if strings.HasSuffix(strings.ToLower(path), ".shp") {
		return path, func() {}, nil
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", nil, err
	}
	defer zr.Close()

	dir, err := os.MkdirTemp(parent, "mmg-ocean-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }

	for _, f := range zr.File {
		if !strings.EqualFold(filepath.Ext(f.Name), ".shp") {
			continue
		}
		out := filepath.Join(dir, filepath.Base(f.Name))
		// The index file is small and saves a walk over the whole .shp file.
		stem := strings.TrimSuffix(f.Name, filepath.Ext(f.Name))
		for _, x := range zr.File {
			if strings.EqualFold(x.Name, stem+".shx") || strings.EqualFold(x.Name, stem+".SHX") {
				extractZipFile(x, strings.TrimSuffix(out, filepath.Ext(out))+".shx", nil)
				break
			}
		}
		if err := extractZipFile(f, out, start); err != nil {
			cleanup()
			return "", nil, err
		}
		return out, cleanup, nil
	}
	cleanup()
	return "", nil, fmt.Errorf("%s: no .shp file inside the zip", path)
}

func extractZipFile(f *zip.File, dst string, start func(name, unit string, total int64) *progress.Stage) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if start == nil {
		_, err = io.Copy(out, rc)
		return err
	}
	st := start("extracting "+f.Name, "bytes", int64(f.UncompressedSize64))
	defer st.Finish()
	_, err = io.Copy(out, &progress.Reader{R: rc, Stage: st})
	return err
}
