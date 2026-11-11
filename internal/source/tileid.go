package source

// zxyToID converts a tile coordinate to its PMTiles tile ID, which orders
// tiles along a Hilbert curve within each zoom level.
func zxyToID(z, x, y int) uint64 {
	var acc uint64
	for i := 0; i < z; i++ {
		acc += 1 << (2 * i)
	}

	n := uint64(1) << z
	xx, yy := uint64(x), uint64(y)
	var d uint64
	for s := n / 2; s > 0; s /= 2 {
		var rx, ry uint64
		if xx&s > 0 {
			rx = 1
		}
		if yy&s > 0 {
			ry = 1
		}
		d += s * s * ((3 * rx) ^ ry)

		if ry == 0 {
			if rx == 1 {
				xx = n - 1 - xx
				yy = n - 1 - yy
			}
			xx, yy = yy, xx
		}
	}
	return acc + d
}
