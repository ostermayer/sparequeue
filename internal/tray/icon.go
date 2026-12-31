package tray

// Rasterize the three slanted cards of favicon.svg at two resolutions.
// A navy ground and pale rim keep the silhouette visible on either bar.
func pixmap(phase string, n int) []byte {
	pixels := make([]byte, 0, n*n*4)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			var a, r, g, b uint32
			for sy := 0; sy < 4; sy++ {
				for sx := 0; sx < 4; sx++ {
					c := pixel(phase, (float64(x*4+sx)+.5)*8/float64(n), (float64(y*4+sy)+.5)*8/float64(n))
					a += c >> 24
					r += c >> 16 & 255
					g += c >> 8 & 255
					b += c & 255
				}
			}
			pixels = append(pixels, byte(a/16), byte(r/16), byte(g/16), byte(b/16))
		}
	}
	return pixels
}

func pixel(phase string, x, y float64) uint32 {
	const dark = 0xff101820
	const light = 0xffedf1f3
	const coral = 0xffff8b70
	c := uint32(dark)
	if x < 1 || x > 31 || y < 1 || y > 31 {
		c = light
	}
	u, v := (x-2)*1.18, (y-1)*1.18
	skew := u + .2*(v-8)
	if v >= 8 && v < 28 && (skew >= 4 && skew < 9.2 || skew >= 12 && skew < 17.2) ||
		v >= 4 && v < 24 && skew >= 20 && skew < 31.2 && (v < 8 || v >= 20 || skew < 23.4 || skew >= 27.8) {
		c = coral
	}
	dx, dy := x-24, y-24
	d := dx*dx + dy*dy
	if d > 63 {
		return c
	}
	if d > 48 {
		return light
	}
	x, y = dx, dy
	glyph := false
	switch phase {
	case "available":
		glyph = x >= -3 && x <= 4 && abs(y) < (4-x)*.7
	case "loading":
		glyph = abs(y) > 3 && abs(y) < 5 && abs(x) < 4 || abs(x) < abs(y) && abs(y) < 4
	case "working":
		glyph = abs(x) < 5 && abs(y) < 1.2 || abs(x) < 1.2 && abs(y) < 5
	case "paused":
		glyph = abs(x) > 1 && abs(x) < 4 && abs(y) < 4
	case "problem":
		glyph = abs(x) < 1.6 && (y > -5 && y < 1 || y > 2 && y < 5)
	default:
		glyph = abs(y) < 1.4 && abs(x) < 4
	}
	if glyph {
		return light
	}
	return dark
}
func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func icon(phase string) property {
	return property{"IconPixmap", "a(iiay)", func(w *wire) {
		w.array(8, func() {
			for _, n := range []int{22, 32} {
				w.align(8)
				w.u(uint32(n))
				w.u(uint32(n))
				data := pixmap(phase, n)
				w.u(uint32(len(data)))
				*w = append(*w, data...)
			}
		})
	}}
}
