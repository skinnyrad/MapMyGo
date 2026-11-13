package render

import (
	"bytes"
	"fmt"
	"image/color"
	"image/png"
	"math"
	"sort"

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

// Neighbor is a tile next to the one being drawn, at the same zoom. Labels are
// placed using the neighbours' features too, so a name near a tile edge is drawn
// whole (and placed the same way) in both tiles instead of being cut off.
type Neighbor struct {
	DX, DY int    // offset from the drawn tile's data tile, each -1, 0 or 1
	Data   []byte // decoded (uncompressed) MVT
}

// Render draws a decoded (uncompressed) MVT tile for zoom z and returns it as PNG.
// The style is evaluated at z, and sub selects which part of the tile to draw.
// Neighbours only contribute labels.
func (r *Renderer) Render(tile []byte, z int, sub Subtile, neighbors ...Neighbor) ([]byte, error) {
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
	var symbols []*style.Layer

	for _, l := range r.style.Layers {
		if !l.Visible(zoom) {
			continue
		}
		if l.Type == "symbol" {
			symbols = append(symbols, l) // labels go on top of everything, below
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

		// Layers whose paint depends on the feature are drawn feature by
		// feature; the others in one batch.
		dyn := l.DataDriven()

		switch l.Type {
		case "fill", "fill-extrusion":
			flush := func(p style.Paint) {
				dc.SetColor(paintColor(p))
				if !p.HasOutline {
					dc.Fill()
					return
				}
				dc.FillPreserve()
				dc.SetColor(paintColor(style.Paint{Color: p.Outline, Opacity: p.Opacity}))
				dc.SetLineWidth(size / referenceSize)
				dc.Stroke()
			}
			// Each feature is filled on its own: filling a whole layer as one
			// even-odd path would cancel wherever two features overlap, and
			// they do overlap (OSM water over the ocean polygon, for one).
			// Even-odd within a feature still cuts out its holes.
			for _, f := range layer.Features {
				gt := GeomType(f.Geometry)
				if gt != "Polygon" || !matches(l, f, gt, zoom) {
					continue
				}
				fp := paint
				if dyn {
					var err error
					fp, err = l.PaintFor(zoom, style.Feature{Properties: f.Properties, GeomType: gt, Zoom: zoom})
					if err != nil {
						return nil, err
					}
				}
				addPolygons(dc, f.Geometry, xf)
				flush(fp)
			}

		case "line":
			setLine := func(p style.Paint) {
				dc.SetColor(paintColor(p))
				width := p.Width * size / referenceSize
				dc.SetLineWidth(width)
				dashes := make([]float64, len(p.Dash))
				for i, d := range p.Dash {
					dashes[i] = d * width
				}
				dc.SetDash(dashes...)
			}
			dc.SetLineCap(lineCap(l.LineCap))
			dc.SetLineJoin(lineJoin(l.LineJoin))
			setLine(paint)
			for _, f := range layer.Features {
				gt := GeomType(f.Geometry)
				// Like MapLibre, a line layer also outlines polygons.
				if (gt != "LineString" && gt != "Polygon") || !matches(l, f, gt, zoom) {
					continue
				}
				if dyn {
					fp, err := l.PaintFor(zoom, style.Feature{Properties: f.Properties, GeomType: gt, Zoom: zoom})
					if err != nil {
						return nil, err
					}
					setLine(fp)
				}
				if gt == "Polygon" {
					addPolygons(dc, f.Geometry, xf) // the rings, as closed lines
				} else {
					addLines(dc, f.Geometry, xf)
				}
				dc.Stroke()
			}
			dc.SetDash()

		case "circle":
			for _, f := range layer.Features {
				gt := GeomType(f.Geometry)
				if gt != "Point" || !matches(l, f, gt, zoom) {
					continue
				}
				fp := paint
				if dyn {
					var err error
					fp, err = l.PaintFor(zoom, style.Feature{Properties: f.Properties, GeomType: gt, Zoom: zoom})
					if err != nil {
						return nil, err
					}
				}
				radius := fp.Radius * size / referenceSize
				strokeW := fp.StrokeWidth * size / referenceSize
				for _, pt := range points(f.Geometry) {
					x, y := xf.apply(pt)
					if x < -radius || y < -radius || x > size+radius || y > size+radius {
						continue
					}
					dc.DrawCircle(x, y, radius)
					dc.SetColor(paintColor(fp))
					dc.Fill()
					if strokeW > 0 {
						dc.DrawCircle(x, y, radius)
						dc.SetColor(paintColor(style.Paint{Color: fp.StrokeColor, Opacity: fp.Opacity}))
						dc.SetLineWidth(strokeW)
						dc.Stroke()
					}
				}
			}
		}
	}

	if len(symbols) > 0 {
		// Every tile that can hold part of a label, in one fixed order (rows
		// then columns) so that neighbouring tiles resolve collisions alike.
		sources := []labelSource{{dx: 0, dy: 0, layers: byName, ox: ox, oy: oy}}
		for _, n := range neighbors {
			nl, err := mvt.Unmarshal(n.Data)
			if err != nil {
				continue // a bad neighbour only costs its labels
			}
			m := make(map[string]*mvt.Layer, len(nl))
			for _, l := range nl {
				m[l.Name] = l
			}
			sources = append(sources, labelSource{
				dx: n.DX, dy: n.DY, layers: m,
				ox: ox - float64(n.DX)*scale*size,
				oy: oy - float64(n.DY)*scale*size,
			})
		}
		sort.Slice(sources, func(i, j int) bool {
			if sources[i].dy != sources[j].dy {
				return sources[i].dy < sources[j].dy
			}
			return sources[i].dx < sources[j].dx
		})
		if err := r.drawLabels(dc, symbols, sources, zoom, scale); err != nil {
			return nil, err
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

// points returns the points of a Point or MultiPoint.
func points(g orb.Geometry) []orb.Point {
	switch v := g.(type) {
	case orb.Point:
		return []orb.Point{v}
	case orb.MultiPoint:
		return v
	}
	return nil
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
