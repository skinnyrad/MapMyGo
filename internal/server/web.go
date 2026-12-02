package server

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/gin-gonic/gin"
)

//go:embed web
var webFS embed.FS

// registerViewer serves the embedded Leaflet viewer at / and its assets at /static.
func registerViewer(r *gin.Engine) {
	index, err := webFS.ReadFile("web/index.html")
	if err != nil {
		panic(err) // embedded at build time
	}
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	r.GET("/", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", index)
	})
	r.StaticFS("/static", http.FS(static))
}
