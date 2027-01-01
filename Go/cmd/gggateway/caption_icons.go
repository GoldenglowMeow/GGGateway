package main

import "math"

// Cache only coverage. A hover or theme change can recolor a button
// without rerasterizing its icon or allocating a new mask.
type captionMask struct {
	icon  captionIcon
	size  int
	alpha []uint8
}

const captionSamples = 8

func (m *captionMask) draw(pixels []uint32, width, height, dpi int, icon captionIcon, ink uint32) {
	size := min(dp(dpi, 10), width, height)
	if size <= 0 {
		return
	}
	if m.size != size || m.icon != icon {
		m.rasterize(size, icon)
	}
	left, top := (width-size)/2, (height-size)/2
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			coverage := m.alpha[y*size+x]
			k := (top+y)*width + left + x
			pixels[k] = blend(pixels[k], ink, float64(coverage)/(captionSamples*captionSamples))
		}
	}
}

// Use one 10 × 10 grid and a one-unit stroke. All channels get the
// same coverage, avoiding ClearType color fringes on the small icons.
func (m *captionMask) rasterize(size int, icon captionIcon) {
	m.size, m.icon = size, icon
	if len(m.alpha) != size*size {
		m.alpha = make([]uint8, size*size)
	} else {
		clear(m.alpha)
	}
	// Keep a solid pixel through the center of the stem and minimize line
	// when they would otherwise straddle two pixels at a fractional width.
	pin := icon == iconPin || icon == iconPinned
	var offsetX, offsetY float64
	if size%2 == 0 && size < 20 {
		shift := 10/float64(size) - .5
		if pin {
			offsetX = shift
		} else if icon == iconMinimize {
			offsetY = shift
		}
	}
	// Snap the bottom of the pin head to a whole pixel.
	baseOffset := 6.5 - math.Round(float64(size)*2/3)*10/float64(size)
	n := size * captionSamples
	step := 10.0 / float64(n)
	for j := 0; j < n; j++ {
		y := (float64(j)+.5)*step - 5 + offsetY
		if pin && y > -3 {
			y += baseOffset
		}
		row := j / captionSamples * size
		for i := 0; i < n; i++ {
			x := (float64(i)+.5)*step - 5 + offsetX
			if icon.contains(x, y) {
				m.alpha[row+i/captionSamples]++
			}
		}
	}
}

func (icon captionIcon) contains(x, y float64) bool {
	switch icon {
	case iconPin, iconPinned:
		// Upright pin, filled in place when on top.
		x = math.Abs(x)
		switch {
		case y < -4:
			return x < 3.25
		case y >= 1.5:
			return x < .5
		case y >= .5:
			return x < 4.25
		default:
			outer := 2.5 + max(y+1.5, 0)*.875
			inner := 1.5 + max(y+1.12, 0)*.875
			return x < outer && (icon == iconPinned || x >= inner)
		}
	case iconMinimize:
		return math.Abs(y) < .5
	case iconMaximize:
		return captionBox(x, y, 5)
	case iconRestore:
		return captionBox(x+1, y-1, 4) || (x >= -2.5 && y <= 2.5 && (x > 3 || y < -3) && captionBox(x-1, y+1, 4))
	case iconClose:
		return math.Abs(math.Abs(x)-math.Abs(y)) < math.Sqrt2/2
	}
	return false
}

// Outline of a rounded square with concentric outer and inner corners.
func captionBox(x, y, half float64) bool {
	dx, dy := max(math.Abs(x)-half+1.5, 0), max(math.Abs(y)-half+1.5, 0)
	d2 := dx*dx + dy*dy
	return d2 >= .5*.5 && d2 <= 1.5*1.5
}
