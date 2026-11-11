// Package osm reads OpenStreetMap PBF files and turns them into map features.
//
// Storage is designed for extracts too large for memory. Node coordinates are
// written to files sorted by ID and read back through memory maps. Each way
// keeps a compact record in memory, and its node references go to a file. A
// resolution step then replaces every reference with the node's position in
// the node files, so drawing a feature is a direct lookup with no searching.
//
// Each PBF is read in two passes. The first collects relations, so the ways
// that make up multipolygons are known before ways are read. The second reads
// nodes and ways.
package osm

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"

	"github.com/edsrzf/mmap-go"
	"github.com/paulmach/orb"
	"github.com/qedus/osmpbf"

	"mapmygo/internal/classify"
	"mapmygo/internal/feature"
	"mapmygo/internal/progress"
)

// NoKind marks a way that is only kept because a multipolygon uses it.
const NoKind = 255

// wayRec is the in-memory record for one way. Its node references are in the
// shared reference file, starting at RefStart.
type wayRec struct {
	ID       int64
	RefStart uint64
	Version  int32
	RefCount uint32
	Kind     uint8
	Attr     uint8
	Area     bool
	Box      [4]float32 // world coordinates: minX, minY, maxX, maxY
}

type relRec struct {
	ID      int64
	Version int32
	Kind    uint8
	Attr    uint8
	Outer   []int64
	Inner   []int64
}

// pointFeature is a point feature. It holds no pointers, so the garbage
// collector does not have to scan the many points an extract contains. Its
// name is stored in the shared nameBytes buffer.
type pointFeature struct {
	X, Y    float32
	NameOff uint32
	NameLen uint16
	Kind    uint8
	Attr    uint8
}

// memFeature is a feature held in memory: points, relations, and ocean polygons.
type memFeature struct {
	Kind, Attr uint8
	Box        [4]float32
	Geom       orb.Geometry
}

// Data collects everything read from the input files.
type Data struct {
	Dir     string // directory for temporary files
	Workers int

	nodes   nodeSet
	inputs  int
	failure error

	memberIDs []int64 // sorted, unique: ways used by a multipolygon
	rels      []relRec
	ways      []wayRec
	refs      *int64Writer // raw node references, 8 bytes each
	refMap    mmap.MMap    // the reference file, mapped read-write after Finalize
	mem       []memFeature
	points    []pointFeature
	nameBytes []byte

	// Bounds of all nodes, in degrees: minLon, minLat, maxLon, maxLat.
	Bounds [4]float64
	hasBox bool
}

// NewData returns an empty collector. Temporary files are written to dir.
func NewData(dir string, workers int) (*Data, error) {
	refs, err := newInt64Writer(tempPath(dir, "refs.bin"))
	if err != nil {
		return nil, err
	}
	return &Data{Dir: dir, Workers: workers, refs: refs}, nil
}

// WayCount returns the number of ways kept for drawing or multipolygons.
func (d *Data) WayCount() int {
	return len(d.ways)
}

// RelationCount returns the number of multipolygon relations to assemble.
func (d *Data) RelationCount() int {
	return len(d.rels)
}

// HasBounds reports whether any node was read, so Bounds is set.
func (d *Data) HasBounds() bool {
	return d.hasBox
}

// ReadRelations is the first pass over one file. It records multipolygon
// relations and the ways they use.
func (d *Data) ReadRelations(path string, st *progress.Stage) error {
	return d.readFile(path, st, func(v any) {
		rel, ok := v.(*osmpbf.Relation)
		if !ok {
			return
		}
		if t := rel.Tags["type"]; t != "multipolygon" && t != "boundary" {
			return
		}
		m, ok := classify.Classify(rel.Tags, classify.Area)
		if !ok {
			return
		}
		r := relRec{ID: rel.ID, Version: rel.Info.Version, Kind: m.Kind, Attr: m.Attr}
		for _, mem := range rel.Members {
			if mem.Type != osmpbf.WayType {
				continue
			}
			switch mem.Role {
			case "outer":
				r.Outer = append(r.Outer, mem.ID)
			case "inner":
				r.Inner = append(r.Inner, mem.ID)
			default:
				continue
			}
			d.memberIDs = append(d.memberIDs, mem.ID)
		}
		if len(r.Outer) > 0 {
			d.rels = append(d.rels, r)
		}
	})
}

// ReadElements is the second pass over one file. It writes nodes to a node
// file, records place points, and keeps the ways that are classified or used
// by a multipolygon. ReadRelations must have run on every input first.
func (d *Data) ReadElements(path string, st *progress.Stage) error {
	if !slices.IsSorted(d.memberIDs) {
		slices.Sort(d.memberIDs)
		d.memberIDs = slices.Compact(d.memberIDs)
	}
	nw, err := newNodeWriter(tempPath(d.Dir, fmt.Sprintf("nodes-%d.bin", d.inputs)))
	if err != nil {
		return err
	}
	d.inputs++

	err = d.readFile(path, st, func(v any) {
		switch e := v.(type) {
		case *osmpbf.Node:
			lat, lon := int32(math.Round(e.Lat*1e7)), int32(math.Round(e.Lon*1e7))
			if err := nw.add(e.ID, lat, lon); err != nil {
				d.fail(err)
				return
			}
			d.extendBounds(e.Lon, e.Lat)
			if len(e.Tags) > 0 {
				if m, ok := classify.Classify(e.Tags, classify.Point); ok {
					p := feature.LonLatToWorld(e.Lon, e.Lat)
					d.addPoint(m.Kind, m.Attr, p, pointName(e.Tags))
				}
			}
		case *osmpbf.Way:
			d.addWay(e)
		}
	})
	if err != nil {
		return err
	}
	nf, err := nw.close()
	if err != nil {
		return err
	}
	d.nodes.add(nf)
	return nil
}

// fail records the first error from a callback; reading stops at the next block.
func (d *Data) fail(err error) {
	if d.failure == nil {
		d.failure = err
	}
}

func (d *Data) addWay(w *osmpbf.Way) {
	_, member := slices.BinarySearch(d.memberIDs, w.ID)
	rec := wayRec{ID: w.ID, Version: w.Info.Version, Kind: NoKind}
	closed := len(w.NodeIDs) >= 4 && w.NodeIDs[0] == w.NodeIDs[len(w.NodeIDs)-1]
	if m, ok := classify.Classify(w.Tags, classify.Line); ok {
		rec.Kind, rec.Attr = m.Kind, m.Attr
	} else if closed && !member {
		if m, ok := classify.Classify(w.Tags, classify.Area); ok {
			rec.Kind, rec.Attr, rec.Area = m.Kind, m.Attr, true
		}
	}
	if rec.Kind == NoKind && !member {
		return
	}
	rec.RefStart = d.refs.n
	for _, id := range w.NodeIDs {
		if err := d.refs.add(id); err != nil {
			d.fail(err)
			return
		}
	}
	rec.RefCount = uint32(len(w.NodeIDs))
	d.ways = append(d.ways, rec)
}

// pointName returns the label for a point feature: its name, or its house
// number for address points.
func pointName(tags map[string]string) string {
	if hn := tags["addr:housenumber"]; hn != "" && tags["name"] == "" {
		return hn
	}
	return tags["name"]
}

// addPoint stores a point feature. Names longer than 65535 bytes are truncated.
func (d *Data) addPoint(kind, attr uint8, p orb.Point, name string) {
	if len(name) > 65535 {
		name = name[:65535]
	}
	pf := pointFeature{X: float32(p[0]), Y: float32(p[1]), NameOff: uint32(len(d.nameBytes)), NameLen: uint16(len(name)), Kind: kind, Attr: attr}
	d.nameBytes = append(d.nameBytes, name...)
	d.points = append(d.points, pf)
}

func pointBox(p orb.Point) [4]float32 {
	x, y := float32(p[0]), float32(p[1])
	return [4]float32{x, y, x, y}
}

func (d *Data) extendBounds(lon, lat float64) {
	if !d.hasBox {
		d.Bounds = [4]float64{lon, lat, lon, lat}
		d.hasBox = true
		return
	}
	d.Bounds[0] = min(d.Bounds[0], lon)
	d.Bounds[1] = min(d.Bounds[1], lat)
	d.Bounds[2] = max(d.Bounds[2], lon)
	d.Bounds[3] = max(d.Bounds[3], lat)
}

// readFile decodes a PBF file and calls handle for every node, way, and relation.
// Bytes read are added to st.
func (d *Data) readFile(path string, st *progress.Stage, handle func(any)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	dec := osmpbf.NewDecoder(&progress.Reader{R: f, Stage: st})
	workers := d.Workers
	if workers <= 0 {
		workers = 1
	}
	if err := dec.Start(workers); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for {
		v, err := dec.Decode()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		handle(v)
		if d.failure != nil {
			return d.failure
		}
	}
	return nil
}

// Finalize closes the raw reference file and removes duplicate ways and
// relations across inputs, keeping the highest version of each.
func (d *Data) Finalize() error {
	if err := d.refs.close(); err != nil {
		return err
	}
	if err := d.mapRefs(); err != nil {
		return err
	}
	d.ways = dedupeWays(d.ways)
	d.rels = dedupeRels(d.rels)
	return nil
}

func dedupeWays(ws []wayRec) []wayRec {
	if isStrictlySorted(len(ws), func(i int) int64 { return ws[i].ID }) {
		return ws
	}
	slices.SortStableFunc(ws, func(a, b wayRec) int {
		if c := cmp.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return cmp.Compare(b.Version, a.Version)
	})
	out := ws[:0]
	for i, w := range ws {
		if i > 0 && w.ID == ws[i-1].ID {
			continue
		}
		out = append(out, w)
	}
	return out
}

func dedupeRels(rs []relRec) []relRec {
	if isStrictlySorted(len(rs), func(i int) int64 { return rs[i].ID }) {
		return rs
	}
	slices.SortStableFunc(rs, func(a, b relRec) int {
		if c := cmp.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return cmp.Compare(b.Version, a.Version)
	})
	out := rs[:0]
	for i, r := range rs {
		if i > 0 && r.ID == rs[i-1].ID {
			continue
		}
		out = append(out, r)
	}
	return out
}

func isStrictlySorted(n int, id func(i int) int64) bool {
	for i := 1; i < n; i++ {
		if id(i) <= id(i-1) {
			return false
		}
	}
	return true
}

// wayIndex returns the position of way id in the sorted way list.
func (d *Data) wayIndex(id int64) (int, bool) {
	i := sort.Search(len(d.ways), func(k int) bool { return d.ways[k].ID >= id })
	return i, i < len(d.ways) && d.ways[i].ID == id
}

// Name returns the name of feature i, or "" when it has none. Only point
// features keep names; ways and multipolygons do not.
func (d *Data) Name(i int) string {
	switch {
	case i < len(d.ways):
		return ""
	case i < len(d.ways)+len(d.mem):
		return ""
	}
	p := d.points[i-len(d.ways)-len(d.mem)]
	return string(d.nameBytes[p.NameOff : p.NameOff+uint32(p.NameLen)])
}

// Len returns the number of features: ways, then in-memory features, then points.
func (d *Data) Len() int {
	return len(d.ways) + len(d.mem) + len(d.points)
}

// Box returns the bounding box of feature i in world coordinates.
func (d *Data) Box(i int) [4]float32 {
	switch {
	case i < len(d.ways):
		return d.ways[i].Box
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Box
	}
	p := d.points[i-len(d.ways)-len(d.mem)]
	return [4]float32{p.X, p.Y, p.X, p.Y}
}

// Kind returns the classify kind of feature i. NoKind means the feature is not drawn.
func (d *Data) Kind(i int) uint8 {
	switch {
	case i < len(d.ways):
		return d.ways[i].Kind
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Kind
	}
	return d.points[i-len(d.ways)-len(d.mem)].Kind
}

// Attr returns the numeric attribute of feature i.
func (d *Data) Attr(i int) uint8 {
	switch {
	case i < len(d.ways):
		return d.ways[i].Attr
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Attr
	}
	return d.points[i-len(d.ways)-len(d.mem)].Attr
}

// Geom returns the geometry of feature i in world coordinates. It returns nil
// when the feature has no usable geometry.
func (d *Data) Geom(i int) orb.Geometry {
	switch {
	case i < len(d.ways):
		w := d.ways[i]
		pts := d.wayPoints(w.RefStart, w.RefCount)
		if w.Area {
			if len(pts) < 4 {
				return nil
			}
			return orb.Polygon{pts}
		}
		if len(pts) < 2 {
			return nil
		}
		return orb.LineString(pts)
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Geom
	}
	p := d.points[i-len(d.ways)-len(d.mem)]
	return orb.Point{float64(p.X), float64(p.Y)}
}

// readFile decodes a PBF file and calls handle for every node, way, and relation.
// Bytes read are added to st.
func (d *Data) wayPoints(start uint64, count uint32) []orb.Point {
	out := make([]orb.Point, 0, count)
	for k := uint64(0); k < uint64(count); k++ {
		slot := d.refMap[(start+k)*8:]
		x := math.Float32frombits(binary.LittleEndian.Uint32(slot))
		if x != x { // NaN marks a missing node
			continue
		}
		y := math.Float32frombits(binary.LittleEndian.Uint32(slot[4:]))
		out = append(out, orb.Point{float64(x), float64(y)})
	}
	return out
}
