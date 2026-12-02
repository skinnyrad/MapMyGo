package add

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/encoding/wkt"
	"github.com/paulmach/orb/geojson"
)

// mergeTiles adds the features of added to existing and returns the combined
// tile, gzip-compressed. Layers keep the order they have in existing; layers
// only in added follow. A feature of added that is identical (same geometry and
// same properties) to one already in the layer is dropped, so adding the same
// data twice changes nothing. changed is false when nothing was new, in which
// case the result is existing itself.
func mergeTiles(existing, added []byte) (merged []byte, changed bool, err error) {
	old, err := decodeTile(existing)
	if err != nil {
		return nil, false, fmt.Errorf("existing tile: %w", err)
	}
	add, err := decodeTile(added)
	if err != nil {
		return nil, false, fmt.Errorf("new tile: %w", err)
	}

	byName := make(map[string]*mvt.Layer, len(old))
	seen := make(map[string]map[string]struct{}, len(old))
	for _, l := range old {
		if _, dup := byName[l.Name]; dup {
			continue
		}
		byName[l.Name] = l
		keys := make(map[string]struct{}, len(l.Features))
		for _, f := range l.Features {
			keys[featureKey(f)] = struct{}{}
		}
		seen[l.Name] = keys
	}

	for _, l := range add {
		dst := byName[l.Name]
		if dst == nil {
			dst = &mvt.Layer{Name: l.Name, Version: l.Version, Extent: l.Extent}
			old = append(old, dst)
			byName[l.Name] = dst
			seen[l.Name] = map[string]struct{}{}
		}
		keys := seen[l.Name]
		for _, f := range l.Features {
			k := featureKey(f)
			if _, dup := keys[k]; dup {
				continue
			}
			keys[k] = struct{}{}
			dst.Features = append(dst.Features, f)
			changed = true
		}
	}
	if !changed {
		return existing, false, nil
	}

	// Layers that ended up empty (a layer only in added with no features cannot
	// happen, but an empty existing one can) are not written.
	out := old[:0]
	for _, l := range old {
		if len(l.Features) > 0 {
			out = append(out, l)
		}
	}
	raw, err := mvt.Marshal(mvt.Layers(out))
	if err != nil {
		return nil, false, err
	}
	data, err := gzipBytes(raw)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func decodeTile(data []byte) (mvt.Layers, error) {
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		if data, err = io.ReadAll(zr); err != nil {
			return nil, err
		}
	}
	return mvt.Unmarshal(data)
}

func gzipBytes(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// featureKey identifies a feature by its geometry and properties. Property maps
// are written with sorted keys, so equal maps give equal keys.
// Numbers are compared as numbers whatever integer or float type they were
// decoded as, since writing a tile again can change that type.
func featureKey(f *geojson.Feature) string {
	props := make(map[string]any, len(f.Properties))
	for k, v := range f.Properties {
		switch n := v.(type) {
		case int:
			v = float64(n)
		case int64:
			v = float64(n)
		case uint:
			v = float64(n)
		case uint64:
			v = float64(n)
		case float32:
			v = float64(n)
		}
		props[k] = v
	}
	b, _ := json.Marshal(props)
	return wkt.MarshalString(canonical(f.Geometry)) + "|" + string(b)
}

// canonical returns the geometry with every polygon ring turned to one
// direction and started at its lowest point. Writing a tile again can change
// either, and the same ring must give the same key.
func canonical(g orb.Geometry) orb.Geometry {
	switch g := g.(type) {
	case orb.Polygon:
		return canonicalPolygon(g)
	case orb.MultiPolygon:
		out := make(orb.MultiPolygon, len(g))
		for i, p := range g {
			out[i] = canonicalPolygon(p)
		}
		return out
	case orb.LineString:
		return dedupe(orb.LineString(g))
	case orb.MultiLineString:
		out := make(orb.MultiLineString, len(g))
		for i, l := range g {
			out[i] = dedupe(l)
		}
		return out
	}
	return g
}

// dedupe drops a point equal to the one before it. A tile written again loses
// such repeats, so they must not make two copies of a feature look different.
func dedupe[T ~[]orb.Point](pts T) T {
	out := make(T, 0, len(pts))
	for i, p := range pts {
		if i == 0 || p != pts[i-1] {
			out = append(out, p)
		}
	}
	return out
}

func canonicalPolygon(p orb.Polygon) orb.Polygon {
	out := make(orb.Polygon, len(p))
	for i, r := range p {
		out[i] = canonicalRing(r)
	}
	return out
}

func canonicalRing(r orb.Ring) orb.Ring {
	n := len(r)
	if n > 1 && r[0] == r[n-1] {
		n--
	}
	if n < 3 {
		return r
	}
	pts := dedupe(append(orb.Ring(nil), r[:n]...))
	if n = len(pts); n > 1 && pts[0] == pts[n-1] {
		pts = pts[:n-1]
	}
	if n = len(pts); n < 3 {
		return pts
	}
	if orb.Ring(pts).Orientation() == orb.CW {
		for i, j := 0, n-1; i < j; i, j = i+1, j-1 {
			pts[i], pts[j] = pts[j], pts[i]
		}
	}
	low := 0
	for i, pt := range pts {
		if pt[0] < pts[low][0] || (pt[0] == pts[low][0] && pt[1] < pts[low][1]) {
			low = i
		}
	}
	out := make(orb.Ring, 0, n+1)
	out = append(out, pts[low:]...)
	out = append(out, pts[:low]...)
	return append(out, out[0])
}
