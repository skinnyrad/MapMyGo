package render

import (
	"bytes"
	"fmt"
	"image/color"
	"image/png"
	"math"

	"github.com/fogleman/gg"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/style"
)

// referenceSize is the tile size that style pixel values are defined for.
// Output tiles are scaled from it, so line widths stay proportional.
const referenceSize = 256

// Subtile selects a part of a tile to draw, for overzoom. Levels is how many
// zoom levels the output is below the tile being drawn, and X and Y locate the
// output within the 2^Levels by 2^Levels grid. The zero value draws the whole tile.
type Subtile struct {
	Levels int
	X, Y   int
}

type Renderer struct {
	style    *style.Style
	tileSize int
}

func New(s *style.Style, tileSize int) *Renderer {
	return &Renderer{style: s, tileSize: tileSize}
}

// Render draws a decoded (uncompressed) MVT tile for zoom z and returns it as PNG.
// The style is evaluated at z, and sub selects which part of the tile to draw.
func (r *Renderer) Render(tile []byte, z int, sub Subtile) ([]byte, error) {
	layers, err := mvt.Unmarshal(tile)
	if err != nil {
		return nil, fmt.Errorf("decode mvt: %w", err)
	}
	byName := make(map[string]*mvt.Layer, len(layers))
	for _, l := range layers {
		byName[l.Name] = l
	}

	size := float64(r.tileSize)
	scale := float64(int(1) << sub.Levels)
	ox, oy := float64(sub.X)*size, float64(sub.Y)*size

	dc := gg.NewContext(r.tileSize, r.tileSize)
	dc.SetFillRuleEvenOdd()
	zoom := float64(z)

	for _, l := range r.style.Layers {
		if !l.Visible(zoom) {
			continue
		}
		paint, err := l.PaintAt(zoom)
		if err != nil {
			return nil, err
		}
		c := paintColor(paint)

		if l.Type == "background" {
			dc.SetColor(c)
			dc.DrawRectangle(0, 0, size, size)
			dc.Fill()
			continue
		}

		layer, ok := byName[l.SourceLayer]
		if !ok {
			continue
		}
		extent := float64(layer.Extent)
		if extent == 0 {
			extent = mvt.DefaultExtent
		}
		xf := transform{k: size / extent * scale, ox: ox, oy: oy}

		switch l.Type {
		case "fill":
			dc.SetColor(c)
			for _, f := range layer.Features {
				gt := GeomType(f.Geometry)
				if gt != "Polygon" || !matches(l, f, gt, zoom) {
					continue
				}
				addPolygons(dc, f.Geometry, xf)
			}
			dc.Fill()

		case "line":
			dc.SetColor(c)
			dc.SetLineWidth(paint.Width * size / referenceSize)
			dc.SetLineCap(lineCap(l.LineCap))
			dc.SetLineJoin(lineJoin(l.LineJoin))
			for _, f := range layer.Features {
				gt := GeomType(f.Geometry)
				if gt != "LineString" || !matches(l, f, gt, zoom) {
					continue
				}
				addLines(dc, f.Geometry, xf)
				dc.Stroke()
			}
		}
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, dc.Image()); err != nil {
		return nil, fmt.Errorf("encode png: %w", err)
	}
	return buf.Bytes(), nil
}

// transform maps MVT coordinates to output pixels: x = mvt*k - ox.
type transform struct {
	k, ox, oy float64
}

func (t transform) apply(p orb.Point) (float64, float64) {
	return p[0]*t.k - t.ox, p[1]*t.k - t.oy
}

func matches(l *style.Layer, f *geojson.Feature, gt string, zoom float64) bool {
	return l.Filter == nil || l.Filter(style.Feature{Properties: f.Properties, GeomType: gt, Zoom: zoom})
}

func paintColor(p style.Paint) color.NRGBA {
	c := p.Color
	c.A = uint8(math.Round(float64(c.A) * p.Opacity))
	return c
}

// GeomType returns the Mapbox geometry type name ("Point", "LineString", or "Polygon").
func GeomType(g orb.Geometry) string {
	switch g.(type) {
	case orb.Point, orb.MultiPoint:
		return "Point"
	case orb.LineString, orb.MultiLineString:
		return "LineString"
	case orb.Polygon, orb.MultiPolygon:
		return "Polygon"
	}
	return ""
}

func addPolygons(dc *gg.Context, g orb.Geometry, xf transform) {
	switch v := g.(type) {
	case orb.Polygon:
		addPolygon(dc, v, xf)
	case orb.MultiPolygon:
		for _, p := range v {
			addPolygon(dc, p, xf)
		}
	}
}

func addPolygon(dc *gg.Context, p orb.Polygon, xf transform) {
	for _, ring := range p {
		addPath(dc, ring, xf)
		dc.ClosePath()
	}
}

func addLines(dc *gg.Context, g orb.Geometry, xf transform) {
	switch v := g.(type) {
	case orb.LineString:
		addPath(dc, v, xf)
	case orb.MultiLineString:
		for _, ls := range v {
			addPath(dc, ls, xf)
		}
	}
}

func addPath(dc *gg.Context, pts []orb.Point, xf transform) {
	for i, pt := range pts {
		x, y := xf.apply(pt)
		if i == 0 {
			dc.MoveTo(x, y)
		} else {
			dc.LineTo(x, y)
		}
	}
}

func lineCap(s string) gg.LineCap {
	switch s {
	case "round":
		return gg.LineCapRound
	case "square":
		return gg.LineCapSquare
	}
	return gg.LineCapButt
}

func lineJoin(s string) gg.LineJoin {
	if s == "round" {
		return gg.LineJoinRound
	}
	return gg.LineJoinBevel
}
