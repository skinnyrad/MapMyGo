package tiler

import (
	"math"
	"strconv"
	"strings"

	"mapmygo/internal/classify"
)

// Which extra attributes (see classify.Extras) each layer writes, and from which
// zoom, following tilemaker's OpenMapTiles profile. An attribute that starts at a
// zoom is left out of the tiles below it, which also lets the lines of lower zooms
// merge (see mergeLines).

// Property keys of a layer.
const (
	keyAdminLevel = iota
	keyClass
	keyHouseNumber // "housenumber"
	keyName
	keySubclass
	keyRamp
	keyBrunnel
	keyLayer
	keyOneway
	keySurface
	keyAccess
	keyBicycle
	keyFoot
	keyHorse
	keyToll
	keyExpressway
	keyMtbScale
	keyService
	keyIntermittent
	keyRenderHeight
	keyRenderMinHeight
	keyRef
	keyNameLatin // the name again, as tilemaker's OpenMapTiles profile writes it
	keyNetwork
	keyRefLength
	keyRank
	keyIndoor
	keyLevel
	keyCapital
	keyIata
	keyIcao
	keyEle
	keyEleFt
	keyDisputed
	numKeys
)

var keyNames = [numKeys]string{
	"admin_level", "class", "housenumber", "name", "subclass", "ramp", "brunnel", "layer",
	"oneway", "surface", "access", "bicycle", "foot", "horse", "toll", "expressway",
	"mtb_scale", "service", "intermittent", "render_height", "render_min_height", "ref", "name:latin", "network", "ref_length",
	"rank", "indoor", "level", "capital", "iata", "icao", "ele", "ele_ft", "disputed",
}

// extraKey maps a classify extra to the property key it is written under.
var extraKey = [classify.NumKeys]int{
	classify.KeyName: keyName, classify.KeyRef: keyRef, classify.KeyBrunnel: keyBrunnel,
	classify.KeyLayer: keyLayer, classify.KeyOneway: keyOneway, classify.KeySurface: keySurface,
	classify.KeyAccess: keyAccess, classify.KeyBicycle: keyBicycle, classify.KeyFoot: keyFoot,
	classify.KeyHorse: keyHorse, classify.KeyToll: keyToll, classify.KeyExpressway: keyExpressway,
	classify.KeyMtbScale: keyMtbScale, classify.KeyService: keyService,
	classify.KeyIntermittent: keyIntermittent, classify.KeyRenderHeight: keyRenderHeight,
	classify.KeyRenderMinHeight: keyRenderMinHeight, classify.KeySubclass: keySubclass,
	classify.KeyRank: keyRank, classify.KeyIndoor: keyIndoor, classify.KeyLevel: keyLevel,
	classify.KeyCapital: keyCapital, classify.KeyIata: keyIata, classify.KeyIcao: keyIcao,
	classify.KeyEle: keyEle, classify.KeyEleFt: keyEleFt, classify.KeyDisputed: keyDisputed,
}

type attrRule struct {
	key     classify.Key
	minZoom int
	// def is written when the feature has no value (nothing when empty).
	def   string
	scope scope
}

// scope limits an attribute to some kinds of a layer.
type scope uint8

const (
	anyKind scope = iota
	roadsOnly
	serviceOrRail // service roads and railways
	classedOnly   // points of interest that have a class
)

var defaultHeight = strconv.FormatFloat(classify.DefaultBuildingHeight, 'f', -1, 64)

// layerAttrs is indexed by layer name.
var layerAttrs = map[string][]attrRule{
	"transportation": {
		{classify.KeyBrunnel, 0, "", anyKind},
		{classify.KeyLayer, 9, "0", anyKind},
		{classify.KeyOneway, 0, "", roadsOnly},
		{classify.KeyService, 0, "", serviceOrRail},
		{classify.KeySurface, 12, "", roadsOnly},
		{classify.KeyAccess, 9, "", roadsOnly},
		{classify.KeyBicycle, 9, "", roadsOnly},
		{classify.KeyFoot, 9, "", roadsOnly},
		{classify.KeyHorse, 9, "", roadsOnly},
		{classify.KeyToll, 9, "0", roadsOnly},
		{classify.KeyExpressway, 7, "", roadsOnly},
		{classify.KeyMtbScale, 10, "", roadsOnly},
	},
	"waterway": {{classify.KeyName, 0, "", anyKind}, {classify.KeyBrunnel, 0, "", anyKind}, {classify.KeyIntermittent, 0, "0", anyKind}},
	"water":    {{classify.KeyIntermittent, 0, "", anyKind}},
	"park":     {{classify.KeyName, 0, "", anyKind}},
	"aeroway":  {{classify.KeyRef, 0, "", anyKind}},
	"poi": {
		{classify.KeySubclass, 0, "", classedOnly},
		{classify.KeyRank, 0, "", classedOnly},
		{classify.KeyLayer, 0, "0", classedOnly},
		{classify.KeyIndoor, 0, "0", classedOnly},
		{classify.KeyLevel, 0, "", classedOnly},
	},
	"boundary":        {{classify.KeyDisputed, 0, "0", anyKind}},
	"place":           {{classify.KeyRank, 0, "", anyKind}, {classify.KeyCapital, 0, "", anyKind}},
	"mountain_peak":   {{classify.KeyEle, 0, "", anyKind}, {classify.KeyEleFt, 0, "", anyKind}, {classify.KeyRank, 0, "1", anyKind}},
	"aerodrome_label": {{classify.KeyIata, 0, "", anyKind}, {classify.KeyIcao, 0, "", anyKind}, {classify.KeyEle, 0, "", anyKind}, {classify.KeyEleFt, 0, "", anyKind}},
	"building":        {{classify.KeyRenderHeight, 0, defaultHeight, anyKind}, {classify.KeyRenderMinHeight, 0, "0", anyKind}},
}

// attrsBySlot is layerAttrs by layer slot.
var attrsBySlot [][]attrRule

// notRoad are the transportation classes that are not roads, which do not get
// the road attributes (toll and the like).
var notRoad = map[string]bool{"rail": true, "transit": true, "ferry": true}

// initAttrs is called by the init in encode.go, once layerNames is filled (init
// functions of a package run in file name order, attrs.go first).
func initAttrs() {
	attrsBySlot = make([][]attrRule, len(layerNames))
	for s, n := range layerNames {
		attrsBySlot[s] = layerAttrs[n]
	}
}

// subclassOf is the subclass tilemaker writes for a kind: the specific road or
// railway value where the class is broader (minor, path, rail, transit).
func subclassOf(k classify.Kind) string {
	if k.Layer != "transportation" {
		return ""
	}
	switch k.Class {
	case "minor", "path":
		return k.Value
	case "rail", "transit":
		switch v := k.Value; v {
		case "", "rail_main", "rail_service":
			return "rail"
		default:
			return v
		}
	}
	return ""
}

// isLink reports whether the kind is a link road, written with ramp = 1.
func isLink(k classify.Kind) bool {
	return k.Layer == "transportation" && strings.HasSuffix(k.Value, "_link")
}

// writeAttrs appends the extra attributes of feature i to tags, in a fixed key
// order so that equal attributes give equal tags.
func (e *encoder) writeAttrs(l *layerBuf, tags []byte, k classify.Kind, slot uint8, blob []byte) []byte {
	rules := attrsBySlot[slot]
	if len(rules) == 0 {
		return tags
	}
	var have [classify.NumKeys][]byte
	if blob != nil {
		classify.ReadExtrasBytes(blob, func(key classify.Key, v []byte) { have[key] = v })
	}
	road := k.Layer == "transportation" && !notRoad[k.Class]
	for _, r := range rules {
		if e.zoom < r.minZoom {
			continue
		}
		switch r.scope {
		case roadsOnly:
			if !road {
				continue
			}
		case classedOnly:
			if k.Class == "" {
				continue
			}
		case serviceOrRail:
			if k.Class != "service" && k.Class != "rail" && k.Class != "transit" {
				continue
			}
		}
		v := have[r.key]
		if v == nil {
			if r.def == "" {
				continue
			}
			v = []byte(r.def)
		}
		tags = appendVarint(tags, uint64(l.key(extraKey[r.key])))
		tags = appendVarint(tags, uint64(l.attrValue(r.key, v)))
		if r.key == classify.KeyName {
			tags = appendVarint(tags, uint64(l.key(keyNameLatin)))
			tags = appendVarint(tags, uint64(l.strValueBytes(v)))
		}
	}
	return tags
}

// strValueBytes is strValue for a value held as bytes: a value the tile already
// has is found without copying it.
func (l *layerBuf) strValueBytes(b []byte) uint32 {
	if i, ok := l.strVals[string(b)]; ok {
		return i
	}
	return l.strValue(string(b))
}

// attrValue interns a value, as the number or bool the attribute is in the tiles.
func (l *layerBuf) attrValue(k classify.Key, v []byte) uint32 {
	switch k {
	case classify.KeyToll, classify.KeyExpressway:
		return l.boolValue(len(v) == 1 && v[0] == '1')
	case classify.KeyIndoor:
		return l.boolValue(len(v) == 1 && v[0] == '1')
	case classify.KeyLayer, classify.KeyOneway, classify.KeyIntermittent, classify.KeyRank, classify.KeyLevel,
		classify.KeyCapital, classify.KeyEle, classify.KeyEleFt, classify.KeyDisputed:
		if n, err := strconv.ParseInt(string(v), 10, 64); err == nil {
			return l.intValue(n)
		}
	case classify.KeyRenderHeight, classify.KeyRenderMinHeight:
		if f, err := strconv.ParseFloat(string(v), 64); err == nil && !math.IsNaN(f) {
			if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
				return l.intValue(int64(f))
			}
			return l.doubleValue(f)
		}
	}
	return l.strValueBytes(v)
}

// --- road labels ---

// label is the second feature written for a named or numbered road: the same
// line in transportation_name, with the road's name and ref.
type label struct {
	kind      uint8 // the transportation_name kind
	name, ref []byte
}

// labelFor reports whether road or waterway feature i, of the given kind, gets a label in
// this tile: it is a line that is not closed, has a name or ref, and its label
// kind is shown at this zoom. Labels need their road to be shown too.
func (e *encoder) labelFor(src Source, i int, kind uint8) (label, bool) {
	if e.closed || e.vis.kindMin == nil {
		return label{}, false
	}
	ck, ok := classify.Companion(kind)
	if !ok || int(ck) >= len(e.vis.enabled) || !e.vis.enabled[ck] || e.zoom < e.vis.kindMin[ck] {
		return label{}, false
	}
	blob := src.Extras(i)
	if blob == nil {
		return label{}, false
	}
	lb := label{kind: ck}
	classify.ReadExtrasBytes(blob, func(k classify.Key, v []byte) {
		switch k {
		case classify.KeyName:
			lb.name = v
		case classify.KeyRef:
			lb.ref = v
		}
	})
	if classify.Kinds[kind].Layer == "waterway" {
		lb.ref = nil // waterways are labelled by name only
	}
	if lb.name == nil && lb.ref == nil {
		return label{}, false
	}
	return lb, true
}

// labelTags returns the layer and encoded tags of a label, in e.ltags: class,
// subclass and network for roads, the name (also as name:latin), ref and its length.
func (e *encoder) labelTags(src Source, i int, road classify.Kind, lb label) (*layerBuf, []byte) {
	l := e.layerFor(kindSlot[lb.kind])
	tags := e.ltags[:0]
	tags = appendVarint(tags, uint64(l.key(keyClass)))
	tags = appendVarint(tags, uint64(l.strValue(classify.Kinds[lb.kind].Class)))
	if road.Layer != "transportation" { // water: the class and the name only
		return e.labelName(l, tags, lb)
	}
	if sc := subclassOf(road); sc != "" && road.Class != "rail" && road.Class != "transit" {
		tags = appendVarint(tags, uint64(l.key(keySubclass)))
		tags = appendVarint(tags, uint64(l.strValue(sc)))
	}
	if !notRoad[road.Class] {
		tags = appendVarint(tags, uint64(l.key(keyNetwork)))
		tags = appendVarint(tags, uint64(l.strValue("road")))
	}
	return e.labelName(l, tags, lb)
}

// labelName appends the name (also as name:latin) and ref of a label to its tags.
func (e *encoder) labelName(l *layerBuf, tags []byte, lb label) (*layerBuf, []byte) {
	if lb.name != nil {
		tags = appendVarint(tags, uint64(l.key(keyName)))
		tags = appendVarint(tags, uint64(l.strValueBytes(lb.name)))
		tags = appendVarint(tags, uint64(l.key(keyNameLatin)))
		tags = appendVarint(tags, uint64(l.strValueBytes(lb.name)))
	}
	if lb.ref != nil {
		tags = appendVarint(tags, uint64(l.key(keyRef)))
		tags = appendVarint(tags, uint64(l.strValueBytes(lb.ref)))
		tags = appendVarint(tags, uint64(l.key(keyRefLength)))
		tags = appendVarint(tags, uint64(l.intValue(int64(len(lb.ref)))))
	}
	e.ltags = tags
	return l, tags
}
