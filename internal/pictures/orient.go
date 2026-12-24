package pictures

import (
	"image"

	"gpb/internal/geo"
)

// storedPixel says which pixel of the stored picture, width by height, is shown at x, y once it
// has been turned upright, for each orientation EXIF numbers.
func storedPixel(orientation, width, height, x, y int) (int, int) {
	switch orientation {
	case 2:
		return width - 1 - x, y
	case 3:
		return width - 1 - x, height - 1 - y
	case 4:
		return x, height - 1 - y
	case 5:
		return y, x
	case 6:
		return y, height - 1 - x
	case 7:
		return width - 1 - y, height - 1 - x
	case 8:
		return width - 1 - y, x
	default:
		return x, y
	}
}

// swapsSides is true of the orientations that turn a quarter of the way round.
func swapsSides(orientation int) bool { return orientation >= 5 }

func upright(stored *image.RGBA, orientation int) *image.RGBA {
	if orientation == geo.Upright {
		return stored
	}
	width, height := stored.Rect.Dx(), stored.Rect.Dy()
	shownWidth, shownHeight := width, height
	if swapsSides(orientation) {
		shownWidth, shownHeight = height, width
	}

	shown := image.NewRGBA(image.Rect(0, 0, shownWidth, shownHeight))
	for y := range shownHeight {
		for x := range shownWidth {
			fromX, fromY := storedPixel(orientation, width, height, x, y)
			copy(shown.Pix[shown.PixOffset(x, y):][:4], stored.Pix[stored.PixOffset(fromX, fromY):][:4])
		}
	}
	return shown
}
