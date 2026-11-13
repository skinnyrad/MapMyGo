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

// Kind is one thing a feature can be: a layer and the class it is written with,
// the OSM value it comes from, and the zoom it first appears at.
//
// Several kinds can share a layer and class. A road tagged highway=motorway_link
// is written with class "motorway", as in OpenMapTiles, but it is a kind of its
// own so that it can have its own zoom: tilemaker shows motorways from zoom 4 and
// their slip roads from zoom 9. Value names the kind in the configuration.
type Kind struct {
	Layer, Class string
	MinZoom      int // tilemaker's zoom for it, the default of the configuration
	Geom         Geometry
	Value        string // the setting's name; empty means the same as Class
	Area         AreaRule
}

// AreaRule says whether a polygon's size decides the zoom it appears at.
// Tilemaker gives buildings, water, landcover and residential land a minimum zoom
// from their area: a polygon first appears at the zoom where it is wider than
// about two pixels, so a lake shows at zoom 6 and a shed only at zoom 14. The
// rule can be turned off per layer in the configuration.
type AreaRule uint8

const (
	NoArea          AreaRule = iota // the kind's own zoom only
	ByArea                          // the larger of the kind's zoom and the zoom its area gives
	ResidentialArea                 // tilemaker's special case for landuse=residential
)

// Name is how the configuration refers to the kind within its layer: the OSM
// value when it has one of its own, otherwise the class.
func (k Kind) Name() string {
	if k.Value != "" {
		return k.Value
	}
	return k.Class
}

// Kinds is the table of all output kinds. A feature's Kind field indexes it.
var Kinds = []Kind{
	// Roads, one kind per highway value, with tilemaker's zoom for each
	// (process-openmaptiles.lua: z4RoadValues ... pathValues). Links are written
	// with their parent's class.
	{"transportation", "motorway", 4, Line, "", NoArea},
	{"transportation", "motorway", 9, Line, "motorway_link", NoArea},
	{"transportation", "trunk", 5, Line, "", NoArea},
	{"transportation", "trunk", 9, Line, "trunk_link", NoArea},
	{"transportation", "primary", 7, Line, "", NoArea},
	{"transportation", "primary", 10, Line, "primary_link", NoArea},
	{"transportation", "secondary", 9, Line, "", NoArea},
	{"transportation", "secondary", 10, Line, "secondary_link", NoArea},
	{"transportation", "tertiary", 11, Line, "", NoArea},
	{"transportation", "tertiary", 11, Line, "tertiary_link", NoArea},
	{"transportation", "busway", 11, Line, "", NoArea},
	{"transportation", "bus_guideway", 11, Line, "", NoArea},
	{"transportation", "minor", 12, Line, "unclassified", NoArea},
	{"transportation", "minor", 12, Line, "residential", NoArea},
	{"transportation", "minor", 12, Line, "living_street", NoArea},
	{"transportation", "minor", 12, Line, "road", NoArea},
	{"transportation", "raceway", 12, Line, "", NoArea},
	{"transportation", "service", 13, Line, "", NoArea},
	{"transportation", "track", 13, Line, "", NoArea},
	{"transportation", "path", 14, Line, "footway", NoArea},
	{"transportation", "path", 14, Line, "cycleway", NoArea},
	{"transportation", "path", 14, Line, "bridleway", NoArea},
	{"transportation", "path", 14, Line, "path", NoArea},
	{"transportation", "path", 14, Line, "steps", NoArea},
	{"transportation", "path", 14, Line, "pedestrian", NoArea},
	// Railways. A main line shows earlier than a branch, and sidings and yards
	// (a service tag) only at the last zoom, as in tilemaker.
	{"transportation", "rail", 8, Line, "rail_main", NoArea},
	{"transportation", "rail", 10, Line, "", NoArea},
	{"transportation", "rail", 10, Line, "narrow_gauge", NoArea},
	{"transportation", "rail", 14, Line, "rail_service", NoArea},
	{"transportation", "rail", 14, Line, "preserved", NoArea},
	{"transportation", "rail", 14, Line, "funicular", NoArea},
	{"transportation", "transit", 11, Line, "light_rail", NoArea},
	{"transportation", "transit", 14, Line, "subway", NoArea},
	{"transportation", "transit", 14, Line, "monorail", NoArea},
	{"transportation", "transit", 14, Line, "tram", NoArea},
	{"transportation", "ferry", 9, Line, "", NoArea},

	// Road labels: tilemaker writes a second feature, in transportation_name, for
	// every named or numbered road, with the road's own geometry. Its zoom depends
	// on the class (process-openmaptiles.lua, "Write names"). Companion links a
	// road kind to its label kind; nothing is classified as a label directly.
	{"transportation_name", "motorway", 7, Line, "", NoArea},
	{"transportation_name", "trunk", 8, Line, "", NoArea},
	{"transportation_name", "primary", 10, Line, "", NoArea},
	{"transportation_name", "secondary", 11, Line, "", NoArea},
	{"transportation_name", "tertiary", 13, Line, "", NoArea},
	{"transportation_name", "minor", 13, Line, "", NoArea},
	{"transportation_name", "track", 13, Line, "", NoArea},
	{"transportation_name", "service", 14, Line, "", NoArea},
	{"transportation_name", "path", 14, Line, "", NoArea},
	{"transportation_name", "busway", 14, Line, "", NoArea},
	{"transportation_name", "bus_guideway", 14, Line, "", NoArea},
	{"transportation_name", "raceway", 14, Line, "", NoArea},
	{"transportation_name", "rail", 14, Line, "", NoArea},
	{"transportation_name", "transit", 14, Line, "", NoArea},
	{"transportation_name", "ferry", 12, Line, "", NoArea},
	// Waterways: a named river from zoom 8, everything else from 12.
	{"waterway", "river", 8, Line, "", NoArea},
	{"waterway", "canal", 12, Line, "", NoArea},
	{"waterway", "stream", 12, Line, "", NoArea},
	{"waterway", "drain", 12, Line, "", NoArea},
	{"waterway", "ditch", 12, Line, "", NoArea},

	// Water. Lakes and the rest from zoom 6, ocean polygons from zoom 0; all but the
	// ocean appear by area.
	{"water", "lake", 6, Area, "", ByArea},
	{"water", "river", 6, Area, "", ByArea},
	{"water", "pond", 6, Area, "", ByArea},
	{"water", "dock", 6, Area, "", ByArea},
	{"water", "swimming_pool", 6, Area, "", ByArea},
	{"water", "ocean", 0, Area, "", NoArea},

	{"building", "building", 13, Area, "", ByArea},

	// Places, by the OSM value, with tilemaker's zoom. A town of more than 8000
	// people and a village of more than 2000 come earlier (town_large and
	// village_large; they are written with class town and village).
	{"place", "continent", 0, Point, "", NoArea},
	{"place", "country", 3, Point, "", NoArea},
	{"place", "state", 4, Point, "", NoArea},
	{"place", "province", 5, Point, "", NoArea},
	{"place", "city", 5, Point, "", NoArea},
	{"place", "town", 7, Point, "town_large", NoArea},
	{"place", "town", 8, Point, "", NoArea},
	{"place", "village", 9, Point, "village_large", NoArea},
	{"place", "village", 10, Point, "", NoArea},
	{"place", "borough", 10, Point, "", NoArea},
	{"place", "suburb", 11, Point, "", NoArea},
	{"place", "quarter", 12, Point, "", NoArea},
	{"place", "hamlet", 12, Point, "", NoArea},
	{"place", "island", 12, Point, "", NoArea},
	{"place", "neighbourhood", 13, Point, "", NoArea},
	{"place", "isolated_dwelling", 13, Point, "", NoArea},
	{"place", "locality", 13, Point, "", NoArea},

	// Administrative boundaries, by admin_level as tilemaker starts them (country 2,
	// state 3-4, region 5-6, district 7, local 8 and up). A boundary has no class,
	// only its admin_level and whether it is disputed. The lines are the ways of the
	// administrative relations and the ways tagged boundary=administrative; they are
	// not classified from tags (see BoundaryKind).
	{"boundary", "", 0, Line, "country", NoArea},
	{"boundary", "", 3, Line, "state", NoArea},
	{"boundary", "", 8, Line, "region", NoArea},
	{"boundary", "", 10, Line, "district", NoArea},
	{"boundary", "", 12, Line, "local", NoArea},

	// Land use: from zoom 11, except residential land, which comes by area.
	{"landuse", "residential", 8, Area, "", ResidentialArea},
	{"landuse", "commercial", 11, Area, "", NoArea},
	{"landuse", "industrial", 11, Area, "", NoArea},
	{"landuse", "retail", 11, Area, "", NoArea},
	{"landuse", "cemetery", 11, Area, "", NoArea},
	{"landuse", "railway", 11, Area, "", NoArea},
	{"landuse", "military", 11, Area, "", NoArea},
	{"landuse", "quarry", 11, Area, "", NoArea},
	{"landuse", "garages", 11, Area, "", NoArea},
	{"landuse", "bus_station", 11, Area, "", NoArea},
	{"landuse", "school", 11, Area, "", NoArea},
	{"landuse", "university", 11, Area, "", NoArea},
	{"landuse", "kindergarten", 11, Area, "", NoArea},
	{"landuse", "college", 11, Area, "", NoArea},
	{"landuse", "library", 11, Area, "", NoArea},
	{"landuse", "hospital", 11, Area, "", NoArea},
	{"landuse", "grave_yard", 11, Area, "", NoArea},
	{"landuse", "stadium", 11, Area, "", NoArea},
	{"landuse", "pitch", 11, Area, "", NoArea},
	{"landuse", "playground", 11, Area, "", NoArea},
	{"landuse", "track", 11, Area, "", NoArea},
	{"landuse", "theme_park", 11, Area, "", NoArea},
	{"landuse", "zoo", 11, Area, "", NoArea},
	{"landuse", "suburb", 11, Area, "", NoArea},
	{"landuse", "quarter", 11, Area, "", NoArea},
	{"landuse", "neighbourhood", 11, Area, "", NoArea},
	{"landuse", "dam", 11, Area, "", NoArea},

	// Parks: nature reserves and protected areas, from zoom 11. (An ordinary park,
	// leisure=park, is landcover with class grass, as in tilemaker.)
	{"park", "nature_reserve", 11, Area, "", NoArea},
	{"park", "national_park", 11, Area, "", NoArea},
	{"park", "protected_area", 11, Area, "", NoArea},

	// Land cover, one kind per OSM value, all by area. Written with the class on the left.
	{"landcover", "wood", 0, Area, "", ByArea},
	{"landcover", "wood", 0, Area, "forest", ByArea},
	{"landcover", "wetland", 0, Area, "", ByArea},
	{"landcover", "sand", 0, Area, "", ByArea},
	{"landcover", "sand", 0, Area, "beach", ByArea},
	{"landcover", "sand", 0, Area, "dune", ByArea},
	{"landcover", "farmland", 0, Area, "", ByArea},
	{"landcover", "farmland", 0, Area, "farm", ByArea},
	{"landcover", "farmland", 0, Area, "orchard", ByArea},
	{"landcover", "farmland", 0, Area, "vineyard", ByArea},
	{"landcover", "farmland", 0, Area, "plant_nursery", ByArea},
	{"landcover", "ice", 0, Area, "glacier", ByArea},
	{"landcover", "ice", 0, Area, "ice_shelf", ByArea},
	{"landcover", "rock", 0, Area, "bare_rock", ByArea},
	{"landcover", "rock", 0, Area, "scree", ByArea},
	{"landcover", "grass", 0, Area, "", ByArea},
	{"landcover", "grass", 0, Area, "fell", ByArea},
	{"landcover", "grass", 0, Area, "flowerbed", ByArea},
	{"landcover", "grass", 0, Area, "grassland", ByArea},
	{"landcover", "grass", 0, Area, "heath", ByArea},
	{"landcover", "grass", 0, Area, "scrub", ByArea},
	{"landcover", "grass", 0, Area, "shrubbery", ByArea},
	{"landcover", "grass", 0, Area, "tundra", ByArea},
	{"landcover", "grass", 0, Area, "meadow", ByArea},
	{"landcover", "grass", 0, Area, "allotments", ByArea},
	{"landcover", "grass", 0, Area, "park", ByArea},
	{"landcover", "grass", 0, Area, "village_green", ByArea},
	{"landcover", "grass", 0, Area, "recreation_ground", ByArea},
	{"landcover", "grass", 0, Area, "garden", ByArea},
	{"landcover", "grass", 0, Area, "golf_course", ByArea},

	// Points of interest. The class a feature is written with is its own (see POI);
	// these kinds group them as tilemaker ranks them, so the configuration can hide
	// a group or start it later. The four best ranked (hospitals, stations, bus
	// stops, attractions) are in the poi layer from zoom 12 and the rest in
	// poi_detail, from zoom 14. Everything else, which has no rank of its own, is
	// "other".
	{"poi", "hospital", 12, Point, "", NoArea},
	{"poi", "railway", 12, Point, "", NoArea},
	{"poi", "bus", 12, Point, "", NoArea},
	{"poi", "attraction", 12, Point, "", NoArea},
	{"poi", "harbor", 14, Point, "", NoArea},
	{"poi", "college", 14, Point, "", NoArea},
	{"poi", "school", 14, Point, "", NoArea},
	{"poi", "stadium", 14, Point, "", NoArea},
	{"poi", "zoo", 14, Point, "", NoArea},
	{"poi", "town_hall", 14, Point, "", NoArea},
	{"poi", "campsite", 14, Point, "", NoArea},
	{"poi", "cemetery", 14, Point, "", NoArea},
	{"poi", "park", 14, Point, "", NoArea},
	{"poi", "library", 14, Point, "", NoArea},
	{"poi", "police", 14, Point, "", NoArea},
	{"poi", "post", 14, Point, "", NoArea},
	{"poi", "golf", 14, Point, "", NoArea},
	{"poi", "shop", 14, Point, "", NoArea},
	{"poi", "grocery", 14, Point, "", NoArea},
	{"poi", "fast_food", 14, Point, "", NoArea},
	{"poi", "clothing_store", 14, Point, "", NoArea},
	{"poi", "office", 14, Point, "", NoArea},
	{"poi", "bar", 14, Point, "", NoArea},
	{"poi", "restaurant", 14, Point, "", NoArea},
	{"poi", "cafe", 14, Point, "", NoArea},
	{"poi", "fuel", 14, Point, "", NoArea},
	{"poi", "bank", 14, Point, "", NoArea},
	{"poi", "pharmacy", 14, Point, "", NoArea},
	{"poi", "place_of_worship", 14, Point, "", NoArea},
	{"poi", "toilets", 14, Point, "", NoArea},
	{"poi", "parking", 14, Point, "", NoArea},
	{"poi", "fire_station", 14, Point, "", NoArea},
	{"poi", "lodging", 14, Point, "", NoArea},
	{"poi", "museum", 14, Point, "", NoArea},
	{"poi", "playground", 14, Point, "", NoArea},
	{"poi", "other", 14, Point, "", NoArea},
	// Named places that are not points of interest are written to the poi layer
	// without a class (tilemaker's "poi_detail" catch-all): a named building at rank
	// 25, and a named landcover, landuse or aeroway area at rank 6.
	{"poi", "", 14, Point, "building_name", NoArea},
	{"poi", "", 14, Point, "area_name", NoArea},

	// Names of water: lakes and the like (from the centre of the polygon), and bays.
	{"water_name", "lake", 14, Point, "", NoArea},
	{"water_name", "pond", 14, Point, "", NoArea},
	{"water_name", "river", 14, Point, "", NoArea},
	{"water_name", "dock", 14, Point, "", NoArea},
	{"water_name", "bay", 14, Point, "", NoArea},
	// Named rivers and streams are labelled along their line, as roads are (see
	// Companion). The river line's setting is "river_line" because "river" is the
	// name of a river polygon.
	{"water_name", "stream", 14, Line, "", NoArea},
	{"water_name", "river", 14, Line, "river_line", NoArea},
	{"water_name", "canal", 14, Line, "", NoArea},
	{"water_name", "drain", 14, Line, "", NoArea},
	{"water_name", "ditch", 14, Line, "", NoArea},
	{"housenumber", "housenumber", 14, Point, "", NoArea},

	{"mountain_peak", "peak", 11, Point, "", NoArea},
	{"mountain_peak", "volcano", 11, Point, "", NoArea},

	// Aerodromes are labelled from zoom 10 by the kind of airport, and the airfield
	// itself is drawn from zoom 11.
	{"aerodrome_label", "international", 10, Point, "", NoArea},
	{"aerodrome_label", "public", 10, Point, "", NoArea},
	{"aerodrome_label", "regional", 10, Point, "", NoArea},
	{"aerodrome_label", "military", 10, Point, "", NoArea},
	{"aerodrome_label", "private", 10, Point, "", NoArea},
	{"aerodrome_label", "other", 10, Point, "", NoArea},
	// Tilemaker writes every aeroway value with its own class, as a line or, when
	// the way is closed, a polygon. The values that are mapped as both have a kind
	// of each: the polygon's is named with "_area".
	{"aeroway", "runway", 11, Line, "", NoArea},
	{"aeroway", "taxiway", 11, Line, "", NoArea},
	{"aeroway", "taxilane", 11, Line, "", NoArea},
	{"aeroway", "stopway", 11, Line, "", NoArea},
	{"aeroway", "parking_position", 11, Line, "", NoArea},
	{"aeroway", "jet_bridge", 11, Line, "", NoArea},
	{"aeroway", "airstrip", 11, Line, "", NoArea},
	{"aeroway", "model_runway", 11, Line, "", NoArea},
	{"aeroway", "aerodrome", 11, Area, "", NoArea},
	{"aeroway", "apron", 11, Area, "", NoArea},
	{"aeroway", "helipad", 11, Area, "", NoArea},
	{"aeroway", "hangar", 11, Area, "", NoArea},
	{"aeroway", "heliport", 11, Area, "", NoArea},
	{"aeroway", "runway", 11, Area, "runway_area", NoArea},
	{"aeroway", "taxiway", 11, Area, "taxiway_area", NoArea},
	{"aeroway", "taxilane", 11, Area, "taxilane_area", NoArea},
	{"aeroway", "stopway", 11, Area, "stopway_area", NoArea},
	{"aeroway", "parking_position", 11, Area, "parking_position_area", NoArea},
	{"aeroway", "jet_bridge", 11, Area, "jet_bridge_area", NoArea},
	{"aeroway", "airstrip", 11, Area, "airstrip_area", NoArea},
	{"aeroway", "model_runway", 11, Area, "model_runway_area", NoArea},
}

// Match is the result of classifying one element.
type Match struct {
	Kind uint8
	// Attr carries a numeric property: admin_level for boundaries.
	Attr uint8
}

// index finds a kind by layer and name, and byClass finds the first kind of a
// layer and class, for callers that know only the class.
var index, byClass = func() (map[[2]string]uint8, map[[2]string]uint8) {
	m, c := map[[2]string]uint8{}, map[[2]string]uint8{}
	for i, k := range Kinds {
		m[[2]string{k.Layer, k.Name()}] = uint8(i)
		if _, ok := c[[2]string{k.Layer, k.Class}]; !ok {
			c[[2]string{k.Layer, k.Class}] = uint8(i)
		}
	}
	return m, c
}()

// companions maps a road or waterway kind to its label kind (by class), -1 for none.
var companions = func() []int16 {
	c := make([]int16, len(Kinds))
	for i, k := range Kinds {
		c[i] = -1
		switch k.Layer {
		case "transportation":
			if j, ok := index[[2]string{"transportation_name", k.Class}]; ok {
				c[i] = int16(j)
			}
		case "waterway":
			for j, l := range Kinds {
				if l.Layer == "water_name" && l.Geom == Line && l.Class == k.Class {
					c[i] = int16(j)
				}
			}
		}
	}
	return c
}()

// Companion returns the kind of the label written along a road or waterway of the
// given kind (see the transportation_name and water_name line kinds), if it has one.
func Companion(kind uint8) (uint8, bool) {
	if int(kind) >= len(companions) || companions[kind] < 0 {
		return 0, false
	}
	return uint8(companions[kind]), true
}

// KindIndex returns the Kinds index for a layer and a kind's name. When there is
// no kind of that name it falls back to the first kind with that class.
func KindIndex(layer, name string) (uint8, bool) {
	if i, ok := index[[2]string{layer, name}]; ok {
		return i, true
	}
	i, ok := byClass[[2]string{layer, name}]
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
	kind, ok := index[[2]string{name.layer, name.class}]
	if !ok || Kinds[kind].Geom != geom {
		return Match{}, false
	}
	return Match{Kind: kind}, true
}

// ClassifyAll returns every feature an element is written as. A way or
// relation has its own kind, if any (the first match, as Classify gives it), and
// can also have kinds with Point geometry, which are drawn at the centre of its
// polygon: its house number, point of interest, airport label or lake name. A
// node can have several: an aerodrome label, a house number, a point of interest.
func ClassifyAll(tags map[string]string, geom Geometry) []Match {
	return AppendAll(nil, tags, geom)
}

// AppendAll is ClassifyAll appending to dst.
func AppendAll(out []Match, tags map[string]string, geom Geometry) []Match {
	if skipped(tags) {
		return out
	}
	var names []name
	if geom == Point {
		names = pointNames(tags)
	} else {
		if geom == Area {
			names = append(names, areaNames(withoutAerowayBuildings(tags))...)
		} else if n, ok := classifyName(tags, geom); ok {
			names = append(names, n)
		}
		names = append(names, centroidNames(tags, geom)...)
		names = appendCatchAll(names, tags)
	}
	for _, n := range names {
		kind, ok := index[[2]string{n.layer, n.class}]
		if !ok || (Kinds[kind].Geom != geom && Kinds[kind].Geom != Point) {
			continue
		}
		out = append(out, Match{Kind: kind})
	}
	return out
}

// appendCatchAll adds the poi without a class that tilemaker writes for a named
// building, or a named landcover, landuse or aeroway feature, that is not a point
// of interest already.
func appendCatchAll(names []name, t map[string]string) []name {
	if t["name"] == "" {
		return names
	}
	var area, building bool
	for _, n := range names {
		switch n.layer {
		case "poi":
			return names
		case "landcover", "landuse", "aeroway":
			area = true
		case "building":
			building = true
		}
	}
	switch {
	case area:
		return append(names, name{"poi", "area_name"})
	case building:
		return append(names, name{"poi", "building_name"})
	}
	return names
}

// pointNames lists what a node is written as, in tilemaker's order.
func pointNames(t map[string]string) []name {
	if v := t["place"]; v != "" {
		if n, ok := placeName(v, t); ok {
			return []name{{"place", n}}
		}
	}
	var out []name
	if t["aeroway"] == "aerodrome" {
		out = append(out, aerodromeName(t))
	}
	if t["addr:housenumber"] != "" {
		out = append(out, name{"housenumber", "housenumber"})
	}
	if c, _, _, ok := POI(t); ok {
		out = append(out, name{"poi", poiKindName(c)})
	}
	if v := t["natural"]; v == "peak" || v == "volcano" {
		out = append(out, name{"mountain_peak", v})
	} else if v == "bay" {
		out = append(out, name{"water_name", "bay"})
	}
	return out
}

func aerodromeName(t map[string]string) name {
	if aerodromeValues[t["aerodrome"]] {
		return name{"aerodrome_label", t["aerodrome"]}
	}
	return name{"aerodrome_label", "other"}
}

// centroidNames lists the point kinds a way or relation also has, drawn at the
// centre of its polygon.
func centroidNames(t map[string]string, geom Geometry) []name {
	var out []name
	if geom == Area && t["aeroway"] == "aerodrome" {
		out = append(out, aerodromeName(t))
	}
	if t["addr:housenumber"] != "" {
		out = append(out, name{"housenumber", "housenumber"})
	}
	if geom == Area {
		// Only actual lakes are named, not every basin: tilemaker's rule.
		if t["name"] != "" && t["natural"] == "water" && t["water"] != "basin" && t["water"] != "wastewater" {
			if c, ok := waterClass(t); ok {
				if _, ok := index[[2]string{"water_name", c}]; ok {
					out = append(out, name{"water_name", c})
				}
			}
		}
	}
	if c, _, _, ok := POI(t); ok {
		// Water has no POI of its own, as in tilemaker's profile.
		if _, isWater := waterClass(t); !isWater || geom != Area {
			out = append(out, name{"poi", poiKindName(c)})
		}
	}
	return out
}

// name is a layer and the name of a kind in it (Kind.Name).
type name struct{ layer, class string }

func classifyName(t map[string]string, geom Geometry) (name, bool) {
	if skipped(t) {
		return name{}, false
	}
	t = withoutAerowayBuildings(t)

	if geom == Point {
		if ns := pointNames(t); len(ns) > 0 {
			return ns[0], true
		}
		return name{}, false
	}

	if geom == Line {
		if v := t["aeroway"]; aerowayLines[v] {
			return name{"aeroway", v}, true
		}
	}

	if v, ok := t["highway"]; ok && geom == Line {
		switch v {
		case "motorway", "motorway_link", "trunk", "trunk_link", "primary", "primary_link",
			"secondary", "secondary_link", "tertiary", "tertiary_link", "busway", "bus_guideway",
			"unclassified", "residential", "living_street", "road", "raceway",
			"service", "track", "footway", "cycleway", "bridleway", "path", "steps", "pedestrian":
			return name{"transportation", v}, true
		case "shipway":
			return name{"transportation", "ferry"}, true
		}
	}
	if geom == Line {
		if v := t["railway"]; v != "" {
			switch v {
			case "rail":
				switch {
				case t["service"] != "":
					return name{"transportation", "rail_service"}, true
				case t["usage"] == "main":
					return name{"transportation", "rail_main"}, true
				}
				return name{"transportation", "rail"}, true
			case "narrow_gauge", "preserved", "funicular", "light_rail", "subway", "monorail", "tram":
				return name{"transportation", v}, true
			}
		}
		if t["route"] == "ferry" {
			return name{"transportation", "ferry"}, true
		}
	}

	if geom == Line {
		switch t["waterway"] {
		case "river", "canal", "stream", "drain", "ditch":
			return name{"waterway", t["waterway"]}, true
		}
	}
	if geom != Area {
		return name{}, false
	}
	if ns := areaNames(t); len(ns) > 0 {
		return ns[0], true
	}
	return name{}, false
}

// areaNames lists everything a polygon is drawn as, in the order tilemaker's
// profile writes it. One element can be several: a library building is a building
// and a landuse; a nature reserve of woodland is landcover and a park. Water ends
// the list, as it does in the profile (nothing after it is written).
func areaNames(t map[string]string) []name {
	var out []name
	if v := t["aeroway"]; aerowayAreas[v] {
		out = append(out, name{"aeroway", v})
	} else if aerowayLines[v] {
		out = append(out, name{"aeroway", v + "_area"})
	}
	building := t["building"] != "" && t["building"] != "no"
	if building {
		out = append(out, name{"building", "building"})
	} else if t["waterway"] == "dam" {
		out = append(out, name{"building", "building"}) // a dam is a building as well as landuse
	}
	if c, ok := waterClass(t); ok {
		return append(out, name{"water", c})
	}
	if n, ok := landName(t); ok {
		out = append(out, n)
	}
	switch {
	case t["leisure"] == "nature_reserve":
		out = append(out, name{"park", "nature_reserve"})
	case t["boundary"] == "national_park" || t["boundary"] == "protected_area":
		out = append(out, name{"park", t["boundary"]})
	}
	return out
}

// skipped reports whether tilemaker's preprocessing drops an element altogether:
// disused things, proposed roads, and national forests of the US Forest Service.
func skipped(t map[string]string) bool {
	if t["disused"] == "yes" || t["highway"] == "proposed" {
		return true
	}
	return t["boundary"] != "" && t["protection_title"] == "National Forest" && t["operator"] == "United States Forest Service"
}

// withoutAerowayBuildings makes an aeroway terminal, gate or tower a building.
func withoutAerowayBuildings(t map[string]string) map[string]string {
	if aerowayBuildings[t["aeroway"]] {
		t = withTag(t, "building", "yes")
		t = withTag(t, "aeroway", "")
	}
	return t
}

// withTag returns a copy of the tags with one set, leaving the original alone:
// the callers keep using their map.
func withTag(t map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(t)+1)
	for kk, vv := range t {
		out[kk] = vv
	}
	out[k] = v
	return out
}

var aerowayLines = setOf("runway", "taxiway", "taxilane", "stopway", "parking_position", "jet_bridge", "airstrip", "model_runway")
var aerowayAreas = setOf("aerodrome", "apron", "helipad", "hangar", "heliport")

var aerowayBuildings = map[string]bool{"terminal": true, "gate": true, "tower": true}

var aerodromeValues = map[string]bool{"international": true, "public": true, "regional": true, "military": true, "private": true}

// placeName returns the kind for a place node. Tilemaker shows a town of more
// than 8000 people at zoom 7 instead of 8, and a village of more than 2000 at 9
// instead of 10.
func placeName(v string, t map[string]string) (string, bool) {
	pop, _ := strconv.Atoi(t["population"])
	switch v {
	case "continent", "country", "state", "province", "city", "borough", "suburb", "quarter",
		"hamlet", "island", "neighbourhood", "isolated_dwelling", "locality":
		return v, true
	case "town":
		if pop > 8000 {
			return "town_large", true
		}
		return "town", true
	case "village":
		if pop > 2000 {
			return "village_large", true
		}
		return "village", true
	}
	return "", false
}

// waterClass classifies an area as water, as tilemaker's water block does, or
// returns false when it is not water.
func waterClass(t map[string]string) (string, bool) {
	water := t["water"]
	isWater := t["natural"] == "water" || t["natural"] == "bay" || t["natural"] == "spring" ||
		t["leisure"] == "swimming_pool" || t["landuse"] == "reservoir" || t["landuse"] == "basin" ||
		t["landuse"] == "salt_pond" || t["waterway"] == "dock" || t["waterway"] == "riverbank" ||
		waterTypes[water]
	if !isWater || t["covered"] == "yes" {
		return "", false
	}
	switch {
	case t["waterway"] == "dock":
		return "dock", true
	case t["leisure"] == "swimming_pool":
		return "swimming_pool", true
	case t["landuse"] == "salt_pond" || water == "pond" || water == "basin" || water == "wastewater":
		return "pond", true
	case waterTypes[water] || t["waterway"] == "riverbank":
		return "river", true
	}
	return "lake", true
}

var waterTypes = map[string]bool{"river": true, "stream": true, "canal": true, "ditch": true, "drain": true, "pond": true, "basin": true, "wastewater": true}

// landcoverValue maps the OSM value of landuse, natural or leisure to its kind
// name: the value itself where it is one of the table's, or the class where the
// class is the name.
var landcoverClass = map[string]string{
	"wood": "wood", "forest": "wood", "wetland": "wetland",
	"beach": "sand", "sand": "sand", "dune": "sand",
	"farmland": "farmland", "farm": "farmland", "orchard": "farmland", "vineyard": "farmland", "plant_nursery": "farmland",
	"glacier": "ice", "ice_shelf": "ice", "bare_rock": "rock", "scree": "rock",
	"fell": "grass", "flowerbed": "grass", "grassland": "grass", "heath": "grass", "scrub": "grass",
	"shrubbery": "grass", "tundra": "grass", "grass": "grass", "meadow": "grass", "allotments": "grass",
	"park": "grass", "village_green": "grass", "recreation_ground": "grass", "garden": "grass", "golf_course": "grass",
}

var landuseValues = map[string]bool{
	"railway": true, "cemetery": true, "military": true, "quarry": true, "residential": true, "commercial": true,
	"industrial": true, "garages": true, "retail": true, "bus_station": true, "school": true, "university": true,
	"kindergarten": true, "college": true, "library": true, "hospital": true, "grave_yard": true, "stadium": true,
	"pitch": true, "playground": true, "track": true, "theme_park": true, "zoo": true, "suburb": true,
	"quarter": true, "neighbourhood": true, "dam": true,
}

// landName follows tilemaker's lookup: the first of landuse, natural and leisure
// that is set decides, and if that is not land cover, land use may come from
// amenity, tourism, place or waterway, but only when none of the three was set.
func landName(t map[string]string) (name, bool) {
	l := t["landuse"]
	if l == "field" {
		l = "farmland"
	}
	if l == "meadow" && t["meadow"] == "agricultural" {
		l = "farmland"
	}
	if l == "" {
		l = t["natural"]
	}
	if l == "" {
		l = t["leisure"]
	}
	if _, ok := landcoverClass[l]; ok {
		return name{"landcover", l}, true
	}
	if l == "" {
		l = t["amenity"]
	}
	if l == "" {
		l = t["tourism"]
	}
	if l == "" {
		l = t["place"]
	}
	if l == "" {
		l = t["waterway"]
	}
	if landuseValues[l] {
		return name{"landuse", l}, true
	}
	return name{}, false
}

// DefaultAdminLevel is the admin_level of a boundary that does not say.
const DefaultAdminLevel = 11

// AdminLevel parses an admin_level tag: DefaultAdminLevel when it is missing or
// not a number, and at most 255.
func AdminLevel(v string) uint8 {
	n, ok := parseNumber(v)
	if !ok || n < 0 {
		return DefaultAdminLevel
	}
	return uint8(min(n, 255))
}

// BoundaryKind returns the kind of an administrative boundary of the given level.
func BoundaryKind(level uint8) uint8 {
	switch {
	case level <= 2:
		return boundaryKinds[0]
	case level <= 4:
		return boundaryKinds[1]
	case level <= 6:
		return boundaryKinds[2]
	case level == 7:
		return boundaryKinds[3]
	}
	return boundaryKinds[4]
}

var boundaryKinds = func() [5]uint8 {
	var out [5]uint8
	for i, n := range []string{"country", "state", "region", "district", "local"} {
		out[i] = index[[2]string{"boundary", n}]
	}
	return out
}()
