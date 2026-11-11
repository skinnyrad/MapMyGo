package render

import (
	"bytes"
	"fmt"
	"image"
	"image/png"

	_ "image/jpeg"
	_ "image/png"

	"golang.org/x/image/draw"
)

// RasterSubtile crops the part of a raster tile selected by sub and scales it
// to a size x size PNG. Formats without a registered decoder (such as WebP)
// return an error wrapping image.ErrFormat.
func RasterSubtile(data []byte, size int, sub Subtile) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode raster tile: %w", err)
	}
	b := src.Bounds()
	n := 1 << sub.Levels
	w, h := b.Dx()/n, b.Dy()/n
	crop := image.Rect(b.Min.X+sub.X*w, b.Min.Y+sub.Y*h, b.Min.X+(sub.X+1)*w, b.Min.Y+(sub.Y+1)*h)

	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, crop, draw.Src, nil)

	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, fmt.Errorf("encode png: %w", err)
	}
	return buf.Bytes(), nil
}
