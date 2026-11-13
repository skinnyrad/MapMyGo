package osm

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"unsafe"

	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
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

// world is where a node at the given position (degrees * 1e7) is stored: its
// world coordinates rounded to the fixed-point grid.
func world(lat7, lon7 int32) orb.Point {
	p := feature.LonLatToWorld(float64(lon7)/1e7, float64(lat7)/1e7)
	return orb.Point{unfixX(fixX(p[0])), unfixY(fixY(p[1]))}
}

// near compares positions to well under the fixed-point resolution (2^-32).
func near(a, b orb.Point) bool {
	return math.Abs(a[0]-b[0]) < 1e-9 && math.Abs(a[1]-b[1]) < 1e-9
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
	// Ways: 10, 11 and 12 are kept, and 14, a shop, for its point of interest. 13
	// loses a node and is not drawable.
	var ids []int64
	for _, w := range d.ways {
		ids = append(ids, w.ID)
	}
	if len(ids) != 4 || ids[0] != 10 || ids[1] != 11 || ids[2] != 12 || ids[3] != 14 {
		t.Fatalf("kept ways = %v, want [10 11 12 14]", ids)
	}
	if d.ways[0].Version != 2 {
		t.Errorf("way 10 version = %d, want 2", d.ways[0].Version)
	}
	if d.ways[2].Kind != NoKind {
		t.Errorf("way 12 is only a member, kind = %d", d.ways[2].Kind)
	}
	if !d.ways[1].isArea() {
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
	for _, c := range [][2]float64{{0.5, 0.25}, {0, 0}, {0.123456789, 0.987654321}, {0.9999, 0.0001}, {0.27, 0.40}} {
		x, y, ok := unpackRef(packRef(c[0], c[1]))
		if !ok || math.Abs(x-c[0]) > 2.4e-10 || math.Abs(y-c[1]) > 1.2e-10 { // half a step in x (2^-32) and in y (2^-33)
			t.Errorf("round trip of %v = %v, %v, %v", c, x, y, ok)
		}
	}
	// A position outside the world is clamped to its edge, never wrapped, and never
	// mistaken for a missing node.
	if x, _, ok := unpackRef(packRef(-0.5, 0.5)); !ok || x != 0 {
		t.Errorf("negative x = %v, %v", x, ok)
	}
	if x, y, ok := unpackRef(packRef(2, 2)); !ok || x < 0.9999999 || y < 0.9999999 {
		t.Errorf("x and y above the world = %v, %v, %v", x, y, ok)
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

// The reason for fixed point: float32 world coordinates snapped every vertex to
// a grid of about a metre. Across the US South extract the position must now be
// kept to a couple of centimetres.
func TestStoredPositionsAreAccurate(t *testing.T) {
	const circumference = 40075016.686
	r := rand.New(rand.NewSource(5))
	worst, sum := 0.0, 0.0
	const n = 200000
	for i := 0; i < n; i++ {
		lon, lat := -108.9+35.2*r.Float64(), 25+16*r.Float64()
		p := feature.LonLatToWorld(lon, lat)
		x, y, ok := unpackRef(packRef(p[0], p[1]))
		if !ok {
			t.Fatal("a valid position unpacked as missing")
		}
		ground := math.Hypot(x-p[0], y-p[1]) * circumference * math.Cos(lat*math.Pi/180)
		worst, sum = math.Max(worst, ground), sum+ground
	}
	if worst > 0.03 {
		t.Errorf("worst position error is %.3f m, want under 3 cm (float32 gave 0.75 m)", worst)
	}
	t.Logf("position error over %d points: mean %.4f m, worst %.4f m", n, sum/n, worst)

	// Two nodes 0.4 m apart stay apart. float32 would have merged many such pairs.
	a, b := feature.LonLatToWorld(-87.0, 33.0), feature.LonLatToWorld(-87.0000043, 33.0)
	if packRef(a[0], a[1]) == packRef(b[0], b[1]) {
		t.Error("nodes 0.4 m apart were stored as the same position")
	}
}

func TestPointFeaturesKeepFullPrecision(t *testing.T) {
	n := tnode{id: 1, lat: 330000001, lon: -870000003, tags: map[string]string{"place": "city", "name": "Pointville"}}
	d := readAll(t, writePBF(t, "pt.osm.pbf", newBlock().nodes([]tnode{n})))
	if len(d.points) != 1 {
		t.Fatalf("points = %d", len(d.points))
	}
	got := d.Geom(len(d.ways) + len(d.mem)).(orb.Point)
	want := feature.LonLatToWorld(-87.0000003, 33.0000001)
	// Within the fixed-point step, far finer than the float32 grid of ~1e-8 in world units.
	if math.Abs(got[0]-want[0]) > 3e-10 || math.Abs(got[1]-want[1]) > 3e-10 {
		t.Errorf("point = %v, want %v", got, want)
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

// rect returns four corner nodes of a rectangle whose lower left is (lat, lon),
// in degrees * 1e7, and a closed way's references through them.
func rect(firstID int64, lat, lon, dLat, dLon int32) ([]tnode, []int64) {
	ns := []tnode{
		{firstID, lat, lon, nil}, {firstID + 1, lat + dLat, lon, nil},
		{firstID + 2, lat + dLat, lon + dLon, nil}, {firstID + 3, lat, lon + dLon, nil},
	}
	return ns, []int64{firstID, firstID + 1, firstID + 2, firstID + 3, firstID}
}

// metres of latitude and of longitude (at 33 degrees north) in degrees * 1e7.
func latUnits(m float64) int32 { return int32(m / 111320 * 1e7) }
func lonUnits(m float64) int32 { return int32(m / (111320 * math.Cos(33*math.Pi/180)) * 1e7) }

func testAreaZoomsOfWays(t *testing.T) {
	var ns []tnode
	var ws []tway
	add := func(id int64, side float64, tags map[string]string, lat, lon int32) {
		n, refs := rect(id*10, lat, lon, latUnits(side), lonUnits(side))
		ns = append(ns, n...)
		ws = append(ws, tway{id: id, tags: tags, refs: refs})
	}
	// Sizes from a shed to a big lake; ids are kept in step with the node ids.
	add(1, 10, map[string]string{"building": "yes"}, 330000000, -870000000)
	add(2, 100, map[string]string{"building": "yes"}, 330100000, -870000000)
	add(3, 500, map[string]string{"building": "yes"}, 330200000, -870000000)
	add(4, 20000, map[string]string{"natural": "water"}, 331000000, -871000000)
	add(5, 300, map[string]string{"landuse": "residential"}, 332000000, -870000000)    // small residential: the kind's own zoom
	add(6, 5000, map[string]string{"landuse": "residential"}, 333000000, -872000000)   // big: by area
	add(7, 1000, map[string]string{"landuse": "commercial"}, 334000000, -870000000)    // no area rule
	add(8, 400, map[string]string{"leisure": "nature_reserve"}, 335000000, -870000000) // no area rule (park)
	ns = append(ns, tnode{9000, 336000000, -870000000, nil}, tnode{9001, 336010000, -870000000, nil})
	ws = append(ws, tway{id: 9, tags: map[string]string{"highway": "residential"}, refs: []int64{9000, 9001}})

	d := readAll(t, writePBF(t, "areas.osm.pbf", newBlock().nodes(ns).ways(ws)))
	got := map[int64]int{}
	for i, w := range d.ways {
		got[w.ID] = d.AreaZoom(i)
		poly, ok := d.Geom(i).(orb.Polygon)
		if !ok {
			continue
		}
		// An independent calculation from the geometry the tiler will see.
		kind := classify.Kinds[w.Kind]
		want := classify.AreaZoom(kind.Area, ringArea(poly[0]))
		if int(want) != d.AreaZoom(i) {
			t.Errorf("way %d (%s/%s): area zoom %d, want %d from its geometry", w.ID, kind.Layer, kind.Name(), d.AreaZoom(i), want)
		}
	}
	// The sizes themselves: a shed is zoom 14, a 500 m building is much earlier, and so on.
	if got[1] != 14 {
		t.Errorf("a 10 m building = %d, want 14", got[1])
	}
	if !(got[3] < got[2] && got[2] < got[1]) {
		t.Errorf("building zooms by size 10/100/500 m: %d %d %d: a bigger building must appear earlier", got[1], got[2], got[3])
	}
	if got[4] < 1 || got[4] > 8 {
		t.Errorf("a 20 km lake = %d, want an early zoom", got[4])
	}
	if got[5] != 0 {
		t.Errorf("small residential land = %d, want 0 (the kind's own zoom)", got[5])
	}
	if got[6] == 0 || got[6] >= 14 {
		t.Errorf("big residential land = %d, want an early zoom by area", got[6])
	}
	for _, id := range []int64{7, 8, 9} {
		if got[id] != 0 {
			t.Errorf("way %d has no area rule but got zoom %d", id, got[id])
		}
	}
}

func TestAreaZoomsOfWays(t *testing.T) { eachMode(t, testAreaZoomsOfWays) }

// A multipolygon's area is its outer rings minus its holes: here a square ring of
// land 4 km across with a hole 3.99 km across, which is a thin strip. Counting
// the outer ring alone would put it at a much earlier zoom.
func TestAreaZoomOfAMultipolygonSubtractsHoles(t *testing.T) {
	outer, orefs := rect(100, 330000000, -870000000, latUnits(4000), lonUnits(4000))
	inner, irefs := rect(200, 330000000+latUnits(5), -870000000+lonUnits(5), latUnits(3990), lonUnits(3990))
	ns := append(outer, inner...)
	ws := []tway{{id: 1, refs: orefs}, {id: 2, refs: irefs}}
	rel := trel{id: 10, tags: map[string]string{"type": "multipolygon", "building": "yes"}, outer: []int64{1}, inner: []int64{2}}
	d := readAll(t, writePBF(t, "mp.osm.pbf", newBlock().nodes(ns).ways(ws).rels([]trel{rel})))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	if len(d.mem) != 1 {
		t.Fatalf("%d relation features", len(d.mem))
	}
	mp := d.mem[0].Geom.(orb.MultiPolygon)
	withHole := multiPolygonArea(mp)
	outerOnly := ringArea(mp[0][0])
	if !(withHole < outerOnly*0.01) {
		t.Fatalf("area with the hole %v is not a sliver of the outer area %v", withHole, outerOnly)
	}
	want := classify.AreaZoom(classify.ByArea, withHole)
	if got := d.mem[0].AreaZoom; got != want {
		t.Errorf("area zoom = %d, want %d (from the area with the hole)", got, want)
	}
	if outerZoom := classify.AreaZoom(classify.ByArea, outerOnly); outerZoom == want {
		t.Errorf("the test does not tell the hole from no hole: both give zoom %d", want)
	}
	if d.AreaZoom(len(d.ways)) != int(want) {
		t.Errorf("Data.AreaZoom of the relation = %d, want %d", d.AreaZoom(len(d.ways)), want)
	}
}

func extrasMap(blob []byte) map[string]string {
	m := map[string]string{}
	classify.ReadExtras(blob, func(k classify.Key, v string) { m[k.String()] = v })
	return m
}

// Ways keep their names and attributes: each way's blob must be its own, whichever
// block it came from, so many small blocks (merged in order, each with its own
// offsets) are read.
func testWaysKeepTheirExtras(t *testing.T) {
	var blocks []*tblock
	var ns []tnode
	for id := int64(1); id <= 400; id++ {
		ns = append(ns, tnode{id, int32(300000000 + id*100), int32(-870000000 + id*100), nil})
	}
	blocks = append(blocks, newBlock().nodes(ns))
	type want struct {
		name, ref, surface string
		none               bool
	}
	wants := map[int64]want{}
	var ws []tway
	for k := int64(1); k < 399; k += 2 {
		id := 1000 + k
		tags := map[string]string{"highway": "residential"}
		switch (k / 2) % 4 {
		case 0: // nothing to keep
			wants[id] = want{none: true}
		case 1:
			tags["name"] = fmt.Sprintf("Street %d", id)
			wants[id] = want{name: tags["name"]}
		case 2:
			tags["ref"], tags["surface"] = fmt.Sprintf("R%d", id), "gravel"
			wants[id] = want{ref: tags["ref"], surface: "unpaved"}
		case 3:
			tags["name"], tags["ref"] = fmt.Sprintf("Road %d", id), "X"
			wants[id] = want{name: tags["name"], ref: "X"}
		}
		ws = append(ws, tway{id: id, tags: tags, refs: []int64{k, k + 1}})
	}
	for lo := 0; lo < len(ws); lo += 7 {
		blocks = append(blocks, newBlock().ways(ws[lo:min(lo+7, len(ws))]))
	}
	d := readAll(t, writePBF(t, "extras.osm.pbf", blocks...))
	if len(d.ways) != len(ws) {
		t.Fatalf("%d ways, want %d", len(d.ways), len(ws))
	}
	for i, w := range d.ways {
		got, want := extrasMap(d.Extras(i)), wants[w.ID]
		if want.none {
			if d.Extras(i) != nil {
				t.Fatalf("way %d should have no extras, has %v", w.ID, got)
			}
			continue
		}
		if got["name"] != want.name || got["ref"] != want.ref || got["surface"] != want.surface {
			t.Fatalf("way %d extras = %v, want %+v", w.ID, got, want)
		}
	}
}

func TestWaysKeepTheirExtras(t *testing.T) { eachMode(t, testWaysKeepTheirExtras) }

// A way that is only used by a relation keeps nothing, and a relation keeps its
// own name and attributes.
func TestRelationsKeepTheirExtras(t *testing.T) {
	outer, orefs := rect(100, 330000000, -870000000, latUnits(400), lonUnits(400))
	rel := trel{id: 10, tags: map[string]string{"type": "multipolygon", "natural": "water", "name": "Lake Test"}, outer: []int64{1}}
	d := readAll(t, writePBF(t, "relx.osm.pbf", newBlock().nodes(outer).ways([]tway{{id: 1, refs: orefs}}).rels([]trel{rel})))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	if len(d.mem) != 2 {
		t.Fatalf("%d relation features, want the lake and its name", len(d.mem))
	}
	i := len(d.ways)
	if got := extrasMap(d.Extras(i)); got["name"] != "Lake Test" {
		t.Errorf("relation extras = %v", got)
	}
	if d.Name(len(d.ways)+1) != "Lake Test" {
		t.Errorf("the lake's name label is %q", d.Name(len(d.ways)+1))
	}
	if d.Name(len(d.ways)) != "" {
		t.Errorf("the polygon itself has no label name, got %q", d.Name(len(d.ways)))
	}
	label := d.mem[1]
	if classify.Kinds[label.Kind].Layer != "water_name" || classify.Kinds[label.Kind].Geom != classify.Point {
		t.Errorf("second feature is %+v, want a water_name point", classify.Kinds[label.Kind])
	}
	if d.Extras(0) != nil {
		t.Errorf("a member-only way kept extras: %v", extrasMap(d.Extras(0)))
	}
}

func kindName(d *Data, i int) string {
	k := classify.Kinds[d.Kind(i)]
	return k.Layer + "/" + k.Name()
}

// A node can be several features: an address and a shop share one blob of extras.
func testNodesWriteEveryKindTheyAre(t *testing.T) {
	d := readAll(t, writePBF(t, "pts.osm.pbf", newBlock().nodes([]tnode{
		{1, 300000000, -870000000, map[string]string{"addr:housenumber": "12", "shop": "bakery", "name": "Buns", "layer": "-1", "indoor": "yes", "level": "2"}},
		{2, 300010000, -870000000, map[string]string{"place": "city", "name": "Bigtown", "population": "600000"}},
		{3, 300020000, -870000000, map[string]string{"natural": "peak", "name": "Mount X", "ele": "1000.7"}},
		{4, 300030000, -870000000, map[string]string{"amenity": "restaurant"}},
		{5, 300040000, -870000000, map[string]string{"foo": "bar"}},
	})))
	if len(d.points) != 5 {
		t.Fatalf("%d points, want 5 (a house number and a shop from one node, a city, a peak, a restaurant)", len(d.points))
	}
	first := len(d.ways) + len(d.mem)
	got := []string{}
	for i := first; i < d.Len(); i++ {
		got = append(got, kindName(d, i))
	}
	want := []string{"housenumber/housenumber", "poi/shop", "place/city", "mountain_peak/peak", "poi/restaurant"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	if d.Name(first) != "12" || d.Name(first+1) != "Buns" || d.Name(first+2) != "Bigtown" {
		t.Errorf("names = %q %q %q", d.Name(first), d.Name(first+1), d.Name(first+2))
	}
	shop := extrasMap(d.Extras(first + 1))
	for k, v := range map[string]string{"class": "shop", "subclass": "bakery", "rank": "18", "layer": "-1", "indoor": "1", "level": "2"} {
		if shop[k] != v {
			t.Errorf("shop %s = %q, want %q", k, shop[k], v)
		}
	}
	if c := extrasMap(d.Extras(first + 2)); c["rank"] != "4" { // 600000 people: rank 3 + ... see placeRank
		if c["rank"] == "" {
			t.Errorf("city has no rank: %v", c)
		}
	}
	if p := extrasMap(d.Extras(first + 3)); p["ele"] != "1000" || p["ele_ft"] != "3280" {
		t.Errorf("peak = %v", p)
	}
	if r := extrasMap(d.Extras(first + 4)); r["class"] != "restaurant" || r["rank"] != "25" {
		t.Errorf("restaurant = %v", r)
	}
	if d.Extras(first) == nil || &d.Extras(first)[0] != &d.Extras(first + 1)[0] {
		t.Error("the kinds of one node should share its extras")
	}
}

func TestNodesWriteEveryKindTheyAre(t *testing.T) { testNodesWriteEveryKindTheyAre(t) }

// A way's point kinds are placed at the centre of its polygon once the nodes are known.
func testWayLabelsAreAtTheCentre(t *testing.T) {
	// A 100 m square, so the centre is easy to check, and a 100 x 300 m lake.
	sq, sqrefs := rect(100, 330000000, -870000000, latUnits(100), lonUnits(100))
	lake, lakerefs := rect(200, 330100000, -870000000, latUnits(300), lonUnits(100))
	ns := append(sq, lake...)
	ns = append(ns, tnode{300, 330200000, -870000000, nil}, tnode{301, 330200000, -869999000, nil})
	ws := []tway{
		{id: 1, tags: map[string]string{"building": "yes", "addr:housenumber": "7", "shop": "x", "name": "Shop"}, refs: sqrefs},
		{id: 2, tags: map[string]string{"natural": "water", "name": "Mere"}, refs: lakerefs},
		{id: 3, tags: map[string]string{"amenity": "school"}, refs: []int64{300, 301}}, // an open way
		{id: 4, tags: map[string]string{"shop": "unclosed", "highway": "residential"}, refs: []int64{300, 301}},
	}
	d := readAll(t, writePBF(t, "wl.osm.pbf", newBlock().nodes(ns).ways(ws)))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	byKind := map[string][]int{}
	for i := len(d.ways) + len(d.mem); i < d.Len(); i++ {
		byKind[kindName(d, i)] = append(byKind[kindName(d, i)], i)
	}
	for _, k := range []string{"housenumber/housenumber", "poi/shop", "water_name/lake", "poi/school"} {
		if len(byKind[k]) < 1 {
			t.Fatalf("no %s point; got %v", k, byKind)
		}
	}
	if len(byKind["poi/shop"]) != 2 {
		t.Errorf("%d shop points, want 2 (the building and the road)", len(byKind["poi/shop"]))
	}
	check := func(i int, wantLat7, wantLon7 int32, what string) {
		g := d.Geom(i).(orb.Point)
		w := world(wantLat7, wantLon7)
		if math.Abs(g[0]-w[0]) > 2e-8 || math.Abs(g[1]-w[1]) > 2e-8 { // ~1 m at world scale 1
			t.Errorf("%s at %v, want %v", what, g, w)
		}
	}
	check(byKind["housenumber/housenumber"][0], 330000000+latUnits(50), -870000000+lonUnits(50), "house number")
	check(byKind["water_name/lake"][0], 330100000+latUnits(150), -870000000+lonUnits(50), "lake name")
	if d.Name(byKind["housenumber/housenumber"][0]) != "7" || d.Name(byKind["water_name/lake"][0]) != "Mere" || d.Name(byKind["poi/school"][0]) != "" {
		t.Errorf("names %q %q %q", d.Name(byKind["housenumber/housenumber"][0]), d.Name(byKind["water_name/lake"][0]), d.Name(byKind["poi/school"][0]))
	}
	// A way kept only for its labels is not drawn.
	for _, w := range d.ways {
		if w.ID == 1 && w.Kind == NoKind {
			t.Error("the building lost its own kind")
		}
	}
}

func TestWayLabelsAreAtTheCentre(t *testing.T) { eachMode(t, testWayLabelsAreAtTheCentre) }

func TestCentroid(t *testing.T) {
	ring := []orb.Point{{0, 0}, {4, 0}, {4, 2}, {0, 2}, {0, 0}}
	if c, ok := centroid(ring); !ok || c != (orb.Point{2, 1}) {
		t.Errorf("rectangle centre = %v, %v", c, ok)
	}
	// An L shape: the centre is the area-weighted one, not the mean of the vertices.
	l := []orb.Point{{0, 0}, {3, 0}, {3, 1}, {1, 1}, {1, 3}, {0, 3}, {0, 0}}
	c, _ := centroid(l)
	if math.Abs(c[0]-1.1) > 1e-9 || math.Abs(c[1]-1.1) > 1e-9 {
		t.Errorf("L centre = %v, want (1.1, 1.1)", c)
	}
	if c, ok := centroid([]orb.Point{{0, 0}, {2, 2}}); !ok || c != (orb.Point{1, 1}) {
		t.Errorf("line centre = %v", c)
	}
	if _, ok := centroid(nil); ok {
		t.Error("no points has no centre")
	}
}

// The same way in two inputs is one way, and so one label: the record of the
// version that was dropped must not be placed.
func TestDuplicateWaysPlaceOneLabel(t *testing.T) {
	sq, refs := rect(100, 330000000, -870000000, latUnits(100), lonUnits(100))
	mk := func(name string, version int32, number string) string {
		return writePBF(t, name, newBlock().nodes(sq).ways([]tway{{id: 5, version: version, tags: map[string]string{"building": "yes", "addr:housenumber": number}, refs: refs}}))
	}
	d := readAll(t, mk("v1.osm.pbf", 1, "1"), mk("v2.osm.pbf", 2, "2"))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	var numbers []string
	for i := len(d.ways) + len(d.mem); i < d.Len(); i++ {
		if kindName(d, i) == "housenumber/housenumber" {
			numbers = append(numbers, d.Name(i))
		}
	}
	if len(numbers) != 1 || numbers[0] != "2" {
		t.Errorf("house numbers = %v, want just the newer version's [2]", numbers)
	}
}

func boundaryLevels(d *Data) []int {
	var out []int
	for _, m := range d.mem {
		if classify.Kinds[m.Kind].Layer == "boundary" {
			out = append(out, int(m.Attr))
		}
	}
	sort.Ints(out)
	return out
}

// Boundaries are the ways of administrative relations at the lowest level of the
// relations they are in, and ways tagged as boundaries; maritime ones are left
// out, a disputed one is marked, and a boundary that is also a road is both.
func testAdministrativeBoundaries(t *testing.T) {
	var ns []tnode
	for id := int64(1); id <= 20; id++ {
		ns = append(ns, tnode{id, int32(300000000 + id*1000), int32(-870000000 + id*1000), nil})
	}
	ws := []tway{
		{id: 1, refs: []int64{1, 2}}, // in a level 6 and a level 4 relation: level 4
		{id: 2, refs: []int64{3, 4}}, // only in a level 8 relation
		{id: 3, tags: map[string]string{"boundary": "administrative", "admin_level": "2", "disputed": "yes"}, refs: []int64{5, 6}},
		{id: 4, tags: map[string]string{"boundary": "administrative", "admin_level": "2", "maritime": "yes"}, refs: []int64{7, 8}},
		{id: 5, tags: map[string]string{"boundary": "administrative", "highway": "residential"}, refs: []int64{9, 10}}, // no level: 11; also a road
		{id: 6, refs: []int64{11, 12}}, // no relation: nothing
		{id: 7, tags: map[string]string{"boundary": "administrative", "admin_level": "6"}, refs: []int64{13, 14}}, // tag 6, relation 3: 3
	}
	rels := []trel{
		{id: 100, tags: map[string]string{"type": "boundary", "boundary": "administrative", "admin_level": "6"}, outer: []int64{1}},
		{id: 101, tags: map[string]string{"type": "boundary", "boundary": "administrative", "admin_level": "4"}, outer: []int64{1}},
		{id: 102, tags: map[string]string{"type": "boundary", "boundary": "administrative", "admin_level": "8"}, outer: []int64{2}},
		{id: 103, tags: map[string]string{"type": "boundary", "boundary": "administrative", "admin_level": "3"}, outer: []int64{7}},
		{id: 104, tags: map[string]string{"type": "route", "route": "bus"}, outer: []int64{6}},
	}
	d := readAll(t, writePBF(t, "adm.osm.pbf", newBlock().nodes(ns).ways(ws).rels(rels)))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	got := boundaryLevels(d)
	want := []int{2, 3, 4, 8, 11}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("boundary levels = %v, want %v", got, want)
	}
	for _, m := range d.mem {
		k := classify.Kinds[m.Kind]
		if k.Layer != "boundary" {
			continue
		}
		if _, ok := m.Geom.(orb.LineString); !ok {
			t.Errorf("boundary geometry is %T", m.Geom)
		}
		if k.Name() != classify.Kinds[classify.BoundaryKind(m.Attr)].Name() {
			t.Errorf("level %d has kind %s", m.Attr, k.Name())
		}
		isDisputed := extrasMap(m.Extras)["disputed"] == "1"
		if isDisputed != (m.Attr == 2) {
			t.Errorf("level %d disputed = %v", m.Attr, isDisputed)
		}
	}
	// The residential road is still a road.
	i, ok := d.wayIndex(5)
	if !ok || d.ways[i].Kind == NoKind || classify.Kinds[d.ways[i].Kind].Layer != "transportation" {
		t.Errorf("way 5 lost its road kind: %+v", d.ways[i])
	}
}

func TestAdministrativeBoundaries(t *testing.T) { eachMode(t, testAdministrativeBoundaries) }

// The same boundary way in two inputs is one line.
func TestDuplicateBoundaryWaysArePlacedOnce(t *testing.T) {
	ns := []tnode{{1, 300000000, -870000000, nil}, {2, 300001000, -870000000, nil}}
	mk := func(name string, version int32, level string) string {
		return writePBF(t, name, newBlock().nodes(ns).ways([]tway{{id: 9, version: version, tags: map[string]string{"boundary": "administrative", "admin_level": level}, refs: []int64{1, 2}}}))
	}
	d := readAll(t, mk("b1.osm.pbf", 1, "6"), mk("b2.osm.pbf", 2, "4"))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	if got := boundaryLevels(d); !reflect.DeepEqual(got, []int{4}) {
		t.Errorf("levels = %v, want one boundary at the lowest level [4]", got)
	}
}

// The centre of a way's label, worked out while the ways are measured, is the
// area centre of its polygon (not the mean of its points) and the mean for a line.
func testLabelCentreOfAnLShapeIsTheAreaCentre(t *testing.T) {
	u := int32(10000)
	base := [2]int32{330000000, -870000000}
	corner := [][2]int32{{0, 0}, {3, 0}, {3, 1}, {1, 1}, {1, 3}, {0, 3}}
	var ns []tnode
	var refs []int64
	for i, c := range corner {
		ns = append(ns, tnode{int64(i + 1), base[0] + c[0]*u, base[1] + c[1]*u, nil})
		refs = append(refs, int64(i+1))
	}
	refs = append(refs, 1)
	ns = append(ns, tnode{20, base[0] + 5*u, base[1], nil}, tnode{21, base[0] + 5*u, base[1] + 4*u, nil}, tnode{22, base[0] + 5*u, base[1] + 5*u, nil})
	ws := []tway{
		{id: 1, tags: map[string]string{"building": "yes", "addr:housenumber": "1"}, refs: refs},
		{id: 2, tags: map[string]string{"amenity": "school"}, refs: []int64{20, 21, 22}},
	}
	d := readAll(t, writePBF(t, "l.osm.pbf", newBlock().nodes(ns).ways(ws)))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	var ring []orb.Point
	for _, r := range refs {
		c := corner[r-1]
		ring = append(ring, world(base[0]+c[0]*u, base[1]+c[1]*u))
	}
	want, _ := centroid(ring)
	mean := orb.Point{}
	for _, p := range ring[:len(ring)-1] {
		mean[0] += p[0] / 6
		mean[1] += p[1] / 6
	}
	found := 0
	for i := len(d.ways) + len(d.mem); i < d.Len(); i++ {
		g := d.Geom(i).(orb.Point)
		switch kindName(d, i) {
		case "housenumber/housenumber":
			found++
			if math.Abs(g[0]-want[0]) > 1e-9 || math.Abs(g[1]-want[1]) > 1e-9 {
				t.Errorf("L centre %v, want the area centre %v (the vertex mean is %v)", g, want, mean)
			}
		case "poi/school": // a line: the mean of its points
			found++
			w := [2]orb.Point{world(base[0]+5*u, base[1]), world(base[0]+5*u, base[1]+5*u)}
			wantMean := orb.Point{(w[0][0] + world(base[0]+5*u, base[1]+4*u)[0] + w[1][0]) / 3, (w[0][1] + world(base[0]+5*u, base[1]+4*u)[1] + w[1][1]) / 3}
			if math.Abs(g[0]-wantMean[0]) > 1e-9 || math.Abs(g[1]-wantMean[1]) > 1e-9 {
				t.Errorf("line centre %v, want %v", g, wantMean)
			}
		}
	}
	if found != 2 {
		t.Fatalf("found %d label points, want 2", found)
	}
}

func TestLabelCentreOfAnLShapeIsTheAreaCentre(t *testing.T) {
	eachMode(t, testLabelCentreOfAnLShapeIsTheAreaCentre)
}

func TestWayRecIsStill48Bytes(t *testing.T) {
	if n := unsafe.Sizeof(wayRec{}); n != 48 {
		t.Errorf("wayRec is %d bytes; every extra byte costs 55M x that on a big extract", n)
	}
}

// A way that is two things is two features: its second kind has the way's
// geometry, extras and box, and its own area zoom.
func testAWayCanBeTwoFeatures(t *testing.T) {
	sq, refs := rect(100, 330000000, -870000000, latUnits(100), lonUnits(100))
	big, brefs := rect(200, 330100000, -870000000, latUnits(3000), lonUnits(3000))
	ws := []tway{
		{id: 1, tags: map[string]string{"building": "yes", "amenity": "library", "name": "Public Library"}, refs: refs},
		{id: 2, tags: map[string]string{"natural": "wood", "boundary": "national_park", "name": "Big Woods"}, refs: brefs},
		{id: 3, tags: map[string]string{"building": "yes"}, refs: refs}, // one thing
	}
	d := readAll(t, writePBF(t, "two.osm.pbf", newBlock().nodes(append(sq, big...)).ways(ws)))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	if len(d.ways) != 3 || len(d.second) != 2 {
		t.Fatalf("%d ways and %d second kinds, want 3 and 2", len(d.ways), len(d.second))
	}
	for _, c := range []struct {
		id            int64
		first, second string
	}{{1, "building/building", "landuse/library"}, {2, "landcover/wood", "park/national_park"}} {
		wi, _ := d.wayIndex(c.id)
		var si int = -1
		for j, w := range d.second {
			if int(w) == wi {
				si = len(d.ways) + len(d.mem) + len(d.points) + j
			}
		}
		if si < 0 {
			t.Fatalf("way %d has no second feature", c.id)
		}
		if kindName(d, wi) != c.first || kindName(d, si) != c.second {
			t.Errorf("way %d = %s and %s, want %s and %s", c.id, kindName(d, wi), kindName(d, si), c.first, c.second)
		}
		if d.Box(si) != d.Box(wi) || !reflect.DeepEqual(d.Geom(si), d.Geom(wi)) {
			t.Errorf("way %d: the second feature does not share the way's box and geometry", c.id)
		}
		if got := extrasMap(d.Extras(si)); got["name"] != extrasMap(d.Extras(wi))["name"] || got["name"] == "" {
			t.Errorf("way %d: second feature's extras %v", c.id, got)
		}
		if d.Name(si) != "" {
			t.Errorf("a way's name is in its extras, got Name %q", d.Name(si))
		}
	}
	// The area zoom is the second kind's own: a 3 km wood has a landcover zoom, and
	// its park (no area rule) none.
	wi, _ := d.wayIndex(2)
	if d.AreaZoom(wi) == 0 {
		t.Error("the wood has no area zoom")
	}
	for j, w := range d.second {
		if int(w) == wi && d.AreaZoom(len(d.ways)+len(d.mem)+len(d.points)+j) != 0 {
			t.Error("the park got an area zoom")
		}
	}
}

func TestAWayCanBeTwoFeatures(t *testing.T) { eachMode(t, testAWayCanBeTwoFeatures) }

// A closed way can be a line and a polygon: a roundabout on a piece of landuse.
func TestClosedWayIsALineAndAPolygon(t *testing.T) {
	sq, refs := rect(100, 330000000, -870000000, latUnits(100), lonUnits(100))
	ws := []tway{{id: 1, tags: map[string]string{"highway": "residential", "landuse": "grass"}, refs: refs}}
	d := readAll(t, writePBF(t, "lp.osm.pbf", newBlock().nodes(sq).ways(ws)))
	if len(d.second) != 1 {
		t.Fatalf("%d second kinds", len(d.second))
	}
	si := len(d.ways) + len(d.mem) + len(d.points)
	if _, ok := d.Geom(0).(orb.LineString); !ok {
		t.Errorf("first kind (%s) geometry is %T, want a line", kindName(d, 0), d.Geom(0))
	}
	if _, ok := d.Geom(si).(orb.Polygon); !ok {
		t.Errorf("second kind (%s) geometry is %T, want a polygon", kindName(d, si), d.Geom(si))
	}
}

// A relation drawn as two things gives two features.
func TestRelationsAreEveryKindTheyAre(t *testing.T) {
	outer, orefs := rect(100, 330000000, -870000000, latUnits(2000), lonUnits(2000))
	rel := trel{id: 10, tags: map[string]string{"type": "multipolygon", "building": "yes", "amenity": "library"}, outer: []int64{1}}
	d := readAll(t, writePBF(t, "rk.osm.pbf", newBlock().nodes(outer).ways([]tway{{id: 1, refs: orefs}}).rels([]trel{rel})))
	st := progress.Start("rels", "relations", 0)
	if err := d.BuildRelations(st); err != nil {
		t.Fatal(err)
	}
	st.Finish()
	var got []string
	for _, m := range d.mem {
		if classify.Kinds[m.Kind].Geom != classify.Point {
			got = append(got, classify.Kinds[m.Kind].Layer+"/"+classify.Kinds[m.Kind].Name())
		}
	}
	if !reflect.DeepEqual(got, []string{"building/building", "landuse/library"}) {
		t.Errorf("relation features = %v", got)
	}
}

// Each kind gets its own area zoom from the same polygon.
func TestSecondKindHasItsOwnAreaZoom(t *testing.T) {
	big, refs := rect(100, 330000000, -870000000, latUnits(3000), lonUnits(3000))
	ws := []tway{{id: 1, tags: map[string]string{"building": "yes", "landuse": "residential"}, refs: refs}}
	d := readAll(t, writePBF(t, "az.osm.pbf", newBlock().nodes(big).ways(ws)))
	if len(d.second) != 1 {
		t.Fatalf("%d second kinds", len(d.second))
	}
	si := len(d.ways) + len(d.mem) + len(d.points)
	if kindName(d, 0) != "building/building" || kindName(d, si) != "landuse/residential" {
		t.Fatalf("kinds %s and %s", kindName(d, 0), kindName(d, si))
	}
	if d.AreaZoom(0) == 0 || d.AreaZoom(si) == 0 {
		t.Errorf("area zooms %d and %d: both kinds have an area rule", d.AreaZoom(0), d.AreaZoom(si))
	}
}
