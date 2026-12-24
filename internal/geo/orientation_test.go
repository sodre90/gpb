package geo

import (
	"bytes"
	"encoding/binary"
	"io"
	"slices"
	"testing"
)

func exifWithOrientation(order binary.AppendByteOrder, value uint16) []byte {
	mark := []byte("II")
	if order == binary.BigEndian {
		mark = []byte("MM")
	}
	tiff := append([]byte{}, mark...)
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 1)
	tiff = order.AppendUint16(tiff, tagOrientation)
	tiff = order.AppendUint16(tiff, 3)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, value)
	tiff = order.AppendUint16(tiff, 0)
	return order.AppendUint32(tiff, 0)
}

func TestOrientationIsReadFromJPEGAndPNGInEitherByteOrder(t *testing.T) {
	for value := uint16(1); value <= 8; value++ {
		for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
			tiff := exifWithOrientation(order, value)
			for kind, file := range map[string][]byte{"jpeg": jpegWithExif(t, tiff), "png": pngWithExif(tiff)} {
				got, err := Orientation(bytes.NewReader(file))
				if err != nil || got != int(value) {
					t.Errorf("%s %v orientation %d read as %d, %v", kind, order, value, got, err)
				}
			}
		}
	}
}

func TestAFileThatSaysNothingUsableIsUpright(t *testing.T) {
	for name, file := range map[string][]byte{
		"empty":        nil,
		"not a jpeg":   []byte("GIF89a and more besides"),
		"no exif":      {0xFF, 0xD8, 0xFF, 0xD9, 0, 0, 0, 0},
		"out of range": jpegWithExif(t, exifWithOrientation(binary.LittleEndian, 9)),
		"zero":         jpegWithExif(t, exifWithOrientation(binary.LittleEndian, 0)),
		"truncated":    jpegWithExif(t, []byte("II*\x00")),
	} {
		got, err := Orientation(bytes.NewReader(file))
		if err != nil || got != Upright {
			t.Errorf("%s: orientation %d, %v", name, got, err)
		}
	}
}

// longChunk serves the start of a file and then zeros without end, and counts what is read.
type longChunk struct {
	start    []byte
	at, read int64
}

func (l *longChunk) Read(into []byte) (int, error) {
	clear(into)
	if l.at < int64(len(l.start)) {
		copy(into, l.start[l.at:])
	}
	l.at += int64(len(into))
	l.read += int64(len(into))
	return len(into), nil
}

func (l *longChunk) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekCurrent {
		offset += l.at
	}
	l.at = offset
	return offset, nil
}

func TestNoMoreOfAnExifChunkIsReadThanOfABareTIFF(t *testing.T) {
	const claimed = 16 * tiffReadLimit
	for kind, start := range map[string][]byte{
		"png":  binary.BigEndian.AppendUint32([]byte("\x89PNG\r\n\x1a\n"), claimed),
		"webp": []byte("RIFF\x00\x00\x00\x00WEBPEXIF"),
	} {
		if kind == "png" {
			start = append(start, "eXIf"...)
		} else {
			start = binary.LittleEndian.AppendUint32(start, claimed)
		}
		file := &longChunk{start: start}

		if _, _, err := Read(file); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if file.read > tiffReadLimit+1<<10 {
			t.Errorf("%s: %d bytes read", kind, file.read)
		}
	}
}

func TestAnExifChunkAfterThePictureDataIsFound(t *testing.T) {
	plain := pngWithExif(nil)
	end := len(plain) - 12
	tiff := exifWithOrientation(binary.BigEndian, 6)
	chunk := append(binary.BigEndian.AppendUint32(nil, uint32(len(tiff))), "eXIf"...)
	chunk = append(append(chunk, tiff...), 0, 0, 0, 0)
	file := slices.Concat(plain[:end], chunk, plain[end:])

	got, err := Orientation(bytes.NewReader(file))

	if err != nil || got != 6 {
		t.Errorf("orientation %d, %v", got, err)
	}
}
