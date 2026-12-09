package server

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// corsMiddleware lets pages from another origin load tiles, styles and glyphs.
// origin is the value for Access-Control-Allow-Origin ("*" for any origin); an
// empty origin adds nothing.
func corsMiddleware(origin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if origin == "" {
			c.Next()
			return
		}
		h := c.Writer.Header()
		h.Set("Access-Control-Allow-Origin", origin)
		if origin != "*" {
			h.Add("Vary", "Origin")
		}
		h.Set("Access-Control-Expose-Headers", "Content-Encoding, Content-Length, ETag")
		if c.Request.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
			if req := c.GetHeader("Access-Control-Request-Headers"); req != "" {
				h.Set("Access-Control-Allow-Headers", req)
			}
			h.Set("Access-Control-Max-Age", "86400")
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// baseURL is the scheme and host clients should use to reach this server. The
// configured public URL wins; otherwise X-Forwarded-Proto and X-Forwarded-Host
// (set by reverse proxies) are honoured, then the request itself.
func (s *Server) baseURL(c *gin.Context) string {
	if s.publicURL != "" {
		return s.publicURL
	}
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	if p := firstForwarded(c.GetHeader("X-Forwarded-Proto")); p == "http" || p == "https" {
		scheme = p
	}
	host := c.Request.Host
	if h := firstForwarded(c.GetHeader("X-Forwarded-Host")); h != "" && !strings.ContainsAny(h, "/\\ @") {
		host = h
	}
	return scheme + "://" + host
}

// firstForwarded returns the first, lower-cased entry of a comma-separated
// forwarding header.
func firstForwarded(v string) string {
	first, _, _ := strings.Cut(v, ",")
	return strings.ToLower(strings.TrimSpace(first))
}
