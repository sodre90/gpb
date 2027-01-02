package web

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gpb/internal/auth"
	"gpb/internal/engine"
	"gpb/internal/store"
	"gpb/internal/syncer"
	"gpb/internal/version"
)

const (
	defaultAPILimit = 60
	maxAPILimit     = 200
)

type apiItem struct {
	MediaKey   string `json:"media_key"`
	Filename   string `json:"filename"`
	CapturedAt string `json:"captured_at,omitempty"`
	SizeBytes  int64  `json:"size_bytes"`
	IsVideo    bool   `json:"is_video"`
	State      string `json:"state"`
	IsLocal    bool   `json:"is_local"`
	ThumbURL   string `json:"thumb_url"`
	ImageURL   string `json:"image_url,omitempty"`
	Favourite  bool   `json:"favourite"`
}

type apiAlbum struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Kind         string `json:"kind"`
	SyncMode     string `json:"sync_mode"`
	ItemCount    int    `json:"item_count"`
	DoneCount    int    `json:"done_count"`
	PendingCount int    `json:"pending_count"`
	Favourite    bool   `json:"favourite"`
	HasCover     bool   `json:"has_cover"`
	CoverURL     string `json:"cover_url,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	IsLocal      bool   `json:"is_local"`
}

func apiItemFor(item store.MediaItem) apiItem {
	out := apiItem{
		MediaKey:  item.MediaKey,
		Filename:  item.Filename,
		SizeBytes: item.SizeBytes,
		IsVideo:   item.IsVideo,
		State:     string(item.State),
		IsLocal:   store.IsLocalKey(item.MediaKey),
		ThumbURL:  "/thumb/" + url.PathEscape(item.MediaKey),
		Favourite: item.Favourite,
	}
	if !item.CapturedAt.IsZero() {
		out.CapturedAt = item.CapturedAt.UTC().Format(time.RFC3339)
	}
	if item.LocalPath != "" {
		out.ImageURL = "/image/" + url.PathEscape(item.MediaKey)
	}
	return out
}

func apiAlbumFor(album store.Album, stats store.AlbumStats) apiAlbum {
	isLocal := album.Kind == store.AlbumLocal
	hasCover := album.CoverURL != "" || (isLocal && stats.Done > 0)
	out := apiAlbum{
		ID:           album.ID,
		Title:        displayTitle(album.Title, album.Kind, album.OwnerName, album.OwnerIsAccount),
		Kind:         string(album.Kind),
		SyncMode:     string(album.SyncMode),
		ItemCount:    album.ItemCount,
		DoneCount:    stats.Done,
		PendingCount: stats.Pending,
		Favourite:    album.Favourite,
		HasCover:     hasCover,
		IsLocal:      isLocal,
	}
	if hasCover {
		out.CoverURL = "/album/" + url.PathEscape(album.ID) + "/cover"
	}
	if isLocal && stats.Known > out.ItemCount {
		out.ItemCount = stats.Known
	}
	if !album.CreatedAt.IsZero() {
		out.CreatedAt = album.CreatedAt.UTC().Format(time.RFC3339)
	}
	return out
}

func parseAPIPagination(r *http.Request) (offset, limit int) {
	offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = defaultAPILimit
	}
	if limit > maxAPILimit {
		limit = maxAPILimit
	}
	return offset, limit
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(dst)
}

func writeAPIError(w http.ResponseWriter, code int, msg string) {
	writeVaultJSON(w, code, map[string]string{"error": msg})
}

var errInsufficientStorage = errors.New("not enough free disk space for this upload")

func (s *Server) checkUploadSpace(targetDir string) error {
	minFree := s.cfg.Limits.MinFreeBytes
	if minFree <= 0 || s.freeBytes == nil {
		return nil
	}
	free, err := s.freeBytes(targetDir)
	if err != nil {
		return nil
	}
	if free < uint64(minFree) {
		return errInsufficientStorage
	}
	return nil
}

func (s *Server) handleAPILogin(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	if code, problem, ok := s.checkPassword(r, req.Password); !ok {
		writeAPIError(w, code, problem)
		return
	}
	id, err := s.sessions.create()
	if err != nil {
		log.Printf("web: api creating session: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not start a session")
		return
	}
	ttl := s.cfg.Web.SessionIdleTTL.Duration
	s.setSessionCookie(w, id, ttl)
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"token":              id,
		"expires_in_seconds": int(ttl.Seconds()),
		"version":            version.Current,
	})
}

func (s *Server) handleAPILogout(w http.ResponseWriter, r *http.Request) {
	id := sessionIDFrom(r)
	if s.reauth.OwnedBy(id) {
		s.reauth.Stop("the session that started it logged out")
	}
	s.vaultSessions.lock(id)
	s.sessions.destroy(id)
	s.clearSessionCookie(w)
	writeVaultJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAPIStatus(w http.ResponseWriter, r *http.Request) {
	set, err := s.store.BackupSet()
	if err != nil {
		log.Printf("web: api status backup set: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "status unavailable")
		return
	}
	separate, _ := s.runs.SeparateCopies()
	authStatus := s.auth.Status()
	activity := s.runs.Activity()

	var freeBytes uint64
	if fb, err := s.freeBytes(s.cfg.PhotosDir); err == nil {
		freeBytes = fb
	}

	var lastSuccess string
	if !authStatus.LastSuccess.IsZero() {
		lastSuccess = authStatus.LastSuccess.UTC().Format(time.RFC3339)
	}

	var lastRun map[string]any
	if runs, err := s.store.RecentRuns(1); err == nil && len(runs) > 0 {
		run := runs[0]
		lr := map[string]any{
			"id":         run.ID,
			"outcome":    string(run.Outcome),
			"listed":     run.Listed,
			"downloaded": run.Downloaded,
			"failed":     run.Failed,
			"bytes":      run.Bytes,
			"started_at": run.StartedAt.UTC().Format(time.RFC3339),
			"error":      run.Error,
		}
		if !run.FinishedAt.IsZero() {
			lr["finished_at"] = run.FinishedAt.UTC().Format(time.RFC3339)
		}
		lastRun = lr
	}

	percent := 0.0
	if set.Known > 0 {
		percent = float64(set.Done) * 100 / float64(set.Known)
	}

	cfg := s.vaultConfig()
	v, _, _ := engine.VaultFor(cfg)
	st, err := v.Status()
	unlocked, rem := s.vaultSessions.peekRemaining(sessionIDFrom(r))
	vaultInfo := map[string]any{
		"initialized":       st.Initialized,
		"header_missing":    st.HeaderMissing,
		"unlocked":          unlocked,
		"transport_allowed": s.vaultTransportAllowedWithConfig(r, cfg),
		"blob_count":        st.BlobCount,
		"inbox_count":       st.InboxCount,
		"remaining_seconds": int(rem.Seconds()),
	}
	if err != nil {
		log.Printf("web: api status vault status: %v", err)
		vaultInfo["initialized"] = false
		vaultInfo["error"] = "vault status unavailable"
	}

	videoCooldown := map[string]any{"active": false}
	if cooldown, err := s.store.VideoCooldown(); err != nil {
		log.Printf("web: api status video cooldown: %v", err)
	} else if cooldown.Active(time.Now()) {
		videoCooldown["active"] = true
		videoCooldown["until"] = cooldown.Until.UTC().Format(time.RFC3339)
		videoCooldown["reason"] = cooldown.Reason
	}

	writeVaultJSON(w, http.StatusOK, map[string]any{
		"version": version.Current,
		"google_session": map[string]any{
			"state":        string(authStatus.State),
			"healthy":      authStatus.State == auth.StateOK,
			"last_success": lastSuccess,
		},
		"backup": map[string]any{
			"known":      set.Known,
			"done":       set.Done,
			"pending":    set.Pending,
			"failed":     set.Failed,
			"bytes":      set.Bytes + separate.Held,
			"free_bytes": freeBytes,
			"percent":    percent,
			"running":    activity != "",
			"activity":   activity,
		},
		"review_waiting": s.waitingForReview(),
		"last_run":       lastRun,
		"vault":          vaultInfo,
		"recognition": map[string]bool{
			"search": s.recognition.SearchEnabled(),
			"faces":  s.peopleOffered(),
		},
		"video_cooldown": videoCooldown,
	})
}

func (s *Server) handleAPIResumeVideos(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ClearVideoCooldown(); err != nil {
		log.Printf("web: api clearing the video cooldown: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not clear the video cooldown")
		return
	}
	writeVaultJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAPISync(w http.ResponseWriter, r *http.Request) {
	switch err := s.runs.StartSync("mobile app"); {
	case err == nil:
		writeVaultJSON(w, http.StatusAccepted, map[string]any{"started": true})
	case errors.Is(err, syncer.ErrRunInProgress), errors.Is(err, auth.ErrProfileBusy):
		writeAPIError(w, http.StatusConflict, "a sync run is already in progress")
	default:
		log.Printf("web: api starting sync: %v", err)
		writeAPIError(w, http.StatusBadGateway, "could not start sync")
	}
}

func (s *Server) handleAPIPhotos(w http.ResponseWriter, r *http.Request) {
	offset, limit := parseAPIPagination(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	var where store.Where
	if q != "" {
		if s.places != nil {
			search, placeWhere := s.searchFor(r.Context(), q)
			if search.Found() {
				where = placeWhere
			} else {
				where = store.Where{Filename: q}
			}
		} else {
			where = store.Where{Filename: q}
		}
	}
	where.Kind = mediaKind(r)
	person, err := s.personAsked(r)
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	if person != nil {
		where.Person = person.ID
	}

	total, err := s.store.EveryItemCount(where)
	if err != nil {
		log.Printf("web: api counting photos: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not count photos")
		return
	}
	items, err := s.store.EveryItemPage(where, offset, limit)
	if err != nil {
		log.Printf("web: api listing photos: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not list photos")
		return
	}
	out := make([]apiItem, 0, len(items))
	for _, item := range items {
		out = append(out, apiItemFor(item))
	}
	nextOffset := offset + len(out)
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"items":       out,
		"total":       total,
		"has_more":    nextOffset < total,
		"next_offset": nextOffset,
	})
}

func (s *Server) handleAPIAlbumsList(w http.ResponseWriter, r *http.Request) {
	kindFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	if kindFilter == "" {
		kindFilter = "all"
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))

	albums, err := s.store.Albums()
	if err != nil {
		log.Printf("web: api listing albums: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not list albums")
		return
	}
	stats, err := s.store.AlbumStatsByID()
	if err != nil {
		log.Printf("web: api album stats: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not read album stats")
		return
	}

	out := make([]apiAlbum, 0, len(albums))
	for _, album := range albums {
		if album.Kind == store.AlbumLibrary {
			continue
		}
		switch kindFilter {
		case "local":
			if album.Kind != store.AlbumLocal {
				continue
			}
		case "google":
			if album.Kind == store.AlbumLocal {
				continue
			}
		case "favourites", "favorites":
			if !album.Favourite {
				continue
			}
		case "followed":
			if album.SyncMode == store.SyncNone {
				continue
			}
		}
		a := apiAlbumFor(album, stats[album.ID])
		if q != "" && !strings.Contains(strings.ToLower(a.Title), q) {
			continue
		}
		out = append(out, a)
	}
	writeVaultJSON(w, http.StatusOK, map[string]any{"albums": out})
}

func (s *Server) handleAPIAlbumCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title string `json:"title"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	album, err := s.store.CreateLocalAlbum(req.Title, time.Now().UTC())
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.relinkAlbums()
	writeVaultJSON(w, http.StatusCreated, apiAlbumFor(album, store.AlbumStats{}))
}

func (s *Server) handleAPIAlbumPatch(w http.ResponseWriter, r *http.Request) {
	albumID := r.PathValue("id")
	album, err := s.store.Album(albumID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "album not found")
		return
	}

	var req struct {
		Title     *string `json:"title"`
		Favourite *bool   `json:"favourite"`
		SyncMode  *string `json:"sync_mode"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}

	if req.Title != nil {
		if album.Kind != store.AlbumLocal {
			writeAPIError(w, http.StatusBadRequest, "only local albums can be renamed")
			return
		}
		if err := s.store.RenameLocalAlbum(albumID, *req.Title); err != nil {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.relinkAlbums()
	}
	if req.Favourite != nil {
		if err := s.store.SetAlbumFavourite(albumID, *req.Favourite); err != nil {
			log.Printf("web: api setting album favourite: %v", err)
			writeAPIError(w, http.StatusInternalServerError, "could not update album")
			return
		}
	}
	if req.SyncMode != nil {
		if album.Kind == store.AlbumLocal {
			writeAPIError(w, http.StatusBadRequest, "sync_mode cannot be changed on a local album")
			return
		}
		if err := s.store.SetAlbumSyncMode(albumID, store.SyncMode(*req.SyncMode)); err != nil {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.relinkAlbums()
	}

	updated, err := s.store.Album(albumID)
	if err != nil {
		log.Printf("web: api reading updated album: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not read album")
		return
	}
	stats, _ := s.store.AlbumStats(albumID)
	writeVaultJSON(w, http.StatusOK, apiAlbumFor(updated, stats))
}

func (s *Server) handleAPIAlbumDelete(w http.ResponseWriter, r *http.Request) {
	albumID := r.PathValue("id")
	album, err := s.store.Album(albumID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "album not found")
		return
	}
	if album.Kind != store.AlbumLocal {
		writeAPIError(w, http.StatusBadRequest, "only local albums can be deleted")
		return
	}
	if err := s.store.DeleteLocalAlbum(albumID); err != nil {
		log.Printf("web: api deleting local album: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not delete album")
		return
	}
	s.relinkAlbums()
	writeVaultJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAPIAlbumItems(w http.ResponseWriter, r *http.Request) {
	albumID := r.PathValue("id")
	album, err := s.store.Album(albumID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "album not found")
		return
	}
	offset, limit := parseAPIPagination(r)
	favouritesOnly := r.URL.Query().Get("favourites") == onlyFavourites
	total, err := s.store.AlbumItemCountFiltered(albumID, favouritesOnly)
	if err != nil {
		log.Printf("web: api counting album items: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not count album items")
		return
	}
	items, err := s.store.AlbumPageFiltered(albumID, favouritesOnly, offset, limit)
	if err != nil {
		log.Printf("web: api listing album items: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not list album items")
		return
	}
	stats, _ := s.store.AlbumStats(albumID)
	out := make([]apiItem, 0, len(items))
	for _, item := range items {
		out = append(out, apiItemFor(item))
	}
	nextOffset := offset + len(out)
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"album":       apiAlbumFor(album, stats),
		"items":       out,
		"total":       total,
		"has_more":    nextOffset < total,
		"next_offset": nextOffset,
	})
}

// handleAPIItemPatch stars or unstars one library item. The request has to name the state it
// wants: a missing field is a malformed request, not an instruction to flip.
func (s *Server) handleAPIItemPatch(w http.ResponseWriter, r *http.Request) {
	mediaKey := r.PathValue("key")
	var req struct {
		Favourite *bool `json:"favourite"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	if req.Favourite == nil {
		writeAPIError(w, http.StatusBadRequest, "favourite is required")
		return
	}
	if _, err := s.store.Item(mediaKey); err != nil {
		writeAPIError(w, http.StatusNotFound, "item not found")
		return
	}
	if err := s.store.SetItemFavourite(mediaKey, *req.Favourite); err != nil {
		log.Printf("web: api setting item favourite %s: %v", mediaKey, err)
		writeAPIError(w, http.StatusInternalServerError, "could not update item")
		return
	}
	updated, err := s.store.Item(mediaKey)
	if err != nil {
		log.Printf("web: api reading updated item %s: %v", mediaKey, err)
		writeAPIError(w, http.StatusInternalServerError, "could not read item")
		return
	}
	writeVaultJSON(w, http.StatusOK, apiItemFor(updated))
}

func (s *Server) streamLocalMultipart(r *http.Request, albumID string) ([]store.MediaItem, error) {
	if err := s.checkUploadSpace(s.cfg.PoolDir()); err != nil {
		return nil, err
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, errors.New("expected a multipart file upload")
	}

	var uploaded []store.MediaItem
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if len(uploaded) > 0 && s.cfg.PhotosDir != "" {
				s.relinkAlbums()
			}
			return uploaded, err
		}
		if part.FileName() == "" {
			_ = part.Close()
			continue
		}
		item, uploadErr := engine.UploadToLocalAlbum(r.Context(), part, engine.LocalUploadOptions{
			Store:     s.store,
			Thumbs:    s.thumbs,
			PoolDir:   s.cfg.PoolDir(),
			TempDir:   engine.TempDir(s.cfg),
			PhotosDir: "",
			AlbumID:   albumID,
			Filename:  sanitizeUploadFilename(part.FileName()),
		})
		_ = part.Close()
		if uploadErr != nil {
			if len(uploaded) > 0 && s.cfg.PhotosDir != "" {
				s.relinkAlbums()
			}
			return uploaded, uploadErr
		}
		uploaded = append(uploaded, item)
	}
	if len(uploaded) > 0 && s.cfg.PhotosDir != "" {
		s.relinkAlbums()
	}
	return uploaded, nil
}

func (s *Server) handleAPIAlbumUpload(w http.ResponseWriter, r *http.Request) {
	albumID := r.PathValue("id")
	album, err := s.store.Album(albumID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "album not found")
		return
	}
	if album.Kind != store.AlbumLocal {
		writeAPIError(w, http.StatusBadRequest, "uploads are only supported for local albums")
		return
	}
	items, err := s.streamLocalMultipart(r, albumID)
	if err != nil {
		if errors.Is(err, errInsufficientStorage) {
			writeAPIError(w, http.StatusInsufficientStorage, err.Error())
			return
		}
		log.Printf("web: api uploading to local album: %v", err)
		writeAPIError(w, http.StatusBadRequest, "upload failed")
		return
	}
	if len(items) == 0 {
		writeAPIError(w, http.StatusBadRequest, "no files provided")
		return
	}
	out := make([]apiItem, 0, len(items))
	for _, item := range items {
		out = append(out, apiItemFor(item))
	}
	writeVaultJSON(w, http.StatusCreated, map[string]any{"items": out})
}

func (s *Server) handleAPIAlbumAddItems(w http.ResponseWriter, r *http.Request) {
	albumID := r.PathValue("id")
	album, err := s.store.Album(albumID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "album not found")
		return
	}
	if album.Kind != store.AlbumLocal {
		writeAPIError(w, http.StatusBadRequest, "only local albums accept adding existing items")
		return
	}
	var req struct {
		MediaKeys []string `json:"media_keys"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	added := 0
	for _, key := range req.MediaKeys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, err := s.store.Item(key); err != nil {
			continue
		}
		if err := s.store.AddItemToLocalAlbum(albumID, key); err != nil {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		added++
	}
	s.relinkAlbums()
	stats, _ := s.store.AlbumStats(albumID)
	updated, _ := s.store.Album(albumID)
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"added": added,
		"album": apiAlbumFor(updated, stats),
	})
}

func (s *Server) handleAPIAlbumRemoveItem(w http.ResponseWriter, r *http.Request) {
	albumID := r.PathValue("id")
	key := r.PathValue("key")
	album, err := s.store.Album(albumID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "album not found")
		return
	}
	if album.Kind != store.AlbumLocal {
		writeAPIError(w, http.StatusBadRequest, "only local albums allow removing items")
		return
	}
	if err := s.store.RemoveItemFromLocalAlbum(albumID, key); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.relinkAlbums()
	writeVaultJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type apiReviewGroup struct {
	AlbumID string    `json:"album_id"`
	Title   string    `json:"title"`
	Items   []apiItem `json:"items"`
}

type apiReviewCopies struct {
	Count     int       `json:"count"`
	Bytes     int64     `json:"bytes"`
	SizeLabel string    `json:"size_label"`
	Items     []apiItem `json:"items"`
}

type apiReviewLinking struct {
	Photos    int    `json:"photos"`
	Separate  int    `json:"separate"`
	Bytes     int64  `json:"bytes"`
	SizeLabel string `json:"size_label"`
	Activity  string `json:"activity"`
}

type apiReviewResponse struct {
	WaitingCount int              `json:"waiting_count"`
	New          []apiReviewGroup `json:"new"`
	Gone         []apiReviewGroup `json:"gone"`
	Copies       apiReviewCopies  `json:"copies"`
	Linking      apiReviewLinking `json:"linking"`
}

func apiReviewGroupsFor(groups []store.ReviewGroup) []apiReviewGroup {
	out := make([]apiReviewGroup, 0, len(groups))
	for _, group := range groups {
		items := make([]apiItem, 0, len(group.Items))
		for _, item := range group.Items {
			items = append(items, apiItemFor(item))
		}
		out = append(out, apiReviewGroup{
			AlbumID: group.AlbumID,
			Title:   displayTitle(group.Title, group.Kind, group.Owner, group.OwnedByMe),
			Items:   items,
		})
	}
	return out
}

func apiReviewCopiesFor(twins []store.Twin) apiReviewCopies {
	items := make([]apiItem, 0, len(twins))
	var bytes int64
	shown := make(map[string]bool, len(twins))
	for _, twin := range twins {
		bytes += twin.WrittenOff.SizeBytes
		if shown[twin.Kept.MediaKey] {
			continue
		}
		shown[twin.Kept.MediaKey] = true
		items = append(items, apiItemFor(twin.Kept))
	}
	return apiReviewCopies{
		Count:     len(twins),
		Bytes:     bytes,
		SizeLabel: humanBytes(bytes),
		Items:     items,
	}
}

func apiReviewResolvedMessage(decision string, settled int) string {
	switch decision {
	case "approve":
		return quantity(settled, "item") + " will be backed up on the next run."
	case "dismiss":
		return quantity(settled, "item") + " left out of the backup."
	default:
		return quantity(settled, "item") + " acknowledged; the files on disk are untouched."
	}
}

func (s *Server) handleAPIReview(w http.ResponseWriter, r *http.Request) {
	fresh, err := s.store.ItemsNeedingReview(store.StateDiscovered)
	if err != nil {
		log.Printf("web: api review new items: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "the review queue is unavailable")
		return
	}
	gone, err := s.store.ItemsNeedingReview(store.StateMissingUpstream)
	if err != nil {
		log.Printf("web: api review gone items: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "the review queue is unavailable")
		return
	}
	twins, err := s.store.WrittenOffTwins()
	if err != nil {
		log.Printf("web: api review twins: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "the review queue is unavailable")
		return
	}
	counted, _ := s.runs.SeparateCopies()
	writeVaultJSON(w, http.StatusOK, apiReviewResponse{
		WaitingCount: s.waitingForReview(),
		New:          apiReviewGroupsFor(fresh),
		Gone:         apiReviewGroupsFor(gone),
		Copies:       apiReviewCopiesFor(twins),
		Linking: apiReviewLinking{
			Photos:    counted.Photos,
			Separate:  counted.Separate,
			Bytes:     counted.Held,
			SizeLabel: humanBytes(counted.Held),
			Activity:  s.runs.Activity(),
		},
	})
}

func (s *Server) handleAPIReviewResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Decision  string   `json:"decision"`
		MediaKeys []string `json:"media_keys"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	switch req.Decision {
	case "approve", "dismiss", "acknowledge":
	default:
		writeAPIError(w, http.StatusBadRequest, "decision must be approve, dismiss, or acknowledge")
		return
	}
	if len(req.MediaKeys) == 0 {
		writeAPIError(w, http.StatusBadRequest, "media_keys must not be empty")
		return
	}
	if len(req.MediaKeys) > maxKeysPerRequest {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "too many items in one request")
		return
	}

	settling, err := s.ticked(req.MediaKeys)
	if err != nil {
		log.Printf("web: api review checking queue: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "those items could not be settled")
		return
	}
	if len(settling) == 0 {
		writeVaultJSON(w, http.StatusOK, map[string]any{
			"settled": 0,
			"message": "Those items have already been settled.",
		})
		return
	}
	if req.Decision == "approve" {
		if err := s.store.SetSelection(settling, true); err != nil {
			log.Printf("web: api review approving items: %v", err)
			writeAPIError(w, http.StatusInternalServerError, "those items could not be approved")
			return
		}
	}
	if err := s.store.ClearNeedsReview(settling); err != nil {
		log.Printf("web: api review clearing flags: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "those items could not be settled")
		return
	}
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"settled": len(settling),
		"message": apiReviewResolvedMessage(req.Decision, len(settling)),
	})
}

func (s *Server) handleAPIReviewRemoveCopies(w http.ResponseWriter, r *http.Request) {
	cleanup, err := syncer.RemoveTwins(r.Context(), s.store, true)
	if err != nil {
		log.Printf("web: api removing written-off copies: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "the copies could not be removed")
		return
	}
	log.Printf("review: %s", cleanup)
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"removed":     cleanup.Removed,
		"kept":        cleanup.Refused,
		"bytes_freed": cleanup.Freed,
		"message":     sentence(cleanup.String()),
	})
}

func (s *Server) handleAPIReviewLinkCopies(w http.ResponseWriter, r *http.Request) {
	switch err := s.runs.StartLinking("mobile app"); {
	case err == nil:
		writeVaultJSON(w, http.StatusAccepted, map[string]any{
			"started": true,
			"message": "Linking the copies has started.",
		})
	case errors.Is(err, syncer.ErrRunInProgress), errors.Is(err, auth.ErrProfileBusy):
		writeAPIError(w, http.StatusConflict, "a run is already in progress")
	default:
		log.Printf("web: api starting linking: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "linking could not start")
	}
}

// handleAlbumDownload streams a ZIP of every downloaded file in an album using zip.Store so
// already-compressed photos and videos stream at disk speed with constant memory.
func (s *Server) handleAlbumDownload(w http.ResponseWriter, r *http.Request) {
	albumID := r.PathValue("id")
	album, err := s.store.Album(albumID)
	if err != nil {
		http.Error(w, "album not found", http.StatusNotFound)
		return
	}
	if album.Kind == store.AlbumLibrary {
		http.Error(w, "the whole library cannot be downloaded as one archive; download individual albums instead", http.StatusBadRequest)
		return
	}
	items, err := s.store.DownloadedInAlbum(albumID)
	if err != nil {
		log.Printf("web: listing album %s for zip download: %v", albumID, err)
		http.Error(w, "could not read album items", http.StatusInternalServerError)
		return
	}

	zipName := safeZipFilename(displayTitle(album.Title, album.Kind, album.OwnerName, album.OwnerIsAccount), "album")
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": zipName})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("X-Content-Type-Options", "nosniff")

	zw := zip.NewWriter(w)
	seen := make(map[string]int, len(items))
	copyFailed := false
	for _, item := range items {
		if r.Context().Err() != nil {
			copyFailed = true
			break
		}
		if item.LocalPath == "" {
			continue
		}
		file, info, err := s.openInPool(item.LocalPath)
		if err != nil {
			log.Printf("web: opening pool file for %s in zip: %v", item.MediaKey, err)
			copyFailed = true
			break
		}
		baseName := item.Filename
		if baseName == "" {
			baseName = filepath.Base(item.LocalPath)
		}
		entryName := uniqueZipName(seen, sanitizeUploadFilename(baseName))
		modTime := item.CapturedAt
		if modTime.IsZero() {
			modTime = info.ModTime()
		}
		hdr := &zip.FileHeader{
			Name:     entryName,
			Method:   zip.Store,
			Modified: modTime,
		}
		entryWriter, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = file.Close()
			log.Printf("web: creating zip header for %s: %v", item.MediaKey, err)
			copyFailed = true
			break
		}
		_, copyErr := io.Copy(entryWriter, file)
		_ = file.Close()
		if copyErr != nil {
			log.Printf("web: streaming %s into zip: %v", item.MediaKey, copyErr)
			copyFailed = true
			break
		}
	}
	if !copyFailed {
		_ = zw.Close()
	}
}

func safeZipFilename(title, fallback string) string {
	cleaned := syncer.SafeName(strings.TrimSpace(title))
	if cleaned == "" || cleaned == "." {
		cleaned = fallback
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".zip") {
		cleaned += ".zip"
	}
	return cleaned
}

func uniqueZipName(seen map[string]int, raw string) string {
	if raw == "" || raw == "." {
		raw = "file"
	}
	key := strings.ToLower(raw)
	if count, exists := seen[key]; !exists {
		seen[key] = 1
		return raw
	} else {
		ext := filepath.Ext(raw)
		stem := strings.TrimSuffix(raw, ext)
		for {
			candidate := fmt.Sprintf("%s_%d%s", stem, count, ext)
			count++
			ckey := strings.ToLower(candidate)
			if _, taken := seen[ckey]; !taken {
				seen[key] = count
				seen[ckey] = 1
				return candidate
			}
		}
	}
}
