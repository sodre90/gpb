package config

import (
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	defaultDataDir   = "/data"
	defaultPhotosDir = "/photos"
	configFileName   = "config.toml"
)

// defaultMinFreeBytes is the free space a run refuses to eat into. It is deliberately generous:
// the pool shares its filesystem with whatever else the machine keeps there, and a backup is the
// one process on it that will consume every byte it is given. Zero, written by hand, turns the
// check off. The syncer enforces it and holds the same number as its own fallback; the two are
// kept honest by a test in internal/engine, where both packages are already in scope.
const (
	defaultMinFreeBytes        = 8 << 30
	defaultPhotoBatchSize      = 25
	defaultVideoBatchSize      = 5
	defaultVideoWorkers        = 1
	defaultVideoPause          = 10 * time.Second
	defaultMaxVideosPerRun     = 50
	defaultMaxVideoBytesPerRun = 5 << 30
	defaultVideoCooldown       = 24 * time.Hour
)

type Config struct {
	PhotosDir    string       `toml:"photos_dir"`
	Web          Web          `toml:"web"`
	Schedule     Schedule     `toml:"schedule"`
	Browser      Browser      `toml:"browser"`
	Limits       Limits       `toml:"limits"`
	Thumbs       Thumbs       `toml:"thumbs"`
	Places       Places       `toml:"places"`
	Search       Search       `toml:"search"`
	Faces        Faces        `toml:"faces"`
	Descriptions Descriptions `toml:"descriptions"`
	Notify       Notify       `toml:"notify"`
	MQTT         MQTT         `toml:"mqtt"`
	Vault        Vault        `toml:"vault"`

	dataDir string
}

// Vault configures the encrypted personal vault stored alongside the backup pool.
type Vault struct {
	Dir             string   `toml:"dir"`
	PinnedID        string   `toml:"pinned_id"`
	AutoLock        Duration `toml:"auto_lock"`
	AllowHTTPUnlock bool     `toml:"allow_http_unlock"`
}

func (v Vault) validate() error {
	if v.AutoLock.Duration < time.Minute {
		return fmt.Errorf("vault.auto_lock must be at least 1m")
	}
	pinned := strings.TrimSpace(v.PinnedID)
	if pinned != "" {
		b, err := hex.DecodeString(pinned)
		if err != nil || len(b) != 32 {
			return fmt.Errorf("vault.pinned_id must be 64 hex characters (32 bytes)")
		}
	}
	return nil
}

type Web struct {
	Listen         string   `toml:"listen"`
	ExternalURL    string   `toml:"external_url"`
	PasswordHash   string   `toml:"password_hash"`
	SessionIdleTTL Duration `toml:"session_idle_ttl"`
	TLS            TLS      `toml:"tls"`
}

// TLS is whether this UI is served over https and what with. It matters more here than the size
// of the thing suggests: the password typed into this page unlocks a Chrome profile that is a
// whole Google account, not a Photos-scoped token, and the session cookie behind it is a bearer
// token for the same. Over plain http both cross the LAN in the clear.
type TLS struct {
	Mode     TLSMode `toml:"mode"`
	CertFile string  `toml:"cert_file"`
	KeyFile  string  `toml:"key_file"`
}

type TLSMode string

const (
	TLSOff TLSMode = "off"
	// TLSSelfSigned is the case a home LAN is actually in: no CA, no domain name, and a
	// certificate this program makes for itself. It encrypts the wire and proves nothing about
	// who is on the other end of it, and the settings page says so rather than letting a browser
	// warning read as a fault.
	TLSSelfSigned TLSMode = "self-signed"
	TLSProvided   TLSMode = "provided"
)

func (t TLS) Enabled() bool {
	return t.Mode == TLSSelfSigned || t.Mode == TLSProvided
}

func (t TLS) Scheme() string {
	if t.Enabled() {
		return "https"
	}
	return "http"
}

// An empty mode is off rather than a fault: Validate runs on every load, and a config written
// before this setting existed keeps the default from Defaults — but one hand-edited to an empty
// string should still start the daemon rather than lock its owner out of the page that would fix
// it. A mode that is neither empty nor one of the three is a typo worth refusing.
func (t TLS) Validate() error {
	switch t.Mode {
	case "", TLSOff, TLSSelfSigned:
		return nil
	case TLSProvided:
		if strings.TrimSpace(t.CertFile) == "" || strings.TrimSpace(t.KeyFile) == "" {
			return fmt.Errorf("web.tls.mode is %q, so web.tls.cert_file and web.tls.key_file must both be set", t.Mode)
		}
		return nil
	}
	return fmt.Errorf("web.tls.mode %q is not one of off, self-signed or provided", t.Mode)
}

type Schedule struct {
	SyncAt            string   `toml:"sync_at"`
	KeepaliveInterval Duration `toml:"keepalive_interval"`
	// WarmupRetries is how soon a warmup that could not be made is tried again, in order, before
	// the daemon falls back to keepalive_interval. An empty list means only the keepalive tries
	// again.
	WarmupRetries []Duration `toml:"warmup_retries"`
}

// Browser is how long the warmup's Chrome is given. chromedp gives Chrome 20s to print its
// DevTools address and 10s more to answer on it, which a cold start on a NAS does not always
// make. Measured 2026-12-22 on the home server: both daemon starts that day failed their first
// warmup on one limit or the other, as did the 01:30 runs of 1 November, 1 December and
// 19 December. Each time that day, the same check made again by hand went through.
type Browser struct {
	// StartTimeout is how long Chrome has to print its DevTools address; chromedp's default is 20s.
	StartTimeout Duration `toml:"start_timeout"`
	// ConnectTimeout is how long it then has to answer on that address; chromedp's default is 10s.
	ConnectTimeout Duration `toml:"connect_timeout"`
	// WarmupTimeout is one whole attempt, page load included.
	WarmupTimeout Duration `toml:"warmup_timeout"`
}

type Limits struct {
	DownloadWorkers   int     `toml:"download_workers"`
	RequestsPerSecond float64 `toml:"requests_per_second"`
	// MinFreeBytes is the headroom a run refuses to eat into, and zero turns the check off
	// altogether. That is why the key must never be absent from a file this program writes:
	// Load decodes over Defaults, so a missing key keeps the floor, but a file saved without
	// the key would come back as no floor at all.
	MinFreeBytes        int64    `toml:"min_free_bytes"`
	PhotoBatchSize      int      `toml:"photo_batch_size"`
	VideoBatchSize      int      `toml:"video_batch_size"`
	VideoWorkers        int      `toml:"video_workers"`
	VideoPause          Duration `toml:"video_pause"`
	MaxVideosPerRun     int      `toml:"max_videos_per_run"`
	MaxVideoBytesPerRun int64    `toml:"max_video_bytes_per_run"`
	VideoCooldown       Duration `toml:"video_cooldown"`
}

type Thumbs struct {
	CacheMaxBytes     int64   `toml:"cache_max_bytes"`
	RequestsPerSecond float64 `toml:"requests_per_second"`
}

// Places is where a name typed into the Photos page's search is turned into a box on the map.
// It is the one server this program talks to that is not Google, and what it is sent is the
// name and nothing else. An empty URL turns the search off.
type Places struct {
	LookupURL string `toml:"lookup_url"`
}

type Notify struct {
	Command string `toml:"command"`
}

// MQTT is how this backup shows up in Home Assistant. An empty broker turns the whole thing off,
// which is why there is no separate enabled flag: a broker nobody set is a broker nobody wanted.
type MQTT struct {
	Broker   string `toml:"broker"`
	Username string `toml:"username"`
	Password string `toml:"password"`
	// TopicPrefix is where this program's own topics live. DiscoveryPrefix is where Home
	// Assistant looks for things announcing themselves, and is its setting rather than ours —
	// changing it here without changing it there means HA never sees any of this.
	TopicPrefix     string `toml:"topic_prefix"`
	DiscoveryPrefix string `toml:"discovery_prefix"`
}

func (m MQTT) Enabled() bool {
	return strings.TrimSpace(m.Broker) != ""
}

// BrokerURL is what the client is handed. Somebody setting this up thinks of their broker as an
// address, not a URL, so a bare host or host:port is completed rather than rejected — which is
// the difference between typing what you know and looking up what a scheme is called.
//
// It never carries a username or password, whatever was typed into the address. This string is
// logged on every dial and quoted back when the address will not parse, and the credentials are
// kept in their own fields by WithoutBrokerUserinfo.
func (m MQTT) BrokerURL() string {
	broker := withoutUserinfo(m.completedBroker())
	if broker == "" {
		return ""
	}

	parsed, err := url.Parse(broker)
	if err != nil {
		return broker
	}
	if parsed.Port() == "" {
		if port := defaultPortFor(parsed.Scheme); port != "" {
			parsed.Host = net.JoinHostPort(parsed.Host, port)
		}
	}
	return parsed.String()
}

func (m MQTT) completedBroker() string {
	broker := strings.TrimSpace(m.Broker)
	if broker == "" || strings.Contains(broker, "://") {
		return broker
	}
	return "tcp://" + broker
}

// WithoutBrokerUserinfo moves a username and password typed into the address into the fields
// meant for them. A broker's own documentation gives you a whole URL and that is what gets
// pasted — but the address is logged when it is dialled and rendered back into the settings form,
// while the password field beside it is never rendered back at all. The credentials go on
// working; they are only kept where the rest of the program already looks for them.
// An address too malformed to read loses its credentials rather than keeping them, since they
// were never going to work: the client parses the address the same way and declines to dial one
// it cannot read at all.
func (m MQTT) WithoutBrokerUserinfo() MQTT {
	broker := m.completedBroker()

	parsed, err := url.Parse(broker)
	if err != nil {
		if stripped := withoutUserinfo(broker); stripped != broker {
			m.Broker = stripped
		}
		return m
	}
	if parsed.User == nil {
		return m
	}

	m.Username = parsed.User.Username()
	if password, set := parsed.User.Password(); set {
		m.Password = password
	}
	parsed.User = nil
	m.Broker = parsed.String()
	return m
}

// withoutUserinfo cuts the credentials out of an address as text rather than by parsing it,
// because an address too malformed to parse is an address that gets quoted in a complaint about
// how malformed it is — and a password typed into it would be quoted with it.
func withoutUserinfo(broker string) string {
	scheme, rest, isURL := strings.Cut(broker, "://")
	if !isURL {
		return broker
	}

	authority, path, hasPath := strings.Cut(rest, "/")
	if _, afterCredentials, hasUserinfo := strings.Cut(authority, "@"); hasUserinfo {
		authority = afterCredentials
	}
	if hasPath {
		return scheme + "://" + authority + "/" + path
	}
	return scheme + "://" + authority
}

func defaultPortFor(scheme string) string {
	switch scheme {
	case "tcp", "mqtt":
		return "1883"
	case "ssl", "tls", "mqtts":
		return "8883"
	default:
		return ""
	}
}

func (m MQTT) validate() error {
	if !m.Enabled() {
		return nil
	}

	// Hostname rather than Host: completing a scheme with no address at all leaves ":1883",
	// which is a host as far as url is concerned and nowhere as far as a network is.
	parsed, err := url.Parse(m.BrokerURL())
	if err != nil || parsed.Hostname() == "" {
		return fmt.Errorf("mqtt.broker %q is not an address such as 192.168.1.10 or tcp://192.168.1.10:1883", m.BrokerURL())
	}
	if m.TopicPrefix == "" || m.DiscoveryPrefix == "" {
		return fmt.Errorf("mqtt.topic_prefix and mqtt.discovery_prefix cannot be empty while a broker is set")
	}
	// A wildcard in a topic we publish to is not a topic at all, and a subscription built from
	// one would listen to a great deal more than this program's own commands.
	if strings.ContainsAny(m.TopicPrefix+m.DiscoveryPrefix, "+#") {
		return fmt.Errorf("mqtt topic prefixes cannot contain + or #")
	}
	return nil
}

type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	d.Duration = parsed
	return nil
}

func (d Duration) MarshalText() ([]byte, error) {
	return []byte(d.String()), nil
}

func Defaults() Config {
	return Config{
		PhotosDir: defaultPhotosDir,
		Web: Web{
			Listen: ":8080",
			// No default: the address this UI answers on from outside the container is not
			// something the process can know, and a wrong one in a notification is worse than
			// none — it sends the user to a page that does not answer.
			ExternalURL:    "",
			SessionIdleTTL: Duration{30 * 24 * time.Hour},
			// Off, and written out as such: an install that upgrades into this feature must
			// answer on the address it always did until its owner says otherwise.
			TLS: TLS{Mode: TLSOff},
		},
		Schedule: Schedule{
			SyncAt:            "03:30",
			KeepaliveInterval: Duration{12 * time.Hour},
			WarmupRetries:     []Duration{{5 * time.Minute}, {15 * time.Minute}, {time.Hour}},
		},
		Browser: Browser{
			StartTimeout:   Duration{time.Minute},
			ConnectTimeout: Duration{30 * time.Second},
			WarmupTimeout:  Duration{2 * time.Minute},
		},
		Limits: Limits{
			DownloadWorkers:     3,
			RequestsPerSecond:   2.0,
			MinFreeBytes:        defaultMinFreeBytes,
			PhotoBatchSize:      defaultPhotoBatchSize,
			VideoBatchSize:      defaultVideoBatchSize,
			VideoWorkers:        defaultVideoWorkers,
			VideoPause:          Duration{defaultVideoPause},
			MaxVideosPerRun:     defaultMaxVideosPerRun,
			MaxVideoBytesPerRun: defaultMaxVideoBytesPerRun,
			VideoCooldown:       Duration{defaultVideoCooldown},
		},
		Thumbs: Thumbs{
			CacheMaxBytes:     1 << 30,
			RequestsPerSecond: 8.0,
		},
		Places: Places{
			LookupURL: "https://nominatim.openstreetmap.org/search",
		},
		Search: Search{Model: "embeddinggemma-2"},
		Faces:  Faces{Model: "buffalo_l"},
		Descriptions: Descriptions{Model: "mistral-5-nano", Language: "English",
			From: "23:00", Until: "07:00", Wake: true},
		MQTT: MQTT{
			// No default broker: a guess would either fail to connect or, worse, connect to
			// somebody else's. The prefixes are the conventional ones, and homeassistant is
			// what HA itself watches unless it has been told otherwise.
			TopicPrefix:     "gpb",
			DiscoveryPrefix: "homeassistant",
		},
		Vault: Vault{
			AutoLock: Duration{15 * time.Minute},
		},
	}
}

func DataDir() string {
	if dir := os.Getenv("GPB_DATA_DIR"); dir != "" {
		return dir
	}
	return defaultDataDir
}

func Path(dataDir string) string {
	return filepath.Join(dataDir, configFileName)
}

func Load(dataDir string) (Config, error) {
	cfg := Defaults()
	cfg.dataDir = dataDir

	path := Path(dataDir)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := cfg.Save(); err != nil {
			return cfg, fmt.Errorf("writing initial config: %w", err)
		}
		return cfg.withEnvOverrides(), nil
	}

	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return cfg, fmt.Errorf("reading %s: %w", path, err)
	}
	cfg.dataDir = dataDir
	cfg.MQTT = cfg.MQTT.WithoutBrokerUserinfo()
	return cfg.withEnvOverrides(), cfg.Validate()
}

func (c Config) withEnvOverrides() Config {
	if dir := os.Getenv("GPB_PHOTOS_DIR"); dir != "" {
		c.PhotosDir = dir
	}
	return c
}

// Validate is what stops a config being written that the daemon would then refuse to load.
// The web UI edits this file, and a saved setting that bricks the next start is worse than a
// rejected form.
func (c Config) Validate() error {
	if _, err := c.SyncTime(); err != nil {
		return err
	}
	if c.Limits.DownloadWorkers < 1 {
		return fmt.Errorf("limits.download_workers must be at least 1")
	}
	if c.Limits.RequestsPerSecond <= 0 || c.Thumbs.RequestsPerSecond <= 0 {
		return fmt.Errorf("requests_per_second must be positive")
	}
	if c.Limits.MinFreeBytes < 0 {
		return fmt.Errorf("limits.min_free_bytes cannot be negative; use 0 to keep no reserve at all")
	}
	if c.Limits.PhotoBatchSize < 0 {
		return fmt.Errorf("limits.photo_batch_size cannot be negative; use 0 or 1 to download photos individually")
	}
	if c.Limits.VideoBatchSize < 0 {
		return fmt.Errorf("limits.video_batch_size cannot be negative; use 0 or 1 to download videos individually")
	}
	if c.Limits.VideoWorkers < 1 {
		return fmt.Errorf("limits.video_workers must be at least 1")
	}
	if c.Limits.VideoPause.Duration < 0 {
		return fmt.Errorf("limits.video_pause cannot be negative")
	}
	if c.Limits.MaxVideosPerRun < 0 {
		return fmt.Errorf("limits.max_videos_per_run cannot be negative; use 0 for unlimited")
	}
	if c.Limits.MaxVideoBytesPerRun < 0 {
		return fmt.Errorf("limits.max_video_bytes_per_run cannot be negative; use 0 for unlimited")
	}
	if c.Limits.VideoCooldown.Duration < 0 {
		return fmt.Errorf("limits.video_cooldown cannot be negative")
	}
	if err := c.MQTT.validate(); err != nil {
		return err
	}
	if err := c.Search.validate(); err != nil {
		return err
	}
	if err := c.Faces.validate(); err != nil {
		return err
	}
	if err := c.Descriptions.validate(); err != nil {
		return err
	}
	if err := c.Web.TLS.Validate(); err != nil {
		return err
	}
	if err := c.Vault.validate(); err != nil {
		return err
	}
	if c.Schedule.KeepaliveInterval.Duration < time.Minute {
		return fmt.Errorf("schedule.keepalive_interval must be at least 1m")
	}
	for _, wait := range c.Schedule.WarmupRetries {
		if wait.Duration < time.Minute {
			return fmt.Errorf("schedule.warmup_retries entries must each be at least 1m")
		}
	}
	return c.Browser.validate()
}

func (b Browser) validate() error {
	timeouts := []struct {
		key   string
		value Duration
	}{
		{"start_timeout", b.StartTimeout},
		{"connect_timeout", b.ConnectTimeout},
		{"warmup_timeout", b.WarmupTimeout},
	}
	for _, timeout := range timeouts {
		if timeout.value.Duration < time.Second {
			return fmt.Errorf("browser.%s must be at least 1s", timeout.key)
		}
	}
	if b.WarmupTimeout.Duration <= b.StartTimeout.Duration+b.ConnectTimeout.Duration {
		return fmt.Errorf("browser.warmup_timeout must be longer than browser.start_timeout and browser.connect_timeout together")
	}
	return nil
}

func (c Config) SyncTime() (time.Time, error) {
	parsed, err := time.Parse("15:04", c.Schedule.SyncAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("schedule.sync_at %q is not HH:MM: %w", c.Schedule.SyncAt, err)
	}
	return parsed, nil
}

func (c Config) DataDir() string {
	if c.dataDir == "" {
		return defaultDataDir
	}
	return c.dataDir
}

func (c Config) ProfileDir() string {
	return filepath.Join(c.DataDir(), "profile")
}

// PoolDir is where the photos themselves land. Two parts of the program need to agree on it —
// the run that writes files there and the viewer that reads them back — so it is stated once.
func (c Config) PoolDir() string {
	return filepath.Join(c.PhotosDir, "pool")
}

// TLSDir holds the certificate this program makes for itself. Under the data dir because that
// directory is already 0700 for the Chrome profile's sake, and a private key wants exactly the
// same treatment.
func (c Config) TLSDir() string {
	return filepath.Join(c.DataDir(), "tls")
}

// ThumbCacheDir holds the grid's images. It sits under cache/ because that is exactly what
// it is: deleting it costs re-fetches and nothing else.
func (c Config) ThumbCacheDir() string {
	return filepath.Join(c.DataDir(), "cache", "thumbs")
}

// VaultDir is where encrypted vault blobs, vault.json, and index.gpbv live.
func (c Config) VaultDir() string {
	if c.Vault.Dir != "" {
		return c.Vault.Dir
	}
	return filepath.Join(c.PhotosDir, "vault")
}

// VaultDataDir sits under the private 0700 data directory and holds vault control
// state that must never live next to the encrypted blobs (exclusion.key,
// exclusions.dat, guard.json).
func (c Config) VaultDataDir() string {
	return filepath.Join(c.DataDir(), "vault")
}

func (c Config) HasPassword() bool {
	return c.Web.PasswordHash != ""
}

func (c Config) Save() error {
	dir := c.DataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	path := Path(dir)
	temporary := path + ".tmp"
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	if err := toml.NewEncoder(file).Encode(c); err != nil {
		file.Close()
		os.Remove(temporary)
		return err
	}
	if err := file.Close(); err != nil {
		os.Remove(temporary)
		return err
	}
	return os.Rename(temporary, path)
}

func (c *Config) SetPassword(password string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	c.Web.PasswordHash = hash
	return c.Save()
}
