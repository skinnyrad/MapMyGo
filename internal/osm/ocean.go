package osm

import (
	"archive/zip"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/jonas-p/go-shp"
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
func (d *Data) ReadOcean(path string, st *progress.Stage) (int, error) {
	shpPath, cleanup, err := locateShapefile(path, d.Dir)
	if err != nil {
		return 0, err
	}
	defer cleanup()

	kind, ok := classify.KindIndex("water", "ocean")
	if !ok {
		return 0, fmt.Errorf("ocean kind missing from classify table")
	}

	r, err := shp.Open(shpPath)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	defer r.Close()

	project := projector(r.BBox())
	area := padBound(d.worldBox(), splitPad)
	var land []landRing
	direct := 0
	for r.Next() {
		st.Add(1)
		_, shape := r.Shape()
		poly, ok := shape.(*shp.Polygon)
		if !ok || !intersects(shapeBound(poly.Box, project), area) {
			continue
		}
		rings := shapeRings(poly, project)
		if isWorldOutline(rings) {
			// Natural Earth style: the first ring is the world, the rest is land.
			for _, ring := range rings[1:] {
				if intersects(ring.box, area) {
					land = append(land, ring)
				}
			}
			continue
		}
		direct += d.addWaterPolygons(kind, rings, area)
	}
	if err := r.Err(); err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	if len(land) == 0 {
		return direct, nil
	}
	return direct + d.addSea(kind, area, land), nil
}

// shapeBound converts a shapefile box to a world-coordinate bound.
func shapeBound(b shp.Box, project func(x, y float64) orb.Point) orb.Bound {
	a, c := project(b.MinX, b.MinY), project(b.MaxX, b.MaxY)
	return orb.Bound{
		Min: orb.Point{math.Min(a[0], c[0]), math.Min(a[1], c[1])},
		Max: orb.Point{math.Max(a[0], c[0]), math.Max(a[1], c[1])},
	}
}

// shapeRings returns the rings of a shape in world coordinates. Outer rings are
// clockwise in the file, which is positive here (see signedArea).
func shapeRings(p *shp.Polygon, project func(x, y float64) orb.Point) []landRing {
	var out []landRing
	for i := 0; i < len(p.Parts); i++ {
		start := int(p.Parts[i])
		end := len(p.Points)
		if i+1 < len(p.Parts) {
			end = int(p.Parts[i+1])
		}
		ring := make([]orb.Point, 0, end-start)
		for _, pt := range p.Points[start:end] {
			ring = append(ring, project(pt.X, pt.Y))
		}
		if len(ring) < 4 {
			continue
		}
		out = append(out, landRing{pts: ring, box: orb.Ring(ring).Bound()})
	}
	return out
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

// addWaterPolygons adds each outer ring that overlaps area as a sea polygon,
// with the holes of the shape that lie inside it as islands. It returns the
// number added.
func (d *Data) addWaterPolygons(kind uint8, rings []landRing, area orb.Bound) int {
	added := 0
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
		d.mem = append(d.mem, memFeature{Kind: kind, Box: box, Geom: poly})
		added++
	}
	return added
}

// landRing is one land ring from the water-polygon file, with its bounds.
type landRing struct {
	pts []orb.Point
	box orb.Bound
}

// addSea adds one sea feature per zoom-6 cell that overlaps area and is not
// entirely land. It returns the number of features added.
func (d *Data) addSea(kind uint8, area orb.Bound, land []landRing) int {
	const side = 1 << bucketZoom
	x0, x1 := int(math.Floor(area.Min[0]*side)), int(math.Floor(area.Max[0]*side))
	y0, y1 := int(math.Floor(area.Min[1]*side)), int(math.Floor(area.Max[1]*side))
	added := 0
	for bx := max(x0, 0); bx <= min(x1, side-1); bx++ {
		for by := max(y0, 0); by <= min(y1, side-1); by++ {
			cell := orb.Bound{
				Min: orb.Point{float64(bx)/side - splitPad, float64(by)/side - splitPad},
				Max: orb.Point{float64(bx+1)/side + splitPad, float64(by+1)/side + splitPad},
			}
			if !intersects(cell, area) {
				continue
			}
			sea, ok := seaInCell(cell, land)
			if !ok {
				continue
			}
			box := [4]float32{float32(cell.Min[0]), float32(cell.Min[1]), float32(cell.Max[0]), float32(cell.Max[1])}
			d.mem = append(d.mem, memFeature{Kind: kind, Box: box, Geom: sea})
			added++
		}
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
	if !d.hasBox {
		return orb.Bound{Min: orb.Point{-1, -1}, Max: orb.Point{2, 2}}
	}
	a := feature.LonLatToWorld(d.Bounds[0], d.Bounds[3])
	b := feature.LonLatToWorld(d.Bounds[2], d.Bounds[1])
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
func projector(b shp.Box) func(x, y float64) orb.Point {
	if b.MinX >= -180.5 && b.MaxX <= 180.5 && b.MinY >= -90.5 && b.MaxY <= 90.5 {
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
func locateShapefile(path, parent string) (string, func(), error) {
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
		if err := extractZipFile(f, out); err != nil {
			cleanup()
			return "", nil, err
		}
		return out, cleanup, nil
	}
	cleanup()
	return "", nil, fmt.Errorf("%s: no .shp file inside the zip", path)
}

func extractZipFile(f *zip.File, dst string) error {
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
	_, err = io.Copy(out, rc)
	return err
}
