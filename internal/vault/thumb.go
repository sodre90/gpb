package vault

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
)

const (
	MaxThumbPixels      = 24_000_000
	MaxThumb16BitPixels = 12_000_000
	ThumbMaxEdge        = 400
	ThumbJPEGQuality    = 80
)

// thumbSem bounds concurrent full-image decodes and resizes process-wide to cap memory and CPU.
var thumbSem = make(chan struct{}, 2)

// GenerateThumbnail decodes a JPEG, PNG, or GIF entirely in memory, rejects
// images exceeding MaxThumbPixels (or MaxThumb16BitPixels for 16-bit color
// models) before full decode, resizes the longest edge to at most
// ThumbMaxEdge, and encodes as JPEG q=80.
func GenerateThumbnail(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return GenerateThumbnailBytes(data)
}

func GenerateThumbnailBytes(data []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupportedImage, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, fmt.Errorf("%w: invalid dimensions %dx%d", ErrImageTooLarge, cfg.Width, cfg.Height)
	}
	maxPixels := int64(MaxThumbPixels)
	switch cfg.ColorModel {
	case color.RGBA64Model, color.NRGBA64Model, color.Gray16Model:
		maxPixels = MaxThumb16BitPixels
	}
	if int64(cfg.Width) > maxPixels/int64(cfg.Height) {
		return nil, fmt.Errorf("%w: %dx%d exceeds %d pixels", ErrImageTooLarge, cfg.Width, cfg.Height, maxPixels)
	}

	thumbSem <- struct{}{}
	defer func() { <-thumbSem }()

	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupportedImage, err)
	}

	dstW, dstH := fitWithin(cfg.Width, cfg.Height, ThumbMaxEdge)
	dst := resizeAreaAverage(src, dstW, dstH)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: ThumbJPEGQuality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func fitWithin(w, h, maxEdge int) (int, int) {
	if w <= maxEdge && h <= maxEdge {
		return w, h
	}
	if w >= h {
		nw := maxEdge
		nh := (h*maxEdge + w/2) / w
		if nh < 1 {
			nh = 1
		}
		return nw, nh
	}
	nh := maxEdge
	nw := (w*maxEdge + h/2) / h
	if nw < 1 {
		nw = 1
	}
	return nw, nh
}

// resizeAreaAverage composites onto white (for JPEG output) and averages source
// pixel areas when downscaling so thumbnails stay sharp without aliasing.
func resizeAreaAverage(src image.Image, dstW, dstH int) *image.NRGBA {
	sb := src.Bounds()
	srcW := sb.Dx()
	srcH := sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))

	switch s := src.(type) {
	case *image.YCbCr:
		for dy := 0; dy < dstH; dy++ {
			sy0, sy1 := spanBounds(sb.Min.Y, sb.Max.Y, srcH, dstH, dy)
			for dx := 0; dx < dstW; dx++ {
				sx0, sx1 := spanBounds(sb.Min.X, sb.Max.X, srcW, dstW, dx)
				var rSum, gSum, bSum, count uint64
				for sy := sy0; sy < sy1; sy++ {
					for sx := sx0; sx < sx1; sx++ {
						y := s.Y[s.YOffset(sx, sy)]
						ci := s.COffset(sx, sy)
						r, g, b := color.YCbCrToRGB(y, s.Cb[ci], s.Cr[ci])
						rSum += uint64(r)
						gSum += uint64(g)
						bSum += uint64(b)
						count++
					}
				}
				dst.SetNRGBA(dx, dy, color.NRGBA{
					R: uint8(rSum / count),
					G: uint8(gSum / count),
					B: uint8(bSum / count),
					A: 0xff,
				})
			}
		}
		return dst

	case *image.RGBA:
		for dy := 0; dy < dstH; dy++ {
			sy0, sy1 := spanBounds(sb.Min.Y, sb.Max.Y, srcH, dstH, dy)
			for dx := 0; dx < dstW; dx++ {
				sx0, sx1 := spanBounds(sb.Min.X, sb.Max.X, srcW, dstW, dx)
				var rSum, gSum, bSum, count uint64
				for sy := sy0; sy < sy1; sy++ {
					row := (sy - s.Rect.Min.Y) * s.Stride
					for sx := sx0; sx < sx1; sx++ {
						off := row + (sx-s.Rect.Min.X)*4
						invA := uint64(255 - s.Pix[off+3])
						rSum += uint64(s.Pix[off]) + invA
						gSum += uint64(s.Pix[off+1]) + invA
						bSum += uint64(s.Pix[off+2]) + invA
						count++
					}
				}
				dst.SetNRGBA(dx, dy, color.NRGBA{
					R: uint8(rSum / count),
					G: uint8(gSum / count),
					B: uint8(bSum / count),
					A: 0xff,
				})
			}
		}
		return dst

	case *image.NRGBA:
		for dy := 0; dy < dstH; dy++ {
			sy0, sy1 := spanBounds(sb.Min.Y, sb.Max.Y, srcH, dstH, dy)
			for dx := 0; dx < dstW; dx++ {
				sx0, sx1 := spanBounds(sb.Min.X, sb.Max.X, srcW, dstW, dx)
				var rSum, gSum, bSum, count uint64
				for sy := sy0; sy < sy1; sy++ {
					row := (sy - s.Rect.Min.Y) * s.Stride
					for sx := sx0; sx < sx1; sx++ {
						off := row + (sx-s.Rect.Min.X)*4
						a := uint64(s.Pix[off+3])
						invA := 255 * (255 - a)
						rSum += uint64(s.Pix[off])*a + invA
						gSum += uint64(s.Pix[off+1])*a + invA
						bSum += uint64(s.Pix[off+2])*a + invA
						count++
					}
				}
				denom := count * 255
				dst.SetNRGBA(dx, dy, color.NRGBA{
					R: uint8(rSum / denom),
					G: uint8(gSum / denom),
					B: uint8(bSum / denom),
					A: 0xff,
				})
			}
		}
		return dst
	}

	for dy := 0; dy < dstH; dy++ {
		sy0, sy1 := spanBounds(sb.Min.Y, sb.Max.Y, srcH, dstH, dy)
		for dx := 0; dx < dstW; dx++ {
			sx0, sx1 := spanBounds(sb.Min.X, sb.Max.X, srcW, dstW, dx)

			var rSum, gSum, bSum, count uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA()
					// Composite premultiplied RGBA over opaque white (#ffff).
					rSum += uint64(cr + (0xffff - ca))
					gSum += uint64(cg + (0xffff - ca))
					bSum += uint64(cb + (0xffff - ca))
					count++
				}
			}
			dst.SetNRGBA(dx, dy, color.NRGBA{
				R: uint8((rSum / count) >> 8),
				G: uint8((gSum / count) >> 8),
				B: uint8((bSum / count) >> 8),
				A: 0xff,
			})
		}
	}
	return dst
}

func spanBounds(minV, maxV, srcLen, dstLen, dstIdx int) (int, int) {
	s0 := minV + (dstIdx*srcLen)/dstLen
	s1 := minV + ((dstIdx+1)*srcLen)/dstLen
	if s1 <= s0 {
		s1 = s0 + 1
	}
	if s1 > maxV {
		s1 = maxV
	}
	return s0, s1
}
