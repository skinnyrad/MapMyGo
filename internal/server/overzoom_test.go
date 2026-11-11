package server

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"testing"
)

// quadrantPNG is a 2x2 image: top-left red, the other three blue.
func quadrantPNG(t *testing.T) []byte {
	t.Helper()
	red := color.NRGBA{255, 0, 0, 255}
	blue := color.NRGBA{0, 0, 255, 255}
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, red)
	img.Set(1, 0, blue)
	img.Set(0, 1, blue)
	img.Set(1, 1, blue)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pixelAt(t *testing.T, resp *http.Response, x, y int) (r, g, b uint32) {
	t.Helper()
	img, err := png.Decode(resp.Body)
	if err != nil {
		t.Fatalf("response is not a PNG: %v", err)
	}
	r, g, b, _ = img.At(x, y).RGBA()
	return r >> 8, g >> 8, b >> 8
}

func TestRasterOverzoomCropsParent(t *testing.T) {
	path := writeFixture(t, "png", []fixtureTile{{0, 0, 0, quadrantPNG(t)}})
	ts, _ := newTestServer(t, path)

	resp := get(t, ts.URL+"/tiles/1/0/0")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if r, g, b := pixelAt(t, resp, 10, 10); !(r > 200 && g < 60 && b < 60) {
		t.Errorf("top-left child pixel = (%d,%d,%d), want red", r, g, b)
	}

	resp = get(t, ts.URL+"/tiles/1/1/1")
	if r, g, b := pixelAt(t, resp, 246, 246); !(b > 200 && r < 60 && g < 60) {
		t.Errorf("bottom-right child pixel = (%d,%d,%d), want blue", r, g, b)
	}
}

func TestVectorOverzoomRenders(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	ts, _ := newTestServer(t, path)

	resp := get(t, ts.URL+"/tiles/5/3/7.png")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Errorf("content type = %q", ct)
	}
	pixelAt(t, resp, 0, 0) // fails the test if the body is not a PNG
}

func TestMissingTileIsPlaceholder(t *testing.T) {
	path := writeFixture(t, "png", []fixtureTile{{1, 0, 0, quadrantPNG(t)}})
	ts, _ := newTestServer(t, path)

	resp := get(t, ts.URL+"/tiles/1/1/1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("cache-control = %q", cc)
	}
	if r, g, b := pixelAt(t, resp, 128, 128); r != 169 || g != 124 || b != 124 {
		t.Errorf("placeholder pixel = (%d,%d,%d), want (169,124,124)", r, g, b)
	}
}

func TestVectorMissingTileIsPlaceholder(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{1, 0, 0, gzipped(t, sampleMVT(t))}})
	ts, _ := newTestServer(t, path)

	resp := get(t, ts.URL+"/tiles/1/1/0")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if r, g, b := pixelAt(t, resp, 0, 0); r != 169 || g != 124 || b != 124 {
		t.Errorf("placeholder pixel = (%d,%d,%d), want (169,124,124)", r, g, b)
	}
}

func TestZoomBeyondLimitIsRejected(t *testing.T) {
	path := writeFixture(t, "png", []fixtureTile{{0, 0, 0, quadrantPNG(t)}})
	ts, _ := newTestServer(t, path)

	if resp := get(t, ts.URL+"/tiles/31/0/0"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}
