package classify

import (
	"math"
	"strconv"
	"strings"
)

// Extras are the tags of a feature that the layers write besides its class:
// names, road attributes, building heights. They are worked out once, when the
// feature is read, and kept as a small blob (see AppendExtras), so the many
// features that have none cost nothing.

// Key identifies an extra attribute.
type Key uint8

// The extra attributes. A key is stored only for a feature that has a value
// for it. Values are the final, OpenMapTiles-style ones: "brunnel" is bridge,
// tunnel or ford, "surface" is paved or unpaved, and so on.
const (
	KeyName Key = iota + 1
	KeyRef
	KeyBrunnel
	KeyLayer // only when not 0
	KeyOneway
	KeySurface
	KeyAccess
	KeyBicycle
	KeyFoot
	KeyHorse
	KeyToll
	KeyExpressway
	KeyMtbScale
	KeyService
	KeyIntermittent
	KeyRenderHeight
	KeyRenderMinHeight
	KeyClass // a POI's own class (the kind only groups them)
	KeySubclass
	KeyRank
	KeyIndoor
	KeyLevel
	KeyCapital
	KeyIata
	KeyIcao
	KeyEle
	KeyEleFt
	KeyHouseNumber
	KeyDisputed
	NumKeys
)

var keyNames = [NumKeys]string{
	"", "name", "ref", "brunnel", "layer", "oneway", "surface", "access", "bicycle",
	"foot", "horse", "toll", "expressway", "mtb_scale", "service", "intermittent",
	"render_height", "render_min_height", "class", "subclass", "rank", "indoor", "level",
	"capital", "iata", "icao", "ele", "ele_ft", "housenumber", "disputed",
}

// String returns the attribute name written to the tiles.
func (k Key) String() string { return keyNames[k] }

// Numeric reports whether the attribute is a number in the tiles, which Value
// parses; the others are strings.
func (k Key) Numeric() bool {
	switch k {
	case KeyLayer, KeyOneway, KeyIntermittent, KeyRenderHeight, KeyRenderMinHeight,
		KeyToll, KeyExpressway, KeyRank, KeyIndoor, KeyLevel, KeyCapital, KeyEle, KeyEleFt, KeyDisputed:
		return true
	}
	return false
}

// AppendExtras appends the extras of an element to dst. The encoding is a
// varint count of bytes followed by (key, varint length, value) entries; it is
// appended only when there is at least one entry, and the result reports whether
// it was.
func AppendExtras(dst []byte, t map[string]string, geom Geometry) ([]byte, bool) {
	var e extraWriter
	e.buf = e.scratch[:0]
	e.add(KeyName, t["name"])
	e.add(KeyRef, t["ref"])
	e.add(KeyHouseNumber, t["addr:housenumber"])
	e.pointExtras(t)
	if geom != Point {
		if t["waterway"] != "" {
			e.brunnel(t)
		}
		if t["highway"] != "" || t["railway"] != "" || t["route"] == "ferry" || t["public_transport"] == "platform" || t["aerialway"] != "" {
			e.roadExtras(t)
		}
		e.add(KeyIntermittent, boolInt(t["intermittent"] == "yes"))
		// Only buildings that say how tall they are: the rest take the defaults
		// (DefaultBuildingHeight, 0) when written, so the many plain ones store nothing.
		if t["building"] != "" && (t["height"] != "" || t["min_height"] != "" || t["building:levels"] != "" || t["building:min_level"] != "") {
			h, mh := BuildingHeights(t)
			e.add(KeyRenderHeight, formatNumber(h))
			e.add(KeyRenderMinHeight, formatNumber(mh))
		}
	}
	if len(e.buf) == 0 {
		return dst, false
	}
	dst = appendUvarint(dst, uint64(len(e.buf)))
	return append(dst, e.buf...), true
}

type extraWriter struct {
	buf     []byte
	scratch [128]byte
}

// DisputedExtras is the extras blob of a boundary that is disputed.
func DisputedExtras() []byte {
	var e extraWriter
	e.buf = e.scratch[:0]
	e.add(KeyDisputed, "1")
	return append(appendUvarint(nil, uint64(len(e.buf))), e.buf...)
}

func (e *extraWriter) add(k Key, v string) {
	if v == "" {
		return
	}
	if len(v) > 4096 {
		v = v[:4096]
	}
	e.buf = append(e.buf, byte(k))
	e.buf = appendUvarint(e.buf, uint64(len(v)))
	e.buf = append(e.buf, v...)
}

func boolInt(b bool) string {
	if b {
		return "1"
	}
	return ""
}

// pointExtras adds what points of interest, places, peaks and aerodromes carry.
func (e *extraWriter) pointExtras(t map[string]string) {
	if place := t["place"]; place != "" {
		pop, _ := parseNumber(t["population"])
		capital := capitalLevel(t["capital"])
		rank := placeRank(place, pop, capital)
		if place == "country" {
			switch {
			case pop > 50e6:
				rank = 1
			case pop > 20e6:
				rank = 2
			default:
				rank = 3
			}
		}
		if rank > 0 {
			e.add(KeyRank, strconv.Itoa(rank))
		}
		if capital > 0 {
			e.add(KeyCapital, strconv.Itoa(capital))
		}
	}
	if class, sub, rank, ok := POI(t); ok {
		e.add(KeyClass, class)
		e.add(KeySubclass, sub)
		e.add(KeyRank, strconv.Itoa(rank))
		if l, ok := parseNumber(t["layer"]); ok && math.Floor(l) != 0 {
			e.add(KeyLayer, strconv.FormatInt(int64(math.Floor(l)), 10))
		}
		e.add(KeyIndoor, boolInt(t["indoor"] == "yes"))
		if l, ok := parseNumber(t["level"]); ok {
			e.add(KeyLevel, strconv.FormatInt(int64(math.Floor(l)), 10))
		}
	}
	if t["boundary"] == "protected_area" && t["leisure"] != "nature_reserve" {
		// A protected area is written with its protection title as its class, and
		// with no class when it has none.
		if title := t["protection_title"]; title != "" {
			e.add(KeyClass, strings.ToLower(strings.ReplaceAll(title, " ", "_")))
		}
	}
	if t["aeroway"] == "aerodrome" {
		e.add(KeyIata, t["iata"])
		e.add(KeyIcao, t["icao"])
	}
	if v := t["natural"]; t["aeroway"] == "aerodrome" || v == "peak" || v == "volcano" {
		if ele := t["ele"]; ele != "" {
			m, _ := parseNumber(ele)
			m = math.Floor(m)
			e.add(KeyEle, strconv.FormatInt(int64(m), 10))
			e.add(KeyEleFt, strconv.FormatInt(int64(math.Floor(m*3.2808399)), 10))
		}
	}
}

// brunnel adds bridge, tunnel or ford, in that order of precedence.
func (e *extraWriter) brunnel(t map[string]string) {
	switch {
	case t["bridge"] == "yes" || t["man_made"] == "bridge":
		e.add(KeyBrunnel, "bridge")
	case t["tunnel"] == "yes":
		e.add(KeyBrunnel, "tunnel")
	case t["ford"] == "yes":
		e.add(KeyBrunnel, "ford")
	}
}

// roadExtras adds the attributes of a road, railway, ferry or similar line.
func (e *extraWriter) roadExtras(t map[string]string) {
	e.brunnel(t)
	if l, ok := parseNumber(t["layer"]); ok && math.Floor(l) != 0 {
		e.add(KeyLayer, strconv.FormatInt(int64(math.Floor(l)), 10))
	}
	if o := t["oneway"]; o == "yes" || o == "1" {
		e.add(KeyOneway, "1")
	}
	e.add(KeySurface, surface(t["surface"]))
	e.add(KeyAccess, t["access"])
	e.add(KeyBicycle, t["bicycle"])
	e.add(KeyFoot, t["foot"])
	e.add(KeyHorse, t["horse"])
	e.add(KeyToll, boolInt(t["toll"] == "yes"))
	e.add(KeyExpressway, boolInt(t["expressway"] == "yes"))
	e.add(KeyMtbScale, t["mtb:scale"])
	e.add(KeyService, t["service"])
}

var unpavedSurfaces = setOf("unpaved", "artificial_turf", "clay", "compacted", "crushed_limestone", "dirt", "dirt/sand", "earth", "fine_gravel", "grass", "grass_paver", "gravel", "gravel_turf", "ground", "ice", "mud", "pebblestone", "rock", "rocky", "rocks", "salt", "sand", "shells", "snow", "soil", "stepping_stones", "stone", "woodchips")
var pavedSurfaces = setOf("paved", "acrylic", "asphalt", "brick", "bricks", "cement", "chipseal", "cobblestone", "concrete", "concrete:lanes", "concrete:plates", "granite", "interlock", "metal", "metal_grid", "paving_stones", "plastic", "rubber", "sett", "tartan", "unhewn_cobblestone", "wood", "grade1")

func setOf(vs ...string) map[string]bool {
	m := make(map[string]bool, len(vs))
	for _, v := range vs {
		m[v] = true
	}
	return m
}

// surface reduces a surface tag, which may list several values, to "unpaved"
// (if any value is) or "paved", or "" when none is recognised.
func surface(v string) string {
	if v == "" {
		return ""
	}
	parts := strings.Split(v, ";")
	for _, p := range parts {
		if unpavedSurfaces[p] {
			return "unpaved"
		}
	}
	for _, p := range parts {
		if pavedSurfaces[p] {
			return "paved"
		}
	}
	return ""
}

// DefaultBuildingHeight is the render_height of a building with no height tags.
const DefaultBuildingHeight = 3.66

const buildingFloorHeight = DefaultBuildingHeight

// BuildingHeights returns render_height and render_min_height in metres.
func BuildingHeights(t map[string]string) (height, minHeight float64) {
	h, hok := parseNumber(t["height"])
	mh, mhok := parseNumber(t["min_height"])
	lv, lok := parseNumber(t["building:levels"])
	ml, mlok := parseNumber(t["building:min_level"])
	height = buildingFloorHeight
	if hok {
		height = h
	} else if lok {
		height = lv * buildingFloorHeight
	}
	if mhok {
		minHeight = mh
	} else if mlok {
		minHeight = ml * buildingFloorHeight
	}
	if height < minHeight {
		height += minHeight
	}
	return height, minHeight
}

// parseNumber reads a leading number the way Lua's tonumber would accept a
// plain value: "12", "12.5", " 12 ". Units ("12 m") are not numbers.
func parseNumber(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func formatNumber(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func appendUvarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

// Extra is one decoded entry.
type Extra struct {
	Key   Key
	Value string
}

// ReadExtras decodes the blob that AppendExtras wrote at the start of b (the
// length prefix included) and calls f for each entry. It returns the number of
// bytes the blob took. A malformed blob stops early.
func ReadExtras(b []byte, f func(Key, string)) int {
	return ReadExtrasBytes(b, func(k Key, v []byte) { f(k, string(v)) })
}

// ReadExtrasBytes is ReadExtras without copying: the value passed to f is only
// valid during the call.
func ReadExtrasBytes(b []byte, f func(Key, []byte)) int {
	n, w := readUvarint(b)
	if w <= 0 || int(n) > len(b)-w {
		return 0
	}
	body := b[w : w+int(n)]
	for len(body) > 0 {
		k := Key(body[0])
		l, lw := readUvarint(body[1:])
		if lw <= 0 || int(l) > len(body)-1-lw || k == 0 || k >= NumKeys {
			break
		}
		f(k, body[1+lw:1+lw+int(l)])
		body = body[1+lw+int(l):]
	}
	return w + int(n)
}

func readUvarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * i)
		if b[i] < 0x80 {
			return v, i + 1
		}
	}
	return 0, 0
}
