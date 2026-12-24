package pictures

import (
	"image"
	"image/color"
	"image/draw"
)

// fittedSize is the size a picture takes inside a square of edge pixels. It never enlarges.
func fittedSize(width, height, edge int) (int, int) {
	longest := max(width, height)
	if longest <= edge {
		return width, height
	}
	scaled := func(side int) int { return max(1, (side*edge+longest/2)/longest) }
	return scaled(width), scaled(height)
}

// fit returns the picture as an opaque RGBA at most edge pixels long, shrunk by area averaging.
// A JPEG is averaged plane by plane and converted afterwards, which converts the 1.5 million
// pixels that are kept rather than the 12 million that were read.
func fit(source image.Image, edge int) *image.RGBA {
	bounds := source.Bounds()
	width, height := fittedSize(bounds.Dx(), bounds.Dy(), edge)
	switch picture := source.(type) {
	case *image.YCbCr:
		return fitYCbCr(picture, width, height)
	case *image.Gray:
		return fitGray(picture, width, height)
	default:
		return fitRGBA(onWhite(source), width, height)
	}
}

// onWhite puts a transparent picture on white, as a viewer would show it: JPEG has no
// transparency, and what is left of a transparent pixel is black.
func onWhite(source image.Image) *image.RGBA {
	bounds := source.Bounds()
	flat := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(flat, flat.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), source, bounds.Min, draw.Over)
	return flat
}

func fitRGBA(source *image.RGBA, width, height int) *image.RGBA {
	if width == source.Rect.Dx() && height == source.Rect.Dy() {
		return source
	}
	fitted := image.NewRGBA(image.Rect(0, 0, width, height))
	for channel := range 4 {
		shrunk := plane{pix: source.Pix[channel:], stride: source.Stride, step: 4,
			width: source.Rect.Dx(), height: source.Rect.Dy()}.shrink(width, height)
		for i, value := range shrunk {
			fitted.Pix[i*4+channel] = value
		}
	}
	return fitted
}

func fitGray(source *image.Gray, width, height int) *image.RGBA {
	bounds := source.Rect
	shrunk := plane{pix: source.Pix[source.PixOffset(bounds.Min.X, bounds.Min.Y):], stride: source.Stride, step: 1,
		width: bounds.Dx(), height: bounds.Dy()}.shrink(width, height)
	fitted := image.NewRGBA(image.Rect(0, 0, width, height))
	for i, value := range shrunk {
		copy(fitted.Pix[i*4:], []byte{value, value, value, 0xFF})
	}
	return fitted
}

func fitYCbCr(source *image.YCbCr, width, height int) *image.RGBA {
	bounds := source.Rect
	firstLuma := source.YOffset(bounds.Min.X, bounds.Min.Y)
	firstChroma := source.COffset(bounds.Min.X, bounds.Min.Y)
	chromaWidth := source.COffset(bounds.Max.X-1, bounds.Min.Y) - firstChroma + 1
	chromaHeight := (source.COffset(bounds.Min.X, bounds.Max.Y-1)-firstChroma)/source.CStride + 1

	luma := plane{pix: source.Y[firstLuma:], stride: source.YStride, step: 1, width: bounds.Dx(), height: bounds.Dy()}
	chroma := plane{stride: source.CStride, step: 1, width: chromaWidth, height: chromaHeight}
	blue, red := chroma, chroma
	blue.pix, red.pix = source.Cb[firstChroma:], source.Cr[firstChroma:]

	y, cb, cr := luma.shrink(width, height), blue.shrink(width, height), red.shrink(width, height)
	fitted := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := range y {
		r, g, b := color.YCbCrToRGB(y[i], cb[i], cr[i])
		pixel := fitted.Pix[i*4 : i*4+4 : i*4+4]
		pixel[0], pixel[1], pixel[2], pixel[3] = r, g, b, 0xFF
	}
	return fitted
}

// plane is one channel of a picture: a byte every step bytes, a row every stride bytes.
type plane struct {
	pix                         []byte
	stride, step, width, height int
}

// span is the source pixels one destination pixel averages, and how much of each it covers.
type span struct {
	first   int
	weights []uint32
}

// spans measures in units where a source pixel is destination long and a destination pixel source
// long, so that every overlap is a whole number and the weights of one span add up to source.
func spans(source, destination int) []span {
	all := make([]span, destination)
	for i := range all {
		from, to := i*source, (i+1)*source
		first := from / destination
		var weights []uint32
		for j := first; j*destination < to; j++ {
			weights = append(weights, uint32(min(to, (j+1)*destination)-max(from, j*destination)))
		}
		all[i] = span{first: first, weights: weights}
	}
	return all
}

// shrink averages the plane down to width by height, returned row after row with nothing between.
func (p plane) shrink(width, height int) []byte {
	across, down := spans(p.width, width), spans(p.height, height)
	total := uint64(p.width) * uint64(p.height)
	shrunk := make([]byte, width*height)
	row := make([]uint64, width)
	sums := make([]uint64, width)
	summed := -1
	for y, vertical := range down {
		clear(sums)
		for offset, weight := range vertical.weights {
			if source := vertical.first + offset; source != summed {
				p.sumRow(source, across, row)
				summed = source
			}
			for x, value := range row {
				sums[x] += value * uint64(weight)
			}
		}
		for x, sum := range sums {
			shrunk[y*width+x] = byte((sum + total/2) / total)
		}
	}
	return shrunk
}

func (p plane) sumRow(y int, across []span, into []uint64) {
	line := p.pix[y*p.stride:]
	for x, horizontal := range across {
		var sum uint64
		at := horizontal.first * p.step
		for _, weight := range horizontal.weights {
			sum += uint64(line[at]) * uint64(weight)
			at += p.step
		}
		into[x] = sum
	}
}
