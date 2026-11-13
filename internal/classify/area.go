package classify

// The area rule: how big a polygon is decides the zoom it first appears at.
//
// Tilemaker's profile (SetMinZoomByAreaWithLimit) puts a polygon at the first
// zoom where its area, in square metres of the Web Mercator plane, is more than
// the square of the ground size of a pixel one zoom lower. A pixel of a 256 pixel
// tile is zres[n] metres at zoom n, so a polygon at least about 300 metres
// across first shows at zoom 13 and anything smaller waits for zoom 14, and a
// lake hundreds of kilometres across shows from zoom 1.

import "math"

// zres[n] is the size of one pixel of a 256 pixel tile at zoom n, in metres.
// These are the values in tilemaker's process-openmaptiles.lua (ZRES0..ZRES12).
var zres = [13]float64{
	156542.97, 78271.48, 39135.74, 19567.87, 9783.94, 4891.97, 2445.98,
	1222.99, 611.5, 305.7, 152.9, 76.4, 38.2,
}

// worldMetres is the width of the world in the Web Mercator plane, in metres. World
// coordinates run from 0 to 1 across it, so an area in world units times its
// square is an area in square metres of the plane, which is what the rule uses (it
// divides a true area by cos² of the latitude to get the same thing).
const worldMetres = 40075016.686

// AreaZoom returns the zoom a polygon appears at because of its size. area is in
// world units (the square of the map's width is 1). It returns 0 for a kind with
// no area rule, and for a polygon that is a small piece of residential land, which
// keeps the kind's own zoom.
func AreaZoom(rule AreaRule, area float64) uint8 {
	if rule == NoArea {
		return 0
	}
	m2 := area * worldMetres * worldMetres
	if rule == ResidentialArea && m2 < zres[8]*zres[8] {
		return 0 // small residential land: the kind's own zoom (8)
	}
	for z := 1; z <= 13; z++ {
		if m2 > zres[z-1]*zres[z-1] {
			return uint8(z)
		}
	}
	return 14
}

// RingArea returns the absolute area of a ring of x, y points, in the units of
// the points squared. The ring may be open: it is closed implicitly.
func RingArea(xs, ys []float64) float64 {
	n := len(xs)
	if n < 3 {
		return 0
	}
	var sum float64
	j := n - 1
	for i := 0; i < n; i++ {
		sum += xs[j]*ys[i] - xs[i]*ys[j]
		j = i
	}
	return math.Abs(sum) / 2
}
