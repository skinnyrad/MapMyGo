package tiler

// The reference encoder is the orb-based implementation the package used
// before encode.go. Tests compare the two on the same input.

import (
	"math"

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
	simp := simplify.DouglasPeucker(simplifyTolerance)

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
			g = dropDegenerate(simp.Simplify(g))
			if g == nil {
				continue
			}
		}

		feat := geojson.NewFeature(g)
		feat.Properties = properties(src, int(i), k)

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

// classProps holds the properties shared by every feature of a kind that has
// only a class. Encoding only reads them, so they can be shared between tiles.
var classProps = func() []geojson.Properties {
	out := make([]geojson.Properties, len(classify.Kinds))
	for i, k := range classify.Kinds {
		out[i] = geojson.Properties{"class": k.Class}
	}
	return out
}()

// properties returns the properties of feature i, which has kind k.
func properties(src Source, i int, k uint8) geojson.Properties {
	kind := classify.Kinds[k]
	attr := src.Attr(i)
	name := src.Name(i)
	if (kind.Layer != "boundary" || attr == 0) && name == "" {
		return classProps[k]
	}
	props := geojson.Properties{"class": kind.Class}
	if kind.Layer == "boundary" && attr > 0 {
		props["admin_level"] = int64(attr)
	}
	if name != "" {
		if kind.Layer == "housenumber" {
			props["housenumber"] = name
		} else {
			props["name"] = name
		}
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
func dropDegenerate(g orb.Geometry) orb.Geometry {
	switch v := g.(type) {
	case orb.LineString:
		if len(v) < 2 {
			return nil
		}
		return v
	case orb.Polygon:
		if p := cleanPolygon(v); p != nil {
			return p
		}
		return nil
	case orb.MultiPolygon:
		var out orb.MultiPolygon
		for _, p := range v {
			if cp := cleanPolygon(p); cp != nil {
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

func cleanPolygon(p orb.Polygon) orb.Polygon {
	if len(p) == 0 || len(p[0]) < 4 {
		return nil
	}
	if planar.Area(orb.Polygon{p[0]}) < minArea {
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
