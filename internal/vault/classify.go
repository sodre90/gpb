package vault

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// MaxThumbSourceBytes caps how much of a source image is read into memory when
// generating a vault thumbnail.
const MaxThumbSourceBytes = 64 << 20

const (
	KindPhoto = "photo"
	KindVideo = "video"
	KindFile  = "file"
)

// ClassifyMedia determines a canonical MIME type and high-level kind
// ("photo", "video", or "file") from filename extension and an optional
// leading byte sniff buffer.
func ClassifyMedia(filename string, sniff []byte) (mimeType string, kind string) {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".jpg", ".jpeg":
		mimeType = "image/jpeg"
	case ".png":
		mimeType = "image/png"
	case ".gif":
		mimeType = "image/gif"
	case ".webp":
		mimeType = "image/webp"
	case ".heic":
		mimeType = "image/heic"
	case ".heif":
		mimeType = "image/heif"
	case ".avif":
		mimeType = "image/avif"
	case ".bmp":
		mimeType = "image/bmp"
	case ".tif", ".tiff":
		mimeType = "image/tiff"
	case ".dng":
		mimeType = "image/x-adobe-dng"
	case ".raw":
		mimeType = "image/x-raw"
	case ".cr2":
		mimeType = "image/x-canon-cr2"
	case ".nef":
		mimeType = "image/x-nikon-nef"
	case ".arw":
		mimeType = "image/x-sony-arw"
	case ".mp4", ".m4v":
		mimeType = "video/mp4"
	case ".mov":
		mimeType = "video/quicktime"
	case ".webm":
		mimeType = "video/webm"
	case ".mkv":
		mimeType = "video/x-matroska"
	case ".avi":
		mimeType = "video/x-msvideo"
	case ".3gp":
		mimeType = "video/3gpp"
	case ".wmv":
		mimeType = "video/x-ms-wmv"
	default:
		if ext != "" {
			mimeType = mime.TypeByExtension(ext)
		}
	}

	if mimeType != "" {
		if mediaType, _, err := mime.ParseMediaType(mimeType); err == nil {
			mimeType = mediaType
		}
	}

	if (mimeType == "" || mimeType == "application/octet-stream") && len(sniff) > 0 {
		detected := http.DetectContentType(sniff)
		if mediaType, _, err := mime.ParseMediaType(detected); err == nil {
			detected = mediaType
		}
		if detected != "" {
			mimeType = detected
		}
	}

	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	switch {
	case strings.HasPrefix(mimeType, "image/"):
		kind = KindPhoto
	case strings.HasPrefix(mimeType, "video/"):
		kind = KindVideo
	default:
		kind = KindFile
	}
	return mimeType, kind
}

// GenerateThumbIfImage reads at most MaxThumbSourceBytes from r when kind is
// "photo" and generates an in-memory JPEG thumbnail. Oversized inputs,
// unsupported image formats, and images exceeding safe pixel bounds return
// (nil, nil) rather than failing the caller.
func GenerateThumbIfImage(r io.Reader, kind string) ([]byte, error) {
	if kind != KindPhoto || r == nil {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxThumbSourceBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxThumbSourceBytes {
		return nil, nil
	}
	thumb, err := GenerateThumbnailBytes(data)
	if err != nil {
		if errors.Is(err, ErrUnsupportedImage) || errors.Is(err, ErrImageTooLarge) {
			return nil, nil
		}
		return nil, err
	}
	return thumb, nil
}

// GenerateThumbIfImageFile generates an in-memory JPEG thumbnail for a local
// file when kind is "photo" and the file fits within MaxThumbSourceBytes.
func GenerateThumbIfImageFile(path, kind string) ([]byte, error) {
	if kind != KindPhoto {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > MaxThumbSourceBytes {
		return nil, nil
	}
	return GenerateThumbIfImage(f, kind)
}
