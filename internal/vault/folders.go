package vault

import (
	"strings"
)

const maxAlbumNameRunes = 200

func stripASCIIControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func truncateAlbumName(s string) string {
	cleaned := strings.TrimSpace(stripASCIIControl(s))
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) > maxAlbumNameRunes {
		return strings.TrimSpace(string(runes[:maxAlbumNameRunes]))
	}
	return cleaned
}

func hasWindowsDrivePrefix(s string) bool {
	if len(s) < 2 || s[1] != ':' {
		return false
	}
	c := s[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// AlbumNameForRelPath turns a relative directory path such as "Trip/Day 1/photo.jpg"
// into a vault album name like "Trip / Day 1". Bare filenames, absolute paths,
// Windows drive prefixes, and traversal paths return "".
func AlbumNameForRelPath(relPath string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(stripASCIIControl(relPath), `\`, "/"))
	if cleaned == "" || strings.HasPrefix(cleaned, "/") || hasWindowsDrivePrefix(cleaned) {
		return ""
	}
	parts := strings.Split(cleaned, "/")
	if len(parts) < 2 {
		return ""
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == ".." {
			return ""
		}
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	if last == "" || last == "." || last == ".." {
		return ""
	}
	var dirs []string
	for _, part := range parts[:len(parts)-1] {
		seg := strings.TrimSpace(part)
		if seg == "" || seg == "." {
			continue
		}
		dirs = append(dirs, seg)
	}
	if len(dirs) == 0 {
		return ""
	}
	return truncateAlbumName(strings.Join(dirs, " / "))
}

// IsOSJunkFile reports whether name refers to an OS metadata file that should
// be skipped during directory uploads.
func IsOSJunkFile(name string) bool {
	norm := strings.ReplaceAll(name, `\`, "/")
	base := norm
	if idx := strings.LastIndex(norm, "/"); idx >= 0 {
		base = norm[idx+1:]
	}
	if strings.HasPrefix(base, "._") {
		return true
	}
	switch strings.ToLower(base) {
	case ".ds_store", "thumbs.db", "desktop.ini":
		return true
	default:
		return false
	}
}

// IsOSJunkDir reports whether name is an OS metadata directory such as __MACOSX.
func IsOSJunkDir(name string) bool {
	return strings.EqualFold(name, "__MACOSX")
}

// IsOSJunkPath reports whether relPath is an OS junk file or lives under an OS
// junk directory.
func IsOSJunkPath(relPath string) bool {
	norm := strings.ReplaceAll(relPath, `\`, "/")
	parts := strings.Split(norm, "/")
	if len(parts) == 0 {
		return false
	}
	if IsOSJunkFile(parts[len(parts)-1]) {
		return true
	}
	for _, dir := range parts[:len(parts)-1] {
		if IsOSJunkDir(dir) {
			return true
		}
	}
	return false
}
