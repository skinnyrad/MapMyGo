package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"

	"mapmygo/internal/source"
	"mapmygo/internal/sprites"
)

const vectorSourceID = "mapmygo"

// Glyph ranges are embedded with the viewer under web/glyphs/<font stack>/<range>.pbf
// (SDF glyphs MapLibre needs to draw labels; only Latin and punctuation ranges).
//
// glyphAliases maps the font names used by the default style to the bundled
// KlokanTech Noto Sans stacks (the names must stay as they are in that project).
var glyphAliases = map[string]string{
	"Open Sans Regular": "KlokanTech Noto Sans Regular",
	"Open Sans Bold":    "KlokanTech Noto Sans Bold",
	"Open Sans Italic":  "KlokanTech Noto Sans Italic",
}

// registerVector adds the routes that serve raw vector tiles and what MapLibre
// needs to draw them. They exist only when the source holds vector tiles.
func (s *Server) registerVector(r *gin.Engine) {
	if !s.meta.Format.IsVector() {
		return
	}
	r.GET("/vector/:z/:x/:y", s.vectorRaw)
	r.GET("/vector.json", s.vectorJSON)
	r.GET("/style.json", s.styleDoc)
	r.GET("/fonts/:stack/:range", s.glyph)
	r.GET("/sprites/:name", s.sprite)
}

// vectorRaw returns the stored tile unchanged; MapLibre overzooms by itself.
func (s *Server) vectorRaw(c *gin.Context) {
	z, x, y, err := parseCoords(c.Param("z"), c.Param("x"), c.Param("y"))
	if err != nil {
		c.String(http.StatusBadRequest, err.Error())
		return
	}
	if err := validCoords(z, x, y); err != nil {
		c.String(http.StatusBadRequest, err.Error())
		return
	}
	data, enc, err := s.src.Get(z, x, y)
	if errors.Is(err, source.ErrNotFound) {
		c.Status(http.StatusNoContent)
		return
	}
	if err != nil {
		c.String(http.StatusInternalServerError, err.Error())
		return
	}
	if enc == source.EncodingGzip {
		c.Header("Content-Encoding", "gzip")
	}
	c.Header("Cache-Control", tileCacheControl)
	c.Data(http.StatusOK, "application/x-protobuf", data)
}

func (s *Server) vectorJSON(c *gin.Context) {
	layers := make([]gin.H, 0, len(s.meta.VectorLayers))
	for _, id := range s.meta.VectorLayers {
		layers = append(layers, gin.H{"id": id})
	}
	doc := gin.H{
		"tilejson":      "3.0.0",
		"name":          s.meta.Name,
		"tiles":         []string{s.baseURL(c) + "/vector/{z}/{x}/{y}.pbf"},
		"minzoom":       s.meta.MinZoom,
		"maxzoom":       s.meta.MaxZoom,
		"bounds":        s.meta.Bounds,
		"vector_layers": layers,
	}
	if s.meta.Attribution != "" {
		doc["attribution"] = s.meta.Attribution
	}
	c.JSON(http.StatusOK, doc)
}

// styleDoc serves the render style with the vector source and glyph URL filled
// in, and every drawing layer pointed at that source.
func (s *Server) styleDoc(c *gin.Context) {
	var doc map[string]any
	if err := json.Unmarshal(s.styleJSON, &doc); err != nil {
		c.String(http.StatusInternalServerError, fmt.Sprintf("style: %v", err))
		return
	}
	base := s.baseURL(c)
	sources, _ := doc["sources"].(map[string]any)
	if sources == nil {
		sources = map[string]any{}
	}
	sources[vectorSourceID] = map[string]any{"type": "vector", "url": base + "/vector.json"}
	doc["sources"] = sources
	doc["glyphs"] = base + "/fonts/{fontstack}/{range}.pbf"
	doc["sprite"] = base + "/sprites/sprite"
	layers, _ := doc["layers"].([]any)
	// The renderer evaluates the style at the tile zoom; MapLibre at a zoom that
	// is log2(512/tileSize) lower for the same scale. Shift the style's zoom
	// values so both views show the same features.
	shift := math.Log2(512 / float64(s.tileSize))
	if shift != 0 {
		shiftStyleZoom(layers, shift)
	}
	for _, l := range layers {
		layer, ok := l.(map[string]any)
		if !ok || layer["type"] == "background" {
			continue
		}
		if _, has := layer["source"]; !has {
			layer["source"] = vectorSourceID
		}
	}
	c.Header("Cache-Control", "no-cache")
	c.JSON(http.StatusOK, doc)
}

// glyph serves one SDF glyph range for a font stack. A range that is not
// bundled answers with an empty glyph file (200), which MapLibre takes as "no
// glyphs here" and simply leaves those characters out, instead of logging a 404
// for every block of symbols that appears in a label. A font that is not bundled
// at all is a 404.
func (s *Server) glyph(c *gin.Context) {
	rng := strings.TrimSuffix(c.Param("range"), ".pbf")
	if rng == "" || strings.ContainsAny(rng, `/\`) || strings.Contains(rng, "..") {
		c.Status(http.StatusNotFound)
		return
	}
	// A stack may list fallbacks ("A,B"); use the first one we have.
	var stackDir string
	for _, name := range strings.Split(c.Param("stack"), ",") {
		if alias, ok := glyphAliases[name]; ok {
			name = alias
		}
		if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
			continue
		}
		if st, err := fs.Stat(webFS, path.Join("web/glyphs", name)); err == nil && st.IsDir() {
			stackDir = path.Join("web/glyphs", name)
			break
		}
	}
	if stackDir == "" {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "public, max-age=604800")
	data, err := webFS.ReadFile(path.Join(stackDir, rng+".pbf"))
	if err != nil {
		c.Data(http.StatusOK, "application/x-protobuf", nil) // range not bundled
		return
	}
	c.Data(http.StatusOK, "application/x-protobuf", data)
}

// spriteFiles are the sprite sheets MapLibre may ask for: the sprite URL in the
// style plus an optional "@2x" and ".json" or ".png". Anything else is a 404.
var spriteFiles = map[string]string{
	"sprite.json":    "application/json",
	"sprite@2x.json": "application/json",
	"sprite.png":     "image/png",
	"sprite@2x.png":  "image/png",
}

// sprite serves the embedded icon sheets (package sprites, built by tools/spritegen).
func (s *Server) sprite(c *gin.Context) {
	name := c.Param("name")
	ctype, ok := spriteFiles[name]
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	data, err := sprites.Read(name)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "public, max-age=86400")
	c.Data(http.StatusOK, ctype, data)
}

// shiftStyleZoom lowers every zoom value in the layers by shift: layer
// minzoom/maxzoom, the stops of zoom-driven interpolate/step expressions, and
// the stops of legacy zoom functions.
func shiftStyleZoom(layers []any, shift float64) {
	for _, l := range layers {
		layer, ok := l.(map[string]any)
		if !ok {
			continue
		}
		for _, k := range []string{"minzoom", "maxzoom"} {
			if z, ok := layer[k].(float64); ok {
				layer[k] = math.Max(0, z-shift)
			}
		}
		for _, group := range []string{"paint", "layout"} {
			props, _ := layer[group].(map[string]any)
			for _, v := range props {
				shiftZoomValue(v, shift)
			}
		}
	}
}

func isZoomExpr(v any) bool {
	a, ok := v.([]any)
	return ok && len(a) == 1 && a[0] == "zoom"
}

// shiftZoomValue walks one property value, shifting zoom stops in place.
func shiftZoomValue(v any, shift float64) {
	switch x := v.(type) {
	case []any:
		if len(x) > 0 {
			op, _ := x[0].(string)
			switch {
			case strings.HasPrefix(op, "interpolate") && len(x) >= 5 && isZoomExpr(x[2]):
				// ["interpolate", type, ["zoom"], z1, v1, z2, v2, ...]
				for i := 3; i < len(x); i += 2 {
					if z, ok := x[i].(float64); ok {
						x[i] = z - shift
					}
				}
			case op == "step" && len(x) >= 4 && isZoomExpr(x[1]):
				// ["step", ["zoom"], v0, z1, v1, z2, v2, ...]
				for i := 3; i < len(x); i += 2 {
					if z, ok := x[i].(float64); ok {
						x[i] = z - shift
					}
				}
			}
		}
		for _, e := range x {
			shiftZoomValue(e, shift)
		}
	case map[string]any:
		// Legacy zoom function: {"stops": [[zoom, value], ...]} without a property.
		if stops, ok := x["stops"].([]any); ok && x["property"] == nil {
			for _, s := range stops {
				if pair, ok := s.([]any); ok && len(pair) == 2 {
					if z, ok := pair[0].(float64); ok {
						pair[0] = z - shift
					}
				}
			}
		}
		for _, e := range x {
			shiftZoomValue(e, shift)
		}
	}
}
