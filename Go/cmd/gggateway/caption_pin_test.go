package main

import "testing"

func TestCaptionGeometry(t *testing.T) {
	for _, dpi := range []int{96, 120, 144, 168, 192, 240, 288} {
		for _, width := range []int{150, 240, 320, 430, 900, 1440, 1920} {
			for _, zoomed := range []bool{false, true} {
				b := layoutCaption(dp(dpi, width), dpi, zoomed)
				check := func(x, y int, want uintptr) {
					t.Helper()
					if got := b.hit(x, y); got != want {
						t.Fatalf("bar %+v at (%d,%d) = %d, want %d", b, x, y, got, want)
					}
				}
				if b.left(captionPin) < dp(dpi, 32) || b.left(captionClose)+b.pitch != b.width || b.pitch < dp(dpi, 25) {
					t.Fatalf("title overlaps controls or unusable buttons: %+v", b)
				}
				if width >= 240 && b.pitch != (46*dpi+48)/96 {
					t.Fatalf("unexpected spacing: %+v", b)
				}
				check(-1, 0, hitDefault)
				check(b.width, 0, hitDefault)
				check(b.width/2, b.height, hitDefault)
				check(dp(dpi, 16), b.height/2, hitMenu)
				if width >= 240 {
					check(b.left(captionPin)-1, b.height/2, hitCaption)
				}
				for i := range captionCount {
					want := uintptr(hitClient)
					if i == captionMax {
						want = hitMax
					}
					for _, x := range []int{b.left(i), b.left(i) + b.pitch/2, b.left(i) + b.pitch - 1} {
						check(x, b.height/2, want)
						check(x, b.height-1, want)
						if zoomed {
							check(x, 0, want)
						}
					}
					if !zoomed {
						check(b.left(i)+b.pitch/2, 0, hitTop)
					}
				}
				if !zoomed {
					check(0, 0, hitTopLeft)
					check(b.width-1, 0, hitTopRight)
				}
			}
		}
	}
}

func TestCaptionActions(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		for _, zoomed := range []bool{false, true} {
			labels := [captionCount]string{"窗口置顶", "最小化", "最大化", "关闭"}
			if pinned {
				labels[captionPin] = "取消置顶"
			}
			if zoomed {
				labels[captionMax] = "还原"
			}
			used := make(map[captionIcon]bool)
			for i, want := range labels {
				label, symbol := captionAction(i, pinned, zoomed)
				if label != want || used[symbol] {
					t.Fatalf("invalid button %q %d, want %q", label, symbol, want)
				}
				used[symbol] = true
			}
		}
	}
	_, pin := captionAction(captionPin, false, false)
	_, unpin := captionAction(captionPin, true, false)
	if pin == unpin {
		t.Fatal("only color distinguishes pin and unpin")
	}
}

func TestCaptionIconRendering(t *testing.T) {
	var mask captionMask
	for _, dpi := range []int{96, 120, 144, 168, 192, 240, 288} {
		b := layoutCaption(1200, dpi, false)
		w, h, size := b.pitch, b.height, dp(dpi, 10)
		left, top := (w-size)/2, (h-size)/2
		pixels := make([]uint32, w*h)
		for _, icon := range []captionIcon{iconPin, iconPinned, iconPin, iconMinimize, iconMaximize, iconRestore, iconClose} {
			clear(pixels)
			mask.draw(pixels, w, h, dpi, icon, 0xffffff)
			var peak uint32
			for k, rgb := range pixels {
				if rgb == 0 {
					continue
				}
				x, y := k%w-left, k/w-top
				if x < 0 || y < 0 || x >= size || y >= size {
					t.Fatalf("%d dpi, icon %d outside grid", dpi, icon)
				}
				if rgb != (rgb&255)*0x010101 {
					t.Fatalf("%d dpi, icon %d has a color fringe: %06x", dpi, icon, rgb)
				}
				peak = max(peak, rgb&255)
			}
			// A one-pixel diagonal crosses almost, but not quite, a full pixel.
			if peak < 220 || (icon == iconMinimize && peak < 255) {
				t.Fatalf("%d dpi, icon %d is too faint (peak %d)", dpi, icon, peak)
			}
			if icon == iconPin || icon == iconPinned {
				center := (top+size/4)*w + left + size/2
				if (pixels[center] != 0) != (icon == iconPinned) {
					t.Fatalf("%d dpi, wrong pin fill after toggle", dpi)
				}
			}
		}
	}
}
