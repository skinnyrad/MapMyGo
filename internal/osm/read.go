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
	"fmt"
	"math"
	"slices"
	"sort"

	"github.com/edsrzf/mmap-go"
	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
	"mapmygo/internal/progress"
)

// NoKind marks a way that is only kept because a multipolygon uses it.
const NoKind = 255

// wayRec is the in-memory record for one way. Its node references are in the
// shared reference file, starting at RefStart.
//
// A way can be drawn as two things at once (a library is a building and a
// landuse): Kind is the first and Kind2 the second, and the second is a feature of
// its own to the tiler (see Data.Len). 48 bytes: the fields are ordered so that
// nothing is padded.
type wayRec struct {
	ID        int64
	RefStart  uint64
	RefCount  uint32
	Extra     uint32     // offset of its extras in Data.extras; 0 for none
	Box       [4]float32 // world coordinates: minX, minY, maxX, maxY; set by Resolve
	Version   uint16     // saturated: only used to keep the newest of a way read twice
	Kind      uint8
	Kind2     uint8 // NoKind for none
	flags     uint8 // flagArea, flagMember, flagLabel
	AreaZoom  uint8 // the zoom its size gives Kind, from Resolve; 0 for none (see classify.AreaZoom)
	AreaZoom2 uint8 // the same for Kind2
}

const (
	flagArea   = 1 << iota // a closed way drawn as a polygon
	flagMember             // a multipolygon relation uses the way
	flagLabel              // the way has point features, placed once it is resolved
)

// isArea: the way is drawn as a polygon (its Kind is an area).
func (w *wayRec) isArea() bool   { return w.flags&flagArea != 0 }
func (w *wayRec) isMember() bool { return w.flags&flagMember != 0 }
func (w *wayRec) hasLabel() bool { return w.flags&flagLabel != 0 }

type relRec struct {
	ID      int64
	Version int32
	Kind    uint8
	Attr    uint8
	More    []classify.Match // further polygon kinds it is drawn as (Kind is the first)
	Labels  []classify.Match // point kinds, drawn at the centre of the polygon
	Extras  []byte           // see classify.AppendExtras; nil for none
	Outer   []int64
	Inner   []int64
}

// pointFeature is a point feature. It holds no pointers, so the garbage
// collector does not have to scan the many points an extract contains. Its name
// and other attributes are in Data.extras at Extra.
type pointFeature struct {
	X, Y  uint32 // fixed point, see fixX and fixY
	Extra uint32 // offset of its extras in Data.extras; 0 for none
	Kind  uint8
	Attr  uint8
}

// labelRec is a point feature that belongs to a way, drawn at the centre of its
// polygon once the way's nodes are known (BuildRelations).
type labelRec struct {
	ID    int64 // the way
	Extra uint32
	Kind  uint8
	Attr  uint8
	Ok    bool   // X and Y are set: the way has some nodes
	X, Y  uint32 // the centre, fixed point; set by measureWay
}

// memFeature is a feature held in memory: points, relations, and ocean polygons.
type memFeature struct {
	Kind, Attr uint8
	AreaZoom   uint8 // the zoom its size gives it; 0 for none
	Extras     []byte
	Box        [4]float32
	Geom       orb.Geometry
}

// Data collects everything read from the input files.
type Data struct {
	oceanPrep map[string]*oceanPrep // see PrepareOcean
	Dir       string                // directory for temporary files
	Workers   int

	nodes  nodeSet
	inputs int

	// Memory for node data, from SetMemoryBudget: the largest node file that is
	// looked up directly while ways are read, and the nodes per chunk when it is
	// swept instead.
	nodeCache  int64
	sweepNodes int   // most nodes one sweep pass covers
	indexLimit int64 // largest chunk index table, in bytes
	inline     bool  // whether ways were resolved while they were read

	// Reorder runs when the references are bigger than reorderMin bytes, in
	// reorderParts partitions (0 chooses the number from the size).
	reorderMin   int64
	reorderParts int

	second    []uint32   // ways drawn as a second thing: feature len(ways)+len(mem)+len(points)+j is way second[j] as its Kind2
	memberIDs []int64    // sorted, unique: ways used by a multipolygon
	adminWays []adminRec // the ways of administrative relations; sorted, one per way, by prepAdmin
	adminBits []uint64   // a filter over adminWays, so most ways skip the search
	bounds    []boundaryRec
	rels      []relRec
	ways      []wayRec
	refs      *int64Writer // raw node references, 8 bytes each
	refMap    mmap.MMap    // the reference file, mapped read-only by Resolve
	mem       []memFeature
	points    []pointFeature
	labels    []labelRec
	extras    []byte // the extras of ways (classify.AppendExtras); starts with a pad byte so 0 means none

	// Bounds of all nodes, in degrees: minLon, minLat, maxLon, maxLat.
	Bounds [4]float64
	hasBox bool

	// oceanArea limits ocean polygons when no node was read (see SetOceanArea).
	oceanArea    [4]float64
	hasOceanArea bool
}

// SetOceanArea limits ocean polygons to a box in degrees (west, south, east,
// north) when the input has no PBF file to take the area from. Without it they
// cover the whole world.
func (d *Data) SetOceanArea(b [4]float64) {
	d.oceanArea, d.hasOceanArea = b, true
}

// NewData returns an empty collector. Temporary files are written to dir.
func NewData(dir string, workers int) (*Data, error) {
	refs, err := newInt64Writer(tempPath(dir, "refs.bin"))
	if err != nil {
		return nil, err
	}
	return &Data{Dir: dir, Workers: workers, refs: refs, extras: []byte{0}}, nil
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
// relations and the ways they use. Only the relation blocks are read.
func (d *Data) ReadRelations(path string, st *progress.Stage) error {
	p, err := openPBF(path)
	if err != nil {
		return err
	}
	defer p.Close()
	_, _, rels, err := p.spans()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	setWork(p, st, rels)
	err = blockPipeline(p, rels, d.workers(), st,
		func() func(*primBlock) (*relBlock, error) {
			sc := newScratch()
			return sc.decodeRelations
		},
		func(rb *relBlock) error {
			for _, r := range rb.rels {
				d.memberIDs = append(d.memberIDs, r.Outer...)
				d.memberIDs = append(d.memberIDs, r.Inner...)
			}
			d.rels = append(d.rels, rb.rels...)
			d.adminWays = append(d.adminWays, rb.admin...)
			return nil
		})
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// setWork sets the total of a pass's progress stage to the bytes of the blocks
// in the given spans, the only ones the pass reads.
func setWork(p *pbfFile, st *progress.Stage, spans ...span) {
	var n int64
	for _, sp := range spans {
		for i := sp.lo; i < sp.hi && i < len(p.blocks); i++ {
			n += int64(p.blocks[i].size)
		}
	}
	st.SetTotal(n)
}

// ReadNodes is the second pass over one file. It writes the nodes to a node
// file and records place points. Every input's nodes must be read before any
// input's ways, because a way may use nodes from another file.
func (d *Data) ReadNodes(path string, st *progress.Stage) error {
	p, err := openPBF(path)
	if err != nil {
		return err
	}
	defer p.Close()
	nodes, _, _, err := p.spans()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	setWork(p, st, nodes)

	nw, err := newNodeWriter(tempPath(d.Dir, fmt.Sprintf("nodes-%d.bin", d.inputs)))
	if err != nil {
		return err
	}
	d.inputs++

	err = blockPipeline(p, nodes, d.workers(), st,
		func() func(*primBlock) (*nodeBlock, error) {
			sc := newScratch()
			return sc.decodeNodes
		},
		func(nb *nodeBlock) error {
			defer putNodeBuf(nb.nodes)
			for _, n := range nb.nodes {
				if err := nw.add(n.id, n.lat, n.lon); err != nil {
					return err
				}
			}
			if nb.hasBounds {
				d.extendBounds(float64(nb.bounds[0])/1e7, float64(nb.bounds[1])/1e7)
				d.extendBounds(float64(nb.bounds[2])/1e7, float64(nb.bounds[3])/1e7)
			}
			if uint64(len(d.extras))+uint64(len(nb.extras)) > math.MaxUint32 {
				return fmt.Errorf("too many names and attributes to keep in memory")
			}
			extraBase := uint32(len(d.extras))
			d.extras = append(d.extras, nb.extras...)
			for _, pf := range nb.points {
				if pf.Extra != 0 {
					pf.Extra += extraBase - 1 // block offsets are 1 based
				}
				d.points = append(d.points, pf)
			}
			return nil
		})
	if err != nil {
		nw.w.Flush()
		nw.f.Close()
		return fmt.Errorf("%s: %w", path, err)
	}
	nf, err := nw.close()
	if err != nil {
		return err
	}
	d.nodes.add(nf)
	return nil
}

// ReadWays is the third pass over one file. It keeps the ways that are
// classified or used by a multipolygon and replaces their node ids with
// coordinates as it goes. ReadRelations must have run on every input first, and
// ReadNodes on every input.
func (d *Data) ReadWays(path string, st *progress.Stage) error {
	if !slices.IsSorted(d.memberIDs) {
		slices.Sort(d.memberIDs)
		d.memberIDs = slices.Compact(d.memberIDs)
	}
	p, err := openPBF(path)
	if err != nil {
		return err
	}
	defer p.Close()
	_, ways, _, err := p.spans()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	setWork(p, st, ways)
	// Resolve the node ids as the ways are read if the node files fit in the
	// memory budget; otherwise keep the ids and let Resolve sweep the files.
	d.inline = d.nodes.bytes() <= d.nodeCache

	member := func(id int64) bool {
		_, ok := slices.BinarySearch(d.memberIDs, id)
		return ok
	}
	d.prepAdmin()
	admin := d.adminLevelOf
	err = blockPipeline(p, ways, d.workers(), st,
		func() func(*primBlock) (*wayBlock, error) {
			sc := newScratch()
			if d.inline {
				sc.nodes = &d.nodes
			}
			return func(pb *primBlock) (*wayBlock, error) { return sc.decodeWays(pb, member, admin) }
		},
		func(wb *wayBlock) error {
			base := d.refs.n
			err := d.refs.addBytes(wb.refs)
			putRefBuf(wb.refs)
			if err != nil {
				return err
			}
			if uint64(len(d.extras))+uint64(len(wb.extras)) > math.MaxUint32 {
				return fmt.Errorf("too many names and attributes to keep in memory")
			}
			extraBase := uint32(len(d.extras))
			d.extras = append(d.extras, wb.extras...)
			d.bounds = append(d.bounds, wb.bounds...)
			for _, lr := range wb.labels {
				if lr.Extra != 0 {
					lr.Extra += extraBase - 1
				}
				d.labels = append(d.labels, lr)
			}
			for _, w := range wb.ways {
				w.RefStart += base
				if w.Extra != 0 {
					w.Extra += extraBase - 1 // block offsets are 1 based
				}
				d.ways = append(d.ways, w)
			}
			return nil
		})
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// prepAdmin sorts the ways of administrative relations, keeps the lowest level of
// each, and builds the filter adminLevelOf checks first.
func (d *Data) prepAdmin() {
	if d.adminBits != nil || len(d.adminWays) == 0 {
		return
	}
	slices.SortFunc(d.adminWays, func(a, b adminRec) int {
		if c := cmp.Compare(a.Way, b.Way); c != 0 {
			return c
		}
		return cmp.Compare(a.Level, b.Level)
	})
	out := d.adminWays[:0]
	for i, a := range d.adminWays {
		if i == 0 || a.Way != d.adminWays[i-1].Way {
			out = append(out, a)
		}
	}
	d.adminWays = out
	d.adminBits = make([]uint64, 1<<18) // 2^24 bits
	for _, a := range out {
		h := adminHash(a.Way)
		d.adminBits[h>>6] |= 1 << (h & 63)
	}
}

func adminHash(id int64) uint64 { return (uint64(id) * 0x9E3779B97F4A7C15) >> 40 }

// adminLevelOf is the lowest admin_level of the administrative relations that
// contain the way, or 0 for none. prepAdmin must have run.
func (d *Data) adminLevelOf(id int64) uint8 {
	if d.adminBits == nil {
		return 0
	}
	h := adminHash(id)
	if d.adminBits[h>>6]&(1<<(h&63)) == 0 {
		return 0
	}
	i, ok := slices.BinarySearchFunc(d.adminWays, id, func(a adminRec, id int64) int { return cmp.Compare(a.Way, id) })
	if !ok {
		return 0
	}
	return d.adminWays[i].Level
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

// ReleaseNodes deletes the node files. Call it after Resolve, once the node
// positions are stored in the way references.
func (d *Data) ReleaseNodes() error {
	return d.nodes.release()
}

// Finalize closes the raw reference file and removes duplicate ways and
// relations across inputs, keeping the highest version of each.
func (d *Data) Finalize() error {
	if err := d.refs.close(); err != nil {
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

// Extras returns the extras blob of feature i (see classify.ReadExtras), or nil
// when it has none. Points keep only a name, see Name.
func (d *Data) Extras(i int) []byte {
	switch {
	case i < len(d.ways):
		if off := d.ways[i].Extra; off != 0 {
			return d.extras[off:]
		}
		return nil
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Extras
	}
	if w, ok := d.secondWay(i); ok {
		if w.Extra != 0 {
			return d.extras[w.Extra:]
		}
		return nil
	}
	if off := d.points[i-len(d.ways)-len(d.mem)].Extra; off != 0 {
		return d.extras[off:]
	}
	return nil
}

// Name returns the name of point feature i (its house number for an address), or
// "" when it has none. Ways and multipolygons keep theirs with their other extras,
// see Extras.
func (d *Data) Name(i int) string {
	var blob []byte
	switch {
	case i < len(d.ways):
		return ""
	case i < len(d.ways)+len(d.mem):
		// A relation's own feature has its name with its extras; only the point
		// features it was given are labelled with it.
		if m := d.mem[i-len(d.ways)]; classify.Kinds[m.Kind].Geom == classify.Point {
			blob = m.Extras
		}
	default:
		if _, ok := d.secondWay(i); ok {
			return ""
		}
		if off := d.points[i-len(d.ways)-len(d.mem)].Extra; off != 0 {
			blob = d.extras[off:]
		}
	}
	if blob == nil {
		return ""
	}
	want := classify.KeyName
	if classify.Kinds[d.Kind(i)].Layer == "housenumber" {
		want = classify.KeyHouseNumber
	}
	var name string
	classify.ReadExtras(blob, func(k classify.Key, v string) {
		if k == want {
			name = v
		}
	})
	return name
}

// Len returns the number of features: ways, then in-memory features, then points,
// then the second kinds of the ways that have one.
func (d *Data) Len() int {
	return len(d.ways) + len(d.mem) + len(d.points) + len(d.second)
}

// secondWay returns the way behind feature i when it is the second kind of a way.
func (d *Data) secondWay(i int) (*wayRec, bool) {
	j := i - len(d.ways) - len(d.mem) - len(d.points)
	if j < 0 || j >= len(d.second) {
		return nil, false
	}
	return &d.ways[d.second[j]], true
}

// Box returns the bounding box of feature i in world coordinates.
func (d *Data) Box(i int) [4]float32 {
	switch {
	case i < len(d.ways):
		return d.ways[i].Box
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Box
	}
	if w, ok := d.secondWay(i); ok {
		return w.Box
	}
	p := d.points[i-len(d.ways)-len(d.mem)]
	x, y := float32(unfixX(p.X)), float32(unfixY(p.Y))
	return [4]float32{x, y, x, y}
}

// Kind returns the classify kind of feature i. NoKind means the feature is not drawn.
func (d *Data) Kind(i int) uint8 {
	switch {
	case i < len(d.ways):
		return d.ways[i].Kind
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Kind
	}
	if w, ok := d.secondWay(i); ok {
		return w.Kind2
	}
	return d.points[i-len(d.ways)-len(d.mem)].Kind
}

// Attr returns the numeric attribute of feature i (the admin level of a boundary).
func (d *Data) Attr(i int) uint8 {
	switch {
	case i < len(d.ways):
		return 0
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Attr
	}
	if _, ok := d.secondWay(i); ok {
		return 0
	}
	return d.points[i-len(d.ways)-len(d.mem)].Attr
}

// AreaZoom returns the zoom the size of feature i gives it, or 0 when its kind has
// no area rule (or it is not a polygon). See classify.AreaZoom.
func (d *Data) AreaZoom(i int) int {
	switch {
	case i < len(d.ways):
		return int(d.ways[i].AreaZoom)
	case i < len(d.ways)+len(d.mem):
		return int(d.mem[i-len(d.ways)].AreaZoom)
	}
	if w, ok := d.secondWay(i); ok {
		return int(w.AreaZoom2)
	}
	return 0
}

// Geom returns the geometry of feature i in world coordinates. It returns nil
// when the feature has no usable geometry.
func (d *Data) Geom(i int) orb.Geometry {
	switch {
	case i < len(d.ways):
		return d.wayGeom(&d.ways[i], d.ways[i].Kind)
	case i < len(d.ways)+len(d.mem):
		return d.mem[i-len(d.ways)].Geom
	}
	if w, ok := d.secondWay(i); ok {
		return d.wayGeom(w, w.Kind2)
	}
	p := d.points[i-len(d.ways)-len(d.mem)]
	return orb.Point{unfixX(p.X), unfixY(p.Y)}
}

// wayGeom is the way's line or polygon, whichever the kind is drawn as.
func (d *Data) wayGeom(w *wayRec, kind uint8) orb.Geometry {
	pts := d.wayPoints(w.RefStart, w.RefCount)
	area := w.isArea()
	if kind != NoKind {
		area = classify.Kinds[kind].Geom == classify.Area
	}
	if area {
		if len(pts) < 4 {
			return nil
		}
		return orb.Polygon{pts}
	}
	if len(pts) < 2 {
		return nil
	}
	return orb.LineString(pts)
}
