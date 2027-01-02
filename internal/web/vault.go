package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gpb/internal/config"
	"gpb/internal/engine"
	"gpb/internal/store"
	"gpb/internal/vault"
)

const (
	minVaultPassphraseLength = 12
	defaultVaultAutoLock     = 15 * time.Minute
	maxVaultThumbUploadBytes = 20 << 20
	maxVaultLibraryJSONBytes = 1 << 20
)

type vaultView struct {
	State string // "blocked", "uninitialized", "missing_header", "locked", "unlocked"

	VaultDir       string
	VaultIDShort   string
	BlobCount      int
	InboxCount     int
	QuarantineCnt  int
	AutoLockLabel  string
	LockoutMessage string

	RecoveryKey      string
	RecoverOpen      bool
	ExpiresAt        string
	RemainingSeconds int
	RemainingLabel   string
	ItemCount        int
	Warnings         []string

	Query          string
	Kind           string
	Tag            string
	FavouritesOnly bool
	AlbumID        string
	ActiveAlbum    *vaultAlbumView
	Albums         []vaultAlbumView
	AvailableTag   []string
	MediaCells     []vaultMediaCellData
	MediaTotal     int
	MediaPage      int
	MediaPages     int
	MediaPrevPage  int
	MediaNextPage  int
	MediaTimeline  timeline
	Files          []vaultItemView
	FileTotal      int
	FilePage       int
	FilePages      int
	FilePrevPage   int
	FileNextPage   int
	EditItem       *vaultItemView

	VerifyReport *vaultVerifyView
}

type vaultMediaCellData struct {
	Item             vaultItemView
	ReturnAlbum      string
	ReturnKind       string
	ReturnQuery      string
	ReturnTag        string
	ReturnFavourites bool
}

type vaultMediaCellsFragment struct {
	Cells []vaultMediaCellData
}

func (v vaultView) MediaPageLink(p int) string {
	return v.pageLink(p, v.FilePage)
}

func (v vaultView) FilePageLink(p int) string {
	return v.pageLink(v.MediaPage, p)
}

func (v vaultView) pageLink(mediaPage, filePage int) string {
	vals := url.Values{}
	if v.AlbumID != "" {
		vals.Set("album", v.AlbumID)
	}
	if v.Kind != "" && v.Kind != "all" {
		vals.Set("kind", v.Kind)
	}
	if v.Query != "" {
		vals.Set("q", v.Query)
	}
	if v.Tag != "" {
		vals.Set("tag", v.Tag)
	}
	if v.FavouritesOnly {
		vals.Set("favourites", onlyFavourites)
	}
	if mediaPage > 1 {
		vals.Set("page", strconv.Itoa(mediaPage))
	}
	if filePage > 1 {
		vals.Set("fpage", strconv.Itoa(filePage))
	}
	if encoded := vals.Encode(); encoded != "" {
		return "/vault?" + encoded
	}
	return "/vault"
}

type vaultAlbumView struct {
	ID        string
	Name      string
	ItemCount int
	CoverID   string
	Active    bool
}

type vaultItemView struct {
	ID          string
	Filename    string
	MIME        string
	Kind        string
	SizeLabel   string
	AddedLabel  string
	DateLabel   string
	Notes       string
	Tags        []string
	TagsCSV     string
	AlbumIDs    []string
	AlbumIDsCSV string
	HasThumb    bool
	IsPhoto     bool
	IsVideo     bool
	FromLib     bool
	Favourite   bool
}

type vaultVerifyView struct {
	Deep         bool
	OK           bool
	CheckedItems int
	CheckedFiles int
	Issues       []vault.VerifyIssue
}

func (s *Server) vaultConfig() config.Config {
	cfgPath := filepath.Join(s.cfg.DataDir(), "config.toml")
	info, statErr := os.Stat(cfgPath)
	if statErr == nil {
		s.vaultCfgMu.Lock()
		if s.vaultCfgInfo != nil &&
			os.SameFile(s.vaultCfgInfo, info) &&
			s.vaultCfgInfo.ModTime().Equal(info.ModTime()) &&
			s.vaultCfgInfo.Size() == info.Size() {
			cfg := s.vaultCfg
			s.vaultCfgMu.Unlock()
			return cfg
		}
		s.vaultCfgMu.Unlock()
	}

	cfg, err := config.Load(s.cfg.DataDir())
	if err != nil {
		log.Printf("web: re-reading the config for the vault: %v", err)
		return s.cfg
	}
	if statErr == nil {
		if afterInfo, afterErr := os.Stat(cfgPath); afterErr == nil &&
			os.SameFile(info, afterInfo) &&
			info.ModTime().Equal(afterInfo.ModTime()) &&
			info.Size() == afterInfo.Size() {
			s.vaultCfgMu.Lock()
			s.vaultCfgInfo = afterInfo
			s.vaultCfg = cfg
			s.vaultCfgMu.Unlock()
		}
	}
	return cfg
}

func (s *Server) vaultAutoLock(cfg config.Config) time.Duration {
	if cfg.Vault.AutoLock.Duration >= time.Minute {
		return cfg.Vault.AutoLock.Duration
	}
	return defaultVaultAutoLock
}

// vaultTransportAllowed refuses to accept passphrases, recovery keys, or decrypted vault media
// over plain HTTP unless the operator explicitly opted in (for an external TLS reverse proxy) or
// the request arrives directly from local loopback outside a container listening on a wildcard.
func (s *Server) vaultTransportAllowed(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return s.vaultTransportAllowedWithConfig(r, s.vaultConfig())
}

func (s *Server) vaultTransportAllowedWithConfig(r *http.Request, cfg config.Config) bool {
	if r.TLS != nil {
		return true
	}
	if cfg.Vault.AllowHTTPUnlock {
		return true
	}
	return s.directLocalLoopback(r)
}

func (s *Server) directLocalLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	if r.Header.Get("X-Forwarded-For") != "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "http") {
		return false
	}
	// Podman slirp4netns and Docker Desktop proxy external LAN traffic onto 127.0.0.1 inside the
	// container, so a loopback peer address alone proves nothing unless gpb itself is bound to
	// loopback.
	if s.inContainer != nil && s.inContainer() && !isLoopbackListen(s.cfg.Web.Listen) {
		return false
	}
	return true
}

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) vaultReadyForRequest(r *http.Request) bool {
	if !s.vaultTransportAllowed(r) {
		return false
	}
	v, _, _ := engine.VaultFor(s.vaultConfig())
	return v.Initialized()
}

func (s *Server) handleVault(w http.ResponseWriter, r *http.Request) {
	s.renderVault(w, r, http.StatusOK, "", "", nil, false)
}

func (s *Server) handleVaultRecoverForm(w http.ResponseWriter, r *http.Request) {
	s.renderVault(w, r, http.StatusOK, "", "", nil, true)
}

func (s *Server) renderVault(w http.ResponseWriter, r *http.Request, code int, problem, notice string, verify *vaultVerifyView, recoverOpen bool) {
	setVaultNoStoreHeaders(w)

	data := s.page(r, "Vault")
	if problem != "" {
		data.Error = problem
	}
	if notice != "" {
		data.Notice = notice
	}

	cfg := s.vaultConfig()
	view := vaultView{
		VaultDir:      cfg.VaultDir(),
		AutoLockLabel: humanDuration(s.vaultAutoLock(cfg)),
		VerifyReport:  verify,
		RecoverOpen:   recoverOpen,
	}

	if !s.vaultTransportAllowedWithConfig(r, cfg) {
		view.State = "blocked"
		data.Data = view
		render(w, code, "vault", data)
		return
	}

	v, _, guard := engine.VaultFor(cfg)
	if !v.Initialized() {
		st, err := v.Status()
		if err != nil {
			log.Printf("web: reading vault status: %v", err)
			view.State = "locked"
			data.Error = "The vault status could not be read: " + err.Error()
			data.Data = view
			render(w, http.StatusInternalServerError, "vault", data)
			return
		}
		view.BlobCount = st.BlobCount
		view.InboxCount = st.InboxCount
		view.QuarantineCnt = st.QuarantineCount
		view.VaultIDShort = shortenVaultID(st.VaultID)
		if st.HeaderMissing {
			view.State = "missing_header"
		} else {
			view.State = "uninitialized"
		}
		data.Data = view
		render(w, code, "vault", data)
		return
	}

	sess, recoveryKey, expiresAt, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		st, err := v.Status()
		if err != nil {
			log.Printf("web: reading vault status: %v", err)
			view.State = "locked"
			data.Error = "The vault status could not be read: " + err.Error()
			data.Data = view
			render(w, http.StatusInternalServerError, "vault", data)
			return
		}
		view.BlobCount = st.BlobCount
		view.InboxCount = st.InboxCount
		view.QuarantineCnt = st.QuarantineCount
		view.VaultIDShort = shortenVaultID(st.VaultID)
		if !st.Initialized {
			if st.HeaderMissing {
				view.State = "missing_header"
			} else {
				view.State = "uninitialized"
			}
			data.Data = view
			render(w, code, "vault", data)
			return
		}
		if msg, lockedOut := s.vaultLockoutMessage(guard); lockedOut {
			view.LockoutMessage = msg
		}
		view.State = "locked"
		data.Data = view
		render(w, code, "vault", data)
		return
	}

	view.VaultIDShort = shortenVaultID(sess.VaultID())
	view.State = "unlocked"
	view.RecoveryKey = recoveryKey
	now := s.vaultSessions.now()
	rem := max(expiresAt.Sub(now), 0)
	view.ExpiresAt = expiresAt.UTC().Format(time.RFC3339)
	view.RemainingSeconds = int(rem.Seconds())
	view.RemainingLabel = formatVaultRemaining(rem)

	if _, _, syncErr := sess.SyncInbox(); syncErr != nil {
		if errors.Is(syncErr, vault.ErrLocked) {
			s.vaultSessions.lock(sessionIDFrom(r))
			view.State = "locked"
			data.Data = view
			render(w, code, "vault", data)
			return
		}
		log.Printf("web: syncing vault inbox: %v", syncErr)
	}
	view.Warnings = sess.Warnings()

	entries, err := sess.List()
	if err != nil {
		if errors.Is(err, vault.ErrLocked) {
			s.vaultSessions.lock(sessionIDFrom(r))
			view.State = "locked"
			data.Data = view
			render(w, code, "vault", data)
			return
		}
		log.Printf("web: listing vault entries: %v", err)
		data.Error = "The vault index could not be read: " + err.Error()
		data.Data = view
		render(w, http.StatusInternalServerError, "vault", data)
		return
	}

	view.ItemCount = len(entries)
	view.Query = strings.TrimSpace(r.URL.Query().Get("q"))
	view.Kind = normalizeVaultKindFilter(r.URL.Query().Get("kind"))
	view.Tag = strings.TrimSpace(r.URL.Query().Get("tag"))
	view.FavouritesOnly = r.URL.Query().Get("favourites") == onlyFavourites
	view.AlbumID = strings.TrimSpace(r.URL.Query().Get("album"))

	vaultAlbums, albumsErr := sess.ListAlbums()
	if albumsErr != nil {
		log.Printf("web: listing vault albums: %v", albumsErr)
	}
	albumCounts := make(map[string]int, len(vaultAlbums))
	albumCovers := make(map[string]string, len(vaultAlbums))
	sortVaultEntriesByAdded(entries)
	var tagSource []vault.Entry
	for _, e := range entries {
		for _, aid := range e.AlbumIDs {
			albumCounts[aid]++
			if e.HasThumb && albumCovers[aid] == "" {
				albumCovers[aid] = e.ID
			}
		}
		if view.AlbumID == "" || containsString(e.AlbumIDs, view.AlbumID) {
			tagSource = append(tagSource, e)
		}
	}
	view.AvailableTag = collectVaultTags(tagSource)
	for _, a := range vaultAlbums {
		active := view.AlbumID != "" && a.ID == view.AlbumID
		av := vaultAlbumView{
			ID:        a.ID,
			Name:      a.Name,
			ItemCount: albumCounts[a.ID],
			CoverID:   albumCovers[a.ID],
			Active:    active,
		}
		if active {
			avCopy := av
			view.ActiveAlbum = &avCopy
			data.Title = a.Name
		}
		view.Albums = append(view.Albums, av)
	}

	if view.AlbumID == "" || view.ActiveAlbum != nil {
		filteredMedia, filteredFiles := filterVaultMediaAndFiles(entries, view.AlbumID, view.Query, view.Kind, view.Tag, view.FavouritesOnly)

		mediaTotal := len(filteredMedia)
		mediaPages := pagesFor(mediaTotal)
		mediaPage := min(pageNumber(r), mediaPages)
		mediaStart := (mediaPage - 1) * pageSize
		mediaEnd := min(mediaStart+pageSize, mediaTotal)

		view.MediaTotal = mediaTotal
		view.MediaPage = mediaPage
		view.MediaPages = mediaPages
		view.MediaPrevPage = max(1, mediaPage-1)
		view.MediaNextPage = min(mediaPages, mediaPage+1)

		if mediaTotal > 0 {
			tl, tlErr := timelineFor(vaultCellsURL(view.AlbumID, view.Query, view.Kind, view.Tag, view.FavouritesOnly), vaultMediaMonths(filteredMedia), mediaTotal, mediaPage)
			if tlErr != nil {
				log.Printf("web: building vault timeline metadata: %v", tlErr)
			} else {
				view.MediaTimeline = tl
			}
		}

		returnAlbum := ""
		if view.ActiveAlbum != nil {
			returnAlbum = view.AlbumID
		}
		view.MediaCells = make([]vaultMediaCellData, 0, mediaEnd-mediaStart)
		for _, e := range filteredMedia[mediaStart:mediaEnd] {
			view.MediaCells = append(view.MediaCells, vaultMediaCellData{
				Item:             vaultItemViewFor(e),
				ReturnAlbum:      returnAlbum,
				ReturnKind:       view.Kind,
				ReturnQuery:      view.Query,
				ReturnTag:        view.Tag,
				ReturnFavourites: view.FavouritesOnly,
			})
		}

		fileTotal := len(filteredFiles)
		filePages := pagesFor(fileTotal)
		filePage := min(filePageNumber(r), filePages)
		fileStart := (filePage - 1) * pageSize
		fileEnd := min(fileStart+pageSize, fileTotal)

		view.FileTotal = fileTotal
		view.FilePage = filePage
		view.FilePages = filePages
		view.FilePrevPage = max(1, filePage-1)
		view.FileNextPage = min(filePages, filePage+1)

		view.Files = make([]vaultItemView, 0, fileEnd-fileStart)
		for _, e := range filteredFiles[fileStart:fileEnd] {
			view.Files = append(view.Files, vaultItemViewFor(e))
		}
	}

	data.Data = view
	render(w, code, "vault", data)
}

func (s *Server) handleVaultCells(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	cfg := s.vaultConfig()
	if !s.vaultTransportAllowedWithConfig(r, cfg) {
		http.Error(w, "vault access requires HTTPS or direct loopback", http.StatusForbidden)
		return
	}

	sess, _, expiresAt, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		http.Error(w, "vault is locked", http.StatusForbidden)
		return
	}
	rem := max(expiresAt.Sub(s.vaultSessions.now()), 0)
	w.Header().Set("X-Vault-Remaining", strconv.Itoa(int(rem.Seconds())))

	offset, limit := cellsWindow(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	kind := normalizeVaultKindFilter(r.URL.Query().Get("kind"))
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	albumID := strings.TrimSpace(r.URL.Query().Get("album"))
	favouritesOnly := r.URL.Query().Get("favourites") == onlyFavourites

	returnAlbum := ""
	if albumID != "" {
		albums, err := sess.ListAlbums()
		if err != nil {
			if errors.Is(err, vault.ErrLocked) {
				s.vaultSessions.lock(sessionIDFrom(r))
				http.Error(w, "vault is locked", http.StatusForbidden)
				return
			}
			log.Printf("web: listing vault albums for cells: %v", err)
			http.Error(w, "vault albums are unavailable", http.StatusInternalServerError)
			return
		}
		found := false
		for _, a := range albums {
			if a.ID == albumID {
				found = true
				break
			}
		}
		if !found {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			return
		}
		returnAlbum = albumID
	}

	entries, err := sess.List()
	if err != nil {
		if errors.Is(err, vault.ErrLocked) {
			s.vaultSessions.lock(sessionIDFrom(r))
			http.Error(w, "vault is locked", http.StatusForbidden)
			return
		}
		log.Printf("web: listing vault entries for cells: %v", err)
		http.Error(w, "vault items are unavailable", http.StatusInternalServerError)
		return
	}

	filteredMedia, _ := filterVaultMediaAndFiles(entries, albumID, q, kind, tag, favouritesOnly)
	start := min(offset, len(filteredMedia))
	end := min(start+limit, len(filteredMedia))
	fragment := vaultMediaCellsFragment{Cells: make([]vaultMediaCellData, 0, end-start)}
	for _, e := range filteredMedia[start:end] {
		fragment.Cells = append(fragment.Cells, vaultMediaCellData{
			Item:             vaultItemViewFor(e),
			ReturnAlbum:      returnAlbum,
			ReturnKind:       kind,
			ReturnQuery:      q,
			ReturnTag:        tag,
			ReturnFavourites: favouritesOnly,
		})
	}
	writeFragment(w, "vault", "vault-media-cells", fragment)
}

func (s *Server) handleVaultItemEdit(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	cfg := s.vaultConfig()
	if !s.vaultTransportAllowedWithConfig(r, cfg) {
		s.renderVault(w, r, http.StatusForbidden,
			"The vault cannot be unlocked or modified over plain HTTP from another device. Enable HTTPS on the Settings page or use a local loopback connection.",
			"", nil, false)
		return
	}

	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		http.Redirect(w, r, "/vault", http.StatusSeeOther)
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
			s.vaultSessions.lock(sessionIDFrom(r))
			http.Redirect(w, r, "/vault", http.StatusSeeOther)
			return
		}
		log.Printf("web: reading vault item %s for edit: %v", id, err)
		data := s.page(r, "Vault")
		data.Error = "The item could not be loaded: " + err.Error()
		data.Data = vaultView{State: "unlocked", VaultDir: cfg.VaultDir(), AutoLockLabel: humanDuration(s.vaultAutoLock(cfg))}
		render(w, http.StatusInternalServerError, "vault", data)
		return
	}

	vaultAlbums, albumsErr := sess.ListAlbums()
	if albumsErr != nil {
		if errors.Is(albumsErr, vault.ErrLocked) {
			s.vaultSessions.lock(sessionIDFrom(r))
			http.Redirect(w, r, "/vault", http.StatusSeeOther)
			return
		}
		log.Printf("web: listing vault albums for edit page: %v", albumsErr)
	}

	returnAlbum := strings.TrimSpace(r.URL.Query().Get("return_album"))
	iv := vaultItemViewFor(entry)
	view := vaultView{
		State:         "edit",
		VaultDir:      cfg.VaultDir(),
		VaultIDShort:  shortenVaultID(sess.VaultID()),
		AutoLockLabel: humanDuration(s.vaultAutoLock(cfg)),
		EditItem:      &iv,
	}
	for _, a := range vaultAlbums {
		active := returnAlbum != "" && a.ID == returnAlbum
		av := vaultAlbumView{
			ID:     a.ID,
			Name:   a.Name,
			Active: active,
		}
		if active {
			avCopy := av
			view.AlbumID = a.ID
			view.ActiveAlbum = &avCopy
		}
		view.Albums = append(view.Albums, av)
	}

	data := s.page(r, "Edit "+iv.Filename)
	data.Data = view
	render(w, http.StatusOK, "vault", data)
}

func (s *Server) requireVaultTransport(w http.ResponseWriter, r *http.Request) bool {
	if s.vaultTransportAllowed(r) {
		return true
	}
	setVaultNoStoreHeaders(w)
	s.renderVault(w, r, http.StatusForbidden,
		"The vault cannot be unlocked or modified over plain HTTP from another device. Enable HTTPS on the Settings page or use a local loopback connection.",
		"", nil, false)
	return false
}

type newPassphraseError struct {
	err error
}

func (e newPassphraseError) Error() string { return e.err.Error() }
func (e newPassphraseError) Unwrap() error { return e.err }

func (s *Server) handleVaultInit(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, false)
		return
	}

	// Refuse initialization on an existing vault or missing header BEFORE checking whether the
	// submitted passphrase matches the web login password so this endpoint cannot act as an oracle.
	cfg := s.vaultConfig()
	existing, _, guard := engine.VaultFor(cfg)
	if existing.Initialized() {
		s.renderVault(w, r, http.StatusConflict, "The vault is already initialized.", "", nil, false)
		return
	}
	if existing.HeaderMissing() || cfg.Vault.PinnedID != "" {
		s.renderVault(w, r, http.StatusConflict,
			"vault.json is missing while encrypted vault files or a pinned vault ID already exist. Restore vault.json from backup instead of re-initializing.",
			"", nil, false)
		return
	}

	passphrase := r.FormValue("passphrase")
	confirm := r.FormValue("confirm")
	if err := s.validateNewVaultPassphrase(passphrase, confirm); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, err.Error(), "", nil, false)
		return
	}

	_, sess, recoveryKey, vaultID, err := vault.InitAndUnlock(cfg.VaultDir(), passphrase, vault.WithGuard(guard))
	if err != nil {
		if errors.Is(err, vault.ErrAlreadyInitialized) {
			s.renderVault(w, r, http.StatusConflict, "The vault is already initialized.", "", nil, false)
			return
		}
		if errors.Is(err, vault.ErrVaultHeaderMissing) {
			s.renderVault(w, r, http.StatusConflict,
				"vault.json is missing while encrypted vault files or a pinned vault ID already exist. Restore vault.json from backup instead of re-initializing.",
				"", nil, false)
			return
		}
		log.Printf("web: initializing vault: %v", err)
		s.renderVault(w, r, http.StatusInternalServerError, "The vault could not be created: "+err.Error(), "", nil, false)
		return
	}

	// Reload fresh config before persisting pinned_id so concurrent changes are not clobbered.
	freshCfg := s.vaultConfig()
	freshCfg.Vault.PinnedID = vaultID
	if err := freshCfg.Save(); err != nil {
		sess.Lock()
		log.Printf("web: pinning vault ID in config.toml: %v", err)
		s.renderVault(w, r, http.StatusInternalServerError,
			"The vault was created, but pinning its ID in config.toml failed: "+err.Error(), "", nil, false)
		return
	}

	s.vaultSessions.put(sessionIDFrom(r), sess, s.vaultAutoLock(freshCfg), recoveryKey)
	redirectVault(w, r, "notice", "Vault created. Save the offline recovery key shown below before leaving this page.")
}

func (s *Server) handleVaultUnlock(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, false)
		return
	}

	cfg := s.vaultConfig()
	v, _, guard := engine.VaultFor(cfg)
	if !v.Initialized() {
		s.renderVault(w, r, http.StatusBadRequest, "The vault has not been created yet.", "", nil, false)
		return
	}

	wasLockedOut := s.isVaultLockedOut(guard)
	sess, err := v.Unlock(r.FormValue("passphrase"))
	if err != nil {
		code, msg := s.handleVaultAuthFailure(guard, wasLockedOut, err)
		s.renderVault(w, r, code, msg, "", nil, false)
		return
	}

	s.vaultSessions.put(sessionIDFrom(r), sess, s.vaultAutoLock(cfg), "")
	redirectVault(w, r, "notice", "Vault unlocked.")
}

func (s *Server) handleVaultLock(w http.ResponseWriter, r *http.Request) {
	s.vaultSessions.lock(sessionIDFrom(r))
	redirectVault(w, r, "notice", "Vault locked and keys cleared from memory.")
}

func (s *Server) handleVaultRecoveryAck(w http.ResponseWriter, r *http.Request) {
	s.vaultSessions.ackRecovery(sessionIDFrom(r))
	redirectVault(w, r, "notice", "Recovery key dismissed from memory.")
}

func (s *Server) handleVaultRecover(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, true)
		return
	}

	recoveryKey := strings.TrimSpace(r.FormValue("recovery_key"))
	newPass := r.FormValue("passphrase")
	confirm := r.FormValue("confirm")

	cfg := s.vaultConfig()
	v, _, guard := engine.VaultFor(cfg)
	if !v.Initialized() {
		s.renderVault(w, r, http.StatusBadRequest, "The vault has not been created yet.", "", nil, true)
		return
	}

	wasLockedOut := s.isVaultLockedOut(guard)
	if err := v.ResetPassphraseWithRecoveryChecked(recoveryKey, newPass, func(p string) error {
		if err := s.validateNewVaultPassphrase(p, confirm); err != nil {
			return newPassphraseError{err: err}
		}
		return nil
	}); err != nil {
		var passErr newPassphraseError
		if errors.As(err, &passErr) {
			s.renderVault(w, r, http.StatusBadRequest, passErr.Error(), "", nil, true)
			return
		}
		code, msg := s.handleVaultAuthFailure(guard, wasLockedOut, err)
		s.renderVault(w, r, code, msg, "", nil, true)
		return
	}

	s.vaultSessions.lockOthers(sessionIDFrom(r))
	sess, err := v.Unlock(newPass)
	if err != nil {
		log.Printf("web: unlocking vault after recovery reset: %v", err)
		redirectVault(w, r, "notice", "Passphrase reset. Unlock the vault with your new passphrase.")
		return
	}
	s.vaultSessions.put(sessionIDFrom(r), sess, s.vaultAutoLock(cfg), "")
	redirectVault(w, r, "notice", "Passphrase reset with your recovery key and vault unlocked.")
}

func (s *Server) handleVaultPasswd(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, false)
		return
	}

	oldPass := r.FormValue("old_passphrase")
	newPass := r.FormValue("new_passphrase")
	confirm := r.FormValue("confirm")

	cfg := s.vaultConfig()
	v, _, guard := engine.VaultFor(cfg)
	if !v.Initialized() {
		s.renderVault(w, r, http.StatusBadRequest, "The vault has not been created yet.", "", nil, false)
		return
	}

	wasLockedOut := s.isVaultLockedOut(guard)
	if err := v.ChangePassphraseChecked(oldPass, newPass, func(p string) error {
		if err := s.validateNewVaultPassphrase(p, confirm); err != nil {
			return newPassphraseError{err: err}
		}
		return nil
	}); err != nil {
		var passErr newPassphraseError
		if errors.As(err, &passErr) {
			s.renderVault(w, r, http.StatusBadRequest, passErr.Error(), "", nil, false)
			return
		}
		code, msg := s.handleVaultAuthFailure(guard, wasLockedOut, err)
		s.renderVault(w, r, code, msg, "", nil, false)
		return
	}
	s.vaultSessions.lockOthers(sessionIDFrom(r))
	redirectVault(w, r, "notice", "Vault passphrase changed. Existing files were not re-encrypted; only the keyslot was replaced.")
}

func (s *Server) handleVaultRotateRecovery(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, false)
		return
	}

	cfg := s.vaultConfig()
	v, _, guard := engine.VaultFor(cfg)
	wasLockedOut := s.isVaultLockedOut(guard)
	newKey, err := v.RotateRecoveryKey(r.FormValue("passphrase"))
	if err != nil {
		code, msg := s.handleVaultAuthFailure(guard, wasLockedOut, err)
		s.renderVault(w, r, code, msg, "", nil, false)
		return
	}

	s.vaultSessions.lockOthers(sessionIDFrom(r))
	idleTTL := s.vaultAutoLock(cfg)
	if !s.vaultSessions.setRecoveryKey(sessionIDFrom(r), newKey, idleTTL) {
		sess, err := v.Unlock(r.FormValue("passphrase"))
		if err != nil {
			log.Printf("web: unlocking vault after recovery rotation: %v", err)
			s.renderVault(w, r, http.StatusInternalServerError,
				"Recovery key rotated, but displaying it failed because the vault could not be unlocked.", "", nil, false)
			return
		}
		s.vaultSessions.put(sessionIDFrom(r), sess, idleTTL, newKey)
	}
	redirectVault(w, r, "notice", "New offline recovery key created. The old key no longer works.")
}

func (s *Server) handleVaultVerify(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}

	cfg := s.vaultConfig()
	v, _, _ := engine.VaultFor(cfg)
	if !v.Initialized() {
		s.renderVault(w, r, http.StatusBadRequest, "The vault has not been created yet.", "", nil, false)
		return
	}

	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	var (
		report *vault.VerifyReport
		err    error
		deep   bool
	)
	if unlocked {
		deep = true
		report, err = sess.VerifyDeep(r.Context())
	} else {
		report, err = v.VerifyLocked(r.Context())
	}
	if err != nil {
		log.Printf("web: verifying vault: %v", err)
		s.renderVault(w, r, http.StatusInternalServerError, "The integrity check did not finish: "+err.Error(), "", nil, false)
		return
	}

	view := &vaultVerifyView{
		Deep:         deep,
		OK:           report.OK(),
		CheckedItems: report.CheckedItems,
		CheckedFiles: report.CheckedFiles,
		Issues:       report.Issues,
	}
	notice := ""
	problem := ""
	if report.OK() {
		if deep {
			notice = fmt.Sprintf("Deep integrity check passed: %s authenticated.", quantity(report.CheckedFiles, "file"))
		} else {
			notice = fmt.Sprintf("Locked integrity check passed: %s verified without unlocking.", quantity(report.CheckedFiles, "file"))
		}
	} else {
		problem = fmt.Sprintf("Integrity check found %s.", quantity(len(report.Issues), "issue"))
	}
	s.renderVault(w, r, http.StatusOK, problem, notice, view, false)
}

func (s *Server) handleVaultSeal(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	v, _, _ := engine.VaultFor(cfg)
	if !v.Initialized() {
		s.renderVault(w, r, http.StatusBadRequest, "The vault has not been created yet.", "", nil, false)
		return
	}

	count, folderAlbums, err := s.streamVaultMultipart(r, cfg.VaultDir(), func(src io.Reader, meta vault.BlobMeta, thumb []byte) error {
		_, err := v.Seal(r.Context(), src, meta, thumb)
		return err
	})
	if err != nil {
		if errors.Is(err, errInsufficientStorage) {
			s.renderVault(w, r, http.StatusInsufficientStorage, "Could not seal upload: "+err.Error(), "", nil, false)
			return
		}
		log.Printf("web: sealing upload into vault inbox: %v", err)
		s.renderVault(w, r, http.StatusBadRequest, "Could not seal upload: "+err.Error(), "", nil, false)
		return
	}
	if count == 0 {
		s.renderVault(w, r, http.StatusBadRequest, "Choose at least one file to seal.", "", nil, false)
		return
	}
	var notice string
	switch len(folderAlbums) {
	case 0:
		notice = fmt.Sprintf("Sealed %s into the inbox. Unlock the vault to read and file them.", quantity(count, "file"))
	case 1:
		notice = fmt.Sprintf("Sealed %s into the inbox for 1 folder album. Unlock the vault to read and file them.", quantity(count, "file"))
	default:
		notice = fmt.Sprintf("Sealed %s into the inbox across %s. Unlock the vault to read and file them.", quantity(count, "file"), quantity(len(folderAlbums), "folder album"))
	}
	redirectVault(w, r, "notice", notice)
}

func (s *Server) handleVaultUpload(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	sid := sessionIDFrom(r)
	idleTTL := s.vaultAutoLock(cfg)
	sess, _, _, unlocked := s.vaultSessions.get(sid, idleTTL)
	if !unlocked {
		s.renderVault(w, r, http.StatusForbidden, "Unlock the vault before uploading directly, or seal files into the inbox while locked.", "", nil, false)
		return
	}

	count, folderAlbums, err := s.streamVaultMultipart(r, cfg.VaultDir(), func(src io.Reader, meta vault.BlobMeta, thumb []byte) error {
		cur, _, _, ok := s.vaultSessions.get(sid, idleTTL)
		if !ok || cur != sess {
			return vault.ErrLocked
		}
		_, err := sess.Seal(r.Context(), src, meta, thumb)
		return err
	})
	if err != nil {
		if count > 0 && !errors.Is(err, vault.ErrLocked) {
			_, _, _ = sess.SyncInbox()
		}
		if errors.Is(err, vault.ErrLocked) {
			if count == 0 {
				s.renderVault(w, r, http.StatusForbidden, "Your vault session locked before any files were encrypted. Unlock the vault and try again.", "", nil, false)
				return
			}
			s.renderVault(w, r, http.StatusConflict, fmt.Sprintf("Only %s were encrypted and sealed into the vault inbox before your session locked; the remaining files were not uploaded. Unlock the vault to see what was saved.", quantity(count, "file")), "", nil, false)
			return
		}
		if errors.Is(err, errInsufficientStorage) {
			s.renderVault(w, r, http.StatusInsufficientStorage, "Could not add upload: "+err.Error(), "", nil, false)
			return
		}
		log.Printf("web: uploading into unlocked vault: %v", err)
		s.renderVault(w, r, http.StatusBadRequest, "Could not add upload: "+err.Error(), "", nil, false)
		return
	}
	if count == 0 {
		s.renderVault(w, r, http.StatusBadRequest, "Choose at least one file to upload.", "", nil, false)
		return
	}
	if _, _, syncErr := sess.SyncInbox(); syncErr != nil {
		if errors.Is(syncErr, vault.ErrLocked) {
			redirectVault(w, r, "notice", fmt.Sprintf("Encrypted and sealed %s into the vault inbox, but your session auto-locked; unlock again to see them.", quantity(count, "file")))
			return
		}
		log.Printf("web: syncing vault inbox after upload: %v", syncErr)
		s.renderVault(w, r, http.StatusInternalServerError, "Files were encrypted and sealed into the vault inbox, but updating the index failed: "+syncErr.Error(), "", nil, false)
		return
	}
	if _, _, _, stillUnlocked := s.vaultSessions.get(sid, idleTTL); !stillUnlocked {
		redirectVault(w, r, "notice", fmt.Sprintf("Encrypted and added %s to the vault, and your session has now auto-locked.", quantity(count, "file")))
		return
	}
	returnAlbum := strings.TrimSpace(r.URL.Query().Get("return_album"))
	var notice string
	switch len(folderAlbums) {
	case 0:
		notice = fmt.Sprintf("Encrypted and added %s to the vault.", quantity(count, "file"))
	case 1:
		notice = fmt.Sprintf("Encrypted and added %s to the vault in 1 folder album.", quantity(count, "file"))
	default:
		notice = fmt.Sprintf("Encrypted and added %s to the vault across %s.", quantity(count, "file"), quantity(len(folderAlbums), "folder album"))
	}
	redirectVaultWithAlbum(w, r, sess, returnAlbum, "notice", notice)
}

func (s *Server) handleVaultItemMeta(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		s.renderVault(w, r, http.StatusForbidden, "Unlock the vault before editing notes or tags.", "", nil, false)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, false)
		return
	}

	id := r.PathValue("id")
	notes := strings.TrimSpace(r.FormValue("notes"))
	tags := parseVaultTags(r.FormValue("tags"))
	updateAlbums := r.FormValue("albums_present") == "1"
	var albumIDs []string
	if updateAlbums {
		for _, aid := range r.Form["album_ids"] {
			aid = strings.TrimSpace(aid)
			if aid != "" {
				albumIDs = append(albumIDs, aid)
			}
		}
	}
	if err := sess.UpdateMeta(id, func(e *vault.Entry) {
		e.Notes = notes
		e.Tags = tags
		if updateAlbums {
			e.AlbumIDs = albumIDs
		}
	}); err != nil {
		if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
			http.NotFound(w, r)
			return
		}
		log.Printf("web: updating vault metadata for %s: %v", id, err)
		s.renderVault(w, r, http.StatusInternalServerError, "The item details could not be updated: "+err.Error(), "", nil, false)
		return
	}
	redirectVaultWithAlbum(w, r, sess, strings.TrimSpace(r.FormValue("return_album")), "notice", "Item details updated.")
}

// handleVaultItemFavourite stars or unstars one encrypted item. The state wanted is posted
// rather than an instruction to flip, like every other star in the app.
func (s *Server) handleVaultItemFavourite(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	if !s.requireVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		s.renderVault(w, r, http.StatusForbidden, "Unlock the vault before starring items.", "", nil, false)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, false)
		return
	}

	id := r.PathValue("id")
	wanted := r.FormValue("favourite") == wantFavourite
	if err := sess.UpdateMeta(id, func(e *vault.Entry) {
		e.Favourite = wanted
	}); err != nil {
		if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
			if savingInPlace(r) {
				writeVaultJSON(w, http.StatusNotFound, map[string]string{"error": "vault item not found"})
				return
			}
			http.NotFound(w, r)
			return
		}
		log.Printf("web: starring vault item %s: %v", id, err)
		if savingInPlace(r) {
			writeVaultJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not update vault item"})
			return
		}
		s.renderVault(w, r, http.StatusInternalServerError, "The item could not be updated: "+err.Error(), "", nil, false)
		return
	}

	if savingInPlace(r) {
		writeVaultJSON(w, http.StatusOK, map[string]bool{"favourite": wanted})
		return
	}
	s.redirectVaultWithFilters(w, r, sess, "notice", favouriteItemNotice(wanted))
}

func (s *Server) handleVaultAlbumCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		s.renderVault(w, r, http.StatusForbidden, "Unlock the vault before creating a vault album.", "", nil, false)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, false)
		return
	}
	_, err := sess.CreateAlbum(r.FormValue("name"))
	if err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "Could not create vault album: "+err.Error(), "", nil, false)
		return
	}
	redirectVault(w, r, "notice", "Vault album created.")
}

func (s *Server) handleVaultAlbumRename(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		s.renderVault(w, r, http.StatusForbidden, "Unlock the vault before renaming a vault album.", "", nil, false)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderVault(w, r, http.StatusBadRequest, "The form could not be read.", "", nil, false)
		return
	}
	album, err := sess.RenameAlbum(r.PathValue("id"), r.FormValue("name"))
	if err != nil {
		if errors.Is(err, vault.ErrAlbumNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderVault(w, r, http.StatusBadRequest, "Could not rename vault album: "+err.Error(), "", nil, false)
		return
	}
	redirectVaultWithAlbum(w, r, sess, album.ID, "notice", "Vault album renamed.")
}

func (s *Server) handleVaultAlbumDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		s.renderVault(w, r, http.StatusForbidden, "Unlock the vault before deleting a vault album.", "", nil, false)
		return
	}
	if err := sess.DeleteAlbum(r.PathValue("id")); err != nil {
		if errors.Is(err, vault.ErrAlbumNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderVault(w, r, http.StatusInternalServerError, "Could not delete vault album: "+err.Error(), "", nil, false)
		return
	}
	redirectVault(w, r, "notice", "Vault album deleted. All encrypted items inside it were kept.")
}

func (s *Server) handleVaultItemDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireVaultTransport(w, r) {
		return
	}
	cfg := s.vaultConfig()
	sess, _, _, unlocked := s.vaultSessions.get(sessionIDFrom(r), s.vaultAutoLock(cfg))
	if !unlocked {
		s.renderVault(w, r, http.StatusForbidden, "Unlock the vault before deleting items.", "", nil, false)
		return
	}
	_ = r.ParseForm()
	unexclude := r.FormValue("unexclude") == "1"

	id := r.PathValue("id")
	var entry vault.Entry
	if unexclude {
		var err error
		entry, err = sess.Get(id)
		if err != nil {
			if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
				http.NotFound(w, r)
				return
			}
			log.Printf("web: reading vault item %s before delete: %v", id, err)
			s.renderVault(w, r, http.StatusInternalServerError, "The item could not be deleted: "+err.Error(), "", nil, false)
			return
		}
	}

	if err := sess.Delete(id); err != nil {
		if errors.Is(err, vault.ErrItemNotFound) || errors.Is(err, vault.ErrInvalidID) {
			http.NotFound(w, r)
			return
		}
		log.Printf("web: deleting vault item %s: %v", id, err)
		s.renderVault(w, r, http.StatusInternalServerError, "The item could not be deleted: "+err.Error(), "", nil, false)
		return
	}
	returnAlbum := strings.TrimSpace(r.FormValue("return_album"))
	if unexclude && (entry.SourceMediaKey != "" || entry.SHA256 != "") {
		_, exclusions, _ := engine.VaultFor(cfg)
		if err := exclusions.Remove(entry.SourceMediaKey, entry.SHA256); err != nil {
			log.Printf("web: removing sync exclusion after deleting vault item %s: %v", id, err)
			redirectVaultWithAlbum(w, r, sess, returnAlbum, "notice", "Item permanently deleted from the vault, but removing its sync exclusion failed.")
			return
		}
		redirectVaultWithAlbum(w, r, sess, returnAlbum, "notice", "Item permanently deleted from the vault and its sync exclusion was removed.")
		return
	}
	redirectVaultWithAlbum(w, r, sess, returnAlbum, "notice", "Item permanently deleted from the vault.")
}

type fromLibraryRequest struct {
	MediaKey string `json:"media_key"`
	Mode     string `json:"mode"`
	Notes    string `json:"notes"`
	Tags     string `json:"tags"`
	AlbumID  string `json:"album_id"`
	ReturnTo string `json:"return_to"`
}

type fromLibraryResponse struct {
	OK          bool     `json:"ok"`
	ItemID      string   `json:"item_id,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	RemovedKeys []string `json:"removed_keys,omitempty"`
	Notice      string   `json:"notice,omitempty"`
	Error       string   `json:"error,omitempty"`
}

func (s *Server) handleVaultFromLibrary(w http.ResponseWriter, r *http.Request) {
	setVaultNoStoreHeaders(w)
	wantsJSON := strings.Contains(r.Header.Get("Accept"), "application/json") ||
		strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")

	replyErr := func(code int, msg string) {
		if wantsJSON {
			writeVaultJSON(w, code, fromLibraryResponse{OK: false, Error: msg})
			return
		}
		http.Error(w, msg, code)
	}

	if !s.vaultTransportAllowed(r) {
		replyErr(http.StatusForbidden, "The vault cannot be used over plain HTTP from another device. Enable HTTPS or use local loopback.")
		return
	}

	var req fromLibraryRequest
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxVaultLibraryJSONBytes)).Decode(&req); err != nil {
			replyErr(http.StatusBadRequest, "Malformed request.")
			return
		}
	} else {
		if err := r.ParseForm(); err != nil {
			replyErr(http.StatusBadRequest, "The form could not be read.")
			return
		}
		req = fromLibraryRequest{
			MediaKey: r.FormValue("media_key"),
			Mode:     r.FormValue("mode"),
			Notes:    r.FormValue("notes"),
			Tags:     r.FormValue("tags"),
			AlbumID:  r.FormValue("album_id"),
			ReturnTo: r.FormValue("return_to"),
		}
	}

	s.executeVaultFromLibrary(w, r, req, wantsJSON)
}

func (s *Server) validateNewVaultPassphrase(newPass, confirm string) error {
	if len(newPass) < minVaultPassphraseLength {
		return fmt.Errorf("The vault passphrase must be at least %d characters.", minVaultPassphraseLength)
	}
	if newPass != confirm {
		return errors.New("The two passphrases do not match.")
	}
	hash := s.passwordHash()
	if hash == "" {
		return nil
	}
	var (
		matches bool
		err     error
	)
	_ = vault.WithArgon2Lock(func() error {
		matches, err = config.VerifyPassword(hash, newPass)
		return nil
	})
	if err != nil {
		log.Printf("web: checking web login password hash during vault setup: %v", err)
		return errors.New("Could not verify that the vault passphrase differs from your web login password.")
	}
	if matches {
		return errors.New("The vault passphrase must be different from your gpb web login password.")
	}
	return nil
}

func (s *Server) isVaultLockedOut(guard *vault.Guard) bool {
	if guard == nil {
		return false
	}
	st, err := guard.State()
	if err != nil {
		return false
	}
	return !st.LockedUntil.IsZero() && time.Now().Before(st.LockedUntil)
}

func (s *Server) vaultLockoutMessage(guard *vault.Guard) (string, bool) {
	if guard == nil {
		return "", false
	}
	st, err := guard.State()
	if err != nil || st.LockedUntil.IsZero() {
		return "", false
	}
	rem := time.Until(st.LockedUntil)
	if rem <= 0 {
		return "", false
	}
	return fmt.Sprintf("Vault unlock is temporarily locked after repeated failed attempts. Try again in %s.", rem.Round(time.Second)), true
}

func (s *Server) handleVaultAuthFailure(guard *vault.Guard, wasLockedOut bool, err error) (int, string) {
	if errors.Is(err, vault.ErrLockedOut) {
		if msg, locked := s.vaultLockoutMessage(guard); locked {
			return http.StatusTooManyRequests, msg
		}
		return http.StatusTooManyRequests, "Vault unlock is temporarily locked. Try again shortly."
	}
	if msg, locked := s.vaultLockoutMessage(guard); locked {
		if !wasLockedOut {
			log.Print("web: vault locked after repeated failed passphrase attempts")
			s.notify("vault_lockout", "Vault locked after repeated failed passphrase attempts")
		}
		return http.StatusTooManyRequests, msg
	}
	switch {
	case errors.Is(err, vault.ErrWrongPassphrase):
		return http.StatusUnauthorized, "Wrong passphrase."
	case errors.Is(err, vault.ErrInvalidRecoveryKey):
		return http.StatusUnauthorized, "That recovery key is invalid or failed its checksum."
	case errors.Is(err, vault.ErrVaultIDMismatch):
		return http.StatusConflict, "The vault ID on disk does not match vault.pinned_id in config.toml."
	default:
		log.Printf("web: vault authentication failed: %v", err)
		return http.StatusInternalServerError, "Vault operation failed: " + err.Error()
	}
}

func rawMultipartFilename(part *multipart.Part) string {
	_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	return params["filename"]
}

// streamVaultMultipart reads multipart parts via r.MultipartReader() so large uploads stream
// directly into the vault cipher without ParseMultipartForm buffering them to RAM or /tmp.
func (s *Server) streamVaultMultipart(r *http.Request, targetDir string, storePart func(src io.Reader, meta vault.BlobMeta, thumb []byte) error) (int, []string, error) {
	if err := s.checkUploadSpace(targetDir); err != nil {
		return 0, nil, err
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return 0, nil, errors.New("expected a multipart file upload")
	}

	var notes string
	var tags []string
	var albumIDs []string
	var nextRelPath string
	var folderAlbums []string
	seenFolderAlbums := make(map[string]bool)
	var count int

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return count, folderAlbums, err
		}

		name := part.FormName()
		if part.FileName() == "" {
			val, readErr := io.ReadAll(io.LimitReader(part, 64<<10))
			_ = part.Close()
			if readErr != nil {
				return count, folderAlbums, readErr
			}
			switch name {
			case "notes":
				notes = strings.TrimSpace(string(val))
			case "tags":
				tags = parseVaultTags(string(val))
			case "album_id":
				if aid := strings.TrimSpace(string(val)); aid != "" && !containsString(albumIDs, aid) {
					albumIDs = append(albumIDs, aid)
				}
			case "relative_path":
				nextRelPath = string(val)
			}
			continue
		}

		relPath := nextRelPath
		nextRelPath = ""
		if relPath == "" {
			relPath = rawMultipartFilename(part)
		}
		folderAlbum := vault.AlbumNameForRelPath(relPath)
		filename := sanitizeUploadFilename(part.FileName())
		if folderAlbum != "" && (vault.IsOSJunkPath(relPath) || vault.IsOSJunkFile(filename)) {
			_ = part.Close()
			continue
		}

		var albumNames []string
		if folderAlbum != "" {
			albumNames = []string{folderAlbum}
			key := strings.ToLower(folderAlbum)
			if !seenFolderAlbums[key] {
				seenFolderAlbums[key] = true
				folderAlbums = append(folderAlbums, folderAlbum)
			}
		}

		var sniff [512]byte
		n, sniffErr := io.ReadFull(part, sniff[:])
		if sniffErr != nil && !errors.Is(sniffErr, io.EOF) && !errors.Is(sniffErr, io.ErrUnexpectedEOF) {
			_ = part.Close()
			return count, folderAlbums, sniffErr
		}
		mimeType, kind := vault.ClassifyMedia(filename, sniff[:n])

		var (
			src   io.Reader
			thumb []byte
			buf   []byte
		)
		if isVaultThumbCandidate(mimeType) {
			// Buffer small decodable images in memory to produce a thumbnail without ever writing
			// plaintext to disk; larger images fall straight through to chunked streaming.
			rest, readErr := io.ReadAll(io.LimitReader(part, int64(maxVaultThumbUploadBytes-n+1)))
			if readErr != nil {
				_ = part.Close()
				return count, folderAlbums, readErr
			}
			buf = make([]byte, n+len(rest))
			copy(buf, sniff[:n])
			copy(buf[n:], rest)
			clear(rest)

			if len(buf) <= maxVaultThumbUploadBytes {
				if generated, thumbErr := vault.GenerateThumbnailBytes(buf); thumbErr == nil {
					thumb = generated
				}
				src = bytes.NewReader(buf)
			} else {
				src = io.MultiReader(bytes.NewReader(buf), part)
			}
		} else {
			src = io.MultiReader(bytes.NewReader(sniff[:n]), part)
		}

		meta := vault.BlobMeta{
			Filename:   filename,
			MIME:       mimeType,
			AddedAt:    time.Now().UTC(),
			Notes:      notes,
			Tags:       tags,
			AlbumIDs:   albumIDs,
			AlbumNames: albumNames,
			Kind:       kind,
		}
		err = storePart(src, meta, thumb)
		clear(buf)
		_ = part.Close()
		if err != nil {
			return count, folderAlbums, err
		}
		count++
	}
	return count, folderAlbums, nil
}

func isVaultThumbCandidate(mimeType string) bool {
	return mimeType == "image/jpeg" || mimeType == "image/png" || mimeType == "image/gif"
}

func sanitizeUploadFilename(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\'' {
			return -1
		}
		if r == '\\' {
			return '/'
		}
		return r
	}, raw)
	base := strings.TrimSpace(filepath.Base(cleaned))
	if base == "" || base == "." || base == ".." || base == "/" || strings.ContainsAny(base, `/\`) {
		return "upload"
	}
	return base
}

func parseVaultTags(raw string) []string {
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	var out []string
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
	}
	return out
}

func normalizeVaultKindFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case vault.KindPhoto, vault.KindVideo, vault.KindFile:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "all"
	}
}

func collectVaultTags(entries []vault.Entry) []string {
	seen := make(map[string]bool)
	var out []string
	for _, e := range entries {
		for _, t := range e.Tags {
			if !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	sort.Strings(out)
	return out
}

func matchesVaultFilter(e vault.Entry, q, kind, tag string, favouritesOnly bool) bool {
	if favouritesOnly && !e.Favourite {
		return false
	}
	if kind != "all" && kind != "" && e.Kind != kind {
		return false
	}
	if tag != "" {
		found := false
		for _, t := range e.Tags {
			if strings.EqualFold(t, tag) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if q != "" {
		needle := strings.ToLower(q)
		if strings.Contains(strings.ToLower(e.Filename), needle) ||
			strings.Contains(strings.ToLower(e.Notes), needle) {
			return true
		}
		for _, t := range e.Tags {
			if strings.Contains(strings.ToLower(t), needle) {
				return true
			}
		}
		return false
	}
	return true
}

func shortenVaultID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func filePageNumber(r *http.Request) int {
	page, err := strconv.Atoi(r.FormValue("fpage"))
	if err != nil || page < 1 {
		return 1
	}
	return page
}

func vaultEntryDate(e vault.Entry) time.Time {
	if !e.CapturedAt.IsZero() {
		return e.CapturedAt
	}
	return e.AddedAt
}

func sortVaultEntriesByAdded(entries []vault.Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].AddedAt.Equal(entries[j].AddedAt) {
			return entries[i].AddedAt.After(entries[j].AddedAt)
		}
		return entries[i].ID < entries[j].ID
	})
}

func sortVaultMedia(entries []vault.Entry) {
	sort.Slice(entries, func(i, j int) bool {
		di, dj := vaultEntryDate(entries[i]), vaultEntryDate(entries[j])
		if !di.Equal(dj) {
			return di.After(dj)
		}
		if !entries[i].AddedAt.Equal(entries[j].AddedAt) {
			return entries[i].AddedAt.After(entries[j].AddedAt)
		}
		return entries[i].ID < entries[j].ID
	})
}

func filterVaultMediaAndFiles(entries []vault.Entry, albumID, query, kind, tag string, favouritesOnly bool) (media, files []vault.Entry) {
	for _, e := range entries {
		if albumID != "" && !containsString(e.AlbumIDs, albumID) {
			continue
		}
		if !matchesVaultFilter(e, query, kind, tag, favouritesOnly) {
			continue
		}
		if e.Kind == vault.KindPhoto || e.Kind == vault.KindVideo {
			media = append(media, e)
		} else {
			files = append(files, e)
		}
	}
	sortVaultMedia(media)
	sortVaultEntriesByAdded(files)
	return media, files
}

func vaultMediaMonths(media []vault.Entry) []store.MonthCount {
	var months []store.MonthCount
	for _, e := range media {
		d := vaultEntryDate(e)
		label := ""
		if !d.IsZero() {
			label = d.UTC().Format("2006-01")
		}
		if len(months) > 0 && months[len(months)-1].Month == label {
			months[len(months)-1].Count++
		} else {
			months = append(months, store.MonthCount{Month: label, Count: 1})
		}
	}
	return months
}

func vaultCellsURL(albumID, query, kind, tag string, favouritesOnly bool) string {
	vals := url.Values{}
	if albumID != "" {
		vals.Set("album", albumID)
	}
	if query != "" {
		vals.Set("q", query)
	}
	if kind != "" && kind != "all" {
		vals.Set("kind", kind)
	}
	if tag != "" {
		vals.Set("tag", tag)
	}
	if favouritesOnly {
		vals.Set("favourites", onlyFavourites)
	}
	if encoded := vals.Encode(); encoded != "" {
		return "/vault/cells?" + encoded
	}
	return "/vault/cells"
}

func vaultItemViewFor(e vault.Entry) vaultItemView {
	date := vaultEntryDate(e)
	return vaultItemView{
		ID:          e.ID,
		Filename:    e.Filename,
		MIME:        e.MIME,
		Kind:        e.Kind,
		SizeLabel:   humanBytes(int64(e.Size)),
		AddedLabel:  humanTime(e.AddedAt),
		DateLabel:   humanDate(date),
		Notes:       e.Notes,
		Tags:        e.Tags,
		TagsCSV:     strings.Join(e.Tags, ", "),
		AlbumIDs:    e.AlbumIDs,
		AlbumIDsCSV: strings.Join(e.AlbumIDs, ","),
		HasThumb:    e.HasThumb,
		IsPhoto:     e.Kind == vault.KindPhoto,
		IsVideo:     e.Kind == vault.KindVideo,
		FromLib:     e.SourceMediaKey != "",
		Favourite:   e.Favourite,
	}
}

func formatVaultRemaining(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	secs := int(d.Round(time.Second).Seconds())
	mins := secs / 60
	rem := secs % 60
	if mins == 0 {
		return fmt.Sprintf("%ds", rem)
	}
	if rem == 0 {
		return fmt.Sprintf("%dm", mins)
	}
	return fmt.Sprintf("%dm %ds", mins, rem)
}

func redirectVault(w http.ResponseWriter, r *http.Request, kind, message string) {
	setVaultNoStoreHeaders(w)
	http.Redirect(w, r, "/vault?"+url.Values{kind: {message}}.Encode(), http.StatusSeeOther)
}

func redirectVaultWithAlbum(w http.ResponseWriter, r *http.Request, sess *vault.Session, returnAlbum, kind, message string) {
	setVaultNoStoreHeaders(w)
	if returnAlbum != "" && sess != nil {
		if albums, err := sess.ListAlbums(); err == nil {
			for _, a := range albums {
				if a.ID == returnAlbum {
					http.Redirect(w, r, "/vault?"+url.Values{"album": {a.ID}, kind: {message}}.Encode(), http.StatusSeeOther)
					return
				}
			}
		}
	}
	redirectVault(w, r, kind, message)
}

// redirectVaultWithFilters returns to the vault keeping the validated album and the filters the
// cell was rendered under. The album must still exist; everything else is passed through the
// query parser as it was.
func (s *Server) redirectVaultWithFilters(w http.ResponseWriter, r *http.Request, sess *vault.Session, kind, message string) {
	setVaultNoStoreHeaders(w)
	vals := url.Values{kind: {message}}

	returnAlbum := strings.TrimSpace(r.FormValue("return_album"))
	if returnAlbum != "" && sess != nil {
		if albums, err := sess.ListAlbums(); err == nil {
			for _, a := range albums {
				if a.ID == returnAlbum {
					vals.Set("album", a.ID)
					break
				}
			}
		}
	}
	if q := strings.TrimSpace(r.FormValue("return_q")); q != "" {
		vals.Set("q", q)
	}
	if k := normalizeVaultKindFilter(r.FormValue("return_kind")); k != "all" {
		vals.Set("kind", k)
	}
	if tag := strings.TrimSpace(r.FormValue("return_tag")); tag != "" {
		vals.Set("tag", tag)
	}
	if r.FormValue("return_favourites") == onlyFavourites {
		vals.Set("favourites", onlyFavourites)
	}
	http.Redirect(w, r, "/vault?"+vals.Encode(), http.StatusSeeOther)
}

func writeVaultJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}
