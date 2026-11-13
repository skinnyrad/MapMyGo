package render

import (
	"image/color"
	"math"
	"strings"
	"sync"

	"github.com/fogleman/gg"
	"github.com/golang/freetype/truetype"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/planar"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/goregular"

	"mapmygo/internal/style"
)

// The Go fonts are embedded in the binary, so labels need no font files. They
// cover Latin scripts only; other scripts draw as blanks.
var (
	fontsOnce sync.Once
	fontsErr  error
	fontReg   *truetype.Font
	fontBold  *truetype.Font
	fontItal  *truetype.Font
)

func loadFonts() error {
	fontsOnce.Do(func() {
		for _, f := range []struct {
			dst *(*truetype.Font)
			ttf []byte
		}{{&fontReg, goregular.TTF}, {&fontBold, gobold.TTF}, {&fontItal, goitalic.TTF}} {
			if *f.dst, fontsErr = truetype.Parse(f.ttf); fontsErr != nil {
				return
			}
		}
	})
	return fontsErr
}

type faceKey struct {
	bold, italic bool
	size         float64
}

// faceCache holds the faces for one render. A font.Face is not safe for
// concurrent use, so each render makes its own.
type faceCache map[faceKey]font.Face

func (c faceCache) get(bold, italic bool, size float64) font.Face {
	k := faceKey{bold, italic, size}
	if f, ok := c[k]; ok {
		return f
	}
	ttf := fontReg
	switch {
	case bold:
		ttf = fontBold
	case italic:
		ttf = fontItal
	}
	f := truetype.NewFace(ttf, &truetype.Options{Size: size})
	c[k] = f
	return f
}

type rect struct{ x0, y0, x1, y1 float64 }

func (a rect) overlaps(b rect) bool {
	return a.x0 < b.x1 && b.x0 < a.x1 && a.y0 < b.y1 && b.y0 < a.y1
}

// labeler places labels so that none overlap.
type labeler struct {
	dc     *gg.Context
	size   float64
	faces  faceCache
	placed []rect
}

const labelPadding = 2.0

// near reports whether a label is close enough to the tile to matter. Labels
// from neighbouring tiles are placed too, even when they are off this tile,
// because they take space that a label on this tile must not use: that is what
// makes the same label come out the same in both tiles.
func (lb *labeler) near(r rect) bool {
	m := lb.size / 2
	return r.x1 >= -m && r.y1 >= -m && r.x0 <= lb.size+m && r.y0 <= lb.size+m
}

func (lb *labeler) free(r rect) bool {
	r = rect{r.x0 - labelPadding, r.y0 - labelPadding, r.x1 + labelPadding, r.y1 + labelPadding}
	for _, p := range lb.placed {
		if r.overlaps(p) {
			return false
		}
	}
	return true
}

// labelSource is one tile's layers, and where its origin falls on the canvas
// (x = mvt*k - ox).
type labelSource struct {
	dx, dy int
	layers map[string]*mvt.Layer
	ox, oy float64
}

// drawLabels draws the symbol layers on top of everything else. Like MapLibre,
// layers later in the style are placed first, so they win a collision.
func (r *Renderer) drawLabels(dc *gg.Context, symbols []*style.Layer, sources []labelSource, zoom, scale float64) error {
	if err := loadFonts(); err != nil {
		return err
	}
	size := float64(r.tileSize)
	lb := &labeler{dc: dc, size: size, faces: faceCache{}}

	for i := len(symbols) - 1; i >= 0; i-- {
		l := symbols[i]
		layerTxt, err := l.TextAt(zoom)
		if err != nil {
			return err
		}
		line := l.Placement == "line"

		for _, src := range sources {
			layer, ok := src.layers[l.SourceLayer]
			if !ok {
				continue
			}
			extent := float64(layer.Extent)
			if extent == 0 {
				extent = mvt.DefaultExtent
			}
			xf := transform{k: size / extent * scale, ox: src.ox, oy: src.oy}

			for _, f := range layer.Features {
				gt := GeomType(f.Geometry)
				// Point labels also sit on areas, at their centre.
				if line && gt != "LineString" || !line && gt != "Point" && gt != "Polygon" {
					continue
				}
				if !matches(l, f, gt, zoom) {
					continue
				}
				s := l.TextField(f.Properties)
				switch l.TextTransform {
				case "uppercase":
					s = strings.ToUpper(s)
				case "lowercase":
					s = strings.ToLower(s)
				}
				if s == "" {
					continue
				}
				txt := layerTxt
				if l.DataDriven() {
					if txt, err = l.TextFor(zoom, style.Feature{Properties: f.Properties, GeomType: gt, Zoom: zoom}); err != nil {
						return err
					}
				}
				if txt.Size <= 0 {
					continue
				}
				px := txt.Size * size / referenceSize
				dc.SetFontFace(lb.faces.get(l.Bold, l.Italic, px))
				if line {
					lb.placeLines(f.Geometry, xf, s, txt)
				} else {
					lb.placePoints(f.Geometry, xf, s, txt, px)
				}
			}
		}
	}
	return nil
}

// wrap breaks s into lines no wider than max pixels, at spaces.
func (lb *labeler) wrap(s string, max float64) []string {
	if max <= 0 {
		return []string{s}
	}
	var lines []string
	cur := ""
	for _, word := range strings.Fields(s) {
		next := word
		if cur != "" {
			next = cur + " " + word
		}
		if w, _ := lb.dc.MeasureString(next); w > max && cur != "" {
			lines = append(lines, cur)
			cur = word
		} else {
			cur = next
		}
	}
	return append(lines, cur)
}

// labelAnchor returns the point a label is positioned from: the point itself,
// or the centre of an area.
func labelAnchors(g orb.Geometry) []orb.Point {
	switch v := g.(type) {
	case orb.Polygon, orb.MultiPolygon:
		c, _ := planar.CentroidArea(v)
		return []orb.Point{c}
	}
	return points(g)
}

func (lb *labeler) placePoints(g orb.Geometry, xf transform, s string, txt style.Text, px float64) {
	lines := lb.wrap(s, txt.MaxWidth*px)
	lineH := px * 1.2
	var w float64
	for _, ln := range lines {
		lw, _ := lb.dc.MeasureString(ln)
		w = math.Max(w, lw)
	}
	h := lineH * float64(len(lines))

	// dx, dy move the box's centre from the anchor point, by text-anchor.
	var dx, dy float64
	switch {
	case strings.HasSuffix(txt.Anchor, "left"):
		dx = w / 2
	case strings.HasSuffix(txt.Anchor, "right"):
		dx = -w / 2
	}
	switch {
	case strings.HasPrefix(txt.Anchor, "top"):
		dy = h / 2
	case strings.HasPrefix(txt.Anchor, "bottom"):
		dy = -h / 2
	}
	dx += txt.OffsetX * px
	dy += txt.OffsetY * px

	for _, p := range labelAnchors(g) {
		x, y := xf.apply(p)
		cx, cy := x+dx, y+dy
		box := rect{cx - w/2, cy - h/2, cx + w/2, cy + h/2}
		if !lb.near(box) || !lb.free(box) {
			continue
		}
		lb.placed = append(lb.placed, box)
		for i, ln := range lines {
			lb.draw(ln, cx, box.y0+(float64(i)+0.5)*lineH, 0, txt)
		}
	}
}

func (lb *labeler) placeLines(g orb.Geometry, xf transform, s string, txt style.Text) {
	var lines []orb.LineString
	switch v := g.(type) {
	case orb.LineString:
		lines = []orb.LineString{v}
	case orb.MultiLineString:
		lines = v
	}
	w, h := lb.dc.MeasureString(s)
	for _, ls := range lines {
		pts := make([][2]float64, len(ls))
		for i, p := range ls {
			pts[i][0], pts[i][1] = xf.apply(p)
		}
		cx, cy, angle, ok := alongLine(pts, w)
		if !ok {
			continue
		}
		cos, sin := math.Abs(math.Cos(angle)), math.Abs(math.Sin(angle))
		hw, hh := cos*w/2+sin*h/2, sin*w/2+cos*h/2
		box := rect{cx - hw, cy - hh, cx + hw, cy + hh}
		if !lb.near(box) || !lb.free(box) {
			continue
		}
		lb.placed = append(lb.placed, box)
		lb.draw(s, cx, cy, angle, txt)
	}
}

// alongLine finds where text of width w fits along pts, centred on the line. It
// uses the whole line, not just the part on this tile, so each tile puts a
// road's name in the same place. It returns the centre and the angle of the
// text, turned so it never reads upside down.
func alongLine(pts [][2]float64, w float64) (cx, cy, angle float64, ok bool) {
	total := pathLength(pts)
	if total < w*1.1 {
		return 0, 0, 0, false
	}
	x0, y0 := pointAt(pts, total/2-w/2)
	x1, y1 := pointAt(pts, total/2+w/2)
	angle = math.Atan2(y1-y0, x1-x0)
	if angle > math.Pi/2 || angle < -math.Pi/2 {
		angle += math.Pi
		if angle > math.Pi {
			angle -= 2 * math.Pi
		}
	}
	return (x0 + x1) / 2, (y0 + y1) / 2, angle, true
}

func pathLength(pts [][2]float64) float64 {
	var n float64
	for i := 1; i < len(pts); i++ {
		n += math.Hypot(pts[i][0]-pts[i-1][0], pts[i][1]-pts[i-1][1])
	}
	return n
}

// pointAt returns the point a distance d along pts.
func pointAt(pts [][2]float64, d float64) (x, y float64) {
	for i := 1; i < len(pts); i++ {
		seg := math.Hypot(pts[i][0]-pts[i-1][0], pts[i][1]-pts[i-1][1])
		if d <= seg || i == len(pts)-1 {
			t := 0.0
			if seg > 0 {
				t = d / seg
			}
			return pts[i-1][0] + (pts[i][0]-pts[i-1][0])*t, pts[i-1][1] + (pts[i][1]-pts[i-1][1])*t
		}
		d -= seg
	}
	return pts[0][0], pts[0][1]
}

// draw paints s centred on (x, y), rotated by angle, with its halo underneath.
func (lb *labeler) draw(s string, x, y, angle float64, txt style.Text) {
	dc := lb.dc
	dc.Push()
	defer dc.Pop()
	if angle != 0 {
		dc.RotateAbout(angle, x, y)
	}
	if hw := txt.HaloWidth * lb.size / referenceSize; hw > 0 && txt.HaloColor.A > 0 {
		dc.SetColor(withOpacity(txt.HaloColor, txt.Opacity))
		for i := 0; i < 8; i++ {
			a := float64(i) * math.Pi / 4
			dc.DrawStringAnchored(s, x+hw*math.Cos(a), y+hw*math.Sin(a), 0.5, 0.35)
		}
	}
	dc.SetColor(withOpacity(txt.Color, txt.Opacity))
	dc.DrawStringAnchored(s, x, y, 0.5, 0.35)
}

func withOpacity(c color.NRGBA, o float64) color.NRGBA {
	c.A = uint8(math.Round(float64(c.A) * o))
	return c
}
