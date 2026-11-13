package osm

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"sync"

	"mapmygo/internal/classify"
	"mapmygo/internal/feature"
)

// Per-block results. Workers build these concurrently; Data merges them in file
// order, which keeps ids sorted and the output deterministic.

type nodeRec struct {
	id       int64
	lat, lon int32 // degrees * 1e7
}

type nodeBlock struct {
	nodes  []nodeRec
	points []pointFeature
	extras []byte // classify.AppendExtras blobs; pointFeature.Extra is an offset into this, 1 based
	// bounds in degrees * 1e7: minLon, minLat, maxLon, maxLat
	bounds    [4]int32
	hasBounds bool
}

type wayBlock struct {
	ways   []wayRec   // RefStart is relative to refs, Extra to extras (1 based)
	refs   []byte     // node ids, 8 bytes each, little endian
	extras []byte     // classify.AppendExtras blobs, back to back
	labels []labelRec // Extra is relative like the ways'
	bounds []boundaryRec
}

type relBlock struct {
	rels  []relRec
	admin []adminRec
}

// adminRec says a way is part of an administrative boundary relation of a level.
type adminRec struct {
	Way   int64
	Level uint8
}

// boundaryRec is a way that is drawn as an administrative boundary line.
type boundaryRec struct {
	ID       int64
	Level    uint8
	Disputed bool
}

// Workers decode into large per-block buffers that the merge step consumes and
// then returns here, so the buffers are reused instead of reallocated for every
// block.
var (
	refBufs  = sync.Pool{New: func() any { b := make([]byte, 0, 1<<20); return &b }}
	nodeBufs = sync.Pool{New: func() any { b := make([]nodeRec, 0, 1<<14); return &b }}
)

func getRefBuf() []byte { return (*refBufs.Get().(*[]byte))[:0] }
func putRefBuf(b []byte) {
	if cap(b) > 0 && cap(b) <= 64<<20 {
		refBufs.Put(&b)
	}
}
func getNodeBuf() []nodeRec { return (*nodeBufs.Get().(*[]nodeRec))[:0] }
func putNodeBuf(b []nodeRec) {
	if cap(b) > 0 && cap(b) <= 4<<20 {
		nodeBufs.Put(&b)
	}
}

// appendVarints appends every varint in a packed field to dst.
func appendVarints(dst []uint64, b []byte) ([]uint64, bool) {
	for len(b) > 0 {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			return dst, false
		}
		dst = append(dst, v)
		b = b[n:]
	}
	return dst, true
}

var errCorrupt = errors.New("corrupt element data")

// scratch holds buffers reused across blocks by one worker.
type scratch struct {
	a, b, c, d []uint64
	tags       map[string]string
	matches    []classify.Match
	nodes      *nodeSet // for resolving way nodes while reading them; nil to store ids
}

func newScratch() *scratch { return &scratch{tags: make(map[string]string, 16)} }

// fillTags fills the tag map from parallel key and value string indexes.
func (s *scratch) fillTags(strs []string, keys, vals []uint64) bool {
	clear(s.tags)
	if len(keys) != len(vals) {
		return false
	}
	for i, k := range keys {
		v := vals[i]
		if k >= uint64(len(strs)) || v >= uint64(len(strs)) {
			return false
		}
		s.tags[strs[k]] = strs[v]
	}
	return true
}

// coord converts a raw block coordinate to degrees * 1e7.
func (pb *primBlock) coord(raw, offset int64) int32 {
	if pb.granularity == 100 && offset == 0 {
		return int32(raw)
	}
	return int32(math.Round(float64(offset+pb.granularity*raw) / 100))
}

// decodeNodes reads every node group in the block.
func (s *scratch) decodeNodes(pb *primBlock) (*nodeBlock, error) {
	out := &nodeBlock{nodes: getNodeBuf()}
	for _, g := range pb.groups {
		if g.typ != typeNode {
			continue
		}
		for b := pbReader(g.data); len(b) > 0; {
			field, wt, _, val, rest, ok := b.nextField()
			if !ok {
				return nil, errCorrupt
			}
			b = rest
			if wt != 2 {
				continue
			}
			switch field {
			case 2:
				if err := s.decodeDense(pb, val, out); err != nil {
					return nil, err
				}
			case 1:
				if err := s.decodePlainNode(pb, val, out); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

func (s *scratch) decodeDense(pb *primBlock, data []byte, out *nodeBlock) error {
	var ids, lats, lons, kv []byte
	for b := pbReader(data); len(b) > 0; {
		field, wt, _, val, rest, ok := b.nextField()
		if !ok {
			return errCorrupt
		}
		b = rest
		if wt != 2 {
			continue
		}
		switch field {
		case 1:
			ids = val
		case 8:
			lats = val
		case 9:
			lons = val
		case 10:
			kv = val
		}
	}
	var ok1, ok2, ok3 bool
	s.a, ok1 = appendVarints(s.a[:0], ids)
	s.b, ok2 = appendVarints(s.b[:0], lats)
	s.c, ok3 = appendVarints(s.c[:0], lons)
	if !ok1 || !ok2 || !ok3 || len(s.a) != len(s.b) || len(s.a) != len(s.c) {
		return errCorrupt
	}
	var id, lat, lon int64
	kvPos := 0
	out.nodes = slices.Grow(out.nodes, len(s.a))
	for i := range s.a {
		id += zigzag(s.a[i])
		lat += zigzag(s.b[i])
		lon += zigzag(s.c[i])
		lat7, lon7 := pb.coord(lat, pb.latOffset), pb.coord(lon, pb.lonOffset)
		out.add(id, lat7, lon7)
		if len(kv) == 0 {
			continue
		}
		// keys_vals holds key, value pairs for each node, ended by a 0.
		if kvPos >= len(kv) {
			return errCorrupt
		}
		if kv[kvPos] == 0 { // no tags: a single zero byte
			kvPos++
			continue
		}
		clear(s.tags)
		for {
			k, n := binary.Uvarint(kv[kvPos:])
			if n <= 0 {
				return errCorrupt
			}
			kvPos += n
			if k == 0 {
				break
			}
			v, n := binary.Uvarint(kv[kvPos:])
			if n <= 0 || k >= uint64(len(pb.strs)) || v >= uint64(len(pb.strs)) {
				return errCorrupt
			}
			kvPos += n
			s.tags[pb.strs[k]] = pb.strs[v]
		}
		out.point(s.tags, lat7, lon7)
	}
	return nil
}

func (s *scratch) decodePlainNode(pb *primBlock, data []byte, out *nodeBlock) error {
	var id, lat, lon int64
	var keys, vals []byte
	for b := pbReader(data); len(b) > 0; {
		field, wt, v, val, rest, ok := b.nextField()
		if !ok {
			return errCorrupt
		}
		b = rest
		switch {
		case field == 1 && wt == 0:
			id = zigzag(v)
		case field == 8 && wt == 0:
			lat = zigzag(v)
		case field == 9 && wt == 0:
			lon = zigzag(v)
		case field == 2 && wt == 2:
			keys = val
		case field == 3 && wt == 2:
			vals = val
		}
	}
	lat7, lon7 := pb.coord(lat, pb.latOffset), pb.coord(lon, pb.lonOffset)
	out.add(id, lat7, lon7)
	if len(keys) == 0 {
		return nil
	}
	var ok1, ok2 bool
	s.a, ok1 = appendVarints(s.a[:0], keys)
	s.b, ok2 = appendVarints(s.b[:0], vals)
	if !ok1 || !ok2 || !s.fillTags(pb.strs, s.a, s.b) {
		return errCorrupt
	}
	out.point(s.tags, lat7, lon7)
	return nil
}

func (nb *nodeBlock) add(id int64, lat, lon int32) {
	nb.nodes = append(nb.nodes, nodeRec{id, lat, lon})
	if !nb.hasBounds {
		nb.bounds = [4]int32{lon, lat, lon, lat}
		nb.hasBounds = true
		return
	}
	nb.bounds[0] = min(nb.bounds[0], lon)
	nb.bounds[1] = min(nb.bounds[1], lat)
	nb.bounds[2] = max(nb.bounds[2], lon)
	nb.bounds[3] = max(nb.bounds[3], lat)
}

// point records a tagged node as one point feature for each kind it is written
// as (see classify.ClassifyAll). The kinds share one blob of extras.
func (nb *nodeBlock) point(tags map[string]string, lat, lon int32) {
	ms := classify.ClassifyAll(tags, classify.Point)
	if len(ms) == 0 {
		return
	}
	p := feature.LonLatToWorld(float64(lon)/1e7, float64(lat)/1e7)
	var off uint32
	if ex, ok := classify.AppendExtras(nb.extras, tags, classify.Point); ok {
		off = uint32(len(nb.extras)) + 1
		nb.extras = ex
	}
	for _, m := range ms {
		nb.points = append(nb.points, pointFeature{X: fixX(p[0]), Y: fixY(p[1]), Extra: off, Kind: m.Kind, Attr: m.Attr})
	}
}

// decodeWays reads every way in the block. member reports whether a multipolygon
// uses the way.
func (s *scratch) decodeWays(pb *primBlock, member func(int64) bool, admin func(int64) uint8) (*wayBlock, error) {
	out := &wayBlock{refs: getRefBuf()}
	var refCount uint64
	for _, g := range pb.groups {
		if g.typ != typeWay {
			continue
		}
		for b := pbReader(g.data); len(b) > 0; {
			field, wt, _, val, rest, ok := b.nextField()
			if !ok {
				return nil, errCorrupt
			}
			b = rest
			if field != 3 || wt != 2 {
				continue
			}
			if err := s.decodeWay(pb, val, member, admin, out, &refCount); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func (s *scratch) decodeWay(pb *primBlock, data []byte, member func(int64) bool, admin func(int64) uint8, out *wayBlock, refCount *uint64) error {
	var id int64
	var version int32
	var keys, vals, refs []byte
	for b := pbReader(data); len(b) > 0; {
		field, wt, v, val, rest, ok := b.nextField()
		if !ok {
			return errCorrupt
		}
		b = rest
		switch {
		case field == 1 && wt == 0:
			id = int64(v)
		case field == 2 && wt == 2:
			keys = val
		case field == 3 && wt == 2:
			vals = val
		case field == 4 && wt == 2:
			version = infoVersion(val)
		case field == 8 && wt == 2:
			refs = val
		}
	}
	var ok1, ok2, ok3 bool
	s.a, ok1 = appendVarints(s.a[:0], keys)
	s.b, ok2 = appendVarints(s.b[:0], vals)
	s.c, ok3 = appendVarints(s.c[:0], refs)
	if !ok1 || !ok2 || !ok3 || !s.fillTags(pb.strs, s.a, s.b) {
		return errCorrupt
	}
	n := len(s.c)
	var first, last int64
	if n > 0 {
		first = zigzag(s.c[0])
		last = first
		for _, d := range s.c[1:] {
			last += zigzag(d)
		}
	}
	closed := n >= 4 && first == last

	rec := wayRec{ID: id, Version: uint16(min(version, math.MaxUint16)), Kind: NoKind, Kind2: NoKind}
	isMember := member(id)
	// A way is drawn as a line, and as a polygon too when it is closed, and as each
	// polygon kind it has (a library is a building and a landuse); at most two
	// things are kept. It can also have point kinds, drawn at the centre of its
	// polygon.
	s.matches = classify.AppendAll(s.matches[:0], s.tags, classify.Line)
	pointsFrom := s.matches
	var drawn []classify.Match
	for _, m := range s.matches {
		if classify.Kinds[m.Kind].Geom != classify.Point {
			drawn = append(drawn, m)
		}
	}
	if closed {
		areas := classify.AppendAll(nil, s.tags, classify.Area)
		pointsFrom = areas        // the polygon's point kinds include the line's
		for _, m := range areas { // tagged ways of relations are drawn too, as tilemaker does
			if classify.Kinds[m.Kind].Geom == classify.Area {
				drawn = append(drawn, m)
			}
		}
	}
	var labels []classify.Match
	for _, m := range pointsFrom {
		if classify.Kinds[m.Kind].Geom == classify.Point {
			labels = append(labels, m)
		}
	}
	if len(drawn) > 0 {
		rec.Kind = drawn[0].Kind
		if classify.Kinds[rec.Kind].Geom == classify.Area {
			rec.flags = flagArea
		}
	}
	if len(drawn) > 1 {
		rec.Kind2 = drawn[1].Kind
	}
	// An administrative boundary is a line of its own, whatever else the way is: it
	// is part of an administrative relation, or tagged so itself. Tilemaker takes the
	// lowest admin_level of them, and leaves out the maritime ones.
	level := admin(id)
	if s.tags["boundary"] == "administrative" {
		if own := classify.AdminLevel(s.tags["admin_level"]); level == 0 || own < level {
			level = own
		}
		if level == 0 {
			level = 1 // admin_level=0 is a country-wide level: keep it a boundary
		}
	}
	isBoundary := level > 0 && s.tags["maritime"] != "yes"
	if isBoundary {
		out.bounds = append(out.bounds, boundaryRec{ID: id, Level: level, Disputed: s.tags["disputed"] == "yes"})
	}
	if rec.Kind == NoKind && !isMember && len(labels) == 0 && !isBoundary {
		return nil
	}

	// Store the node references. With the node files at hand they are resolved to
	// world positions now; otherwise the ids are kept for Resolve to join later.
	rec.RefStart = *refCount
	rec.RefCount = uint32(n)
	if isMember {
		rec.flags |= flagMember
	}
	if len(labels) > 0 || isBoundary {
		rec.flags |= flagLabel
	}
	if rec.Kind != NoKind || len(labels) > 0 {
		geom := classify.Line
		if rec.isArea() {
			geom = classify.Area
		}
		at := len(out.extras)
		if ex, ok := classify.AppendExtras(out.extras, s.tags, geom); ok {
			out.extras = ex
			rec.Extra = uint32(at) + 1
		}
	}
	for _, m := range labels {
		out.labels = append(out.labels, labelRec{ID: id, Kind: m.Kind, Attr: m.Attr, Extra: rec.Extra})
	}
	var ref int64
	for _, d := range s.c {
		ref += zigzag(d)
		var slot uint64
		switch {
		case ref <= 0: // not a valid node id
			slot = missingRef
		case s.nodes != nil:
			if lat, lon, ok := s.nodes.lookup(ref); ok {
				slot = refFromNode(lat, lon)
			} else {
				slot = missingRef
			}
		default:
			slot = uint64(ref)
		}
		out.refs = binary.LittleEndian.AppendUint64(out.refs, slot)
	}
	*refCount += uint64(n)
	out.ways = append(out.ways, rec)
	return nil
}

// infoVersion returns the version field of an Info message.
func infoVersion(data []byte) int32 {
	for b := pbReader(data); len(b) > 0; {
		field, wt, v, _, rest, ok := b.nextField()
		if !ok {
			return 0
		}
		b = rest
		if field == 1 && wt == 0 {
			return int32(v)
		}
	}
	return 0
}

// decodeRelations reads the multipolygon and boundary relations in the block.
func (s *scratch) decodeRelations(pb *primBlock) (*relBlock, error) {
	out := &relBlock{}
	for _, g := range pb.groups {
		if g.typ != typeRelation {
			continue
		}
		for b := pbReader(g.data); len(b) > 0; {
			field, wt, _, val, rest, ok := b.nextField()
			if !ok {
				return nil, errCorrupt
			}
			b = rest
			if field != 4 || wt != 2 {
				continue
			}
			if err := s.decodeRelation(pb, val, out); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func (s *scratch) decodeRelation(pb *primBlock, data []byte, out *relBlock) error {
	var id int64
	var version int32
	var keys, vals, roles, memids, types []byte
	for b := pbReader(data); len(b) > 0; {
		field, wt, v, val, rest, ok := b.nextField()
		if !ok {
			return errCorrupt
		}
		b = rest
		switch {
		case field == 1 && wt == 0:
			id = int64(v)
		case field == 2 && wt == 2:
			keys = val
		case field == 3 && wt == 2:
			vals = val
		case field == 4 && wt == 2:
			version = infoVersion(val)
		case field == 8 && wt == 2:
			roles = val
		case field == 9 && wt == 2:
			memids = val
		case field == 10 && wt == 2:
			types = val
		}
	}
	var ok1, ok2 bool
	s.a, ok1 = appendVarints(s.a[:0], keys)
	s.b, ok2 = appendVarints(s.b[:0], vals)
	if !ok1 || !ok2 || !s.fillTags(pb.strs, s.a, s.b) {
		return errCorrupt
	}
	if t := s.tags["type"]; t != "multipolygon" && t != "boundary" {
		return nil
	}
	if s.tags["type"] == "boundary" && s.tags["boundary"] == "administrative" {
		// Its ways are boundary lines; the level is the relation's own.
		level := classify.AdminLevel(s.tags["admin_level"])
		var ok4, ok5 bool
		s.b, ok4 = appendVarints(s.b[:0], memids)
		s.c, ok5 = appendVarints(s.c[:0], types)
		if !ok4 || !ok5 || len(s.b) != len(s.c) {
			return errCorrupt
		}
		var mem int64
		for i := range s.b {
			mem += zigzag(s.b[i])
			if s.c[i] == 1 {
				out.admin = append(out.admin, adminRec{Way: mem, Level: level})
			}
		}
	}
	r := relRec{ID: id, Version: version, Kind: NoKind}
	for _, m := range classify.ClassifyAll(s.tags, classify.Area) {
		switch g := classify.Kinds[m.Kind].Geom; {
		case g == classify.Point:
			r.Labels = append(r.Labels, m)
		case r.Kind == NoKind:
			r.Kind, r.Attr = m.Kind, m.Attr
		default:
			r.More = append(r.More, m)
		}
	}
	if r.Kind == NoKind && len(r.Labels) == 0 {
		return nil
	}
	var ok3, ok4, ok5 bool
	s.a, ok3 = appendVarints(s.a[:0], roles)
	s.b, ok4 = appendVarints(s.b[:0], memids)
	s.c, ok5 = appendVarints(s.c[:0], types)
	if !ok3 || !ok4 || !ok5 || len(s.a) != len(s.b) || len(s.a) != len(s.c) {
		return errCorrupt
	}
	if ex, ok := classify.AppendExtras(nil, s.tags, classify.Area); ok {
		r.Extras = ex
	}
	var mem int64
	for i := range s.b {
		mem += zigzag(s.b[i])
		if s.c[i] != 1 { // only way members
			continue
		}
		if s.a[i] >= uint64(len(pb.strs)) {
			return errCorrupt
		}
		switch pb.strs[s.a[i]] {
		case "outer":
			r.Outer = append(r.Outer, mem)
		case "inner":
			r.Inner = append(r.Inner, mem)
		}
	}
	if len(r.Outer) > 0 {
		out.rels = append(out.rels, r)
	}
	return nil
}

// hasGeom reports whether any match is a kind drawn with the given geometry.
func hasGeom(ms []classify.Match, g classify.Geometry) bool {
	for _, m := range ms {
		if classify.Kinds[m.Kind].Geom == g {
			return true
		}
	}
	return false
}
