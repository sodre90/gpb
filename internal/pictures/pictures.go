// Package pictures turns a backed-up item into an upright picture that search and faces can look
// at. The file in the pool is used when the standard library can decode it; for everything else —
// a HEIC, a video, a file that does not decode — Google's own rendition is.
package pictures

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"time"

	"gpb/internal/geo"
	"gpb/internal/store"
)

// Edge is the longest side of an opened picture, and the size asked of Google. 1440 is what face
// detection was measured at: 8.5-11 pictures a second on the home server, 2026-12-24.
const Edge = 1440

// renditionTimeout bounds one rendition, from asking to its last byte. The client Google's images
// come through has no timeout of its own, and a connection that stalls would stop the sweep.
const renditionTimeout = time.Minute

// A picture above largePixels takes hundreds of megabytes to decode, so those are opened one at a
// time; above refusedPixels the file is not decoded at all.
const (
	largePixels   = 40_000_000
	refusedPixels = 200_000_000
)

var (
	// ErrUnreadable means there is no picture to be had from the item: its file does not decode
	// and Google has no rendition of it.
	ErrUnreadable = errors.New("there is no picture to be had from this item")
	// ErrNotNow means Google's rendition cannot be asked for at the moment — nobody is signed in,
	// Google is refusing, or a backup has the right of way. It says nothing about the item.
	ErrNotNow = errors.New("google's rendition cannot be asked for just now")

	errNotDecodable = errors.New("the file is not one that can be decoded here")
	errEmptyPicture = errors.New("the picture has no width or no height")
)

// Renditions is Google's converted copies of what is in the library. Its errors say ErrUnreadable
// for a rendition that does not exist and ErrNotNow when asking is pointless for the time being.
type Renditions interface {
	Rendition(ctx context.Context, baseURL string, edge int, w io.Writer) (int64, error)
}

type Opener struct {
	renditions Renditions
}

func NewOpener(renditions Renditions) *Opener {
	return &Opener{renditions: renditions}
}

// oneLargePictureAtATime is shared by every opener, whatever asks for the picture.
var oneLargePictureAtATime = make(chan struct{}, 1)

// Open returns the item upright, its longest side at most Edge. A file that cannot be read — a
// mount that is not there — is an ordinary error and is not looked for at Google instead.
func (o *Opener) Open(ctx context.Context, item store.MediaItem) (image.Image, error) {
	picture, err := openFile(ctx, item.LocalPath)
	if errors.Is(err, errNotDecodable) {
		return o.openRendition(ctx, item.ThumbnailURL)
	}
	if err != nil {
		return nil, err
	}
	return picture, nil
}

// faultRecorder tells a file that could not be read from one whose contents do not decode: a
// decoder reports both as its own failure.
type faultRecorder struct {
	file  *os.File
	fault error
}

func (r *faultRecorder) Read(into []byte) (int, error) {
	n, err := r.file.Read(into)
	if err != nil && !errors.Is(err, io.EOF) {
		r.fault = err
	}
	return n, err
}

func (r *faultRecorder) Seek(offset int64, whence int) (int64, error) {
	return r.file.Seek(offset, whence)
}

func openFile(ctx context.Context, path string) (*image.RGBA, error) {
	if path == "" {
		return nil, errNotDecodable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening the file: %w", err)
	}
	defer file.Close()

	reader := &faultRecorder{file: file}
	picture, err := decodeUpright(ctx, reader)
	if reader.fault != nil {
		return nil, fmt.Errorf("reading the file: %w", reader.fault)
	}
	return picture, err
}

type format struct {
	signature string
	config    func(io.Reader) (image.Config, error)
	decode    func(io.Reader) (image.Image, error)
}

var decodedHere = []format{
	{"\xff\xd8", jpeg.DecodeConfig, jpeg.Decode},
	{"\x89PNG\r\n\x1a\n", png.DecodeConfig, png.Decode},
	{"GIF8", gif.DecodeConfig, gif.Decode},
}

func formatOf(r io.ReadSeeker) (format, error) {
	var head [8]byte
	n, err := io.ReadFull(r, head[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return format{}, errNotDecodable
	}
	for _, candidate := range decodedHere {
		if bytes.HasPrefix(head[:n], []byte(candidate.signature)) {
			return candidate, nil
		}
	}
	return format{}, errNotDecodable
}

func rewound(r io.ReadSeeker) (*bufio.Reader, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return bufio.NewReader(r), nil
}

// costInPixels is what decoding a picture takes, counted in pixels of eight bits a channel: one of
// sixteen takes twice the memory. A GIF may say that it has no width or no height, and such a
// picture cannot be shrunk.
func costInPixels(config image.Config) (int64, error) {
	if config.Width <= 0 || config.Height <= 0 {
		return 0, errEmptyPicture
	}
	pixels := int64(config.Width) * int64(config.Height)
	switch config.ColorModel {
	case color.RGBA64Model, color.NRGBA64Model, color.Gray16Model:
		return 2 * pixels, nil
	default:
		return pixels, nil
	}
}

func decodeUpright(ctx context.Context, file io.ReadSeeker) (*image.RGBA, error) {
	kind, err := formatOf(file)
	if err != nil {
		return nil, err
	}
	start, err := rewound(file)
	if err != nil {
		return nil, err
	}
	config, err := kind.config(start)
	if err != nil {
		return nil, errNotDecodable
	}

	pixels, err := costInPixels(config)
	if err != nil || pixels > refusedPixels {
		return nil, errNotDecodable
	}
	if pixels > largePixels {
		select {
		case oneLargePictureAtATime <- struct{}{}:
			defer func() { <-oneLargePictureAtATime }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	orientation, err := geo.Orientation(file)
	if err != nil {
		return nil, err
	}
	if start, err = rewound(file); err != nil {
		return nil, err
	}
	decoded, err := kind.decode(start)
	if err != nil || decoded.Bounds().Empty() {
		return nil, errNotDecodable
	}
	return upright(fit(decoded, Edge), orientation), nil
}

// openRendition applies no orientation: Google's rendition arrives the right way up.
func (o *Opener) openRendition(ctx context.Context, baseURL string) (image.Image, error) {
	if baseURL == "" {
		return nil, ErrUnreadable
	}
	if o.renditions == nil {
		return nil, ErrNotNow
	}
	ctx, cancel := context.WithTimeout(ctx, renditionTimeout)
	defer cancel()
	var answer bytes.Buffer
	if _, err := o.renditions.Rendition(ctx, baseURL, Edge, &answer); err != nil {
		return nil, err
	}

	config, _, err := image.DecodeConfig(bytes.NewReader(answer.Bytes()))
	if err != nil {
		return nil, fmt.Errorf("google's rendition is not a picture: %w", err)
	}
	pixels, err := costInPixels(config)
	if err != nil {
		return nil, fmt.Errorf("google's rendition cannot be used: %w", err)
	}
	if pixels > refusedPixels {
		return nil, errors.New("google's rendition is far larger than the one asked for")
	}
	decoded, _, err := image.Decode(&answer)
	if err != nil {
		return nil, fmt.Errorf("google's rendition is not a picture: %w", err)
	}
	if decoded.Bounds().Empty() {
		return nil, fmt.Errorf("google's rendition cannot be used: %w", errEmptyPicture)
	}
	return fit(decoded, Edge), nil
}
