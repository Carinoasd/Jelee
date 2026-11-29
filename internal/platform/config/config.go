package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Resources ResourcesConfig `json:"resources"`
	Access    AccessConfig    `json:"access"`
	Streaming StreamingConfig `json:"streaming"`
	Playback  PlaybackConfig  `json:"playback"`
	Stats     StatsConfig     `json:"stats"`
	// Compression is the gzip compression of non-media responses (G11.7).
	Compression           CompressionConfig `json:"compression"`
	Listen                string            `json:"listen"`
	AllowedHosts          []string          `json:"allowedHosts"`
	TrustedProxies        []string          `json:"trustedProxies"`
	DatabaseURL           string            `json:"-"`
	TMDBAPIKey            string            `json:"-"`
	MaxConnections        int32             `json:"maxConnections"`
	MaxStreams            int               `json:"maxStreams"`
	RequestTimeoutSeconds int               `json:"requestTimeoutSeconds"`
	EnableCatalog         bool              `json:"enableCatalog"`
	EnableDirect          bool              `json:"enableDirect"`
	EnableAccounts        bool              `json:"enableAccounts"`
	EnableMetrics         bool              `json:"enableMetrics"`
	EnableImages          bool              `json:"enableImages"`
	Images                ImagesConfig      `json:"images"`
	// Matroska is the optional embedded subtitle and font extraction (E4).
	Matroska MatroskaConfig `json:"matroska"`
	// SubtitleOCR derives SRT tracks from bitmap subtitles (G15.6); off by
	// default and only together with Matroska extraction.
	SubtitleOCR        SubtitleOCRConfig `json:"subtitleOcr"`
	Accounts           AccountsConfig    `json:"accounts"`
	EnableJobs         bool              `json:"enableJobs"`
	Jobs               JobsConfig        `json:"jobs"`
	EnableProbe        bool              `json:"enableProbe"`
	EnableFamilyIgnore bool              `json:"enableFamilyIgnore"`
	Logging            LoggingConfig     `json:"logging"`
	// Audit controls the audit retention purge (G46.9).
	Audit AuditConfig `json:"audit"`
	// Tracing selects the optional OTLP span exporter (G46.6).
	Tracing TracingConfig `json:"tracing"`
	// EnableNFOWrite lets job workers claim nfo_write jobs and run NFO commit
	// recovery. It is off by default and requires job rollout.
	EnableNFOWrite bool `json:"enableNFOWrite"`
	// EnableEmbeddedCovers copies embedded cover pictures (attached_pic
	// streams) of probed media into the image store at the end of a catalog
	// sync (G40.4). Off by default; it needs probe, images and a storeRoot.
	EnableEmbeddedCovers bool `json:"enableEmbeddedCovers"`
	// EnableChapterImages copies the chapter pictures a container already
	// stores (QuickTime/MP4 chapter picture tracks) of probed media into the
	// image store at the end of a catalog sync (G40.1). Off by default; it
	// needs probe, images and a storeRoot. Pictures are never generated from
	// video frames (ADR 0007: no ffmpeg).
	EnableChapterImages bool `json:"enableChapterImages"`
	// EnableImageFetch lets image_refresh jobs download remote artwork
	// (G40.9). Off by default, which is the local-only image mode: no image
	// request leaves the server and refresh jobs cannot be submitted. It
	// needs jobs, images and a storeRoot.
	EnableImageFetch bool `json:"enableImageFetch"`
	// WebDir is the built single-page frontend (for example web/dist). Empty
	// disables the frontend; the API is unaffected either way.
	WebDir string `json:"webDir"`
	// EnableCompat mounts the third-party client compatibility layer under
	// /compat. It is off by default.
	EnableCompat bool `json:"enableCompat"`
	// CompatServerID pins the server identifier reported by the compatibility
	// layer (32 lowercase hex digits). Empty derives a stable value from
	// allowedHosts.
	CompatServerID string `json:"compatServerId"`
	// CompatDeliveryTickets turns the compatibility layer's short-lived
	// delivery tickets (ADR 0015) on or off; unset is on (see
	// CompatTicketsEnabled). Off restores the exact earlier wire format and
	// behavior: no ticket in any answer, and a player that sends no
	// credential gets 401.
	CompatDeliveryTickets *bool `json:"compatDeliveryTickets,omitempty"`
	// EnableWebhooks runs the webhook deliverer and mounts its
	// administration API (G12). It requires accounts and a master key.
	EnableWebhooks bool           `json:"enableWebhooks"`
	Webhooks       WebhooksConfig `json:"webhooks"`
	// SetupTokenFile receives the one-time setup wizard token (G18) when
	// setup is incomplete at startup, with mode 0600. Empty prints the token
	// to standard error instead.
	SetupTokenFile string `json:"setupTokenFile"`
	// Dev is the developer mode section (G45); see DevConfig.
	Dev DevConfig `json:"dev"`
	// TMDB is the request budget of the TMDB adapter (G14.3).
	TMDB TMDBConfig `json:"tmdb"`
	// API is the rate limit, processing timeout and body ceiling of API
	// requests (G08.7).
	API APIConfig `json:"api"`
}

func Load() (Config, error) { return LoadWith(os.LookupEnv) }

// LoadWith keeps environment lookup injectable and never includes values in errors.
func LoadWith(lookup func(string) (string, bool)) (Config, error) {
	c := Config{Resources: DefaultResourcesConfig(), Access: DefaultAccessConfig(), Streaming: DefaultStreamingConfig(), Playback: DefaultPlaybackConfig(), Stats: DefaultStatsConfig(), Listen: "127.0.0.1:8097", AllowedHosts: []string{"localhost", "127.0.0.1", "::1"}, MaxConnections: defaultMaxConnections, MaxStreams: defaultMaxStreams, RequestTimeoutSeconds: 15, Accounts: DefaultAccountsConfig(), Jobs: DefaultJobsConfig(), Images: DefaultImagesConfig(), Matroska: DefaultMatroskaConfig(), SubtitleOCR: DefaultSubtitleOCRConfig(), Logging: DefaultLoggingConfig(), Audit: DefaultAuditConfig(), Webhooks: DefaultWebhooksConfig()}
	if path, ok := lookup("JELEE_CONFIG"); ok && path != "" {
		f, err := os.Open(path) //nolint:gosec // G304: the operator names the configuration file
		if err != nil {
			return c, errors.New("cannot read JELEE_CONFIG")
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 65537))
		if err != nil || len(data) > 65536 {
			return c, errors.New("configuration file exceeds the size limit or cannot be read")
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&c); err != nil {
			return c, errors.New("invalid configuration file")
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return c, errors.New("configuration must contain one JSON object")
		}
	}
	if value, ok := lookup("JELEE_DATABASE_URL"); ok {
		c.DatabaseURL = value
	}
	var tmdbErr error
	c.TMDBAPIKey, tmdbErr = loadTMDBKey(lookup)
	if tmdbErr != nil {
		return c, tmdbErr
	}
	if value, ok := lookup("JELEE_DATABASE_URL_FILE"); ok && value != "" {
		if c.DatabaseURL != "" {
			return c, errors.New("set only one database credential source")
		}
		f, err := os.Open(value) //nolint:gosec // G304: the operator names the secret file
		if err != nil {
			return c, errors.New("cannot read database credential file")
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 16385))
		if err != nil || len(data) > 16384 {
			return c, errors.New("invalid database credential file")
		}
		c.DatabaseURL = strings.TrimSpace(string(data))
	}
	if value, ok := lookup("JELEE_LISTEN"); ok {
		c.Listen = value
	}
	if value, ok := lookup("JELEE_ALLOWED_HOSTS"); ok {
		c.AllowedHosts = strings.Split(value, ",")
	}
	if value, ok := lookup("JELEE_COMPAT_SERVER_ID"); ok {
		c.CompatServerID = value
	}
	if value, ok := lookup("JELEE_COMPAT_DELIVERY_TICKETS"); ok {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return c, errors.New("invalid JELEE_COMPAT_DELIVERY_TICKETS")
		}
		c.CompatDeliveryTickets = &enabled
	}
	if value, ok := lookup("JELEE_WEB_DIR"); ok {
		c.WebDir = value
	}
	if value, ok := lookup("JELEE_SETUP_TOKEN_FILE"); ok {
		c.SetupTokenFile = value
	}
	if value, ok := lookup("JELEE_TRUSTED_PROXIES"); ok {
		c.TrustedProxies = nil
		if strings.TrimSpace(value) != "" {
			c.TrustedProxies = strings.Split(value, ",")
		}
	}
	for name, target := range map[string]*bool{"JELEE_ENABLE_CATALOG": &c.EnableCatalog, "JELEE_ENABLE_DIRECT": &c.EnableDirect, "JELEE_ENABLE_ACCOUNTS": &c.EnableAccounts, "JELEE_ENABLE_METRICS": &c.EnableMetrics, "JELEE_ENABLE_IMAGES": &c.EnableImages, "JELEE_ENABLE_JOBS": &c.EnableJobs, "JELEE_ENABLE_PROBE": &c.EnableProbe, "JELEE_ENABLE_EMBEDDED_COVERS": &c.EnableEmbeddedCovers, "JELEE_ENABLE_CHAPTER_IMAGES": &c.EnableChapterImages, "JELEE_ENABLE_IMAGE_FETCH": &c.EnableImageFetch, "JELEE_ENABLE_FAMILY_IGNORE": &c.EnableFamilyIgnore, "JELEE_ENABLE_NFO_WRITE": &c.EnableNFOWrite, "JELEE_COMPAT_ENABLED": &c.EnableCompat, "JELEE_ENABLE_WEBHOOKS": &c.EnableWebhooks} {
		if value, ok := lookup(name); ok {
			b, err := strconv.ParseBool(value)
			if err != nil {
				return c, fmt.Errorf("invalid %s", name)
			}
			*target = b
		}
	}
	if err := c.Dev.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if value, ok := lookup("JELEE_MAX_CONNECTIONS"); ok {
		n, err := strconv.ParseInt(value, 10, 32)
		if err != nil || n < 1 || n > maxConnectionsLimit {
			return c, errors.New("invalid JELEE_MAX_CONNECTIONS")
		}
		c.MaxConnections = int32(n)
	}
	if value, ok := lookup("JELEE_MAX_STREAMS"); ok {
		n, err := strconv.Atoi(value)
		if err != nil {
			return c, errors.New("invalid JELEE_MAX_STREAMS")
		}
		c.MaxStreams = n
	}
	if err := c.Accounts.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Jobs.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Images.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Matroska.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.SubtitleOCR.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Resources.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Access.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Streaming.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Playback.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Stats.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Compression.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.API.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Logging.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Audit.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Tracing.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.Webhooks.loadEnvironment(lookup); err != nil {
		return c, err
	}
	if err := c.TMDB.loadEnvironment(lookup); err != nil {
		return c, err
	}
	return c, c.Validate()
}

func (c Config) Validate() error {
	if err := c.Resources.Validate(); err != nil {
		return err
	}
	if err := c.Access.Validate(); err != nil {
		return err
	}
	if err := c.Streaming.Validate(); err != nil {
		return err
	}
	if err := c.Playback.Validate(); err != nil {
		return err
	}
	if err := c.Stats.Validate(); err != nil {
		return err
	}
	if err := c.Compression.Validate(); err != nil {
		return err
	}
	if err := c.API.Validate(c.RequestTimeoutSeconds); err != nil {
		return err
	}
	if err := c.Logging.Validate(); err != nil {
		return err
	}
	if err := c.Audit.Validate(); err != nil {
		return err
	}
	if err := c.Tracing.Validate(); err != nil {
		return err
	}
	if err := c.Dev.Validate(); err != nil {
		return err
	}
	if err := c.TMDB.Validate(); err != nil {
		return err
	}
	u, err := url.Parse(c.DatabaseURL)
	if err != nil || u == nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return errors.New("JELEE_DATABASE_URL must identify a PostgreSQL database")
	}
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil || net.ParseIP(host) == nil {
		return errors.New("listen must be an explicit IP address and port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return errors.New("invalid listen port")
	}
	if _, err := c.TrustedProxyPrefixes(); err != nil {
		return err
	}
	if c.TMDBAPIKey != "" && !validTMDBKey(c.TMDBAPIKey) {
		return errors.New("invalid TMDB_API_KEY")
	}
	if len(c.AllowedHosts) == 0 {
		return errors.New("allowedHosts cannot be empty")
	}
	for _, h := range c.AllowedHosts {
		if h == "" || strings.ContainsAny(h, " /\\@\r\n\t") || h != strings.ToLower(h) {
			return errors.New("invalid allowedHosts entry")
		}
	}
	if c.WebDir != "" && (!filepath.IsAbs(c.WebDir) || filepath.Clean(c.WebDir) != c.WebDir || strings.ContainsRune(c.WebDir, 0)) {
		return errors.New("webDir must be a clean absolute path")
	}
	if c.SetupTokenFile != "" && (!filepath.IsAbs(c.SetupTokenFile) || filepath.Clean(c.SetupTokenFile) != c.SetupTokenFile || strings.ContainsRune(c.SetupTokenFile, 0)) {
		return errors.New("setupTokenFile must be a clean absolute path")
	}
	if c.MaxConnections < 1 || c.MaxConnections > maxConnectionsLimit || c.MaxStreams < 1 || c.MaxStreams > maxStreamsLimit || c.RequestTimeoutSeconds < 1 || c.RequestTimeoutSeconds > 120 {
		return errors.New("concurrency or timeout is outside the supported range")
	}
	if c.CompatServerID != "" && !validCompatServerID(c.CompatServerID) {
		return errors.New("compatServerId must be 32 lowercase hex digits and not all zero")
	}
	if c.EnableDirect && !c.EnableCatalog {
		return errors.New("direct delivery requires catalog rollout")
	}
	if c.EnableAccounts {
		if err := c.Accounts.Validate(); err != nil {
			return err
		}
	}
	if c.EnableMetrics && !c.EnableAccounts {
		return errors.New("metrics require account rollout")
	}
	if c.Matroska.EnableExtraction {
		if !c.EnableCatalog || !c.EnableDirect {
			return errors.New("matroska extraction requires catalog and direct delivery rollout")
		}
		if err := c.Matroska.Validate(); err != nil {
			return err
		}
	}
	if c.SubtitleOCR.Enable {
		if !c.Matroska.EnableExtraction {
			return errors.New("subtitle OCR requires matroska extraction")
		}
		if err := c.SubtitleOCR.Validate(); err != nil {
			return err
		}
		// The two caches enforce their own bounds and must never share files.
		if within(c.SubtitleOCR.CacheRoot, c.Matroska.CacheRoot) || within(c.Matroska.CacheRoot, c.SubtitleOCR.CacheRoot) {
			return errors.New("subtitle OCR cacheRoot must be separate from the matroska cacheRoot")
		}
	}
	if c.EnableImages {
		if !c.EnableAccounts || !c.EnableCatalog {
			return errors.New("images require account and catalog rollout")
		}
		if err := c.Images.Validate(); err != nil {
			return err
		}
	}
	if c.EnableJobs {
		if !c.EnableAccounts {
			return errors.New("jobs require account rollout")
		}
		if err := c.Jobs.Validate(); err != nil {
			return err
		}
		if int(c.MaxConnections) < c.Jobs.Workers+2 {
			return errors.New("jobs require at least workers plus two database connections")
		}
	}
	if c.EnableFamilyIgnore && !c.EnableJobs {
		return errors.New("family ignore requires job rollout")
	}
	if c.EnableNFOWrite {
		if !c.EnableJobs {
			return errors.New("nfo write requires job rollout")
		}
		// The recovery loop and its lease renewal need a connection of their own.
		if int(c.MaxConnections) < c.Jobs.Workers+3 {
			return errors.New("nfo write requires at least workers plus three database connections")
		}
	}
	if c.EnableWebhooks {
		if !c.EnableAccounts {
			return errors.New("webhooks require account rollout")
		}
		if err := c.Webhooks.Validate(); err != nil {
			return err
		}
	}
	if c.EnableEmbeddedCovers {
		if !c.EnableProbe || !c.EnableImages || c.Images.StoreRoot == "" {
			return errors.New("embedded covers require probe, images and an image storeRoot")
		}
	}
	if c.EnableChapterImages {
		if !c.EnableProbe || !c.EnableImages || c.Images.StoreRoot == "" {
			return errors.New("chapter images require probe, images and an image storeRoot")
		}
	}
	if c.EnableImageFetch {
		if !c.EnableJobs || !c.EnableImages || c.Images.StoreRoot == "" {
			return errors.New("image fetch requires jobs, images and an image storeRoot")
		}
	}
	if c.EnableProbe {
		if !c.EnableJobs {
			return errors.New("probe requires job rollout")
		}
		if c.Jobs.DatabaseTimeoutSeconds >= 10 {
			return errors.New("probe database timeout must be shorter than its heartbeat interval")
		}
	}
	return nil
}

func (c Config) RequestTimeout() time.Duration {
	return time.Duration(c.RequestTimeoutSeconds) * time.Second
}

// CompatTicketsEnabled reports whether the compatibility layer issues and
// accepts delivery tickets: compatDeliveryTickets or
// JELEE_COMPAT_DELIVERY_TICKETS, on unless set to false.
func (c Config) CompatTicketsEnabled() bool {
	return c.CompatDeliveryTickets == nil || *c.CompatDeliveryTickets
}

func validCompatServerID(id string) bool {
	if len(id) != 32 || strings.Trim(id, "0") == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
