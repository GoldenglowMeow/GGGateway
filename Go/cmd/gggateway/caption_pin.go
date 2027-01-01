package main

const (
	captionPin = iota
	captionMin
	captionMax
	captionClose
	captionCount
)

// WM_NCHITTEST codes. Leave the sides and bottom to DefWindowProc.
const (
	hitDefault  = 0
	hitClient   = 1
	hitCaption  = 2
	hitMenu     = 3
	hitMax      = 9
	hitTop      = 12
	hitTopLeft  = 13
	hitTopRight = 14
)

// All four buttons share a client-relative grid. Moving the window (even
// across negative monitor coordinates) never moves a button separately.
type captionLayout struct {
	width, height, pitch, dpi int
	zoomed                    bool
}

func layoutCaption(width, dpi int, zoomed bool) captionLayout {
	available := max(0, width-dp(dpi, 32))
	return captionLayout{width, dp(dpi, 32), min(dp(dpi, 46), available/captionCount), dpi, zoomed}
}

func (b captionLayout) left(index int) int { return b.width - (captionCount-index)*b.pitch }

func (b captionLayout) hit(x, y int) uintptr {
	if x < 0 || x >= b.width || y < 0 || y >= b.height {
		return hitDefault
	}
	if !b.zoomed && y < dp(b.dpi, 5) {
		corner := dp(b.dpi, 8)
		if x < corner {
			return hitTopLeft
		}
		if x >= b.width-corner {
			return hitTopRight
		}
		return hitTop
	}
	switch {
	case x < dp(b.dpi, 32):
		return hitMenu
	case x < b.left(captionPin):
		return hitCaption
	case x >= b.left(captionMax) && x < b.left(captionClose):
		return hitMax // Windows 11 Snap Layouts
	default:
		return hitClient
	}
}

type captionIcon uint8

const (
	iconPin captionIcon = iota
	iconPinned
	iconMinimize
	iconMaximize
	iconRestore
	iconClose
)

func captionAction(index int, pinned, zoomed bool) (string, captionIcon) {
	switch index {
	case captionPin:
		if pinned {
			return "取消置顶", iconPinned
		}
		return "窗口置顶", iconPin
	case captionMin:
		return "最小化", iconMinimize
	case captionMax:
		if zoomed {
			return "还原", iconRestore
		}
		return "最大化", iconMaximize
	default:
		return "关闭", iconClose
	}
}
