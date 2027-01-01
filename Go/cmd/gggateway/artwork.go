package main

func dp(dpi, value int) int { return (value*dpi + 48) / 96 }

func blend(a, b uint32, t float64) uint32 {
	if t <= 0 {
		return a
	}
	if t >= 1 {
		return b
	}
	w := uint32(t * 256)
	return ((((a&0xff00ff)*(256-w) + (b&0xff00ff)*w) >> 8) & 0xff00ff) | ((((a&0xff00)*(256-w) + (b&0xff00)*w) >> 8) & 0xff00)
}
