// Package classify maps OpenStreetMap tags to vector tile layers and classes.
// The rules follow the OpenMapTiles schema that tilemaker produces, reduced
// to the subset that the default style draws.
package classify

import "strconv"

// Geometry says which OSM element kinds a rule applies to.
type Geometry uint8

const (
	Point Geometry = iota // OSM nodes
	Line                  // open ways
	Area                  // closed ways and multipolygon relations
)

// Kind is one layer/class combination with its default minimum zoom.
type Kind struct {
	Layer, Class string
	MinZoom      int
	Geom         Geometry
}

// Kinds is the table of all output kinds. A feature's Kind field indexes it.
var Kinds = []Kind{
	{"transportation", "motorway", 4, Line},
	{"transportation", "trunk", 5, Line},
	{"transportation", "primary", 6, Line},
	{"transportation", "secondary", 7, Line},
	{"transportation", "tertiary", 8, Line},
	{"transportation", "minor", 10, Line},
	{"transportation", "service", 11, Line},
	{"transportation", "track", 12, Line},
	{"transportation", "path", 13, Line},
	{"transportation", "rail", 9, Line},
	{"waterway", "river", 8, Line},
	{"waterway", "canal", 10, Line},
	{"waterway", "stream", 12, Line},
	{"water", "lake", 0, Area},
	{"water", "river", 8, Area},
	{"water", "ocean", 0, Area},
	{"building", "building", 13, Area},
	{"place", "city", 4, Point},
	{"place", "town", 7, Point},
	{"place", "village", 10, Point},
	{"place", "hamlet", 12, Point},
	{"place", "suburb", 11, Point},
	{"place", "neighbourhood", 13, Point},
	{"boundary", "country", 0, Line},
	{"boundary", "state", 4, Line},
	{"boundary", "other", 8, Line},
	{"landuse", "residential", 6, Area},
	{"landuse", "commercial", 6, Area},
	{"landuse", "industrial", 6, Area},
	{"landuse", "retail", 6, Area},
	{"landuse", "cemetery", 6, Area},
	{"park", "park", 6, Area},
	{"landcover", "wood", 6, Area},
	{"landcover", "grass", 6, Area},
	{"landcover", "farmland", 6, Area},
	{"landcover", "wetland", 6, Area},
	{"landcover", "scrub", 6, Area},
	{"poi", "hospital", 12, Point},
	{"poi", "school", 12, Point},
	{"poi", "restaurant", 12, Point},
	{"poi", "cafe", 12, Point},
	{"poi", "fast_food", 12, Point},
	{"poi", "bar", 12, Point},
	{"poi", "fuel", 12, Point},
	{"poi", "bank", 12, Point},
	{"poi", "pharmacy", 12, Point},
	{"poi", "place_of_worship", 12, Point},
	{"poi", "library", 12, Point},
	{"poi", "post", 12, Point},
	{"poi", "toilets", 12, Point},
	{"poi", "parking", 12, Point},
	{"poi", "police", 12, Point},
	{"poi", "fire_station", 12, Point},
	{"poi", "lodging", 12, Point},
	{"poi", "museum", 12, Point},
	{"poi", "attraction", 12, Point},
	{"poi", "shop", 12, Point},
	{"poi", "playground", 13, Point},
	{"housenumber", "housenumber", 14, Point},
	{"mountain_peak", "peak", 8, Point},
	{"aerodrome_label", "aerodrome", 10, Point},
	{"aeroway", "runway", 11, Line},
	{"aeroway", "taxiway", 12, Line},
	{"aeroway", "aerodrome", 10, Area},
}

// Match is the result of classifying one element.
type Match struct {
	Kind uint8
	// Attr carries a numeric property: admin_level for boundaries.
	Attr uint8
}

var index = func() map[[2]string]uint8 {
	m := map[[2]string]uint8{}
	for i, k := range Kinds {
		m[[2]string{k.Layer, k.Class}] = uint8(i)
	}
	return m
}()

// KindIndex returns the Kinds index for a layer and class.
func KindIndex(layer, class string) (uint8, bool) {
	i, ok := index[[2]string{layer, class}]
	return i, ok
}

// Classify returns the layer and class for an element with the given tags.
// geom is the element's geometry: Point for nodes, Line for open ways,
// Area for closed ways and multipolygon relations. ok is false when no rule
// applies.
func Classify(tags map[string]string, geom Geometry) (Match, bool) {
	name, ok := classifyName(tags, geom)
	if !ok {
		return Match{}, false
	}
	kind, ok := KindIndex(name.layer, name.class)
	if !ok || Kinds[kind].Geom != geom {
		return Match{}, false
	}
	m := Match{Kind: kind}
	if name.layer == "boundary" {
		m.Attr = adminLevel(tags)
	}
	return m, true
}

type name struct{ layer, class string }

func classifyName(t map[string]string, geom Geometry) (name, bool) {
	if geom == Point {
		if v, ok := t["place"]; ok {
			switch v {
			case "city", "town", "village", "hamlet", "suburb", "neighbourhood":
				return name{"place", v}, true
			}
		}
		if c, ok := poiClass(t); ok {
			return name{"poi", c}, true
		}
		if t["addr:housenumber"] != "" {
			return name{"housenumber", "housenumber"}, true
		}
		if t["natural"] == "peak" {
			return name{"mountain_peak", "peak"}, true
		}
		if t["aeroway"] == "aerodrome" {
			return name{"aerodrome_label", "aerodrome"}, true
		}
		return name{}, false
	}

	if t["aeroway"] == "runway" || t["aeroway"] == "taxiway" {
		if geom == Line {
			return name{"aeroway", t["aeroway"]}, true
		}
	}
	if t["aeroway"] == "aerodrome" && geom == Area {
		return name{"aeroway", "aerodrome"}, true
	}

	if v, ok := t["highway"]; ok && geom == Line {
		switch v {
		case "motorway", "motorway_link":
			return name{"transportation", "motorway"}, true
		case "trunk", "trunk_link":
			return name{"transportation", "trunk"}, true
		case "primary", "primary_link":
			return name{"transportation", "primary"}, true
		case "secondary", "secondary_link":
			return name{"transportation", "secondary"}, true
		case "tertiary", "tertiary_link":
			return name{"transportation", "tertiary"}, true
		case "unclassified", "residential", "living_street":
			return name{"transportation", "minor"}, true
		case "service":
			return name{"transportation", "service"}, true
		case "track":
			return name{"transportation", "track"}, true
		case "path", "footway", "cycleway", "pedestrian", "bridleway", "steps":
			return name{"transportation", "path"}, true
		}
	}
	if t["railway"] == "rail" && geom == Line {
		return name{"transportation", "rail"}, true
	}

	if geom == Line {
		switch t["waterway"] {
		case "river":
			return name{"waterway", "river"}, true
		case "canal":
			return name{"waterway", "canal"}, true
		case "stream":
			return name{"waterway", "stream"}, true
		}
	}
	if geom == Line && t["boundary"] == "administrative" {
		switch adminLevel(t) {
		case 2:
			return name{"boundary", "country"}, true
		case 3, 4:
			return name{"boundary", "state"}, true
		case 0:
			return name{}, false
		}
		return name{"boundary", "other"}, true
	}

	if geom != Area {
		return name{}, false
	}
	if t["waterway"] == "riverbank" {
		return name{"water", "river"}, true
	}
	if t["natural"] == "water" || t["landuse"] == "reservoir" || t["landuse"] == "basin" {
		return name{"water", "lake"}, true
	}
	if t["building"] != "" && t["building"] != "no" {
		return name{"building", "building"}, true
	}
	switch t["leisure"] {
	case "park", "nature_reserve", "garden":
		return name{"park", "park"}, true
	}
	switch t["boundary"] {
	case "national_park", "protected_area":
		return name{"park", "park"}, true
	}
	switch t["landuse"] {
	case "residential", "commercial", "industrial", "retail", "cemetery":
		return name{"landuse", t["landuse"]}, true
	case "forest":
		return name{"landcover", "wood"}, true
	case "grass", "meadow":
		return name{"landcover", "grass"}, true
	case "farmland", "farm":
		return name{"landcover", "farmland"}, true
	}
	switch t["natural"] {
	case "wood":
		return name{"landcover", "wood"}, true
	case "grassland":
		return name{"landcover", "grass"}, true
	case "wetland":
		return name{"landcover", "wetland"}, true
	case "scrub", "heath":
		return name{"landcover", "scrub"}, true
	}
	return name{}, false
}

// poiClass maps amenity, shop, and tourism tags to a point-of-interest class.
func poiClass(t map[string]string) (string, bool) {
	if v, ok := t["amenity"]; ok {
		switch v {
		case "hospital", "school", "restaurant", "cafe", "fast_food", "bar", "fuel", "bank",
			"pharmacy", "place_of_worship", "library", "toilets", "parking", "police":
			return v, true
		case "post_office":
			return "post", true
		case "fire_station":
			return "fire_station", true
		case "university", "college", "kindergarten":
			return "school", true
		case "pub":
			return "bar", true
		}
	}
	if t["shop"] != "" {
		return "shop", true
	}
	switch t["tourism"] {
	case "hotel", "motel", "guest_house", "hostel":
		return "lodging", true
	case "museum":
		return "museum", true
	case "attraction", "viewpoint":
		return "attraction", true
	}
	if t["leisure"] == "playground" {
		return "playground", true
	}
	return "", false
}

// adminLevel parses admin_level, returning 0 when it is missing or invalid.
// Values above 255 are clamped.
func adminLevel(t map[string]string) uint8 {
	v, err := strconv.Atoi(t["admin_level"])
	if err != nil || v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}
