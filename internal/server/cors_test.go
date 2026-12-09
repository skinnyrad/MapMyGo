package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mapmygo/internal/render"
	"mapmygo/internal/source"
	"mapmygo/internal/style"
)

// newRouter builds a vector-source server with the given CORS and public URL
// settings and returns its handler, for tests that inspect headers directly.
func newRouter(t *testing.T, cors, publicURL string) http.Handler {
	t.Helper()
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	src, err := source.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	st, err := style.Default()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{
		Source:        src,
		Renderer:      render.New(st, 256),
		StyleJSON:     style.DefaultJSON(),
		CacheBytes:    1 << 20,
		RenderWorkers: 1,
		CORSOrigin:    cors,
		PublicURL:     publicURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv.Router()
}

func do(h http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestCORSHeaders(t *testing.T) {
	h := newRouter(t, "*", "")

	w := do(h, http.MethodGet, "/vector.json", map[string]string{"Origin": "http://example.com"})
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("Allow-Origin = %q, want *", got)
	}
	if !strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "Content-Encoding") {
		t.Errorf("Content-Encoding not exposed: %q", w.Header().Get("Access-Control-Expose-Headers"))
	}

	w = do(h, http.MethodOptions, "/vector/0/0/0.pbf", map[string]string{
		"Origin":                         "http://example.com",
		"Access-Control-Request-Method":  "GET",
		"Access-Control-Request-Headers": "range",
	})
	if w.Code != http.StatusNoContent {
		t.Errorf("preflight status = %d, want 204", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "GET") {
		t.Errorf("Allow-Methods = %q", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Headers"); got != "range" {
		t.Errorf("Allow-Headers = %q, want range", got)
	}
}

func TestCORSSpecificOriginVaries(t *testing.T) {
	h := newRouter(t, "https://app.example", "")
	w := do(h, http.MethodGet, "/vector.json", nil)
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Errorf("Allow-Origin = %q", got)
	}
	if got := w.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Errorf("Vary = %q, want Origin", got)
	}
}

func TestCORSDisabled(t *testing.T) {
	h := newRouter(t, "", "")
	w := do(h, http.MethodGet, "/vector.json", map[string]string{"Origin": "http://example.com"})
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Allow-Origin = %q, want none", got)
	}
}

func TestForwardedHeadersShapeURLs(t *testing.T) {
	h := newRouter(t, "", "")
	w := do(h, http.MethodGet, "/vector.json", map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-Host":  "maps.example.com",
	})
	if !strings.Contains(w.Body.String(), "https://maps.example.com/vector/{z}/{x}/{y}.pbf") {
		t.Errorf("vector.json ignores forwarded headers: %s", w.Body)
	}

	// Junk values fall back to the request's own scheme and host.
	w = do(h, http.MethodGet, "/vector.json", map[string]string{
		"X-Forwarded-Proto": "javascript",
		"X-Forwarded-Host":  "evil.com/path",
	})
	if !strings.Contains(w.Body.String(), "http://example.com/vector/") {
		t.Errorf("invalid forwarded values were used: %s", w.Body)
	}
}

func TestPublicURLOverrides(t *testing.T) {
	h := newRouter(t, "", "https://tiles.example.org/")
	hdr := map[string]string{"X-Forwarded-Host": "other.example"}

	if body := do(h, http.MethodGet, "/vector.json", hdr).Body.String(); !strings.Contains(body, "https://tiles.example.org/vector/{z}/{x}/{y}.pbf") {
		t.Errorf("vector.json: %s", body)
	}
	if body := do(h, http.MethodGet, "/style.json", hdr).Body.String(); !strings.Contains(body, "https://tiles.example.org/vector.json") {
		t.Errorf("style.json does not use public URL")
	}
}
