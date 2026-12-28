package web

import (
	"errors"
	"log"
	"mime"
	"net/http"

	"gpb/internal/vault"
)

// vaultInlineMIMEAllowlist is deliberately strict: active document formats such as SVG, HTML,
// XHTML, XML, and JavaScript are never served inline from the vault origin.
var vaultInlineMIMEAllowlist = map[string]bool{
	"image/jpeg":      true,
	"image/png":       true,
	"image/webp":      true,
	"image/gif":       true,
	"image/avif":      true,
	"video/mp4":       true,
	"video/webm":      true,
	"video/quicktime": true,
	"audio/mpeg":      true,
	"audio/mp4":       true,
	"audio/ogg":       true,
	"audio/wav":       true,
	"audio/webm":      true,
}

func setVaultNoStoreHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func (s *Server) handleVaultThumb(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	cfg := s.vaultConfig()
	if !s.vaultTransportAllowedWithConfig(r, cfg) {
		http.Error(w, "vault access requires HTTPS or direct loopback", http.StatusForbidden)
		return
	}

	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		http.Error(w, "vault is locked", http.StatusForbidden)
		return
	}

	id := r.PathValue("id")
	thumb, err := sess.ReadThumbnail(id)
	if err != nil {
		if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, vault.ErrLocked) {
			http.Error(w, "vault is locked", http.StatusForbidden)
			return
		}
		log.Printf("web: reading vault thumbnail %s: %v", id, err)
		http.Error(w, "thumbnail unavailable", http.StatusInternalServerError)
		return
	}
	defer clear(thumb)
	if len(thumb) == 0 {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	_, _ = w.Write(thumb)
}

func (s *Server) handleVaultFile(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	cfg := s.vaultConfig()
	if !s.vaultTransportAllowedWithConfig(r, cfg) {
		http.Error(w, "vault access requires HTTPS or direct loopback", http.StatusForbidden)
		return
	}

	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		http.Error(w, "vault is locked", http.StatusForbidden)
		return
	}

	id := r.PathValue("id")
	entry, err := sess.Get(id)
	if err != nil {
		if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, vault.ErrLocked) {
			http.Error(w, "vault is locked", http.StatusForbidden)
			return
		}
		log.Printf("web: reading vault entry %s: %v", id, err)
		http.Error(w, "file unavailable", http.StatusInternalServerError)
		return
	}

	br, err := sess.OpenBlob(id)
	if err != nil {
		if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, vault.ErrLocked) {
			http.Error(w, "vault is locked", http.StatusForbidden)
			return
		}
		log.Printf("web: opening vault blob %s: %v", id, err)
		http.Error(w, "file unavailable", http.StatusInternalServerError)
		return
	}
	defer br.Close()

	rawMIME := entry.MIME
	if rawMIME == "" && br.Meta() != nil {
		rawMIME = br.Meta().MIME
	}
	mediaType, _, err := mime.ParseMediaType(rawMIME)
	if err != nil {
		mediaType = ""
	}

	forceDownload := r.URL.Query().Get("download") == "1"
	if !forceDownload && vaultInlineMIMEAllowlist[mediaType] {
		w.Header().Set("Content-Type", mediaType)
		w.Header().Set("Content-Disposition", "inline")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'")
	} else {
		safeName := sanitizeUploadFilename(entry.Filename)
		if safeName == "upload" && entry.Filename == "" {
			safeName = id
		}
		disposition := mime.FormatMediaType("attachment", map[string]string{"filename": safeName})
		if disposition == "" {
			disposition = "attachment"
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", disposition)
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	}

	// Pass an empty filename so http.ServeContent never overrides our explicit Content-Type by
	// sniffing or guessing from the extension, while keeping O(1) Range support for video seeking.
	// Never emit a plaintext SHA-256 as ETag.
	http.ServeContent(w, r, "", entry.AddedAt, br)
}
