package web

import (
	"context"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
	"gpb/internal/engine"
	"gpb/internal/homeassistant"
	"gpb/internal/store"
	"gpb/internal/syncer"
	"gpb/internal/thumbs"
)

const defaultNoVNCDir = "/usr/share/novnc"

// Notifier is the outbound alert hook. It is declared here because this is where it is
// consumed; the daemon supplies the implementation.
type Notifier func(event, detail string)

// Runs is the sync engine as the UI needs it: start work, say what is already running, and say
// how far it has got. Declaring it here rather than importing the daemon's concrete runner keeps
// the dependency pointing one way — the daemon builds the web server, never the reverse.
type Runs interface {
	StartSync(reason string) error
	StartRefresh(reason string) error
	StartAlbumListing(albumID, reason string) error
	StartLinking(reason string) error
	Activity() string
	Progress() syncer.Progress
	SeparateCopies() (syncer.Linking, bool)
}

// MQTTBridge is the Home Assistant bridge as the settings page needs it: something that can say
// how it is getting on with the broker, and be told to try again with whatever was just saved.
type MQTTBridge interface {
	Status() homeassistant.Status
	Reload()
}

// GoogleSession is the browser-held login as the pages need it: what state it is in, and a way
// to prod it. Declared here for the same reason Runs is — and it is what lets the pages be
// photographed, and one day tested, in a state no test can drive a real browser into.
type GoogleSession interface {
	Status() auth.Status
	Warmup(ctx context.Context) (*auth.Session, error)
}

// LoginBrowser is the headful Google login the reauth page drives. An interface for the same
// reason GoogleSession is: no test can spawn a real browser, and whether one is running — and
// whose it is — decides what every one of those handlers is allowed to do.
type LoginBrowser interface {
	Start(sessionID string) error
	Stop(reason string)
	Running() bool
	OwnedBy(sessionID string) bool
	Owner() string
	StartedAt() time.Time
	RemoteCanvas() bool
	WebsockifyAddr() string
	Available() error
	Touch()
}

// Deps are what a server needs to exist. A struct rather than six positional arguments:
// they are all pointers and interfaces, and a call site that reads NewServer(a, b, c, d, e, f)
// tells a reviewer nothing about which is which.
type Deps struct {
	Config        config.Config
	Auth          *auth.Manager
	Reauth        LoginBrowser
	Store         *store.Store
	Runs          Runs
	Notify        Notifier
	HomeAssistant MQTTBridge
	OnWarmup      func(err error)
	Recognition   Recognition
	Describer     Describer
}

type Server struct {
	cfg           config.Config
	vaultCfgMu    sync.Mutex
	vaultCfgInfo  os.FileInfo
	vaultCfg      config.Config
	auth          GoogleSession
	reauth        LoginBrowser
	store         *store.Store
	runs          Runs
	sessions      *sessionStore
	vaultSessions *vaultSessions
	guard         *loginGuard
	notify        Notifier
	onWarmup      func(err error)
	mqtt          MQTTBridge
	novncDir      string
	live          *hub
	thumbs        *thumbs.Cache
	// images is an interface rather than the concrete *engine.ImageSource so a test can exercise the
	// whole serving path — store row, cache, headers — without a Google session.
	images thumbs.Fetcher
	// recognition is search by description and faces.
	recognition Recognition
	// describer writes a few sentences about each backed-up picture.
	describer Describer
	// places turns a name into a box on the map; nil when no lookup is configured, and then
	// the Photos page offers no search.
	places PlaceFinder

	// wait is time.Sleep under another name, so a test can watch the delay being charged rather
	// than time it against a clock that also counts the password hashing it cannot control.
	wait func(time.Duration)

	// stop is stopTheProcess under another name. A test that exercised the real one would signal
	// the test binary and take the whole run down with it.
	stop func() error

	// freeBytes is syncer.FreeBytes under another name, so the invented library the README is
	// photographed against can invent its free space too. Measuring the real disk put the host's
	// spare terabytes into a picture of a made-up backup, and changed the file every time.
	freeBytes func(dir string) (uint64, error)

	// inContainer reports whether gpb is running inside a container runtime where loopback peer
	// addresses can represent proxied LAN traffic (e.g. Podman slirp4netns or Docker Desktop).
	inContainer func() bool
}

func NewServer(deps Deps) *Server {
	if deps.Notify == nil {
		deps.Notify = func(string, string) {}
	}
	return &Server{
		cfg:           deps.Config,
		auth:          deps.Auth,
		reauth:        deps.Reauth,
		store:         deps.Store,
		runs:          deps.Runs,
		sessions:      newSessionStore(deps.Store, deps.Config.Web.SessionIdleTTL.Duration),
		vaultSessions: newVaultSessions(),
		guard:         &loginGuard{},
		notify:        deps.Notify,
		onWarmup:      deps.OnWarmup,
		mqtt:          deps.HomeAssistant,
		novncDir:      noVNCDir(),
		live:          newHub(),
		thumbs:        thumbs.NewCache(deps.Config.ThumbCacheDir(), deps.Config.Thumbs.CacheMaxBytes),
		images:        engine.NewImageSource(deps.Auth, deps.Config.Thumbs.RequestsPerSecond, engine.GridBurst),
		places:        placeFinderFor(deps.Config.Places.LookupURL),
		recognition:   recognitionOrBothOff(deps),
		describer:     describerOrOff(deps),
		wait:          time.Sleep,
		stop:          stopTheProcess,
		freeBytes:     syncer.FreeBytes,
		inContainer:   detectContainer,
	}
}

func detectContainer() bool {
	if os.Getenv("container") != "" {
		return true
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /manifest.webmanifest", s.handleManifest)
	mux.Handle("GET /static/", staticHandler(http.FileServerFS(assets)))

	mux.HandleFunc("GET /login", s.handleLoginForm)
	mux.HandleFunc("POST /login", s.handleLoginSubmit)
	mux.Handle("POST /logout", s.requireSession(http.HandlerFunc(s.handleLogout)))

	mux.Handle("GET /{$}", s.requireSession(http.HandlerFunc(s.handleOverview)))
	mux.Handle("GET /albums", s.requireSession(http.HandlerFunc(s.handleAlbums)))
	mux.Handle("GET /photos", s.requireSession(http.HandlerFunc(s.handlePhotos)))
	mux.Handle("GET /photos/cells", s.requireSessionForFragment(http.HandlerFunc(s.handlePhotoCells)))

	mux.Handle("GET /people", s.requireSession(http.HandlerFunc(s.handlePeople)))
	mux.Handle("GET /people/{id}/cover", s.requireSession(http.HandlerFunc(s.handlePersonCover)))
	mux.Handle("POST /people/{id}/name", s.requireSession(http.HandlerFunc(s.handlePersonName)))
	mux.Handle("POST /people/{id}/hidden", s.requireSession(http.HandlerFunc(s.handlePersonHidden)))
	mux.Handle("POST /people/{id}/remove-photos", s.requireSession(http.HandlerFunc(s.handlePersonRemovePhotos)))
	mux.Handle("POST /people/merge", s.requireSession(http.HandlerFunc(s.handlePeopleMerge)))
	mux.Handle("POST /people/keep-apart", s.requireSession(http.HandlerFunc(s.handlePeopleKeepApart)))
	mux.Handle("POST /album/{id}/mode", s.requireSession(http.HandlerFunc(s.handleAlbumMode)))
	mux.Handle("POST /album/{id}/favourite", s.requireSession(http.HandlerFunc(s.handleAlbumFavourite)))
	mux.Handle("POST /album/{id}/item/{key}/favourite", s.requireSession(http.HandlerFunc(s.handleAlbumItemFavourite)))
	mux.Handle("POST /albums/refresh", s.requireSession(http.HandlerFunc(s.handleAlbumRefresh)))
	mux.Handle("POST /albums/local", s.requireSession(http.HandlerFunc(s.handleLocalAlbumCreate)))
	mux.Handle("POST /library", s.requireSession(http.HandlerFunc(s.handleLibrary)))
	mux.Handle("POST /sync", s.requireSession(http.HandlerFunc(s.handleSyncNow)))

	mux.Handle("GET /runs", s.requireSession(http.HandlerFunc(s.handleRuns)))
	mux.Handle("POST /runs/resume-videos", s.requireSession(http.HandlerFunc(s.handleResumeVideos)))

	mux.Handle("GET /ws", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveSocket)))
	mux.Handle("GET /live/nav", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveNav)))
	mux.Handle("GET /live/banner", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveSessionBanner)))
	mux.Handle("GET /live/overview", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveOverview)))
	mux.Handle("GET /live/runs/now", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveRunsNow)))
	mux.Handle("GET /live/runs/history", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveRunsHistory)))
	mux.Handle("GET /live/albums/now", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveAlbumsNow)))
	mux.Handle("GET /live/album/{id}/listing", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveAlbumListing)))
	mux.Handle("GET /live/reauth/status", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveReauthStatus)))
	mux.Handle("GET /live/reauth/actions", s.requireSessionForFragment(http.HandlerFunc(s.handleLiveReauthActions)))

	mux.Handle("GET /review", s.requireSession(http.HandlerFunc(s.handleReview)))
	mux.Handle("POST /review/resolve", s.requireSession(http.HandlerFunc(s.handleReviewResolve)))
	mux.Handle("POST /review/copies", s.requireSession(http.HandlerFunc(s.handleReviewRemoveCopies)))
	mux.Handle("POST /review/link", s.requireSession(http.HandlerFunc(s.handleReviewLinkCopies)))

	mux.Handle("GET /vault", s.requireSession(http.HandlerFunc(s.handleVault)))
	mux.Handle("GET /vault/cells", s.requireSessionForFragment(http.HandlerFunc(s.handleVaultCells)))
	mux.Handle("POST /vault/init", s.requireSession(http.HandlerFunc(s.handleVaultInit)))
	mux.Handle("POST /vault/unlock", s.requireSession(http.HandlerFunc(s.handleVaultUnlock)))
	mux.Handle("POST /vault/lock", s.requireSession(http.HandlerFunc(s.handleVaultLock)))
	mux.Handle("POST /vault/seal", s.requireSession(http.HandlerFunc(s.handleVaultSeal)))
	mux.Handle("POST /vault/upload", s.requireSession(http.HandlerFunc(s.handleVaultUpload)))
	mux.Handle("GET /vault/recover", s.requireSession(http.HandlerFunc(s.handleVaultRecoverForm)))
	mux.Handle("POST /vault/recover", s.requireSession(http.HandlerFunc(s.handleVaultRecover)))
	mux.Handle("POST /vault/recovery-ack", s.requireSession(http.HandlerFunc(s.handleVaultRecoveryAck)))
	mux.Handle("POST /vault/passwd", s.requireSession(http.HandlerFunc(s.handleVaultPasswd)))
	mux.Handle("POST /vault/rotate-recovery", s.requireSession(http.HandlerFunc(s.handleVaultRotateRecovery)))
	mux.Handle("POST /vault/verify", s.requireSession(http.HandlerFunc(s.handleVaultVerify)))
	mux.Handle("GET /vault/thumb/{id}", s.requireSession(http.HandlerFunc(s.handleVaultThumb)))
	mux.Handle("GET /vault/file/{id}", s.requireSession(http.HandlerFunc(s.handleVaultFile)))
	mux.Handle("GET /vault/item/{id}/edit", s.requireSession(http.HandlerFunc(s.handleVaultItemEdit)))
	mux.Handle("POST /vault/item/{id}/meta", s.requireSession(http.HandlerFunc(s.handleVaultItemMeta)))
	mux.Handle("POST /vault/item/{id}/favourite", s.requireSession(http.HandlerFunc(s.handleVaultItemFavourite)))
	mux.Handle("POST /vault/item/{id}/delete", s.requireSession(http.HandlerFunc(s.handleVaultItemDelete)))
	mux.Handle("POST /vault/albums", s.requireSession(http.HandlerFunc(s.handleVaultAlbumCreate)))
	mux.Handle("POST /vault/albums/{id}/rename", s.requireSession(http.HandlerFunc(s.handleVaultAlbumRename)))
	mux.Handle("POST /vault/albums/{id}/delete", s.requireSession(http.HandlerFunc(s.handleVaultAlbumDelete)))
	mux.Handle("GET /vault/albums/{id}/download", s.requireSession(http.HandlerFunc(s.handleVaultAlbumDownload)))
	mux.Handle("POST /vault/from-library", s.requireSession(http.HandlerFunc(s.handleVaultFromLibrary)))

	mux.Handle("GET /settings", s.requireSession(http.HandlerFunc(s.handleSettings)))
	mux.Handle("POST /settings", s.requireSession(http.HandlerFunc(s.handleSettingsSave)))
	mux.Handle("POST /settings/broker", s.requireSession(http.HandlerFunc(s.handleBrokerRedial)))
	mux.Handle("POST /settings/restart", s.requireSession(http.HandlerFunc(s.handleRestart)))
	mux.Handle("POST /settings/faces/delete", s.requireSession(http.HandlerFunc(s.handleFacesDelete)))
	mux.Handle("POST /settings/faces/start", s.requireSession(http.HandlerFunc(s.handleFacesStart)))
	mux.Handle("POST /settings/descriptions/delete", s.requireSession(http.HandlerFunc(s.handleDescriptionsDelete)))

	mux.Handle("GET /album/{id}", s.requireSession(http.HandlerFunc(s.handleAlbum)))
	mux.Handle("GET /album/{id}/cells", s.requireSessionForFragment(http.HandlerFunc(s.handleAlbumCells)))
	mux.Handle("POST /album/{id}/grid-mode", s.requireSession(http.HandlerFunc(s.handleAlbumModeFromGrid)))
	mux.Handle("POST /album/{id}/picks", s.requireSession(http.HandlerFunc(s.handlePicks)))
	mux.Handle("POST /album/{id}/refresh", s.requireSession(http.HandlerFunc(s.handleAlbumItemRefresh)))
	mux.Handle("POST /album/{id}/upload", s.requireSession(http.HandlerFunc(s.handleLocalAlbumUpload)))
	mux.Handle("POST /album/{id}/rename", s.requireSession(http.HandlerFunc(s.handleLocalAlbumRename)))
	mux.Handle("POST /album/{id}/delete", s.requireSession(http.HandlerFunc(s.handleLocalAlbumDelete)))
	mux.Handle("POST /album/{id}/remove-item", s.requireSession(http.HandlerFunc(s.handleLocalAlbumRemoveItem)))
	mux.Handle("GET /album/{id}/download", s.requireSession(http.HandlerFunc(s.handleAlbumDownload)))
	mux.Handle("GET /thumb/{key}", s.requireSession(http.HandlerFunc(s.handleThumb)))
	mux.Handle("GET /image/{key}", s.requireSession(http.HandlerFunc(s.handleImage)))
	mux.Handle("GET /album/{id}/cover", s.requireSession(http.HandlerFunc(s.handleAlbumCover)))

	// Mobile / JSON API v1 (Bearer token or session cookie).
	mux.HandleFunc("POST /api/v1/login", s.handleAPILogin)
	mux.Handle("POST /api/v1/logout", s.requireAPIAuth(http.HandlerFunc(s.handleAPILogout)))
	mux.Handle("GET /api/v1/status", s.requireAPIAuth(http.HandlerFunc(s.handleAPIStatus)))
	mux.Handle("POST /api/v1/sync", s.requireAPIAuth(http.HandlerFunc(s.handleAPISync)))
	mux.Handle("POST /api/v1/videos/resume", s.requireAPIAuth(http.HandlerFunc(s.handleAPIResumeVideos)))
	mux.Handle("GET /api/v1/photos", s.requireAPIAuth(http.HandlerFunc(s.handleAPIPhotos)))
	mux.Handle("GET /api/v1/photos/search", s.requireAPIAuth(http.HandlerFunc(s.handleAPIPhotoSearch)))
	mux.Handle("GET /api/v1/photos/{key}/info", s.requireAPIAuth(http.HandlerFunc(s.handleAPIPhotoInfo)))
	mux.Handle("GET /api/v1/people", s.requireAPIAuth(http.HandlerFunc(s.handleAPIPeople)))
	mux.Handle("PATCH /api/v1/people/{id}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIPersonPatch)))
	mux.Handle("PATCH /api/v1/items/{key}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIItemPatch)))
	mux.Handle("POST /api/v1/people/{id}/merge", s.requireAPIAuth(http.HandlerFunc(s.handleAPIPersonMerge)))
	mux.Handle("POST /api/v1/people/keep-apart", s.requireAPIAuth(http.HandlerFunc(s.handleAPIPeopleKeepApart)))
	mux.Handle("POST /api/v1/people/{id}/remove-photos", s.requireAPIAuth(http.HandlerFunc(s.handleAPIPersonRemovePhotos)))
	mux.Handle("GET /api/v1/albums", s.requireAPIAuth(http.HandlerFunc(s.handleAPIAlbumsList)))
	mux.Handle("POST /api/v1/albums", s.requireAPIAuth(http.HandlerFunc(s.handleAPIAlbumCreate)))
	mux.Handle("PATCH /api/v1/albums/{id}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIAlbumPatch)))
	mux.Handle("DELETE /api/v1/albums/{id}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIAlbumDelete)))
	mux.Handle("GET /api/v1/albums/{id}/items", s.requireAPIAuth(http.HandlerFunc(s.handleAPIAlbumItems)))
	mux.Handle("POST /api/v1/albums/{id}/upload", s.requireAPIAuth(http.HandlerFunc(s.handleAPIAlbumUpload)))
	mux.Handle("POST /api/v1/albums/{id}/items", s.requireAPIAuth(http.HandlerFunc(s.handleAPIAlbumAddItems)))
	mux.Handle("DELETE /api/v1/albums/{id}/items/{key}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIAlbumRemoveItem)))
	mux.Handle("GET /api/v1/albums/{id}/download", s.requireAPIAuth(http.HandlerFunc(s.handleAlbumDownload)))

	mux.Handle("GET /api/v1/review", s.requireAPIAuth(http.HandlerFunc(s.handleAPIReview)))
	mux.Handle("POST /api/v1/review/resolve", s.requireAPIAuth(http.HandlerFunc(s.handleAPIReviewResolve)))
	mux.Handle("POST /api/v1/review/copies", s.requireAPIAuth(http.HandlerFunc(s.handleAPIReviewRemoveCopies)))
	mux.Handle("POST /api/v1/review/link", s.requireAPIAuth(http.HandlerFunc(s.handleAPIReviewLinkCopies)))

	mux.Handle("GET /api/v1/vault/status", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultStatus)))
	mux.Handle("POST /api/v1/vault/init", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultInit)))
	mux.Handle("POST /api/v1/vault/unlock", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultUnlock)))
	mux.Handle("POST /api/v1/vault/lock", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultLock)))
	mux.Handle("POST /api/v1/vault/recover", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultRecover)))
	mux.Handle("POST /api/v1/vault/seal", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultSeal)))
	mux.Handle("POST /api/v1/vault/upload", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultUpload)))
	mux.Handle("GET /api/v1/vault/items", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultItems)))
	mux.Handle("PATCH /api/v1/vault/items/{id}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultItemPatch)))
	mux.Handle("DELETE /api/v1/vault/items/{id}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultItemDelete)))
	mux.Handle("GET /api/v1/vault/albums", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultAlbumsList)))
	mux.Handle("POST /api/v1/vault/albums", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultAlbumCreate)))
	mux.Handle("PATCH /api/v1/vault/albums/{id}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultAlbumPatch)))
	mux.Handle("DELETE /api/v1/vault/albums/{id}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultAlbumDelete)))
	mux.Handle("POST /api/v1/vault/albums/{id}/items", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultAlbumAddItems)))
	mux.Handle("DELETE /api/v1/vault/albums/{id}/items/{item_id}", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultAlbumRemoveItem)))
	mux.Handle("GET /api/v1/vault/albums/{id}/download", s.requireAPIAuth(http.HandlerFunc(s.handleVaultAlbumDownload)))
	mux.Handle("POST /api/v1/vault/from-library", s.requireAPIAuth(http.HandlerFunc(s.handleAPIVaultFromLibrary)))

	// /status was the Google page before it had a name. Notifications and bookmarks still point
	// at it, so it keeps answering — by sending the reader to where its contents now live.
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/reauth", http.StatusMovedPermanently)
	})
	mux.Handle("POST /warmup", s.requireSession(http.HandlerFunc(s.handleWarmup)))

	mux.Handle("GET /reauth", s.requireSession(http.HandlerFunc(s.handleReauthPage)))
	mux.Handle("POST /reauth/start", s.requireSession(http.HandlerFunc(s.handleReauthStart)))
	mux.Handle("POST /reauth/stop", s.requireSession(http.HandlerFunc(s.handleReauthStop)))
	mux.Handle("GET /reauth/ws", s.requireSession(http.HandlerFunc(s.handleReauthSocket)))
	mux.Handle("GET /novnc/", s.requireSession(http.StripPrefix("/novnc/", http.FileServer(http.Dir(s.novncDir)))))

	protection := http.NewCrossOriginProtection()
	return protection.Handler(mux)
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	defer s.LockAllVaults()

	server := &http.Server{
		Addr:              s.cfg.Web.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go s.watchForChanges(ctx)
	go s.sweepVaultSessions(ctx)

	go func() {
		<-ctx.Done()
		s.live.closeAll()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(shutdownCtx)
	}()

	if err := s.serve(server); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// serve refuses to start rather than falling back to plain http when the certificate cannot be
// had. Quietly serving the thing the user turned off would be the one failure they would never
// notice, and the settings page has already tried the certificate once, when it was saved — so
// the only way to reach this is a file that has moved since.
func (s *Server) serve(server *http.Server) error {
	if !s.cfg.Web.TLS.Enabled() {
		return server.ListenAndServe()
	}

	certFile, keyFile, err := certificateFor(s.cfg, time.Now())
	if err != nil {
		return err
	}
	log.Printf("web: serving https with the certificate at %s", certFile)
	return server.ListenAndServeTLS(certFile, keyFile)
}

type contextKey string

const sessionContextKey contextKey = "gpb.session"

func (s *Server) requireSession(next http.Handler) http.Handler {
	return s.guardedBySession(next, s.rejectUnauthenticated)
}

// requireSessionForFragment guards what a page fetches for itself rather than navigates to. A
// redirect there is followed by fetch() without anyone noticing, and the login page it lands on
// is swapped into the region — which after a restart turned every region on an open page into a
// login form stacked one above the next. A status the script can read sends the reader to the
// login page as a page.
func (s *Server) requireSessionForFragment(next http.Handler) http.Handler {
	return s.guardedBySession(next, func(w http.ResponseWriter, r *http.Request) {
		s.clearSessionCookie(w)
		http.Error(w, "not authenticated", http.StatusUnauthorized)
	})
}

func (s *Server) requireAPIAuth(next http.Handler) http.Handler {
	return s.guardedBySession(next, func(w http.ResponseWriter, r *http.Request) {
		writeVaultJSON(w, http.StatusUnauthorized, map[string]string{"error": "not authenticated"})
	})
}

func (s *Server) guardedBySession(next http.Handler, reject http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ""
		if cookie, err := r.Cookie(s.sessionCookieName()); err == nil && cookie.Value != "" {
			token = cookie.Value
		} else if authz := strings.TrimSpace(r.Header.Get("Authorization")); len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
			token = strings.TrimSpace(authz[7:])
		}
		if token == "" || !s.sessions.touch(token) {
			reject(w, r)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionContextKey, token)))
	})
}

func (s *Server) rejectUnauthenticated(w http.ResponseWriter, r *http.Request) {
	s.clearSessionCookie(w)
	if r.Method != http.MethodGet {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, "/login?next="+r.URL.EscapedPath(), http.StatusSeeOther)
}

func sessionIDFrom(r *http.Request) string {
	id, _ := r.Context().Value(sessionContextKey).(string)
	return id
}

// passwordHash re-reads the config file so `gpb passwd` takes effect without restarting
// the daemon. It is consulted only on the two password prompts, weeks apart.
func (s *Server) passwordHash() string {
	cfg, err := config.Load(s.cfg.DataDir())
	if err != nil {
		log.Printf("web: re-reading the config for the password hash: %v", err)
		return s.cfg.Web.PasswordHash
	}
	return cfg.Web.PasswordHash
}

func staticHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	raw, err := fs.ReadFile(assets, "static/manifest.webmanifest")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(raw)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(string(s.auth.Status().State) + "\n"))
}

func noVNCDir() string {
	if dir := os.Getenv("GPB_NOVNC_DIR"); dir != "" {
		return dir
	}
	return defaultNoVNCDir
}
