package server

import (
	"errors"
	"fmt"
	"image"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"

	"mapmygo/internal/cache"
	"mapmygo/internal/render"
	"mapmygo/internal/source"
)

const (
	maxZoom                 = 30
	defaultTileSize         = 256
	tileCacheControl        = "public, max-age=86400"
	placeholderCacheControl = "no-cache"
)

type Config struct {
	Source        source.TileSource
	Renderer      *render.Renderer // required when the source holds vector tiles
	TileSize      int              // size of raster output and placeholders; defaults to 256
	CacheBytes    int64
	RenderWorkers int
	NoOverzoom    bool   // serve the placeholder above the source's maxzoom instead of re-rendering
	StyleJSON     []byte // style document served to the vector viewer at /style.json
	CORSOrigin    string // Access-Control-Allow-Origin value ("*" for any); empty disables CORS
	PublicURL     string // external base URL used in generated links; empty derives it from the request
}

type Server struct {
	src         source.TileSource
	meta        source.Metadata
	renderer    *render.Renderer
	tileSize    int
	placeholder []byte
	cache       *cache.LRU[string, []byte]
	group       singleflight.Group
	sem         chan struct{}
	noOverzoom  bool
	styleJSON   []byte
	corsOrigin  string
	publicURL   string
}

func New(cfg Config) (*Server, error) {
	meta := cfg.Source.Metadata()
	if meta.Format.IsVector() && cfg.Renderer == nil {
		return nil, fmt.Errorf("vector source requires a renderer")
	}
	if meta.Format == source.FormatWebP {
		slog.Warn("webp tiles cannot be overzoomed; zooms above maxzoom will show the no-data placeholder")
	}
	workers := cfg.RenderWorkers
	if workers < 1 {
		workers = 1
	}
	tileSize := cfg.TileSize
	if tileSize <= 0 {
		tileSize = defaultTileSize
	}
	placeholder, err := render.Placeholder(tileSize)
	if err != nil {
		return nil, err
	}
	return &Server{
		src:         cfg.Source,
		meta:        meta,
		renderer:    cfg.Renderer,
		tileSize:    tileSize,
		placeholder: placeholder,
		cache:       cache.NewLRU[string, []byte](int(cfg.CacheBytes)),
		sem:         make(chan struct{}, workers),
		noOverzoom:  cfg.NoOverzoom,
		styleJSON:   cfg.StyleJSON,
		corsOrigin:  cfg.CORSOrigin,
		publicURL:   strings.TrimRight(cfg.PublicURL, "/"),
	}, nil
}

func (s *Server) Router() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), gin.Logger(), corsMiddleware(s.corsOrigin))
	r.GET("/tiles/:z/:x/:y", s.tile)
	r.GET("/tilejson.json", s.tileJSON)
	s.registerVector(r)
	s.registerViewer(r)
	return r
}

func (s *Server) tile(c *gin.Context) {
	z, x, y, err := parseCoords(c.Param("z"), c.Param("x"), c.Param("y"))
	if err != nil {
		c.String(http.StatusBadRequest, err.Error())
		return
	}
	if err := validCoords(z, x, y); err != nil {
		c.String(http.StatusBadRequest, err.Error())
		return
	}
	if z < s.meta.MinZoom || (s.noOverzoom && z > s.meta.MaxZoom) {
		s.writePlaceholder(c)
		return
	}
	if s.meta.Format.IsVector() {
		s.vectorTile(c, z, x, y)
		return
	}
	s.rasterTile(c, z, x, y)
}

// parseCoords parses the z/x/y path parameters. Any file extension on y
// (such as ".png") is accepted and ignored.
func parseCoords(zs, xs, ys string) (int, int, int, error) {
	if i := strings.IndexByte(ys, '.'); i >= 0 {
		ys = ys[:i]
	}
	z, errZ := strconv.Atoi(zs)
	x, errX := strconv.Atoi(xs)
	y, errY := strconv.Atoi(ys)
	if errZ != nil || errX != nil || errY != nil {
		return 0, 0, 0, fmt.Errorf("tile coordinates must be integers")
	}
	return z, x, y, nil
}

func validCoords(z, x, y int) error {
	if z < 0 || z > maxZoom {
		return fmt.Errorf("zoom %d outside 0-%d", z, maxZoom)
	}
	n := 1 << z
	if x < 0 || x >= n || y < 0 || y >= n {
		return fmt.Errorf("tile %d/%d/%d out of range", z, x, y)
	}
	return nil
}

// dataTile returns the stored tile that holds the requested tile. For zooms
// above the file's maxzoom it is the ancestor at maxzoom, and sub locates the
// requested tile inside it.
func (s *Server) dataTile(z, x, y int) (int, int, int, render.Subtile) {
	if z <= s.meta.MaxZoom {
		return z, x, y, render.Subtile{}
	}
	dz := z - s.meta.MaxZoom
	px, py := x>>dz, y>>dz
	return s.meta.MaxZoom, px, py, render.Subtile{Levels: dz, X: x - (px << dz), Y: y - (py << dz)}
}

func (s *Server) rasterTile(c *gin.Context, z, x, y int) {
	pz, px, py, sub := s.dataTile(z, x, y)
	data, enc, err := s.src.Get(pz, px, py)
	if errors.Is(err, source.ErrNotFound) {
		s.writePlaceholder(c)
		return
	}
	if err != nil {
		s.fail(c, err, z, x, y)
		return
	}
	data, err = source.Decompress(data, enc)
	if err != nil {
		s.fail(c, err, z, x, y)
		return
	}
	if len(data) == 0 {
		s.writePlaceholder(c)
		return
	}

	c.Header("Cache-Control", tileCacheControl)
	if sub.Levels == 0 {
		c.Data(http.StatusOK, s.meta.Format.ContentType(), data)
		return
	}
	out, err := render.RasterSubtile(data, s.tileSize, sub)
	if errors.Is(err, image.ErrFormat) {
		s.writePlaceholder(c)
		return
	}
	if err != nil {
		s.fail(c, err, z, x, y)
		return
	}
	c.Data(http.StatusOK, "image/png", out)
}

func (s *Server) vectorTile(c *gin.Context, z, x, y int) {
	key := fmt.Sprintf("%d/%d/%d", z, x, y)
	if png, ok := s.cache.Get(key); ok {
		writePNG(c, png)
		return
	}

	v, err, _ := s.group.Do(key, func() (any, error) {
		return s.renderTile(z, x, y, key)
	})
	if errors.Is(err, source.ErrNotFound) {
		s.writePlaceholder(c)
		return
	}
	if err != nil {
		s.fail(c, err, z, x, y)
		return
	}
	writePNG(c, v.([]byte))
}

func (s *Server) renderTile(z, x, y int, key string) ([]byte, error) {
	pz, px, py, sub := s.dataTile(z, x, y)

	s.sem <- struct{}{}
	defer func() { <-s.sem }()

	raw, enc, err := s.src.Get(pz, px, py)
	if err != nil {
		return nil, err
	}
	tile, err := source.Decompress(raw, enc)
	if err != nil {
		return nil, err
	}
	if len(tile) == 0 {
		return nil, source.ErrNotFound
	}
	png, err := s.renderer.Render(tile, z, sub, s.neighbors(pz, px, py, sub)...)
	if err != nil {
		return nil, err
	}
	s.cache.Add(key, png, len(png))
	return png, nil
}

// neighbors loads the stored tiles around (pz, px, py) that can hold part of a
// label drawn on the requested tile, so that names near its edge are not cut
// off. When overzooming, only the edges of the stored tile have neighbours that
// matter; the rest of the surroundings are inside the stored tile itself.
// Missing or unreadable neighbours are skipped: they only cost labels.
func (s *Server) neighbors(pz, px, py int, sub render.Subtile) []render.Neighbor {
	last := 1<<sub.Levels - 1
	reach := func(i int) []int {
		out := []int{0}
		if i == 0 {
			out = append(out, -1)
		}
		if i == last {
			out = append(out, 1)
		}
		return out
	}
	n := 1 << pz
	var out []render.Neighbor
	for _, dy := range reach(sub.Y) {
		for _, dx := range reach(sub.X) {
			nx, ny := px+dx, py+dy
			if (dx == 0 && dy == 0) || nx < 0 || ny < 0 || nx >= n || ny >= n {
				continue
			}
			raw, enc, err := s.src.Get(pz, nx, ny)
			if err != nil {
				continue
			}
			data, err := source.Decompress(raw, enc)
			if err != nil || len(data) == 0 {
				continue
			}
			out = append(out, render.Neighbor{DX: dx, DY: dy, Data: data})
		}
	}
	return out
}

func (s *Server) fail(c *gin.Context, err error, z, x, y int) {
	slog.Error("tile request failed", "z", z, "x", x, "y", y, "err", err)
	c.AbortWithStatus(http.StatusInternalServerError)
}

// writePlaceholder returns the no-data image. It is not cached by clients
// for long, so a re-processed file shows its real tiles without a wait.
func (s *Server) writePlaceholder(c *gin.Context) {
	c.Header("Cache-Control", placeholderCacheControl)
	c.Data(http.StatusOK, "image/png", s.placeholder)
}

func writePNG(c *gin.Context, png []byte) {
	c.Header("Cache-Control", tileCacheControl)
	c.Data(http.StatusOK, "image/png", png)
}

func (s *Server) tileJSON(c *gin.Context) {
	ext := string(s.meta.Format)
	if s.meta.Format.IsVector() {
		ext = "png"
	}
	doc := gin.H{
		"tilejson": "3.0.0",
		"name":     s.meta.Name,
		"tiles":    []string{fmt.Sprintf("%s/tiles/{z}/{x}/{y}.%s", s.baseURL(c), ext)},
		"minzoom":  s.meta.MinZoom,
		"maxzoom":  s.meta.MaxZoom,
		"bounds":   s.meta.Bounds,
		"tileSize": s.tileSize, // non-standard; lets the viewer set Leaflet's tileSize
	}
	if s.meta.Attribution != "" {
		doc["attribution"] = s.meta.Attribution
	}
	c.JSON(http.StatusOK, doc)
}
