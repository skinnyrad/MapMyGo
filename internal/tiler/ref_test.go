package tiler

// The reference encoder is the orb-based implementation the package used
// before encode.go. Tests compare the two on the same input.

import (
	"math"
	"strings"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/clip"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"
	"github.com/paulmach/orb/planar"
	"github.com/paulmach/orb/simplify"

	"mapmygo/internal/classify"
)

// encodeTile clips, simplifies, and encodes the features of one tile. It returns
// nil when nothing is left to draw.
func refEncodeTile(src Source, z, tx, ty int, idx []uint32) ([]byte, error) {
	scale := math.Ldexp(1, z)
	ox, oy := float64(tx), float64(ty)
	bound := orb.Bound{Min: orb.Point{-buffer, -buffer}, Max: orb.Point{extent + buffer, extent + buffer}}
	minA := minAreaAt(z)

	layers := map[string]*mvt.Layer{}
	for _, i := range idx {
		k := src.Kind(int(i))
		kind := classify.Kinds[k]
		geom := src.Geom(int(i))
		if geom == nil {
			continue
		}
		g := project(geom, ox, oy, scale)
		if p, isPoint := g.(orb.Point); isPoint {
			if p[0] < -buffer || p[1] < -buffer || p[0] > extent+buffer || p[1] > extent+buffer {
				continue
			}
		} else {
			g = clip.Geometry(bound, g)
			if g == nil {
				continue
			}
			if tolSqAt(k, z) > 0 {
				g = simplifyKeepingSmall(g, kindTolerance[k])
			}
			g = dropDegenerate(g, minA)
			if g == nil {
				continue
			}
		}

		feat := geojson.NewFeature(g)
		feat.Properties = properties(src, int(i), k, z)

		l := layers[kind.Layer]
		if l == nil {
			l = &mvt.Layer{Name: kind.Layer, Version: 2, Extent: extent}
			layers[kind.Layer] = l
		}
		l.Features = append(l.Features, feat)
	}
	if len(layers) == 0 {
		return nil, nil
	}
	var ls mvt.Layers
	for _, l := range layers {
		ls = append(ls, l)
	}
	raw, err := mvt.Marshal(ls)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// properties returns the properties of feature i, which has kind k, in a tile of
// zoom z. The test sources carry no extras, so only the attributes a layer writes
// by default appear, written out here from the profile, not from the encoder's tables.
func properties(src Source, i int, k uint8, z int) geojson.Properties {
	kind := classify.Kinds[k]
	attr := src.Attr(i)
	name := src.Name(i)
	props := geojson.Properties{"class": kind.Class}
	if kind.Layer == "housenumber" {
		delete(props, "class") // an address has only its number
	}
	if kind.Layer == "boundary" {
		delete(props, "class") // a boundary has its admin_level and disputed flag only
		props["disputed"] = int64(0)
		if attr > 0 {
			props["admin_level"] = int64(attr)
		}
	}
	if name != "" {
		if kind.Layer == "housenumber" {
			props["housenumber"] = name
		} else {
			props["name"] = name
			props["name:latin"] = name // tilemaker writes the name under this key too
		}
	}
	switch kind.Layer {
	case "transportation":
		if strings.HasSuffix(kind.Value, "_link") {
			props["ramp"] = int64(1)
		}
		switch kind.Class {
		case "minor", "path":
			props["subclass"] = kind.Value
		case "rail", "transit":
			sub := kind.Value
			if sub == "" || sub == "rail_main" || sub == "rail_service" {
				sub = "rail"
			}
			props["subclass"] = sub
		}
		if z >= 9 {
			props["layer"] = int64(0)
			if kind.Class != "rail" && kind.Class != "transit" && kind.Class != "ferry" {
				props["toll"] = false
			}
		}
	case "poi":
		if kind.Class == "" { // a named building or area: no class, a rank by what it is
			delete(props, "class")
			props["rank"] = int64(6)
			if kind.Value == "building_name" {
				props["rank"] = int64(25)
			}
			break
		}
		props["layer"] = int64(0)
		props["indoor"] = false
	case "mountain_peak":
		props["rank"] = int64(1)
	case "park":
		if kind.Class == "protected_area" { // no protection title in the test sources: no class
			delete(props, "class")
		}
	case "waterway":
		props["intermittent"] = int64(0)
	case "building":
		props["render_height"] = 3.66
		props["render_min_height"] = int64(0)
	}
	return props
}

// project maps world coordinates into the tile's extent coordinates.
func project(g orb.Geometry, ox, oy, scale float64) orb.Geometry {
	pt := func(p orb.Point) orb.Point {
		return orb.Point{(p[0]*scale - ox) * extent, (p[1]*scale - oy) * extent}
	}
	ring := func(r orb.Ring) orb.Ring {
		out := make(orb.Ring, len(r))
		for i, p := range r {
			out[i] = pt(p)
		}
		return out
	}
	line := func(l orb.LineString) orb.LineString {
		out := make(orb.LineString, len(l))
		for i, p := range l {
			out[i] = pt(p)
		}
		return out
	}
	switch v := g.(type) {
	case orb.Point:
		return pt(v)
	case orb.LineString:
		return line(v)
	case orb.Polygon:
		out := make(orb.Polygon, len(v))
		for i, r := range v {
			out[i] = ring(r)
		}
		return out
	case orb.MultiPolygon:
		out := make(orb.MultiPolygon, len(v))
		for i, p := range v {
			pp := make(orb.Polygon, len(p))
			for k, r := range p {
				pp[k] = ring(r)
			}
			out[i] = pp
		}
		return out
	}
	return g
}

// dropDegenerate removes lines with fewer than two points and polygons that are
// too small or whose rings collapsed. It returns nil when nothing is left.
func dropDegenerate(g orb.Geometry, minA float64) orb.Geometry {
	switch v := g.(type) {
	case orb.LineString:
		if len(v) < 2 {
			return nil
		}
		return v
	case orb.Polygon:
		if p := cleanPolygon(v, minA); p != nil {
			return p
		}
		return nil
	case orb.MultiPolygon:
		var out orb.MultiPolygon
		for _, p := range v {
			if cp := cleanPolygon(p, minA); cp != nil {
				out = append(out, cp)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return g
}

func cleanPolygon(p orb.Polygon, minA float64) orb.Polygon {
	if len(p) == 0 || len(p[0]) < 4 {
		return nil
	}
	if planar.Area(orb.Polygon{p[0]}) < minA {
		return nil
	}
	var out orb.Polygon
	for _, r := range p {
		if len(r) >= 4 {
			out = append(out, r)
		}
	}
	return out
}

// simplifyKeepingSmall simplifies, but a polygon's outer ring that would collapse
// is simplified again with a tolerance a quarter, then a sixteenth, as large, and
// then not at all: the reference of the encoder's simplifyOuter.
func simplifyKeepingSmall(g orb.Geometry, tol float64) orb.Geometry {
	keep := func(p orb.Polygon) orb.Polygon {
		for _, div := range []float64{1, 4, 16} {
			out, _ := simplify.DouglasPeucker(tol / div).Simplify(p.Clone()).(orb.Polygon)
			if len(out) > 0 && len(out[0]) >= 4 {
				return out
			}
		}
		return p
	}
	switch v := g.(type) {
	case orb.Polygon:
		return keep(v)
	case orb.MultiPolygon:
		var out orb.MultiPolygon
		for _, p := range v {
			out = append(out, keep(p))
		}
		return out
	}
	return simplify.DouglasPeucker(tol).Simplify(g)
}
