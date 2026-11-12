package osm

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/paulmach/orb"

	"mapmygo/internal/feature"
	"mapmygo/internal/progress"
)

// A minimal PBF writer, just enough to build test files.

type wbuf []byte

func (b *wbuf) varint(v uint64) {
	for v >= 0x80 {
		*b = append(*b, byte(v)|0x80)
		v >>= 7
	}
	*b = append(*b, byte(v))
}
func (b *wbuf) tag(field, wt int)       { b.varint(uint64(field<<3 | wt)) }
func (b *wbuf) num(field int, v uint64) { b.tag(field, 0); b.varint(v) }
func (b *wbuf) bytes(field int, d []byte) {
	b.tag(field, 2)
	b.varint(uint64(len(d)))
	*b = append(*b, d...)
}
func (b *wbuf) packed(field int, vals []uint64) {
	var p wbuf
	for _, v := range vals {
		p.varint(v)
	}
	b.bytes(field, p)
}

func zz(v int64) uint64 { return uint64(v<<1) ^ uint64(v>>63) }

type tnode struct {
	id       int64
	lat, lon int32 // degrees * 1e7
	tags     map[string]string
}

type tway struct {
	id      int64
	version int32
	tags    map[string]string
	refs    []int64
}

type trel struct {
	id      int64
	tags    map[string]string
	outer   []int64
	inner   []int64
	nodeMem []int64 // a non-way member, which must be ignored
}

// tblock builds one PrimitiveBlock.
type tblock struct {
	gran, latOff, lonOff int64 // zero gran means the default of 100
	strs                 []string
	idx                  map[string]uint64
	groups               [][]byte
}

func newBlock() *tblock {
	return &tblock{strs: []string{""}, idx: map[string]uint64{"": 0}}
}

func (tb *tblock) str(s string) uint64 {
	if i, ok := tb.idx[s]; ok {
		return i
	}
	i := uint64(len(tb.strs))
	tb.strs = append(tb.strs, s)
	tb.idx[s] = i
	return i
}

func (tb *tblock) granularity() int64 {
	if tb.gran == 0 {
		return 100
	}
	return tb.gran
}

// raw converts degrees * 1e7 to the block's coordinate units.
func (tb *tblock) raw(v7 int32, off int64) int64 {
	return (int64(v7)*100 - off) / tb.granularity()
}

func (tb *tblock) nodes(ns []tnode) *tblock {
	var ids, lats, lons, kv []uint64
	var pid, plat, plon int64
	anyTags := false
	for _, n := range ns {
		ids = append(ids, zz(n.id-pid))
		pid = n.id
		lat, lon := tb.raw(n.lat, tb.latOff), tb.raw(n.lon, tb.lonOff)
		lats = append(lats, zz(lat-plat))
		lons = append(lons, zz(lon-plon))
		plat, plon = lat, lon
		for k, v := range n.tags {
			anyTags = true
			kv = append(kv, tb.str(k), tb.str(v))
		}
		kv = append(kv, 0)
	}
	var dense wbuf
	dense.packed(1, ids)
	dense.packed(8, lats)
	dense.packed(9, lons)
	if anyTags {
		dense.packed(10, kv)
	}
	var g wbuf
	g.bytes(2, dense)
	tb.groups = append(tb.groups, g)
	return tb
}

func (tb *tblock) tagFields(m *wbuf, tags map[string]string) {
	var ks, vs []uint64
	for k, v := range tags {
		ks = append(ks, tb.str(k))
		vs = append(vs, tb.str(v))
	}
	if len(ks) > 0 {
		m.packed(2, ks)
		m.packed(3, vs)
	}
}

func (tb *tblock) ways(ws []tway) *tblock {
	var g wbuf
	for _, w := range ws {
		var m wbuf
		m.num(1, uint64(w.id))
		tb.tagFields(&m, w.tags)
		if w.version != 0 {
			var info wbuf
			info.num(1, uint64(w.version))
			m.bytes(4, info)
		}
		var refs []uint64
		var prev int64
		for _, r := range w.refs {
			refs = append(refs, zz(r-prev))
			prev = r
		}
		m.packed(8, refs)
		g.bytes(3, m)
	}
	tb.groups = append(tb.groups, g)
	return tb
}

func (tb *tblock) rels(rs []trel) *tblock {
	var g wbuf
	for _, r := range rs {
		var m wbuf
		m.num(1, uint64(r.id))
		tb.tagFields(&m, r.tags)
		var roles, mems, types []uint64
		var prev int64
		add := func(id int64, role string, typ uint64) {
			roles = append(roles, tb.str(role))
			mems = append(mems, zz(id-prev))
			prev = id
			types = append(types, typ)
		}
		for _, id := range r.nodeMem {
			add(id, "label", 0)
		}
		for _, id := range r.outer {
			add(id, "outer", 1)
		}
		for _, id := range r.inner {
			add(id, "inner", 1)
		}
		m.packed(8, roles)
		m.packed(9, mems)
		m.packed(10, types)
		g.bytes(4, m)
	}
	tb.groups = append(tb.groups, g)
	return tb
}

func (tb *tblock) encode() []byte {
	var st wbuf
	for _, s := range tb.strs {
		st.bytes(1, []byte(s))
	}
	var pb wbuf
	pb.bytes(1, st)
	for _, g := range tb.groups {
		pb.bytes(2, g)
	}
	if tb.gran != 0 {
		pb.num(17, uint64(tb.gran))
	}
	if tb.latOff != 0 {
		pb.num(19, uint64(tb.latOff))
	}
	if tb.lonOff != 0 {
		pb.num(20, uint64(tb.lonOff))
	}
	return pb
}

// blob wraps data in a Blob and BlobHeader. compress selects zlib or raw.
func blob(typ string, data []byte, compress bool) []byte {
	var b wbuf
	if compress {
		var z bytes.Buffer
		zw := zlib.NewWriter(&z)
		zw.Write(data)
		zw.Close()
		b.num(2, uint64(len(data)))
		b.bytes(3, z.Bytes())
	} else {
		b.bytes(1, data)
	}
	var h wbuf
	h.bytes(1, []byte(typ))
	h.num(3, uint64(len(b)))
	out := binary.BigEndian.AppendUint32(nil, uint32(len(h)))
	out = append(out, h...)
	return append(out, b...)
}

// writePBF writes a header blob followed by one data blob per block.
func writePBF(t *testing.T, name string, blocks ...*tblock) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	out := blob("OSMHeader", []byte{}, true)
	for i, b := range blocks {
		out = append(out, blob("OSMData", b.encode(), i%2 == 0)...) // mix raw and zlib blobs
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// sweepMode makes readAll resolve node ids by sweeping the node files in tiny
// chunks, instead of looking them up while the ways are read. reorderMode makes
// it put the references in location order afterwards, in tiny partitions.
var (
	sweepMode   bool
	reorderMode bool
	testParts   = 3 // partitions readAll uses when it reorders
)

// eachMode runs a test with ways resolved as they are read and by sweeping, each
// with and without the references being put in location order.
func eachMode(t *testing.T, fn func(*testing.T)) {
	for _, sweep := range []bool{false, true} {
		for _, reorder := range []bool{false, true} {
			name := "inline"
			if sweep {
				name = "sweep"
			}
			if reorder {
				name += "+reorder"
			}
			t.Run(name, func(t *testing.T) {
				sweepMode, reorderMode = sweep, reorder
				defer func() { sweepMode, reorderMode = false, false }()
				fn(t)
			})
		}
	}
}

// readAll runs every pass over the files, resolves, and finalizes.
func readAll(t *testing.T, paths ...string) *Data {
	t.Helper()
	d, err := NewData(t.TempDir(), 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	d.SetMemoryBudget(1 << 30)
	if sweepMode {
		d.nodeCache = 0 // nothing fits: always sweep
		d.sweepNodes = 3
	}
	if reorderMode {
		d.reorderMin = -1 // always reorder
		d.reorderParts = testParts
	}
	for _, pass := range []func(*Data, string, *progress.Stage) error{
		(*Data).ReadRelations, (*Data).ReadNodes, (*Data).ReadWays,
	} {
		for _, p := range paths {
			st := progress.Start("test", "bytes", 0)
			if err := pass(d, p, st); err != nil {
				t.Fatal(err)
			}
			st.Finish()
		}
	}
	if err := d.Finalize(); err != nil {
		t.Fatal(err)
	}
	if err := d.Resolve(progress.Start); err != nil {
		t.Fatal(err)
	}
	if d.inline == sweepMode {
		t.Fatalf("inline = %v in sweep mode %v", d.inline, sweepMode)
	}
	if err := d.ReleaseNodes(); err != nil {
		t.Fatal(err)
	}
	if err := d.Reorder(progress.Start); err != nil {
		t.Fatal(err)
	}
	return d
}

func world(lat7, lon7 int32) orb.Point {
	p := feature.LonLatToWorld(float64(lon7)/1e7, float64(lat7)/1e7)
	return orb.Point{float64(float32(p[0])), float64(float32(p[1]))}
}

func near(a, b orb.Point) bool {
	return math.Abs(a[0]-b[0]) < 1e-6 && math.Abs(a[1]-b[1]) < 1e-6
}

// A file with nodes in two blocks, a block that mixes nodes and ways, a way
// block, and a relation block.
func sampleFile(t *testing.T) string {
	n := func(id int64, lat, lon int32, tags map[string]string) tnode { return tnode{id, lat, lon, tags} }
	b1 := newBlock().nodes([]tnode{
		n(1, 300000000, -870000000, nil),
		n(2, 300010000, -870000000, nil),
		n(3, 300010000, -869990000, map[string]string{"place": "city", "name": "Townsville"}),
		n(4, 300000000, -869990000, nil),
	})
	b2 := newBlock().nodes([]tnode{
		n(5, 300020000, -870000000, nil),
		n(6, 300020000, -869990000, nil),
		n(7, 300030000, -869990000, nil),
	}).ways([]tway{
		{id: 10, version: 2, tags: map[string]string{"highway": "residential"}, refs: []int64{1, 2, 3, 4}},
		{id: 11, tags: map[string]string{"building": "yes"}, refs: []int64{1, 2, 4, 1}},
	})
	b3 := newBlock().ways([]tway{
		{id: 12, refs: []int64{5, 6, 7, 5}},                                                // only a relation member
		{id: 13, tags: map[string]string{"highway": "residential"}, refs: []int64{1, 999}}, // one node is missing
		{id: 14, tags: map[string]string{"shop": "x"}, refs: []int64{1, 2}},                // not drawn
	})
	b4 := newBlock().rels([]trel{
		{id: 20, tags: map[string]string{"type": "multipolygon", "building": "yes"}, outer: []int64{12}, nodeMem: []int64{3}},
		{id: 21, tags: map[string]string{"type": "route"}, outer: []int64{10}},
	})
	return writePBF(t, "sample.osm.pbf", b1, b2, b3, b4)
}

func testReadSampleFile(t *testing.T) {
	d := readAll(t, sampleFile(t))

	if len(d.rels) != 0 && len(d.mem) != 0 {
		t.Fatal("relations should still be unassembled or consumed")
	}
	// Ways: 10, 11 and 12 are kept. 13 loses a node and is not drawable; 14 is not classified.
	var ids []int64
	for _, w := range d.ways {
		ids = append(ids, w.ID)
	}
	if len(ids) != 3 || ids[0] != 10 || ids[1] != 11 || ids[2] != 12 {
		t.Fatalf("kept ways = %v, want [10 11 12]", ids)
	}
	if d.ways[0].Version != 2 {
		t.Errorf("way 10 version = %d, want 2", d.ways[0].Version)
	}
	if d.ways[2].Kind != NoKind {
		t.Errorf("way 12 is only a member, kind = %d", d.ways[2].Kind)
	}
	if !d.ways[1].Area {
		t.Error("way 11 should be an area")
	}

	// Geometry is in world coordinates.
	i, _ := d.wayIndex(10)
	line, ok := d.Geom(i).(orb.LineString)
	if !ok || len(line) != 4 {
		t.Fatalf("way 10 geometry = %#v", d.Geom(i))
	}
	want := []orb.Point{world(300000000, -870000000), world(300010000, -870000000), world(300010000, -869990000), world(300000000, -869990000)}
	for k := range want {
		if !near(line[k], want[k]) {
			t.Errorf("way 10 point %d = %v, want %v", k, line[k], want[k])
		}
	}
	box := d.Box(i)
	if box[0] > float32(want[0][0]) || box[2] < float32(want[3][0]) {
		t.Errorf("way 10 box %v does not cover its points", box)
	}

	// One place point, with its name.
	if len(d.points) != 1 || d.Name(len(d.ways)+len(d.mem)) != "Townsville" {
		t.Fatalf("points = %d, name %q", len(d.points), d.Name(len(d.ways)+len(d.mem)))
	}

	// Bounds in degrees.
	if d.Bounds != [4]float64{-87, 30, -86.999, 30.003} {
		t.Errorf("bounds = %v", d.Bounds)
	}
}

func testRelationBuildsFromMemberWay(t *testing.T) {
	d := readAll(t, sampleFile(t))
	if len(d.rels) != 1 || d.rels[0].ID != 20 || len(d.rels[0].Outer) != 1 || d.rels[0].Outer[0] != 12 {
		t.Fatalf("relations = %+v", d.rels)
	}
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	if len(d.mem) != 1 {
		t.Fatalf("assembled %d relations, want 1", len(d.mem))
	}
	if _, ok := d.mem[0].Geom.(orb.MultiPolygon); !ok {
		t.Errorf("geometry = %T", d.mem[0].Geom)
	}
}

func testWaysUseNodesFromAnotherFile(t *testing.T) {
	// File A has the way; one of its nodes is only in file B.
	a := writePBF(t, "a.osm.pbf",
		newBlock().nodes([]tnode{{1, 300000000, -870000000, nil}, {2, 300010000, -870000000, nil}}).
			ways([]tway{{id: 10, tags: map[string]string{"highway": "residential"}, refs: []int64{1, 2, 3}}}))
	b := writePBF(t, "b.osm.pbf",
		newBlock().nodes([]tnode{{3, 300020000, -870000000, nil}}))
	d := readAll(t, a, b)
	i, ok := d.wayIndex(10)
	if !ok {
		t.Fatal("way 10 missing")
	}
	line, _ := d.Geom(i).(orb.LineString)
	if len(line) != 3 {
		t.Fatalf("way 10 has %d points, want 3 (node 3 is in the other file)", len(line))
	}
	if !near(line[2], world(300020000, -870000000)) {
		t.Errorf("last point = %v", line[2])
	}
}

func testNonDefaultGranularityAndOffset(t *testing.T) {
	b := newBlock()
	b.gran, b.latOff, b.lonOff = 1000, 100000000, -900000000 // 1e-6 degree units, offsets in nanodegrees
	b.nodes([]tnode{{1, 300000000, -870000000, nil}, {2, 300010000, -869990000, nil}}).
		ways([]tway{{id: 10, tags: map[string]string{"highway": "residential"}, refs: []int64{1, 2}}})
	d := readAll(t, writePBF(t, "g.osm.pbf", b))
	i, ok := d.wayIndex(10)
	if !ok {
		t.Fatal("way missing")
	}
	line, _ := d.Geom(i).(orb.LineString)
	if len(line) != 2 || !near(line[0], world(300000000, -870000000)) || !near(line[1], world(300010000, -869990000)) {
		t.Fatalf("geometry = %v", line)
	}
}

func testReadManyBlocksInOrder(t *testing.T) {
	// Many small blocks exercise the worker pool and the ordered merge.
	var blocks []*tblock
	const perBlock = 50
	for bi := 0; bi < 40; bi++ {
		var ns []tnode
		for k := 0; k < perBlock; k++ {
			id := int64(bi*perBlock + k + 1)
			ns = append(ns, tnode{id, int32(300000000 + id*100), int32(-870000000 + id*100), nil})
		}
		blocks = append(blocks, newBlock().nodes(ns))
	}
	var ws []tway
	for k := int64(1); k < 1900; k += 2 {
		ws = append(ws, tway{id: 1000 + k, tags: map[string]string{"highway": "residential"}, refs: []int64{k, k + 1}})
	}
	for lo := 0; lo < len(ws); lo += 100 {
		blocks = append(blocks, newBlock().ways(ws[lo:min(lo+100, len(ws))]))
	}
	d := readAll(t, writePBF(t, "many.osm.pbf", blocks...))
	if len(d.ways) != len(ws) {
		t.Fatalf("ways = %d, want %d", len(d.ways), len(ws))
	}
	for k, w := range d.ways {
		if w.ID != ws[k].id {
			t.Fatalf("way %d has id %d, want %d: the merge reordered blocks", k, w.ID, ws[k].id)
		}
		if !reorderMode && w.RefStart != uint64(k*2) { // reordering moves the references on purpose
			t.Fatalf("way %d RefStart = %d, want %d", k, w.RefStart, k*2)
		}
	}
	i, _ := d.wayIndex(1001)
	line, _ := d.Geom(i).(orb.LineString)
	if len(line) != 2 || !near(line[0], world(300000000+100, -870000000+100)) {
		t.Errorf("geometry = %v", line)
	}
}

func TestCorruptFilesFailCleanly(t *testing.T) {
	dir := t.TempDir()
	cases := map[string][]byte{
		"empty":        {},
		"short header": {0, 0},
		"huge header":  {0xff, 0xff, 0xff, 0xff, 1, 2, 3},
		"truncated":    blob("OSMData", newBlock().nodes([]tnode{{1, 1, 1, nil}}).encode(), true)[:20],
		"garbage":      bytes.Repeat([]byte{0x80}, 200),
	}
	for name, data := range cases {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		d, err := NewData(t.TempDir(), 2)
		if err != nil {
			t.Fatal(err)
		}
		st := progress.Start("x", "bytes", 0)
		// None of these may panic. Most are errors; an empty file simply has no blocks.
		_ = d.ReadRelations(path, st)
		_ = d.ReadNodes(path, st)
		_ = d.ReadWays(path, st)
		st.Finish()
		d.Close()
	}
}

func TestReadSampleFile(t *testing.T) { eachMode(t, testReadSampleFile) }

func TestRelationBuildsFromMemberWay(t *testing.T) { eachMode(t, testRelationBuildsFromMemberWay) }

func TestWaysUseNodesFromAnotherFile(t *testing.T) { eachMode(t, testWaysUseNodesFromAnotherFile) }

func TestNonDefaultGranularityAndOffset(t *testing.T) {
	eachMode(t, testNonDefaultGranularityAndOffset)
}

func TestReadManyBlocksInOrder(t *testing.T) { eachMode(t, testReadManyBlocksInOrder) }

func TestLaterInputWinsForSharedNodes(t *testing.T) {
	eachMode(t, func(t *testing.T) {
		// Node 1 is in both files, at different places. File A's way uses it. The
		// later file takes precedence, as it does for any node in both.
		a := writePBF(t, "a.osm.pbf",
			newBlock().nodes([]tnode{{1, 300000000, -870000000, nil}, {2, 300010000, -870000000, nil}}).
				ways([]tway{{id: 10, tags: map[string]string{"highway": "residential"}, refs: []int64{1, 2}}}))
		b := writePBF(t, "b.osm.pbf",
			newBlock().nodes([]tnode{{1, 310000000, -860000000, nil}}))
		d := readAll(t, a, b)
		i, ok := d.wayIndex(10)
		if !ok {
			t.Fatal("way 10 missing")
		}
		line, _ := d.Geom(i).(orb.LineString)
		if len(line) != 2 || !near(line[0], world(310000000, -860000000)) || !near(line[1], world(300010000, -870000000)) {
			t.Fatalf("geometry = %v, want node 1 from the later file", line)
		}
	})
}

func TestMissingNodesAndAreaClosure(t *testing.T) {
	eachMode(t, func(t *testing.T) {
		b := newBlock().nodes([]tnode{
			{1, 300000000, -870000000, nil}, {2, 300010000, -870000000, nil},
			{3, 300010000, -869990000, nil}, {4, 300000000, -869990000, nil},
		}).ways([]tway{
			// Closed, every node present: kept.
			{id: 10, tags: map[string]string{"building": "yes"}, refs: []int64{1, 2, 3, 1}},
			// Closed, but its first and last node is missing: cannot be a ring.
			{id: 11, tags: map[string]string{"building": "yes"}, refs: []int64{99, 2, 3, 99}},
			// A missing node in the middle only drops that point.
			{id: 12, tags: map[string]string{"highway": "residential"}, refs: []int64{1, 99, 2, 3}},
			// A negative id is not a node.
			{id: 13, tags: map[string]string{"highway": "residential"}, refs: []int64{1, -5, 2}},
		})
		d := readAll(t, writePBF(t, "m.osm.pbf", b))
		ids := map[int64]bool{}
		for _, w := range d.ways {
			ids[w.ID] = true
		}
		if !ids[10] || ids[11] || !ids[12] || !ids[13] {
			t.Fatalf("kept ways = %v, want 10, 12 and 13 but not 11", ids)
		}
		i, _ := d.wayIndex(12)
		if line, _ := d.Geom(i).(orb.LineString); len(line) != 3 {
			t.Errorf("way 12 has %d points, want 3 (node 99 is missing)", len(line))
		}
		i, _ = d.wayIndex(13)
		if line, _ := d.Geom(i).(orb.LineString); len(line) != 2 {
			t.Errorf("way 13 has %d points, want 2 (id -5 is not a node)", len(line))
		}
	})
}

func TestRefPacking(t *testing.T) {
	for _, c := range [][2]float32{{0.5, 0.25}, {0, 0}, {1, 1}, {0.123456, -0.01}, {0.9999, 1.2}} {
		x, y, ok := unpackRef(packRef(c[0], c[1]))
		if !ok || x != c[0] || y != c[1] {
			t.Errorf("round trip of %v = %v, %v, %v", c, x, y, ok)
		}
	}
	// A negative x would collide with the resolved flag, so it is clamped.
	if x, _, ok := unpackRef(packRef(-0.5, 0.5)); !ok || x != 0 {
		t.Errorf("negative x = %v, %v", x, ok)
	}
	if _, _, ok := unpackRef(missingRef); ok {
		t.Error("missingRef unpacked as a position")
	}
	if _, _, ok := unpackRef(123456789); ok {
		t.Error("an unresolved id unpacked as a position")
	}
	if missingRef&refResolved == 0 {
		t.Error("missingRef is not marked resolved")
	}
}

func TestSweepWithSmallBlocks(t *testing.T) {
	// Blocks of 3 references: several blocks per way, a short last block, and
	// blocks with nothing to resolve in a given chunk, which are not written back.
	old := refPiece
	defer func() { refPiece = old }()
	for _, piece := range []int64{1, 2, 3, 5, 7} {
		refPiece = piece
		t.Run("piece", func(t *testing.T) {
			sweepMode = true
			defer func() { sweepMode = false }()
			testReadManyBlocksInOrder(t)
			testReadSampleFile(t)
			testWaysUseNodesFromAnotherFile(t)
		})
	}
}

func TestMortonKey(t *testing.T) {
	const c = 1 << mortonZoom
	// A box whose centre is in cell (x, y) of the zoom 14 grid.
	at := func(x, y int) uint32 {
		fx, fy := (float32(x)+0.5)/c, (float32(y)+0.5)/c
		return mortonKey([4]float32{fx, fy, fx, fy})
	}
	for _, tc := range []struct {
		x, y int
		want uint32
	}{{0, 0, 0}, {1, 0, 1}, {0, 1, 2}, {1, 1, 3}, {2, 0, 4}, {3, 3, 15}, {c - 1, c - 1, 1<<28 - 1}} {
		if got := at(tc.x, tc.y); got != tc.want {
			t.Errorf("key of cell (%d,%d) = %d, want %d", tc.x, tc.y, got, tc.want)
		}
	}
	// Outside the world is clamped, not wrapped.
	if got := mortonKey([4]float32{-1, -1, -1, -1}); got != 0 {
		t.Errorf("key below the world = %d, want 0", got)
	}
	if got := mortonKey([4]float32{2, 2, 2, 2}); got != 1<<28-1 {
		t.Errorf("key above the world = %d", got)
	}
	// Every cell of a coarser tile is contiguous: all the zoom 14 cells inside
	// one zoom 12 tile share their key's high bits.
	base := at(40, 80) >> 4
	for x := 40; x < 44; x++ {
		for y := 80; y < 84; y++ {
			if at(x, y)>>4 != base {
				t.Fatalf("cell (%d,%d) is outside the key range of its zoom 12 tile", x, y)
			}
		}
	}
}

func TestReorderGroupsWaysByLocation(t *testing.T) {
	// Ways alternate between two far apart places in id order, so before the
	// reorder neighbours in the file are from different places. Afterwards each
	// place is one contiguous run.
	var ns []tnode
	var ws []tway
	for i := int64(0); i < 40; i++ {
		lon := int32(-870000000)
		if i%2 == 1 {
			lon = -1000000000 // about 13 degrees west
		}
		a, b := 2*i+1, 2*i+2
		ns = append(ns,
			tnode{a, int32(300000000 + i*1000), lon + int32(i*1000), nil},
			tnode{b, int32(300000000 + i*1000), lon + int32(i*1000) + 500, nil})
		ws = append(ws, tway{id: 1000 + i, tags: map[string]string{"highway": "residential"}, refs: []int64{a, b}})
	}
	path := writePBF(t, "two.osm.pbf", newBlock().nodes(ns).ways(ws))

	// One partition, so the order inside it is the whole job: with several, the
	// two places might simply be dealt to different partitions.
	testParts = 1
	defer func() { testParts = 3 }()
	for _, reorder := range []bool{false, true} {
		sweepMode, reorderMode = false, reorder
		d := readAll(t, path)
		sweepMode, reorderMode = false, false

		type placed struct {
			start uint64
			west  bool
		}
		var all []placed
		for i, w := range d.ways {
			line := d.Geom(i).(orb.LineString)
			all = append(all, placed{w.RefStart, line[0][0] < 0.25}) // x below 0.25 is west of about -90
		}
		sort.Slice(all, func(i, j int) bool { return all[i].start < all[j].start })
		switches := 0
		for i := 1; i < len(all); i++ {
			if all[i].west != all[i-1].west {
				switches++
			}
		}
		if reorder && switches != 1 {
			t.Errorf("after reorder the file switches place %d times, want 1", switches)
		}
		if !reorder && switches < 10 {
			t.Errorf("without reorder the file switches place only %d times; the test data is not interleaved", switches)
		}
	}
}

func TestReorderIsSkippedForSmallReferences(t *testing.T) {
	d := readAll(t, sampleFile(t)) // default budget: the references are far below the threshold
	var starts []uint64
	for _, w := range d.ways {
		starts = append(starts, w.RefStart)
	}
	if !sort.SliceIsSorted(starts, func(i, j int) bool { return starts[i] < starts[j] }) {
		t.Errorf("small references were reordered: starts %v", starts)
	}
}

func TestReorderWithManyChunksAndPartitions(t *testing.T) {
	old, oldW := reorderChunk, reorderWriteBuf
	defer func() { reorderChunk, reorderWriteBuf = old, oldW }()
	reorderChunk, reorderWriteBuf = 7, 64 // many chunks, and writes smaller than a partition
	for _, parts := range []int{1, 2, 5, 17} {
		sweepMode, reorderMode = false, true
		func() {
			defer func() { sweepMode, reorderMode = false, false }()
			var ns []tnode
			var ws []tway
			for i := int64(0); i < 300; i++ {
				ns = append(ns, tnode{i + 1, int32(300000000 + (i*7919)%100000*100), int32(-870000000 + (i*104729)%100000*100), nil})
			}
			for i := int64(1); i < 300; i++ {
				ws = append(ws, tway{id: 5000 + i, tags: map[string]string{"highway": "residential"}, refs: []int64{i, i + 1, 1 + (i*13)%299}})
			}
			path := writePBF(t, "chunks.osm.pbf", newBlock().nodes(ns).ways(ws))
			// The reference answer: the same file, not reordered.
			sweepMode, reorderMode = false, false
			want := readAll(t, path)
			sweepMode, reorderMode = false, true
			d, err := NewData(t.TempDir(), 3)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			d.SetMemoryBudget(1 << 30)
			d.reorderMin, d.reorderParts = -1, parts
			st := progress.Start("t", "b", 0)
			for _, pass := range []func(*Data, string, *progress.Stage) error{(*Data).ReadRelations, (*Data).ReadNodes, (*Data).ReadWays} {
				if err := pass(d, path, st); err != nil {
					t.Fatal(err)
				}
			}
			st.Finish()
			if err := d.Finalize(); err != nil {
				t.Fatal(err)
			}
			if err := d.Resolve(progress.Start); err != nil {
				t.Fatal(err)
			}
			if err := d.ReleaseNodes(); err != nil {
				t.Fatal(err)
			}
			if err := d.Reorder(progress.Start); err != nil {
				t.Fatal(err)
			}
			if len(d.ways) != len(want.ways) {
				t.Fatalf("parts %d: %d ways, want %d", parts, len(d.ways), len(want.ways))
			}
			for i := range want.ways {
				a, b := want.Geom(i), d.Geom(i)
				if !reflect.DeepEqual(a, b) {
					t.Fatalf("parts %d: way %d geometry changed:\n%v\n%v", parts, i, a, b)
				}
				if want.ways[i].Box != d.ways[i].Box || want.ways[i].Kind != d.ways[i].Kind {
					t.Fatalf("parts %d: way %d metadata changed", parts, i)
				}
			}
			// Every reference is used exactly once: the new file is the same size.
			var slots uint64
			for _, w := range d.ways {
				slots += uint64(w.RefCount)
			}
			if int64(len(d.refMap)) != int64(slots)*8 {
				t.Errorf("parts %d: file is %d bytes, want %d", parts, len(d.refMap), slots*8)
			}
		}()
	}
}
