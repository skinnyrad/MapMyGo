package render

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
)

// placeholderColor is a reddish grey, returned for tiles with no data.
var placeholderColor = color.NRGBA{R: 169, G: 124, B: 124, A: 255}

// Placeholder returns a size x size PNG filled with the no-data color.
func Placeholder(size int) ([]byte, error) {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: placeholderColor}, image.Point{}, draw.Src)

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
