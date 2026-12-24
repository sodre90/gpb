package pictures

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gpb/internal/store"
)

// fakeGoogle hands out one answer for every rendition and remembers what it was asked.
type fakeGoogle struct {
	answer []byte
	err    error
	asked  []string
	edges  []int
}

func (g *fakeGoogle) Rendition(_ context.Context, baseURL string, edge int, w io.Writer) (int64, error) {
	g.asked, g.edges = append(g.asked, baseURL), append(g.edges, edge)
	if g.err != nil {
		return 0, g.err
	}
	written, err := w.Write(g.answer)
	return int64(written), err
}

const baseURL = "https://lh3.googleusercontent.com/pw/nothing"

func fileOf(t testing.TB, contents []byte) store.MediaItem {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	return store.MediaItem{LocalPath: path, ThumbnailURL: baseURL}
}

var (
	red   = color.RGBA{R: 230, G: 20, B: 20, A: 255}
	green = color.RGBA{R: 20, G: 230, B: 20, A: 255}
	blue  = color.RGBA{R: 20, G: 20, B: 230, A: 255}
	white = color.RGBA{R: 240, G: 240, B: 240, A: 255}
)

var letters = map[byte]color.RGBA{'R': red, 'G': green, 'B': blue, 'W': white}

// quartered paints the four quarters in reading order.
func quartered(width, height int, quarters string) *image.RGBA {
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := range 4 {
		left, top := i%2*width/2, i/2*height/2
		draw.Draw(picture, image.Rect(left, top, left+width/2, top+height/2),
			image.NewUniform(letters[quarters[i]]), image.Point{}, draw.Src)
	}
	return picture
}

func quartersOf(picture image.Image) string {
	bounds := picture.Bounds()
	seen := []byte{}
	for i := range 4 {
		x := bounds.Min.X + bounds.Dx()/4 + i%2*bounds.Dx()/2
		y := bounds.Min.Y + bounds.Dy()/4 + i/2*bounds.Dy()/2
		seen = append(seen, letterOf(picture.At(x, y)))
	}
	return string(seen)
}

// cornersOf shows a crop that hangs over the edge of its picture: what is outside has no colour.
func cornersOf(picture image.Image) string {
	bounds := picture.Bounds()
	seen := []byte{}
	for i := range 4 {
		x := bounds.Min.X + i%2*(bounds.Dx()-1)
		y := bounds.Min.Y + i/2*(bounds.Dy()-1)
		seen = append(seen, letterOf(picture.At(x, y)))
	}
	return string(seen)
}

func letterOf(c color.Color) byte {
	r, g, b, _ := c.RGBA()
	switch {
	case r > 0x8000 && g > 0x8000 && b > 0x8000:
		return 'W'
	case r > 0x8000 && g < 0x8000 && b < 0x8000:
		return 'R'
	case g > 0x8000 && r < 0x8000 && b < 0x8000:
		return 'G'
	case b > 0x8000 && r < 0x8000 && g < 0x8000:
		return 'B'
	}
	return '?'
}

func exifSaying(orientation uint16) []byte {
	order := binary.BigEndian
	tiff := []byte("MM")
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 1)
	tiff = order.AppendUint16(tiff, 0x0112)
	tiff = order.AppendUint16(tiff, 3)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, orientation)
	tiff = order.AppendUint16(tiff, 0)
	return order.AppendUint32(tiff, 0)
}

func jpegOf(t testing.TB, picture image.Image) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, picture, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func turnedJPEG(t *testing.T, picture image.Image, orientation uint16) []byte {
	encoded := jpegOf(t, picture)
	body := append([]byte("Exif\x00\x00"), exifSaying(orientation)...)
	segment := binary.BigEndian.AppendUint16([]byte{0xFF, 0xE1}, uint16(len(body)+2))
	return append(append(encoded[:2:2], append(segment, body...)...), encoded[2:]...)
}

func chunk(kind string, data []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	body := append([]byte(kind), data...)
	return binary.BigEndian.AppendUint32(append(out, body...), crc32.ChecksumIEEE(body))
}

const pngHeaderLength = 8 + 25

func turnedPNG(t *testing.T, picture image.Image, orientation uint16) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, picture); err != nil {
		t.Fatal(err)
	}
	encoded := out.Bytes()
	return append(append(encoded[:pngHeaderLength:pngHeaderLength], chunk("eXIf", exifSaying(orientation))...),
		encoded[pngHeaderLength:]...)
}

// What the file holds for an upright picture of red, green, blue and white quarters, by the
// orientation it is filed under.
var storedQuarters = map[uint16]string{
	1: "RGBW", 2: "GRWB", 3: "WBGR", 4: "BWRG",
	5: "RBGW", 6: "GWRB", 7: "WGBR", 8: "BRWG",
}

func TestEveryOrientationComesOutUpright(t *testing.T) {
	encoders := map[string]func(*testing.T, image.Image, uint16) []byte{"jpeg": turnedJPEG, "png": turnedPNG}
	for orientation, quarters := range storedQuarters {
		width, height := 64, 40
		if orientation >= 5 {
			width, height = height, width
		}
		for kind, encode := range encoders {
			item := fileOf(t, encode(t, quartered(width, height, quarters), orientation))

			opened, err := NewOpener(nil).Open(context.Background(), item)

			if err != nil {
				t.Fatalf("%s %d: %v", kind, orientation, err)
			}
			if size := opened.Bounds().Size(); size != image.Pt(64, 40) || quartersOf(opened) != "RGBW" {
				t.Errorf("%s filed as %d came out %v %s", kind, orientation, size, quartersOf(opened))
			}
		}
	}
}

func TestAGIFAndATransparentPNGOpen(t *testing.T) {
	var animated bytes.Buffer
	if err := gif.Encode(&animated, quartered(64, 40, "RGBW"), nil); err != nil {
		t.Fatal(err)
	}
	var clear bytes.Buffer
	if err := png.Encode(&clear, image.NewNRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}

	for name, contents := range map[string][]byte{"gif": animated.Bytes(), "png": clear.Bytes()} {
		opened, err := NewOpener(nil).Open(context.Background(), fileOf(t, contents))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if name == "png" && letterOf(opened.At(4, 4)) != 'W' {
			t.Errorf("transparency is shown as %v, not white", opened.At(4, 4))
		}
	}
}

func TestALargerPictureIsShrunkByAveragingWhatItCovers(t *testing.T) {
	for name, shape := range map[string]struct {
		width, height int
		white         func(x, y int) bool
		shrunkTo      image.Point
	}{
		"upright stripes": {2 * Edge, 400, func(x, _ int) bool { return x%2 == 1 }, image.Pt(Edge, 200)},
		"level stripes":   {400, 2 * Edge, func(_, y int) bool { return y%2 == 1 }, image.Pt(200, Edge)},
	} {
		stripes := image.NewGray(image.Rect(0, 0, shape.width, shape.height))
		for y := range shape.height {
			for x := range shape.width {
				if shape.white(x, y) {
					stripes.SetGray(x, y, color.Gray{Y: 255})
				}
			}
		}
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, stripes); err != nil {
			t.Fatal(err)
		}

		opened, err := NewOpener(nil).Open(context.Background(), fileOf(t, encoded.Bytes()))

		if err != nil {
			t.Fatal(err)
		}
		if size := opened.Bounds().Size(); size != shape.shrunkTo {
			t.Fatalf("%s: size %v", name, size)
		}
		for _, at := range []int{0, 1, 100, 199} {
			if r, _, _, _ := opened.At(at, at).RGBA(); r>>8 < 127 || r>>8 > 129 {
				t.Errorf("%s: pixel %d is %d, not the average of black and white", name, at, r>>8)
			}
		}
	}
}

func TestShrinkingAColourJPEGKeepsItsColoursInPlace(t *testing.T) {
	item := fileOf(t, jpegOf(t, quartered(3000, 2001, "RGBW")))

	opened, err := NewOpener(nil).Open(context.Background(), item)

	if err != nil {
		t.Fatal(err)
	}
	if size := opened.Bounds().Size(); size != image.Pt(1440, 960) || quartersOf(opened) != "RGBW" {
		t.Errorf("%v %s", size, quartersOf(opened))
	}
}

func TestGooglesRenditionStandsInForWhatCannotBeDecoded(t *testing.T) {
	for name, contents := range map[string][]byte{
		"a heic":           []byte("\x00\x00\x00\x18ftypheic"),
		"a broken jpeg":    []byte("\xff\xd8\xff\xe0 and nothing of use"),
		"a cut-off jpeg":   jpegOf(t, quartered(64, 40, "RGBW"))[:200],
		"an empty file":    nil,
		"a few bytes only": []byte("\xff"),
	} {
		google := &fakeGoogle{answer: turnedJPEG(t, quartered(64, 40, "BRWG"), 6)}

		opened, err := NewOpener(google).Open(context.Background(), fileOf(t, contents))

		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// It arrives the right way up, whatever its own metadata says.
		if quartersOf(opened) != "BRWG" || opened.Bounds().Dx() != 64 {
			t.Errorf("%s: %s %v", name, quartersOf(opened), opened.Bounds())
		}
		if len(google.asked) != 1 || google.asked[0] != baseURL || google.edges[0] != Edge {
			t.Errorf("%s: asked %v at %v", name, google.asked, google.edges)
		}
	}
}

func TestWhatIsUnreadableAndWhatOnlyCannotBeHadNow(t *testing.T) {
	heic := fileOf(t, []byte("ftypheic"))
	withoutRendition := heic
	withoutRendition.ThumbnailURL = ""
	refused := errors.New("google answered HTTP 500")

	for name, expected := range map[string]struct {
		item        store.MediaItem
		google      Renditions
		unreadable  bool
		notNow      bool
		passingOnly bool
	}{
		"no rendition to ask for": {item: withoutRendition, google: &fakeGoogle{}, unreadable: true},
		"google has none":         {item: heic, google: &fakeGoogle{err: ErrUnreadable}, unreadable: true},
		"nobody is signed in":     {item: heic, google: &fakeGoogle{err: ErrNotNow}, notNow: true},
		"nothing to ask":          {item: heic, notNow: true},
		"google fails":            {item: heic, google: &fakeGoogle{err: refused}, passingOnly: true},
		"google sends a page":     {item: heic, google: &fakeGoogle{answer: []byte("<html>")}, passingOnly: true},
	} {
		_, err := NewOpener(expected.google).Open(context.Background(), expected.item)

		if err == nil || errors.Is(err, ErrUnreadable) != expected.unreadable || errors.Is(err, ErrNotNow) != expected.notNow {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAFileThatCannotBeReadIsNotLookedForAtGoogle(t *testing.T) {
	dir := t.TempDir()
	for name, path := range map[string]string{"a missing file": filepath.Join(dir, "gone"), "a failing read": dir} {
		google := &fakeGoogle{answer: jpegOf(t, quartered(8, 8, "RGBW"))}

		_, err := NewOpener(google).Open(context.Background(), store.MediaItem{LocalPath: path, ThumbnailURL: baseURL})

		if err == nil || errors.Is(err, ErrUnreadable) || errors.Is(err, ErrNotNow) || len(google.asked) != 0 {
			t.Errorf("%s: %v, %d asked", name, err, len(google.asked))
		}
	}
}

func pngOf(width, height int, depth byte, data []byte) []byte {
	header := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, uint32(width)), uint32(height))
	header = append(header, depth, 0, 0, 0, 0)
	out := []byte("\x89PNG\r\n\x1a\n")
	out = append(out, chunk("IHDR", header)...)
	out = append(out, chunk("IDAT", data)...)
	return append(out, chunk("IEND", nil)...)
}

// blackPNG is a grey picture of any size and of 8 or 16 bits, written without ever holding it in
// memory.
func blackPNG(t *testing.T, width, height int, depth byte) []byte {
	t.Helper()
	var data bytes.Buffer
	compressed, err := zlib.NewWriterLevel(&data, zlib.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	row := make([]byte, 1+width*int(depth)/8)
	for range height {
		compressed.Write(row)
	}
	compressed.Close()
	return pngOf(width, height, depth, data.Bytes())
}

func TestAnAbsurdlyLargeFileIsNotDecoded(t *testing.T) {
	google := &fakeGoogle{answer: jpegOf(t, quartered(64, 40, "RGBW"))}

	opened, err := NewOpener(google).Open(context.Background(), fileOf(t, blackPNG(t, 15_000, 14_000, 8)))

	if err != nil || len(google.asked) != 1 || quartersOf(opened) != "RGBW" {
		t.Errorf("%v, %d asked", err, len(google.asked))
	}
}

func TestLargePicturesAreOpenedOneAtATime(t *testing.T) {
	large := fileOf(t, blackPNG(t, 7_000, 6_000, 8))
	small := fileOf(t, jpegOf(t, quartered(64, 40, "RGBW")))
	oneLargePictureAtATime <- struct{}{}
	defer func() { <-oneLargePictureAtATime }()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	if _, err := NewOpener(nil).Open(ctx, small); err != nil {
		t.Errorf("a small picture waited: %v", err)
	}
	if _, err := NewOpener(nil).Open(ctx, large); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a large one did not: %v", err)
	}
}

func decoded(t *testing.T, encoded []byte, err error) image.Image {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	picture, err := jpeg.Decode(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	return picture
}

func TestJPEGShrinksToTheEdgeAndNeverEnlarges(t *testing.T) {
	picture := quartered(1000, 500, "RGBW")
	for edge, want := range map[int]image.Point{512: image.Pt(512, 256), 2000: image.Pt(1000, 500)} {
		encoded, err := JPEG(picture, edge)
		if got := decoded(t, encoded, err); got.Bounds().Size() != want || quartersOf(got) != "RGBW" {
			t.Errorf("edge %d: %v %s", edge, got.Bounds().Size(), quartersOf(got))
		}
	}
}

func TestAFaceIsCutSquareWithRoomAroundItAndInsideThePicture(t *testing.T) {
	picture := quartered(400, 200, "RGBW")
	for name, expected := range map[string]struct {
		box      store.Box
		side     int
		quarters string
	}{
		// 40 pixels of face make a crop of 60, centred on the meeting of the four quarters.
		"in the middle":  {store.Box{X0: 0.45, Y0: 0.4, X1: 0.55, Y1: 0.6}, 60, "RGBW"},
		"in a corner":    {store.Box{X0: 0, Y0: 0, X1: 0.1, Y1: 0.2}, 60, "RRRR"},
		"at the far end": {store.Box{X0: 0.9, Y0: 0.8, X1: 1, Y1: 1}, 60, "WWWW"},
		"filling it":     {store.Box{X0: 0, Y0: 0, X1: 1, Y1: 1}, 160, "RGBW"},
	} {
		encoded, err := Face(picture, expected.box, 160)
		got := decoded(t, encoded, err)
		if got.Bounds().Size() != image.Pt(expected.side, expected.side) || quartersOf(got) != expected.quarters ||
			cornersOf(got) != expected.quarters {
			t.Errorf("%s: %v %s, corners %s", name, got.Bounds().Size(), quartersOf(got), cornersOf(got))
		}
	}
	if _, err := Face(picture, store.Box{}, 160); err == nil {
		t.Error("a face with no size made a picture")
	}
}

// photograph is 12 megapixels of gradient and noise, which decodes about as slowly as a real one.
func photograph() image.Image {
	const width, height = 4000, 3000
	source := rand.New(rand.NewPCG(1, 2))
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			noise := uint8(source.IntN(24))
			picture.SetRGBA(x, y, color.RGBA{R: uint8(x/16) + noise, G: uint8(y/12) + noise, B: 100 + noise, A: 255})
		}
	}
	return picture
}

func BenchmarkOpenA12MegapixelJPEG(b *testing.B) {
	item := fileOf(b, jpegOf(b, photograph()))
	opener := NewOpener(nil)
	for b.Loop() {
		if _, err := opener.Open(context.Background(), item); err != nil {
			b.Fatal(err)
		}
	}
}

// gifOfSizes is a GIF whose screen and first frame are as large as said, which may be not at all.
func gifOfSizes(screenWidth, screenHeight, frameWidth, frameHeight uint16) []byte {
	order := binary.LittleEndian
	out := order.AppendUint16(order.AppendUint16([]byte("GIF89a"), screenWidth), screenHeight)
	// A table of two colours, black and white, and then the one frame.
	out = append(out, 0x80, 0, 0, 0, 0, 0, 255, 255, 255, ',')
	out = order.AppendUint16(order.AppendUint16(out, 0), 0)
	out = order.AppendUint16(order.AppendUint16(out, frameWidth), frameHeight)
	// Two bits to a code, and one byte of data that says "clear" and "end" and holds no pixel.
	return append(out, 0, 2, 1, 0x2C, 0, ';')
}

func TestAGIFWithNoWidthOrNoHeightIsRefused(t *testing.T) {
	for name, contents := range map[string][]byte{
		"a frame with no width":   gifOfSizes(1, 2000, 0, 2000),
		"a frame with no height":  gifOfSizes(2000, 1, 2000, 0),
		"a screen with no width":  gifOfSizes(0, 2000, 0, 2000),
		"nothing at all":          gifOfSizes(0, 0, 0, 0),
		"small and without width": gifOfSizes(10, 10, 0, 10),
	} {
		item := fileOf(t, contents)
		item.ThumbnailURL = ""
		if opened, err := NewOpener(nil).Open(context.Background(), item); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: %v, %v", name, opened, err)
		}

		google := &fakeGoogle{answer: contents}
		opened, err := NewOpener(google).Open(context.Background(), fileOf(t, []byte("ftypheic")))
		if err == nil || errors.Is(err, ErrNotNow) || len(google.asked) != 1 {
			t.Errorf("%s as a rendition: %v, %v", name, opened, err)
		}
	}
}

func TestAPictureOfSixteenBitsCountsForTwiceItsPixels(t *testing.T) {
	// 100 million pixels, which only twice over is more than is ever decoded.
	absurd := fileOf(t, pngOf(10_001, 10_000, 16, nil))
	absurd.ThumbnailURL = ""
	// 25 million, which only twice over is a large picture.
	large := fileOf(t, blackPNG(t, 5_000, 5_000, 16))
	oneLargePictureAtATime <- struct{}{}
	defer func() { <-oneLargePictureAtATime }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if _, err := NewOpener(nil).Open(ctx, absurd); !errors.Is(err, ErrUnreadable) {
		t.Errorf("an absurdly large one was not refused outright: %v", err)
	}
	if _, err := NewOpener(nil).Open(ctx, large); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a large one did not wait its turn: %v", err)
	}
}

func TestAVeryWidePictureDoesNotOverflowItsSums(t *testing.T) {
	const width = 17_000_000
	white := bytes.Repeat([]byte{255}, width)

	shrunk := plane{pix: white, stride: width, step: 1, width: width, height: 1}.shrink(2, 1)

	if !bytes.Equal(shrunk, []byte{255, 255}) {
		t.Errorf("white shrank to %v", shrunk)
	}
}

// stalled notes how long it was given and then behaves like a download that used it all.
type stalled struct {
	limited bool
	given   time.Duration
}

func (s *stalled) Rendition(ctx context.Context, _ string, _ int, _ io.Writer) (int64, error) {
	deadline, limited := ctx.Deadline()
	s.limited, s.given = limited, time.Until(deadline)
	return 0, context.DeadlineExceeded
}

func TestARenditionIsGivenAMinuteAndThenIsAnOrdinaryFailure(t *testing.T) {
	google := &stalled{}

	_, err := NewOpener(google).Open(context.Background(), fileOf(t, []byte("ftypheic")))

	if !google.limited || google.given < 55*time.Second || google.given > time.Minute {
		t.Errorf("given %v, limited %v", google.given, google.limited)
	}
	if err == nil || errors.Is(err, ErrUnreadable) || errors.Is(err, ErrNotNow) {
		t.Errorf("%v", err)
	}
}
