package tiler

// Tile encoding without per-feature allocation. For each feature the encoder
// projects the geometry into tile coordinates, clips it to the tile with its
// buffer, simplifies it, and writes the result straight into Mapbox Vector Tile
// bytes. All working memory lives in an encoder that one worker reuses for
// every tile. The clipping and simplification follow the paulmach/orb routines
// this package used before, so the output is equivalent.

import (
	"math"

	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
)

// layerSlot gives each distinct layer name a small index.
var (
	layerNames []string // slot -> layer name
	kindSlot   []uint8  // classify kind -> layer slot
)

func init() {
	index := map[string]uint8{}
	kindSlot = make([]uint8, len(classify.Kinds))
	for i, k := range classify.Kinds {
		s, ok := index[k.Layer]
		if !ok {
			s = uint8(len(layerNames))
			index[k.Layer] = s
			layerNames = append(layerNames, k.Layer)
		}
		kindSlot[i] = s
	}
	initAttrs()
}

// layerBuf collects the encoded features of one layer in one tile.
type layerBuf struct {
	used     bool
	feats    []byte // encoded Feature messages, each wrapped as field 2
	vals     []byte // encoded Value messages, each wrapped as field 4
	nvals    uint32
	strVals  map[string]uint32
	intVals  map[int64]uint32
	dblVals  map[float64]uint32
	boolVals [2]int32       // value index of false and true; -1 when not used yet
	keyIndex [numKeys]int32 // -1 when the key is not used yet
	keyOrder []int          // keys in first-use order

	// Lines that are to be merged, one group per distinct set of attributes.
	groups   []lineGroup
	nGroups  int
	groupIdx map[string]int // encoded tags -> index in groups
	gkey     []byte
}

// lineGroup collects every line of a layer that has the same attributes, to be
// written as a single feature.
type lineGroup struct {
	point bool    // a group of points, written as one multipoint
	tags  []byte  // the encoded tags they share
	pts   []int32 // x, y of every vertex, in tile units
	ends  []int32 // for each part, the index in pts/2 after its last vertex
}

func (l *layerBuf) reset() {
	l.used = false
	l.feats = l.feats[:0]
	l.vals = l.vals[:0]
	l.nvals = 0
	clear(l.strVals)
	clear(l.intVals)
	clear(l.dblVals)
	l.boolVals = [2]int32{-1, -1}
	for i := range l.keyIndex {
		l.keyIndex[i] = -1
	}
	l.keyOrder = l.keyOrder[:0]
	l.nGroups = 0
	clear(l.groupIdx)
}

// group returns the group for lines with the given encoded tags, starting it if
// there is none yet. The result is valid until the layer is reset.
func (l *layerBuf) group(tags []byte) *lineGroup { return l.groupOf(tags, false) }

// pointGroup is group for points. The key differs from a line group's with the
// same tags by a trailing 0xff, which no complete list of varints ends with.
func (l *layerBuf) pointGroup(tags []byte) *lineGroup { return l.groupOf(tags, true) }

func (l *layerBuf) groupOf(tags []byte, point bool) *lineGroup {
	key := tags
	if point {
		l.gkey = append(append(l.gkey[:0], tags...), 0xff)
		key = l.gkey
	}
	if i, ok := l.groupIdx[string(key)]; ok { // the conversion allocates nothing in a lookup
		return &l.groups[i]
	}
	if l.nGroups == len(l.groups) {
		l.groups = append(l.groups, lineGroup{})
	}
	g := &l.groups[l.nGroups]
	g.point = point
	g.tags = append(g.tags[:0], tags...)
	g.pts, g.ends = g.pts[:0], g.ends[:0]
	l.groupIdx[string(key)] = l.nGroups
	l.nGroups++
	return g
}

func (l *layerBuf) key(k int) uint32 {
	if l.keyIndex[k] < 0 {
		l.keyIndex[k] = int32(len(l.keyOrder))
		l.keyOrder = append(l.keyOrder, k)
	}
	return uint32(l.keyIndex[k])
}

func (l *layerBuf) strValue(s string) uint32 {
	if i, ok := l.strVals[s]; ok {
		return i
	}
	i := l.nvals
	l.nvals++
	l.strVals[s] = i
	// Value.string_value is field 1.
	n := len(s)
	l.vals = appendTag(l.vals, 4, 2)
	l.vals = appendVarint(l.vals, uint64(1+varintLen(uint64(n))+n))
	l.vals = appendTag(l.vals, 1, 2)
	l.vals = appendVarint(l.vals, uint64(n))
	l.vals = append(l.vals, s...)
	return i
}

func (l *layerBuf) intValue(v int64) uint32 {
	if i, ok := l.intVals[v]; ok {
		return i
	}
	i := l.nvals
	l.nvals++
	l.intVals[v] = i
	// Value.sint_value is field 6.
	z := uint64(v<<1) ^ uint64(v>>63)
	l.vals = appendTag(l.vals, 4, 2)
	l.vals = appendVarint(l.vals, uint64(1+varintLen(z)))
	l.vals = appendTag(l.vals, 6, 0)
	l.vals = appendVarint(l.vals, z)
	return i
}

func (l *layerBuf) doubleValue(v float64) uint32 {
	if i, ok := l.dblVals[v]; ok {
		return i
	}
	i := l.nvals
	l.nvals++
	l.dblVals[v] = i
	// Value.double_value is field 3, a fixed 64 bit number.
	b := math.Float64bits(v)
	l.vals = appendTag(l.vals, 4, 2)
	l.vals = appendVarint(l.vals, 9)
	l.vals = appendTag(l.vals, 3, 1)
	for k := 0; k < 8; k++ {
		l.vals = append(l.vals, byte(b>>(8*k)))
	}
	return i
}

func (l *layerBuf) boolValue(v bool) uint32 {
	n := 0
	if v {
		n = 1
	}
	if l.boolVals[n] >= 0 {
		return uint32(l.boolVals[n])
	}
	i := l.nvals
	l.nvals++
	l.boolVals[n] = int32(i)
	// Value.bool_value is field 7.
	l.vals = appendTag(l.vals, 4, 2)
	l.vals = appendVarint(l.vals, 2)
	l.vals = appendTag(l.vals, 7, 0)
	l.vals = append(l.vals, byte(n))
	return i
}

// encoder holds the reusable state for encoding one tile at a time.
type encoder struct {
	layers [32]layerBuf
	order  []int // layer slots in first-use order

	proj  []orb.Point // projected input ring or line
	bufA  []orb.Point // clip ping-pong buffers
	bufB  []orb.Point
	out   []orb.Point // clipped, simplified parts of one feature
	ends  []int       // end offsets of the parts in out
	mask  []byte
	stack []int

	geom  []byte // encoded geometry commands of one feature
	tags  []byte // encoded tags of one feature
	tile  []byte
	ox    float64
	oy    float64
	scale float64

	zoom    int        // zoom of the tile being written
	vis     visibility // which kinds are shown, for the labels; zero in tests that need none
	closed  bool       // the line being written is closed (a ring), so it gets no label
	ltags   []byte
	ring    []orb.Point // scratch for simplifyOuter
	tolSq   float64     // squared simplification tolerance for the current feature; 0 for none
	minArea float64     // smallest polygon kept at this zoom
}

func newEncoder() *encoder {
	e := &encoder{}
	if len(layerNames) > len(e.layers) {
		panic("tiler: too many layers")
	}
	for i := range e.layers {
		e.layers[i].strVals = map[string]uint32{}
		e.layers[i].intVals = map[int64]uint32{}
		e.layers[i].dblVals = map[float64]uint32{}
		e.layers[i].groupIdx = map[string]int{}
		e.layers[i].reset()
	}
	return e
}

// --- protobuf helpers ---

func appendVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func varintLen(v uint64) int {
	n := 1
	for v >= 0x80 {
		v >>= 7
		n++
	}
	return n
}

func appendTag(b []byte, field, wt int) []byte {
	return appendVarint(b, uint64(field<<3|wt))
}

func zigzag32(v int32) uint64 { return uint64(uint32((v << 1) ^ (v >> 31))) }

// --- bounds ---

var tileBound = orb.Bound{Min: orb.Point{-buffer, -buffer}, Max: orb.Point{extent + buffer, extent + buffer}}

const (
	edgeLeft   = 1
	edgeRight  = 2
	edgeBottom = 4
	edgeTop    = 8
)

func bitCode(box *orb.Bound, p orb.Point) int {
	code := 0
	if p[0] < box.Min[0] {
		code |= edgeLeft
	} else if p[0] > box.Max[0] {
		code |= edgeRight
	}
	if p[1] < box.Min[1] {
		code |= edgeBottom
	} else if p[1] > box.Max[1] {
		code |= edgeTop
	}
	return code
}

func intersect(box *orb.Bound, edge int, a, b orb.Point) orb.Point {
	switch {
	case edge&edgeTop != 0:
		return orb.Point{a[0] + (b[0]-a[0])*(box.Max[1]-a[1])/(b[1]-a[1]), box.Max[1]}
	case edge&edgeBottom != 0:
		return orb.Point{a[0] + (b[0]-a[0])*(box.Min[1]-a[1])/(b[1]-a[1]), box.Min[1]}
	case edge&edgeRight != 0:
		return orb.Point{box.Max[0], a[1] + (b[1]-a[1])*(box.Max[0]-a[0])/(b[0]-a[0])}
	default:
		return orb.Point{box.Min[0], a[1] + (b[1]-a[1])*(box.Min[0]-a[0])/(b[0]-a[0])}
	}
}

// project converts world coordinates to tile coordinates and appends them to dst.
func (e *encoder) project(dst []orb.Point, src []orb.Point) []orb.Point {
	for _, p := range src {
		dst = append(dst, orb.Point{(p[0]*e.scale - e.ox) * extent, (p[1]*e.scale - e.oy) * extent})
	}
	return dst
}

// boundsOutside reports whether the points' bounding box misses the tile bound.
// It also returns the box's area, an upper bound on the area of the points'
// ring after clipping and simplification.
func boundsOutside(pts []orb.Point) (outside bool, area float64) {
	if len(pts) == 0 {
		return true, 0
	}
	minX, minY, maxX, maxY := pts[0][0], pts[0][1], pts[0][0], pts[0][1]
	for _, p := range pts[1:] {
		if p[0] < minX {
			minX = p[0]
		} else if p[0] > maxX {
			maxX = p[0]
		}
		if p[1] < minY {
			minY = p[1]
		} else if p[1] > maxY {
			maxY = p[1]
		}
	}
	outside = maxX < tileBound.Min[0] || minX > tileBound.Max[0] || maxY < tileBound.Min[1] || minY > tileBound.Max[1]
	return outside, (maxX - minX) * (maxY - minY)
}

// --- clipping ---

// clipLine clips a line to box and appends each resulting part to out, recording
// the end of each part in ends. It follows the lineclip algorithm.
func clipLine(box *orb.Bound, in []orb.Point, out []orb.Point, ends []int) ([]orb.Point, []int) {
	if len(in) == 0 {
		return out, ends
	}
	part := -1 // index in ends of the part being built, or -1 when none is open
	push := func(p orb.Point) {
		if part < 0 {
			part = len(ends)
			ends = append(ends, 0)
		}
		out = append(out, p)
		ends[part] = len(out)
	}
	next := func() { part = -1 }

	codeA := bitCode(box, in[0])
	last := len(in) - 1
	for i := 1; i <= last; i++ {
		a, b := in[i-1], in[i]
		codeB := bitCode(box, b)
		endCode := codeB
		for {
			if codeA|codeB == 0 {
				push(a)
				if codeB != endCode { // the segment went outside
					push(b)
					if i < last {
						next()
					}
				} else if i == last {
					push(b)
				}
				break
			} else if codeA&codeB != 0 {
				break
			} else if codeA != 0 {
				a = intersect(box, codeA, a, b)
				codeA = bitCode(box, a)
			} else {
				b = intersect(box, codeB, a, b)
				codeB = bitCode(box, b)
			}
		}
		codeA = endCode
	}
	return out, ends
}

// clipRing clips a ring against box and returns the clipped ring, or nil when
// nothing is left. It works in the two scratch buffers and returns them (the
// result is in one of them) so the caller can keep reusing them; the result is
// valid until the next call with the same buffers.
func clipRing(box *orb.Bound, in []orb.Point, bufA, bufB []orb.Point) (res, a, b []orb.Point) {
	if len(in) == 0 {
		return nil, bufA, bufB
	}
	closed := in[0] == in[len(in)-1]
	src := in
	dst := bufA[:0]
	other := bufB
	for edge := 1; edge <= 8; edge <<= 1 {
		dst = dst[:0]
		prev := src[len(src)-1]
		if !closed {
			prev = src[0]
		}
		prevInside := bitCode(box, prev)&edge == 0
		for _, p := range src {
			inside := bitCode(box, p)&edge == 0
			if inside != prevInside {
				dst = append(dst, intersect(box, edge, prev, p))
			}
			if inside {
				dst = append(dst, p)
			}
			prev, prevInside = p, inside
		}
		if len(dst) == 0 {
			return nil, dst, other
		}
		// The next pass reads dst and writes the other buffer. The first pass's
		// source is the caller's slice, which must not be written.
		src = dst
		dst, other = other[:0], dst
	}
	out := src
	if closed && len(out) != 0 && out[0] != out[len(out)-1] {
		out = append(out, out[0])
	}
	return out, out, dst
}

func (e *encoder) clipLine(in []orb.Point) {
	e.out, e.ends = clipLine(&tileBound, in, e.out, e.ends)
}

func (e *encoder) clipRing(in []orb.Point) []orb.Point {
	var res []orb.Point
	res, e.bufA, e.bufB = clipRing(&tileBound, in, e.bufA, e.bufB)
	return res
}

// --- simplification ---

func distSegSq(a, b, p orb.Point) float64 {
	x, y := a[0], a[1]
	dx, dy := b[0]-x, b[1]-y
	if dx != 0 || dy != 0 {
		t := ((p[0]-x)*dx + (p[1]-y)*dy) / (dx*dx + dy*dy)
		if t > 1 {
			x, y = b[0], b[1]
		} else if t > 0 {
			x += dx * t
			y += dy * t
		}
	}
	dx, dy = p[0]-x, p[1]-y
	return dx*dx + dy*dy
}

// simplify runs Douglas-Peucker in place with the tolerance of the feature being
// written, and returns the shortened slice. It does nothing at full detail.
// simplifyOuter simplifies the outer ring of a polygon, but does not let a small
// polygon vanish: tilemaker keeps a playground at zoom 11 as a speck, where plain
// simplification would flatten it to a line. A ring that collapses is simplified
// again with a finer tolerance, down to none.
func (e *encoder) simplifyOuter(r []orb.Point) []orb.Point {
	if e.tolSq == 0 {
		return r
	}
	full := e.tolSq
	defer func() { e.tolSq = full }()
	for _, div := range []float64{1, 16, 256} {
		e.tolSq = full / div
		// simplify works in place on a copy of the ring, so r is intact for the next try
		out := e.simplify(append(e.ring[:0], r...))
		if len(out) >= 4 {
			return out
		}
	}
	return r
}

func (e *encoder) simplify(ls []orb.Point) []orb.Point {
	if len(ls) <= 2 || e.tolSq == 0 {
		return ls
	}
	if cap(e.mask) < len(ls) {
		e.mask = make([]byte, len(ls))
	}
	mask := e.mask[:len(ls)]
	clear(mask)
	mask[0], mask[len(mask)-1] = 1, 1
	stack := append(e.stack[:0], 0, len(ls)-1)
	for len(stack) > 0 {
		start, end := stack[len(stack)-2], stack[len(stack)-1]
		maxDist, maxIdx := 0.0, 0
		for i := start + 1; i < end; i++ {
			if d := distSegSq(ls[start], ls[end], ls[i]); d > maxDist {
				maxDist, maxIdx = d, i
			}
		}
		if maxDist > e.tolSq {
			mask[maxIdx] = 1
			stack[len(stack)-1] = maxIdx
			stack = append(stack, maxIdx, end)
		} else {
			stack = stack[:len(stack)-2]
		}
	}
	e.stack = stack
	n := 0
	for i, m := range mask {
		if m == 1 {
			ls[n] = ls[i]
			n++
		}
	}
	return ls[:n]
}

// ringArea returns the absolute area of a ring.
func ringArea(r []orb.Point) float64 {
	var sum float64
	for i := 1; i < len(r); i++ {
		sum += r[i-1][0]*r[i][1] - r[i][0]*r[i-1][1]
	}
	if len(r) > 0 { // close the ring if it is open
		last, first := r[len(r)-1], r[0]
		if last != first {
			sum += last[0]*first[1] - first[0]*last[1]
		}
	}
	return math.Abs(sum) / 2
}

// --- geometry encoding ---

func (e *encoder) cmd(id, count int) {
	e.geom = appendVarint(e.geom, uint64(count<<3|id))
}

func (e *encoder) points(prevX, prevY *int32, pts []orb.Point) {
	for _, p := range pts {
		x, y := int32(p[0]), int32(p[1])
		e.geom = appendVarint(e.geom, zigzag32(x-*prevX))
		e.geom = appendVarint(e.geom, zigzag32(y-*prevY))
		*prevX, *prevY = x, y
	}
}

// Geometry types of a Feature.
const (
	typePoint   = 1
	typeLine    = 2
	typePolygon = 3
)

// layerFor returns the buffer for a layer, marking it used.
func (e *encoder) layerFor(slot uint8) *layerBuf {
	l := &e.layers[slot]
	if !l.used {
		l.used = true
		e.order = append(e.order, int(slot))
	}
	return l
}

// layerAndTags returns the buffer of a feature's layer and its encoded tags,
// which are also left in e.tags: admin_level for boundaries, class, the subclass
// and ramp of roads, then the layer's extra attributes (see attrs.go), and the
// name of a point or the house number of an address. Two features of a layer have
// the same tags exactly when they have the same attributes, because keys and
// values are numbered per layer.
func (e *encoder) layerAndTags(src Source, i int, kind uint8) (*layerBuf, []byte) {
	k := classify.Kinds[kind]
	slot := kindSlot[kind]
	l := e.layerFor(slot)
	tags := e.tags[:0]
	if attr := src.Attr(i); k.Layer == "boundary" && attr > 0 {
		tags = appendVarint(tags, uint64(l.key(keyAdminLevel)))
		tags = appendVarint(tags, uint64(l.intValue(int64(attr))))
	}
	blob := src.Extras(i)
	if k.Layer != "housenumber" && k.Class != "" { // an address has only its number
		// The kind of a point of interest only groups them, and a protected area's class
		// is its protection title: each is written with the class its extras give.
		own, hasOwn := []byte(k.Class), false
		if (k.Layer == "poi" || k.Class == "protected_area") && blob != nil {
			classify.ReadExtrasBytes(blob, func(key classify.Key, v []byte) {
				if key == classify.KeyClass {
					own, hasOwn = v, true
				}
			})
		}
		if hasOwn || k.Class != "protected_area" { // a protected area with no title has no class
			tags = appendVarint(tags, uint64(l.key(keyClass)))
			tags = appendVarint(tags, uint64(l.strValueBytes(own)))
		}
	}
	if k.Layer == "transportation" {
		if sc := subclassOf(k); sc != "" {
			tags = appendVarint(tags, uint64(l.key(keySubclass)))
			tags = appendVarint(tags, uint64(l.strValue(sc)))
		}
		if isLink(k) {
			tags = appendVarint(tags, uint64(l.key(keyRamp)))
			tags = appendVarint(tags, uint64(l.intValue(1)))
		}
	}
	if k.Layer == "poi" && k.Class == "" { // a named area: no class, a rank by what it is
		rank := int64(6)
		if k.Value == "building_name" {
			rank = 25
		}
		tags = appendVarint(tags, uint64(l.key(keyRank)))
		tags = appendVarint(tags, uint64(l.intValue(rank)))
	}
	tags = e.writeAttrs(l, tags, k, slot, blob)
	if name := src.Name(i); name != "" {
		if k.Layer == "housenumber" {
			tags = appendVarint(tags, uint64(l.key(keyHouseNumber)))
			tags = appendVarint(tags, uint64(l.strValue(name)))
		} else {
			tags = appendVarint(tags, uint64(l.key(keyName)))
			tags = appendVarint(tags, uint64(l.strValue(name)))
			tags = appendVarint(tags, uint64(l.key(keyNameLatin)))
			tags = appendVarint(tags, uint64(l.strValue(name)))
		}
	}
	e.tags = tags
	return l, tags
}

// writeFeature appends a feature with the given encoded tags and geometry.
func (l *layerBuf) writeFeature(tags []byte, geomType int, geom []byte) {
	// Feature: tags (2, packed), type (3), geometry (4, packed).
	size := 1 + varintLen(uint64(len(tags))) + len(tags) +
		2 +
		1 + varintLen(uint64(len(geom))) + len(geom)
	l.feats = appendTag(l.feats, 2, 2)
	l.feats = appendVarint(l.feats, uint64(size))
	l.feats = appendTag(l.feats, 2, 2)
	l.feats = appendVarint(l.feats, uint64(len(tags)))
	l.feats = append(l.feats, tags...)
	l.feats = appendTag(l.feats, 3, 0)
	l.feats = appendVarint(l.feats, uint64(geomType))
	l.feats = appendTag(l.feats, 4, 2)
	l.feats = appendVarint(l.feats, uint64(len(geom)))
	l.feats = append(l.feats, geom...)
}

// addFeature writes the geometry currently in e.geom as a feature of the given kind.
func (e *encoder) addFeature(src Source, i int, kind uint8, geomType int) {
	l, tags := e.layerAndTags(src, i, kind)
	l.writeFeature(tags, geomType, e.geom)
}

// flushGroups writes each merged group of lines as one feature. The geometry is
// delta coded with a position that carries on from one part to the next, so it
// could not be written as the lines came in: it is written here, from absolute
// coordinates, once the tile's lines are all collected.
func (e *encoder) flushGroups() {
	for _, s := range e.order {
		l := &e.layers[s]
		for gi := 0; gi < l.nGroups; gi++ {
			g := &l.groups[gi]
			e.geom = e.geom[:0]
			var px, py int32
			if g.point {
				e.cmd(1, len(g.pts)/2)
				e.intPoints(&px, &py, g.pts)
				l.writeFeature(g.tags, typePoint, e.geom)
				continue
			}
			from := int32(0)
			for _, end := range g.ends {
				n := int(end - from)
				pts := g.pts[2*int(from) : 2*int(end)]
				e.cmd(1, 1)
				e.intPoints(&px, &py, pts[:2])
				e.cmd(2, n-1)
				e.intPoints(&px, &py, pts[2:])
				from = end
			}
			l.writeFeature(g.tags, typeLine, e.geom)
		}
	}
}

// intPoints writes vertices given as x, y pairs of integer tile units.
func (e *encoder) intPoints(prevX, prevY *int32, pts []int32) {
	for k := 0; k+1 < len(pts); k += 2 {
		x, y := pts[k], pts[k+1]
		e.geom = appendVarint(e.geom, zigzag32(x-*prevX))
		e.geom = appendVarint(e.geom, zigzag32(y-*prevY))
		*prevX, *prevY = x, y
	}
}

// encode builds the tile at (z, tx, ty) from the features in idx. It returns
// the uncompressed tile, or nil when nothing is left to draw. The result is
// valid until the next call.
func (e *encoder) encode(src Source, z, tx, ty int, idx []uint32) []byte {
	e.scale = math.Ldexp(1, z)
	e.zoom = z
	e.minArea = minAreaAt(z)
	e.ox, e.oy = float64(tx), float64(ty)
	for _, s := range e.order {
		e.layers[s].reset()
	}
	e.order = e.order[:0]

	for _, i := range idx {
		geom := src.Geom(int(i))
		if geom == nil {
			continue
		}
		e.feature(src, int(i), src.Kind(int(i)), geom)
	}
	e.flushGroups()
	if len(e.order) == 0 {
		return nil
	}

	t := e.tile[:0]
	for _, s := range e.order {
		l := &e.layers[s]
		name := layerNames[s]
		// Layer: name (1), features (2), keys (3), values (4), extent (5), version (15).
		size := 1 + varintLen(uint64(len(name))) + len(name) + len(l.feats) + len(l.vals)
		for _, k := range l.keyOrder {
			size += 1 + varintLen(uint64(len(keyNames[k]))) + len(keyNames[k])
		}
		size += 1 + varintLen(extent) + 2 // extent, version
		t = appendTag(t, 3, 2)
		t = appendVarint(t, uint64(size))
		t = appendTag(t, 1, 2)
		t = appendVarint(t, uint64(len(name)))
		t = append(t, name...)
		t = append(t, l.feats...)
		for _, k := range l.keyOrder {
			t = appendTag(t, 3, 2)
			t = appendVarint(t, uint64(len(keyNames[k])))
			t = append(t, keyNames[k]...)
		}
		t = append(t, l.vals...)
		t = appendTag(t, 5, 0)
		t = appendVarint(t, extent)
		t = appendTag(t, 15, 0)
		t = appendVarint(t, 2)
	}
	e.tile = t
	return t
}

// feature clips, simplifies and writes one feature.
func (e *encoder) feature(src Source, i int, kind uint8, g orb.Geometry) {
	e.tolSq = tolSqAt(kind, e.zoom)
	switch v := g.(type) {
	case orb.Point:
		p := orb.Point{(v[0]*e.scale - e.ox) * extent, (v[1]*e.scale - e.oy) * extent}
		if p[0] < -buffer || p[1] < -buffer || p[0] > extent+buffer || p[1] > extent+buffer {
			return
		}
		if combinePoints {
			l, tags := e.layerAndTags(src, i, kind)
			g := l.pointGroup(tags)
			g.pts = append(g.pts, int32(p[0]), int32(p[1]))
			return
		}
		e.geom = e.geom[:0]
		e.cmd(1, 1)
		var px, py int32
		e.points(&px, &py, []orb.Point{p})
		e.addFeature(src, i, kind, typePoint)
	case orb.LineString:
		e.out, e.ends = e.out[:0], e.ends[:0]
		e.closed = len(v) > 3 && v[0] == v[len(v)-1]
		e.addLine(v)
		e.finishLines(src, i, kind)
	case orb.MultiLineString:
		e.closed = false
		e.out, e.ends = e.out[:0], e.ends[:0]
		for _, l := range v {
			e.addLine(l)
		}
		e.finishLines(src, i, kind)
	case orb.Polygon:
		e.out, e.ends = e.out[:0], e.ends[:0]
		e.addPolygon(v)
		e.finishPolygons(src, i, kind)
	case orb.MultiPolygon:
		e.out, e.ends = e.out[:0], e.ends[:0]
		for _, p := range v {
			e.addPolygon(p)
		}
		e.finishPolygons(src, i, kind)
	}
}

// addLine projects and clips one line, appending its parts to e.out.
func (e *encoder) addLine(l orb.LineString) {
	e.proj = e.project(e.proj[:0], l)
	if outside, _ := boundsOutside(e.proj); outside {
		return
	}
	e.clipLine(e.proj)
}

// finishLines simplifies the parts collected in e.out and writes them as one
// feature, or, below combineLinesBelow, adds them to the group of lines that have
// the same attributes, to be written with the rest at the end of the tile.
func (e *encoder) finishLines(src Source, i int, kind uint8) {
	if e.zoom < combineLinesBelow {
		e.mergeLines(src, i, kind)
		return
	}
	e.geom = e.geom[:0]
	var px, py int32
	start, parts := 0, 0
	for _, end := range e.ends {
		part := e.simplify(e.out[start:end])
		start = end
		if len(part) < 2 {
			continue
		}
		e.cmd(1, 1)
		e.points(&px, &py, part[:1])
		e.cmd(2, len(part)-1)
		e.points(&px, &py, part[1:])
		parts++
	}
	if parts == 0 {
		return
	}
	e.addFeature(src, i, kind, typeLine)
	if lb, ok := e.labelFor(src, i, kind); ok {
		l, tags := e.labelTags(src, i, classify.Kinds[kind], lb)
		l.writeFeature(tags, typeLine, e.geom)
	}
}

// mergeLines adds the parts collected in e.out to their group.
func (e *encoder) mergeLines(src Source, i int, kind uint8) {
	var g, gl *lineGroup // the road's group, and its label's group
	start := 0
	for _, end := range e.ends {
		part := e.simplify(e.out[start:end])
		start = end
		if len(part) < 2 {
			continue
		}
		if g == nil {
			l, tags := e.layerAndTags(src, i, kind)
			g = l.group(tags)
			if lb, ok := e.labelFor(src, i, kind); ok {
				ll, ltags := e.labelTags(src, i, classify.Kinds[kind], lb)
				gl = ll.group(ltags)
			}
		}
		for _, p := range part {
			g.pts = append(g.pts, int32(p[0]), int32(p[1]))
		}
		g.ends = append(g.ends, int32(len(g.pts)/2))
		if gl != nil {
			for _, p := range part {
				gl.pts = append(gl.pts, int32(p[0]), int32(p[1]))
			}
			gl.ends = append(gl.ends, int32(len(gl.pts)/2))
		}
	}
}

// addPolygon clips and simplifies the rings of one polygon and appends them to
// e.out, outer ring first. A polygon is dropped when its outer ring is clipped
// away, collapses, or is smaller than minArea.
func (e *encoder) addPolygon(p orb.Polygon) {
	mark, markEnds := len(e.out), len(e.ends)
	for k, ring := range p {
		e.proj = e.project(e.proj[:0], ring)
		var r []orb.Point
		outside, area := boundsOutside(e.proj)
		if k == 0 && !outside && area < e.minArea {
			// Clipping and simplifying only shrink the box, so the polygon is
			// certain to fall under the minimum area: skip the work.
			outside = true
		}
		if !outside {
			r = e.clipRing(e.proj)
		}
		if r == nil {
			if k == 0 {
				e.out, e.ends = e.out[:mark], e.ends[:markEnds]
				return
			}
			continue
		}
		if k == 0 {
			r = e.simplifyOuter(r)
		} else {
			r = e.simplify(r)
		}
		if len(r) < 4 || (k == 0 && ringArea(r) < e.minArea) {
			if k == 0 {
				e.out, e.ends = e.out[:mark], e.ends[:markEnds]
				return
			}
			continue
		}
		e.out = append(e.out, r...)
		e.ends = append(e.ends, len(e.out))
	}
}

// finishPolygons writes every ring collected in e.out as one polygon feature.
func (e *encoder) finishPolygons(src Source, i int, kind uint8) {
	if len(e.ends) == 0 {
		return
	}
	e.geom = e.geom[:0]
	var px, py int32
	start := 0
	for _, end := range e.ends {
		ring := e.out[start:end]
		start = end
		if ring[0] == ring[len(ring)-1] {
			ring = ring[:len(ring)-1]
		}
		e.cmd(1, 1)
		e.points(&px, &py, ring[:1])
		e.cmd(2, len(ring)-1)
		e.points(&px, &py, ring[1:])
		e.cmd(7, 1)
	}
	e.addFeature(src, i, kind, typePolygon)
}
