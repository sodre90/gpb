package geo

import (
	"bytes"
	"io"
)

// Upright is the EXIF orientation of a picture whose stored rows are already the right way up.
const Upright = 1

const tagOrientation = 0x0112

// Orientation is how a JPEG or PNG says its stored pixels are turned, numbered 1 to 8 as EXIF
// numbers it. A file that says nothing usable, or is of another kind, is Upright.
func Orientation(r io.ReadSeeker) (int, error) {
	var head [8]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return Upright, nil
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return Upright, err
	}

	var tiff []byte
	var err error
	switch {
	case bytes.HasPrefix(head[:], []byte{0xFF, 0xD8}):
		tiff, err = exifOfJPEG(r)
	case bytes.HasPrefix(head[:], []byte("\x89PNG\r\n\x1a\n")):
		tiff, err = exifOfPNG(r)
	}
	if err != nil {
		return Upright, err
	}
	return orientationFromTIFF(tiff), nil
}

func orientationFromTIFF(data []byte) int {
	tiff, ifd0, ok := openTIFF(data)
	if !ok {
		return Upright
	}
	field, ok := tiff.find(ifd0, tagOrientation)
	if !ok || field.count != 1 {
		return Upright
	}
	value := Upright
	switch field.kind {
	case 3:
		value = int(tiff.order.Uint16(field.value))
	case 4:
		value = int(tiff.order.Uint32(field.value))
	}
	if value < Upright || value > 8 {
		return Upright
	}
	return value
}
