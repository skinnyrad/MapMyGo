package server

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/gin-gonic/gin"
)

//go:embed web
var webFS embed.FS

// registerViewer serves the embedded map viewers and their assets at /static.
//
// For vector sources, / is the MapLibre viewer of the raw vector tiles and
// /raster is the Leaflet viewer of the rendered PNG tiles. For raster sources
// there is only the Leaflet viewer, at / and /raster.
func (s *Server) registerViewer(r *gin.Engine) {
	leaflet := mustRead("web/index.html")
	vector := mustRead("web/vector.html")
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	page := func(body []byte) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Data(http.StatusOK, "text/html; charset=utf-8", body)
		}
	}
	r.GET("/raster", page(leaflet))
	if s.meta.Format.IsVector() {
		r.GET("/", page(vector))
		r.GET("/vector", page(vector))
	} else {
		r.GET("/", page(leaflet))
	}
	r.StaticFS("/static", http.FS(static))
}

func mustRead(name string) []byte {
	b, err := webFS.ReadFile(name)
	if err != nil {
		panic(err) // embedded at build time
	}
	return b
}
