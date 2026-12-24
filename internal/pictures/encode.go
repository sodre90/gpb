package pictures

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"math"

	"gpb/internal/store"
)

const jpegQuality = 85

// faceMargin is how much wider than the face itself a crop is, so that a head is not cut off at
// the hairline and the chin.
const faceMargin = 1.5

// JPEG encodes the picture, shrunk first if its longest side is over edge.
func JPEG(picture image.Image, edge int) ([]byte, error) {
	bounds := picture.Bounds()
	if width, height := fittedSize(bounds.Dx(), bounds.Dy(), edge); width != bounds.Dx() || height != bounds.Dy() {
		picture = fit(picture, edge)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, picture, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, fmt.Errorf("encoding a picture: %w", err)
	}
	return out.Bytes(), nil
}

// Face is a square JPEG around one face, with some margin, kept inside the picture and at most
// edge pixels on a side.
func Face(picture image.Image, box store.Box, edge int) ([]byte, error) {
	square := squareAround(box, picture.Bounds())
	if square.Empty() {
		return nil, fmt.Errorf("the face lies outside its picture")
	}
	crop := image.NewRGBA(image.Rect(0, 0, square.Dx(), square.Dy()))
	draw.Draw(crop, crop.Bounds(), picture, square.Min, draw.Src)
	return JPEG(crop, edge)
}

// squareAround centres a square on the box, whose coordinates are fractions of the picture, and
// slides it back inside where it would hang over an edge.
func squareAround(box store.Box, bounds image.Rectangle) image.Rectangle {
	width, height := float64(bounds.Dx()), float64(bounds.Dy())
	faceWidth, faceHeight := (box.X1-box.X0)*width, (box.Y1-box.Y0)*height
	side := int(math.Round(math.Min(math.Max(faceWidth, faceHeight)*faceMargin, math.Min(width, height))))
	if side < 1 {
		return image.Rectangle{}
	}
	within := func(centre float64, length int) int {
		return max(0, min(int(math.Round(centre))-side/2, length-side))
	}
	left := bounds.Min.X + within((box.X0+box.X1)/2*width, bounds.Dx())
	top := bounds.Min.Y + within((box.Y0+box.Y1)/2*height, bounds.Dy())
	return image.Rect(left, top, left+side, top+side)
}
