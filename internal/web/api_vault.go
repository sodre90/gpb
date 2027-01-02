package web

import (
	"archive/zip"
	"database/sql"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"gpb/internal/engine"
	"gpb/internal/vault"
)

type apiVaultItem struct {
	ID             string   `json:"id"`
	Filename       string   `json:"filename"`
	MIME           string   `json:"mime"`
	Kind           string   `json:"kind"`
	Size           uint64   `json:"size"`
	CapturedAt     string   `json:"captured_at,omitempty"`
	AddedAt        string   `json:"added_at"`
	Notes          string   `json:"notes,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	AlbumIDs       []string `json:"album_ids,omitempty"`
	HasThumb       bool     `json:"has_thumb"`
	SourceMediaKey string   `json:"source_media_key,omitempty"`
	ThumbURL       string   `json:"thumb_url,omitempty"`
	FileURL        string   `json:"file_url"`
	DownloadURL    string   `json:"download_url"`
	Favourite      bool     `json:"favourite"`
}

type apiVaultAlbum struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
	ItemCount int    `json:"item_count"`
	CoverURL  string `json:"cover_url,omitempty"`
}

func apiVaultItemFor(e vault.Entry) apiVaultItem {
	id := url.PathEscape(e.ID)
	out := apiVaultItem{
		ID:             e.ID,
		Filename:       e.Filename,
		MIME:           e.MIME,
		Kind:           e.Kind,
		Size:           e.Size,
		AddedAt:        e.AddedAt.UTC().Format(time.RFC3339),
		Notes:          e.Notes,
		Tags:           e.Tags,
		AlbumIDs:       e.AlbumIDs,
		HasThumb:       e.HasThumb,
		SourceMediaKey: e.SourceMediaKey,
		FileURL:        "/vault/file/" + id,
		DownloadURL:    "/vault/file/" + id + "?download=1",
		Favourite:      e.Favourite,
	}
	if !e.CapturedAt.IsZero() {
		out.CapturedAt = e.CapturedAt.UTC().Format(time.RFC3339)
	}
	if e.HasThumb {
		out.ThumbURL = "/vault/thumb/" + id
	}
	return out
}

func apiVaultAlbumsFor(albums []vault.VaultAlbum, entries []vault.Entry) []apiVaultAlbum {
	counts := make(map[string]int, len(albums))
	covers := make(map[string]string, len(albums))
	coverTime := make(map[string]time.Time, len(albums))
	for _, e := range entries {
		for _, aid := range e.AlbumIDs {
			counts[aid]++
			if e.HasThumb && (covers[aid] == "" || e.AddedAt.After(coverTime[aid])) {
				covers[aid] = "/vault/thumb/" + url.PathEscape(e.ID)
				coverTime[aid] = e.AddedAt
			}
		}
	}
	out := make([]apiVaultAlbum, 0, len(albums))
	for _, a := range albums {
		va := apiVaultAlbum{
			ID:        a.ID,
			Name:      a.Name,
			CreatedAt: a.CreatedAt.UTC().Format(time.RFC3339),
			ItemCount: counts[a.ID],
			CoverURL:  covers[a.ID],
		}
		out = append(out, va)
	}
	return out
}

func (s *Server) requireAPIVaultTransport(w http.ResponseWriter, r *http.Request) bool {
	setVaultNoStoreHeaders(w)
	if s.vaultTransportAllowed(r) {
		return true
	}
	writeAPIError(w, http.StatusForbidden, "vault access requires HTTPS or direct loopback")
	return false
}

func (s *Server) requireAPIVaultSession(w http.ResponseWriter, r *http.Request) (*vault.Session, time.Duration, bool) {
	if !s.requireAPIVaultTransport(w, r) {
		return nil, 0, false
	}
	cfg := s.vaultConfig()
	sess, _, expiresAt, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		writeAPIError(w, http.StatusForbidden, "vault is locked")
		return nil, 0, false
	}
	rem := max(expiresAt.Sub(s.vaultSessions.now()), 0)
	return sess, rem, true
}

func (s *Server) handleAPIVaultStatus(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	cfg := s.vaultConfig()
	transportAllowed := s.vaultTransportAllowedWithConfig(r, cfg)
	v, _, _ := engine.VaultFor(cfg)
	st, err := v.Status()
	if err != nil {
		log.Printf("web: api reading vault status: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "vault status unavailable")
		return
	}
	unlocked, rem := s.vaultSessions.peekRemaining(sessionIDFrom(r))
	idShort := st.VaultID
	if len(idShort) > 12 {
		idShort = idShort[:12]
	}
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"initialized":       st.Initialized,
		"header_missing":    st.HeaderMissing,
		"unlocked":          unlocked,
		"transport_allowed": transportAllowed,
		"vault_id_short":    idShort,
		"blob_count":        st.BlobCount,
		"inbox_count":       st.InboxCount,
		"quarantine_count":  st.QuarantineCount,
		"auto_lock_seconds": int(s.vaultAutoLock(cfg).Seconds()),
		"remaining_seconds": int(rem.Seconds()),
	})
}

func (s *Server) handleAPIVaultInit(w http.ResponseWriter, r *http.Request) {
	if !s.requireAPIVaultTransport(w, r) {
		return
	}
	var req struct {
		Passphrase string `json:"passphrase"`
		Confirm    string `json:"confirm"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	cfg := s.vaultConfig()
	existing, _, guard := engine.VaultFor(cfg)
	if existing.Initialized() {
		writeAPIError(w, http.StatusConflict, "the vault is already initialized")
		return
	}
	if existing.HeaderMissing() || cfg.Vault.PinnedID != "" {
		writeAPIError(w, http.StatusConflict, "vault.json is missing while encrypted vault files or a pinned vault ID already exist")
		return
	}
	if err := s.validateNewVaultPassphrase(req.Passphrase, req.Confirm); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}

	_, sess, recoveryKey, vaultID, err := vault.InitAndUnlock(cfg.VaultDir(), req.Passphrase, vault.WithGuard(guard))
	if err != nil {
		if errors.Is(err, vault.ErrAlreadyInitialized) || errors.Is(err, vault.ErrVaultHeaderMissing) {
			writeAPIError(w, http.StatusConflict, err.Error())
			return
		}
		log.Printf("web: api initializing vault: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not initialize vault")
		return
	}

	freshCfg := s.vaultConfig()
	freshCfg.Vault.PinnedID = vaultID
	if err := freshCfg.Save(); err != nil {
		sess.Lock()
		log.Printf("web: api pinning vault ID: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "vault was created, but pinning its ID failed")
		return
	}
	idleTTL := s.vaultAutoLock(freshCfg)
	s.vaultSessions.put(sessionIDFrom(r), sess, idleTTL, "")
	writeVaultJSON(w, http.StatusCreated, map[string]any{
		"vault_id":          vaultID,
		"recovery_key":      recoveryKey,
		"remaining_seconds": int(idleTTL.Seconds()),
	})
}

func (s *Server) handleAPIVaultUnlock(w http.ResponseWriter, r *http.Request) {
	if !s.requireAPIVaultTransport(w, r) {
		return
	}
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	cfg := s.vaultConfig()
	v, _, guard := engine.VaultFor(cfg)
	if !v.Initialized() {
		writeAPIError(w, http.StatusBadRequest, "the vault has not been created yet")
		return
	}
	wasLockedOut := s.isVaultLockedOut(guard)
	sess, err := v.Unlock(req.Passphrase)
	if err != nil {
		code, msg := s.handleVaultAuthFailure(guard, wasLockedOut, err)
		writeAPIError(w, code, msg)
		return
	}
	idleTTL := s.vaultAutoLock(cfg)
	s.vaultSessions.put(sessionIDFrom(r), sess, idleTTL, "")
	entries, _ := sess.List()
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"unlocked":          true,
		"remaining_seconds": int(idleTTL.Seconds()),
		"item_count":        len(entries),
		"warnings":          sess.Warnings(),
	})
}

func (s *Server) handleAPIVaultLock(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	s.vaultSessions.lock(sessionIDFrom(r))
	writeVaultJSON(w, http.StatusOK, map[string]bool{"locked": true})
}

func (s *Server) handleAPIVaultRecover(w http.ResponseWriter, r *http.Request) {
	if !s.requireAPIVaultTransport(w, r) {
		return
	}
	var req struct {
		RecoveryKey string `json:"recovery_key"`
		Passphrase  string `json:"passphrase"`
		Confirm     string `json:"confirm"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	cfg := s.vaultConfig()
	v, _, guard := engine.VaultFor(cfg)
	if !v.Initialized() {
		writeAPIError(w, http.StatusBadRequest, "the vault has not been created yet")
		return
	}
	wasLockedOut := s.isVaultLockedOut(guard)
	if err := v.ResetPassphraseWithRecoveryChecked(strings.TrimSpace(req.RecoveryKey), req.Passphrase, func(p string) error {
		if err := s.validateNewVaultPassphrase(p, req.Confirm); err != nil {
			return newPassphraseError{err: err}
		}
		return nil
	}); err != nil {
		var passErr newPassphraseError
		if errors.As(err, &passErr) {
			writeAPIError(w, http.StatusBadRequest, passErr.Error())
			return
		}
		code, msg := s.handleVaultAuthFailure(guard, wasLockedOut, err)
		writeAPIError(w, code, msg)
		return
	}
	s.vaultSessions.lockOthers(sessionIDFrom(r))
	sess, err := v.Unlock(req.Passphrase)
	if err != nil {
		log.Printf("web: api unlocking vault after recovery reset: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "passphrase reset, but unlocking failed")
		return
	}
	idleTTL := s.vaultAutoLock(cfg)
	s.vaultSessions.put(sessionIDFrom(r), sess, idleTTL, "")
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"unlocked":          true,
		"remaining_seconds": int(idleTTL.Seconds()),
	})
}

func (s *Server) handleAPIVaultSeal(w http.ResponseWriter, r *http.Request) {
	if !s.requireAPIVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	v, _, _ := engine.VaultFor(cfg)
	if !v.Initialized() {
		writeAPIError(w, http.StatusBadRequest, "the vault has not been created yet")
		return
	}
	var sealed []map[string]any
	count, _, err := s.streamVaultMultipart(r, cfg.VaultDir(), func(src io.Reader, meta vault.BlobMeta, thumb []byte) error {
		item, err := v.Seal(r.Context(), src, meta, thumb)
		if err != nil {
			return err
		}
		sealed = append(sealed, map[string]any{
			"id":        item.ID,
			"filename":  item.Filename,
			"size":      item.Size,
			"has_thumb": item.HasThumb,
		})
		return nil
	})
	if err != nil {
		if errors.Is(err, errInsufficientStorage) {
			writeAPIError(w, http.StatusInsufficientStorage, err.Error())
			return
		}
		log.Printf("web: api sealing upload into vault inbox: %v", err)
		writeAPIError(w, http.StatusBadRequest, "upload failed")
		return
	}
	if count == 0 {
		writeAPIError(w, http.StatusBadRequest, "no files provided")
		return
	}
	writeVaultJSON(w, http.StatusCreated, map[string]any{"sealed": sealed})
}

func (s *Server) handleAPIVaultUpload(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	cfg := s.vaultConfig()
	sid := sessionIDFrom(r)
	idleTTL := s.vaultAutoLock(cfg)
	var sealedIDs []string
	count, _, err := s.streamVaultMultipart(r, cfg.VaultDir(), func(src io.Reader, meta vault.BlobMeta, thumb []byte) error {
		cur, _, _, active := s.vaultSessions.get(sid, idleTTL)
		if !active || cur != sess {
			return vault.ErrLocked
		}
		item, err := sess.Seal(r.Context(), src, meta, thumb)
		if err != nil {
			return err
		}
		sealedIDs = append(sealedIDs, item.ID)
		return nil
	})
	if err != nil {
		if count > 0 && !errors.Is(err, vault.ErrLocked) {
			_, _, _ = sess.SyncInbox()
		}
		if errors.Is(err, vault.ErrLocked) {
			if count == 0 {
				writeAPIError(w, http.StatusConflict, "vault session locked before any files could be uploaded; unlock again and retry")
				return
			}
			writeAPIError(w, http.StatusConflict, "some files were encrypted and sealed into the vault inbox before your session locked; the remaining files were not uploaded")
			return
		}
		if errors.Is(err, errInsufficientStorage) {
			writeAPIError(w, http.StatusInsufficientStorage, err.Error())
			return
		}
		log.Printf("web: api uploading into vault: %v", err)
		writeAPIError(w, http.StatusBadRequest, "upload failed")
		return
	}
	if count == 0 {
		writeAPIError(w, http.StatusBadRequest, "no files provided")
		return
	}
	if _, _, syncErr := sess.SyncInbox(); syncErr != nil {
		if errors.Is(syncErr, vault.ErrLocked) {
			writeAPIError(w, http.StatusConflict, "files were encrypted and sealed into the vault inbox, but your session auto-locked; unlock again to view them")
			return
		}
		log.Printf("web: api syncing vault inbox after upload: %v", syncErr)
		writeAPIError(w, http.StatusInternalServerError, "could not update vault index")
		return
	}
	entries, listErr := sess.List()
	if listErr != nil {
		if errors.Is(listErr, vault.ErrLocked) {
			writeAPIError(w, http.StatusConflict, "file was encrypted and sealed into the vault inbox, but your session auto-locked; unlock again to view it")
			return
		}
		log.Printf("web: api listing vault items after upload: %v", listErr)
		writeAPIError(w, http.StatusInternalServerError, "could not list uploaded vault items")
		return
	}
	byID := make(map[string]vault.Entry, len(entries))
	for _, e := range entries {
		byID[e.ID] = e
	}
	added := make([]apiVaultItem, 0, len(sealedIDs))
	for _, id := range sealedIDs {
		if e, found := byID[id]; found {
			added = append(added, apiVaultItemFor(e))
		}
	}
	writeVaultJSON(w, http.StatusCreated, map[string]any{"items": added})
}

func (s *Server) handleAPIVaultItems(w http.ResponseWriter, r *http.Request) {
	sess, rem, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	if _, _, err := sess.SyncInbox(); err != nil {
		if errors.Is(err, vault.ErrLocked) {
			s.vaultSessions.lock(sessionIDFrom(r))
			writeAPIError(w, http.StatusForbidden, "vault is locked")
			return
		}
		log.Printf("web: api syncing vault inbox: %v", err)
	}
	entries, err := sess.List()
	if err != nil {
		log.Printf("web: api listing vault items: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not list vault items")
		return
	}
	albums, err := sess.ListAlbums()
	if err != nil {
		log.Printf("web: api listing vault albums: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not list vault albums")
		return
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].AddedAt.After(entries[j].AddedAt)
	})

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	kind := normalizeVaultKindFilter(r.URL.Query().Get("kind"))
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	albumID := strings.TrimSpace(r.URL.Query().Get("album_id"))
	favouritesOnly := r.URL.Query().Get("favourites") == onlyFavourites

	filtered := make([]apiVaultItem, 0, len(entries))
	for _, e := range entries {
		if albumID != "" && !containsString(e.AlbumIDs, albumID) {
			continue
		}
		if !matchesVaultFilter(e, q, kind, tag, favouritesOnly) {
			continue
		}
		filtered = append(filtered, apiVaultItemFor(e))
	}
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"items":             filtered,
		"albums":            apiVaultAlbumsFor(albums, entries),
		"remaining_seconds": int(rem.Seconds()),
	})
}

func (s *Server) handleAPIVaultItemPatch(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	var req struct {
		Notes     *string   `json:"notes"`
		Tags      *[]string `json:"tags"`
		AlbumIDs  *[]string `json:"album_ids"`
		Favourite *bool     `json:"favourite"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	id := r.PathValue("id")
	if err := sess.UpdateMeta(id, func(e *vault.Entry) {
		if req.Notes != nil {
			e.Notes = strings.TrimSpace(*req.Notes)
		}
		if req.Tags != nil {
			e.Tags = cleanStringList(*req.Tags)
		}
		if req.AlbumIDs != nil {
			e.AlbumIDs = *req.AlbumIDs
		}
		if req.Favourite != nil {
			e.Favourite = *req.Favourite
		}
	}); err != nil {
		if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
			writeAPIError(w, http.StatusNotFound, "vault item not found")
			return
		}
		log.Printf("web: api updating vault item %s: %v", id, err)
		writeAPIError(w, http.StatusInternalServerError, "could not update vault item")
		return
	}
	updated, err := sess.Get(id)
	if err != nil {
		log.Printf("web: api reading vault item %s: %v", id, err)
		writeAPIError(w, http.StatusInternalServerError, "could not read vault item")
		return
	}
	writeVaultJSON(w, http.StatusOK, apiVaultItemFor(updated))
}

func (s *Server) handleAPIVaultItemDelete(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	unexclude := r.URL.Query().Get("unexclude") == "1"
	var entry vault.Entry
	if unexclude {
		var err error
		entry, err = sess.Get(id)
		if err != nil {
			if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
				writeAPIError(w, http.StatusNotFound, "vault item not found")
				return
			}
			log.Printf("web: api reading vault item %s before delete: %v", id, err)
			writeAPIError(w, http.StatusInternalServerError, "could not read vault item")
			return
		}
	}
	if err := sess.Delete(id); err != nil {
		if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
			writeAPIError(w, http.StatusNotFound, "vault item not found")
			return
		}
		log.Printf("web: api deleting vault item %s: %v", id, err)
		writeAPIError(w, http.StatusInternalServerError, "could not delete vault item")
		return
	}
	if unexclude && (entry.SourceMediaKey != "" || entry.SHA256 != "") {
		_, exclusions, _ := engine.VaultFor(s.vaultConfig())
		if err := exclusions.Remove(entry.SourceMediaKey, entry.SHA256); err != nil {
			log.Printf("web: api removing sync exclusion after deleting vault item %s: %v", id, err)
			writeVaultJSON(w, http.StatusOK, map[string]any{"ok": true, "unexclude_error": "failed to remove sync exclusion"})
			return
		}
	}
	writeVaultJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAPIVaultAlbumsList(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	albums, err := sess.ListAlbums()
	if err != nil {
		log.Printf("web: api listing vault albums: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not list vault albums")
		return
	}
	entries, err := sess.List()
	if err != nil {
		log.Printf("web: api listing vault items for albums: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not list vault items")
		return
	}
	writeVaultJSON(w, http.StatusOK, map[string]any{"albums": apiVaultAlbumsFor(albums, entries)})
}

func (s *Server) handleAPIVaultAlbumCreate(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	created, err := sess.CreateAlbum(req.Name)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeVaultJSON(w, http.StatusCreated, apiVaultAlbum{
		ID:        created.ID,
		Name:      created.Name,
		CreatedAt: created.CreatedAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleAPIVaultAlbumPatch(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	renamed, err := sess.RenameAlbum(r.PathValue("id"), req.Name)
	if err != nil {
		if errors.Is(err, vault.ErrAlbumNotFound) {
			writeAPIError(w, http.StatusNotFound, "vault album not found")
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	entries, _ := sess.List()
	list := apiVaultAlbumsFor([]vault.VaultAlbum{renamed}, entries)
	writeVaultJSON(w, http.StatusOK, list[0])
}

func (s *Server) handleAPIVaultAlbumDelete(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	if err := sess.DeleteAlbum(r.PathValue("id")); err != nil {
		if errors.Is(err, vault.ErrAlbumNotFound) {
			writeAPIError(w, http.StatusNotFound, "vault album not found")
			return
		}
		log.Printf("web: api deleting vault album: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not delete vault album")
		return
	}
	writeVaultJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAPIVaultAlbumAddItems(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	var req struct {
		ItemIDs []string `json:"item_ids"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	if err := sess.AddItemsToAlbum(r.PathValue("id"), req.ItemIDs); err != nil {
		if errors.Is(err, vault.ErrAlbumNotFound) {
			writeAPIError(w, http.StatusNotFound, "vault album not found")
			return
		}
		log.Printf("web: api adding items to vault album: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not add items to vault album")
		return
	}
	writeVaultJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAPIVaultAlbumRemoveItem(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireAPIVaultSession(w, r)
	if !ok {
		return
	}
	if err := sess.RemoveItemFromAlbum(r.PathValue("id"), r.PathValue("item_id")); err != nil {
		if errors.Is(err, vault.ErrAlbumNotFound) || errors.Is(err, vault.ErrItemNotFound) {
			writeAPIError(w, http.StatusNotFound, err.Error())
			return
		}
		log.Printf("web: api removing item from vault album: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not remove item from vault album")
		return
	}
	writeVaultJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleVaultAlbumDownload streams a decrypted ZIP directly from the vault using zip.Store and
// zero temporary files on disk.
func (s *Server) handleVaultAlbumDownload(w http.ResponseWriter, r *http.Request) {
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

	albumID := r.PathValue("id")
	albums, err := sess.ListAlbums()
	if err != nil {
		http.Error(w, "could not read vault albums", http.StatusInternalServerError)
		return
	}
	var target *vault.VaultAlbum
	for i := range albums {
		if albums[i].ID == albumID {
			target = &albums[i]
			break
		}
	}
	if target == nil {
		http.NotFound(w, r)
		return
	}
	entries, err := sess.List()
	if err != nil {
		http.Error(w, "could not read vault items", http.StatusInternalServerError)
		return
	}

	zipName := safeZipFilename(target.Name, "vault-album")
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": zipName})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")

	zw := zip.NewWriter(w)
	seen := make(map[string]int)
	copyFailed := false
	for _, entry := range entries {
		if r.Context().Err() != nil {
			copyFailed = true
			break
		}
		if !containsString(entry.AlbumIDs, albumID) {
			continue
		}
		br, err := sess.OpenBlob(entry.ID)
		if err != nil {
			log.Printf("web: opening vault item %s for album zip: %v", entry.ID, err)
			copyFailed = true
			break
		}
		modTime := entry.CapturedAt
		if modTime.IsZero() {
			modTime = entry.AddedAt
		}
		hdr := &zip.FileHeader{
			Name:     uniqueZipName(seen, sanitizeUploadFilename(entry.Filename)),
			Method:   zip.Store,
			Modified: modTime,
		}
		ew, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = br.Close()
			log.Printf("web: creating zip header for vault item %s: %v", entry.ID, err)
			copyFailed = true
			break
		}
		_, copyErr := io.Copy(ew, br)
		_ = br.Close()
		if copyErr != nil {
			log.Printf("web: streaming vault item %s into album zip: %v", entry.ID, copyErr)
			copyFailed = true
			break
		}
	}
	if !copyFailed {
		_ = zw.Close()
	}
}

func (s *Server) handleAPIVaultFromLibrary(w http.ResponseWriter, r *http.Request) {
	if !s.requireAPIVaultTransport(w, r) {
		return
	}
	var req fromLibraryRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	s.executeVaultFromLibrary(w, r, req, true)
}

func (s *Server) executeVaultFromLibrary(w http.ResponseWriter, r *http.Request, req fromLibraryRequest, wantsJSON bool) {
	replyErr := func(code int, msg string) {
		if wantsJSON {
			writeVaultJSON(w, code, fromLibraryResponse{OK: false, Error: msg})
			return
		}
		http.Error(w, msg, code)
	}
	req.MediaKey = strings.TrimSpace(req.MediaKey)
	req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
	if req.MediaKey == "" {
		replyErr(http.StatusBadRequest, "Missing media_key.")
		return
	}
	if req.Mode != "copy" && req.Mode != "move" {
		replyErr(http.StatusBadRequest, `Mode must be "copy" or "move".`)
		return
	}
	cfg := s.vaultConfig()
	v, exclusions, _ := engine.VaultFor(cfg)
	if !v.Initialized() {
		replyErr(http.StatusConflict, "The vault has not been created yet. Open /vault to initialize it first.")
		return
	}
	removePlaintext := req.Mode == "move"
	if removePlaintext {
		if activity := s.runs.Activity(); activity != "" {
			replyErr(http.StatusConflict, "A "+activity+" run is in progress. Wait for it to finish before moving a photo into the vault.")
			return
		}
		release, err := engine.LockRun(cfg)
		if err != nil {
			replyErr(http.StatusConflict, "Another gpb run is active right now. Wait for it to finish before moving a photo into the vault.")
			return
		}
		defer release()
	}

	var albumIDs []string
	if aid := strings.TrimSpace(req.AlbumID); aid != "" {
		albumIDs = []string{aid}
	}
	sess, _, _, _ := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	result, err := engine.MoveLibraryItem(r.Context(), engine.MoveOptions{
		Store:           s.store,
		Vault:           v,
		Session:         sess,
		Exclusions:      exclusions,
		Thumbs:          s.thumbs,
		PoolDir:         cfg.PoolDir(),
		TempDir:         engine.TempDir(cfg),
		PhotosDir:       cfg.PhotosDir,
		MediaKey:        req.MediaKey,
		RemovePlaintext: removePlaintext,
		Notes:           strings.TrimSpace(req.Notes),
		Tags:            parseVaultTags(req.Tags),
		AlbumIDs:        albumIDs,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			replyErr(http.StatusNotFound, "That library item was not found.")
			return
		}
		log.Printf("web: moving library item into vault: %v", err)
		replyErr(http.StatusInternalServerError, "could not move library item into vault")
		return
	}
	notice := "Copied into the vault. The plaintext copy remains in your backup library."
	if removePlaintext {
		notice = "Moved into the vault and removed the local plaintext copy. The unencrypted original remains in Google Photos until you delete it there and empty Google's bin."
	}
	if wantsJSON {
		writeVaultJSON(w, http.StatusOK, fromLibraryResponse{
			OK:          true,
			ItemID:      result.ItemID,
			Mode:        req.Mode,
			RemovedKeys: result.RemovedKeys,
			Notice:      notice,
		})
		return
	}
	dest := safeNext(req.ReturnTo)
	if dest == "/" {
		dest = "/photos"
	}
	sep := "?"
	if strings.Contains(dest, "?") {
		sep = "&"
	}
	http.Redirect(w, r, dest+sep+"notice="+url.QueryEscape(notice), http.StatusSeeOther)
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func cleanStringList(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	var out []string
	for _, item := range raw {
		t := strings.TrimSpace(item)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
	}
	return out
}
