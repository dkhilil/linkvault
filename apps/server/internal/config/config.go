// Package config reads the server's settings from the environment. The
// variable names are the ones the Next.js app used before (NEXTAUTH_*,
// NEXT_PUBLIC_*), so existing .env files keep working.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

type Config struct {
	Port        string
	DatabaseURL string

	Secret  string   // NEXTAUTH_SECRET
	AuthURL *url.URL // NEXTAUTH_URL, the base of the /api/v1/auth routes

	// AdminID is the administrator's user id, Number(NEXT_PUBLIC_ADMIN || 1)
	// as in the Next.js app: NaN, so nobody, when the variable isn't a number.
	AdminID float64

	// PaginationTake is the page size of link and tag lists,
	// Number(PAGINATION_TAKE_COUNT) || 50.
	PaginationTake int

	// Storage is where preserved files are kept.
	Storage StorageConfig

	// Email is enabled when both are set (EMAIL_SERVER is a nodemailer-style smtp(s):// URL).
	EmailFrom   string
	EmailServer string
	// Directory of the email templates (apps/server/templates).
	TemplatesDir string

	// UIDir is the web UI build (UI_DIR, default apps/ui/dist), served for
	// every path that isn't the API.
	UIDir string

	// INSTANCE_VERSION reported to clients: the version in the root
	// package.json, which the mobile apps use to tell what the server supports.
	Version string

	// Backup is the per-user Google Drive backup.
	Backup BackupConfig

	Public PublicSettings
}

// StorageConfig is a local folder, or an S3-compatible bucket when all four
// of SPACES_ENDPOINT, SPACES_REGION, SPACES_KEY and SPACES_SECRET are set.
type StorageConfig struct {
	// Dir is STORAGE_FOLDER (default "data") relative to the repository
	// root, which is this server's working directory.
	Dir string
	S3  *S3Config
}

type S3Config struct {
	Endpoint, Region, Key, Secret string
	Bucket                        string // SPACES_BUCKET_NAME
	ForcePathStyle                bool   // SPACES_FORCE_PATH_STYLE=true
}

func loadStorage() StorageConfig {
	s := StorageConfig{Dir: env("STORAGE_FOLDER", "data")}
	endpoint, region, key, secret := os.Getenv("SPACES_ENDPOINT"), os.Getenv("SPACES_REGION"), os.Getenv("SPACES_KEY"), os.Getenv("SPACES_SECRET")
	if endpoint != "" && region != "" && key != "" && secret != "" {
		s.S3 = &S3Config{
			Endpoint: endpoint, Region: region, Key: key, Secret: secret,
			Bucket:         os.Getenv("SPACES_BUCKET_NAME"),
			ForcePathStyle: os.Getenv("SPACES_FORCE_PATH_STYLE") == "true",
		}
	}
	return s
}

// PublicSettings are the settings the web app and the mobile apps read from
// /api/v1/config.
type PublicSettings struct {
	DisableRegistration       bool
	Admin                     *float64
	RSSPollingIntervalMinutes *float64
	EmailProvider             bool
	MaxFileBuffer             *float64
	UserContentDomain         string
	Demo                      bool
	DemoUsername              string
	DemoPassword              string
	PostHogKey                string
	PostHogHost               string
	// GoogleDriveBackup is whether users can back up to Google Drive: the
	// OAuth client is configured (GOOGLE_DRIVE_CLIENT_ID and _SECRET).
	GoogleDriveBackup bool
	// Chat is whether users can chat with their bookmarks: a model provider
	// is configured (CHAT_API_KEY).
	Chat bool
}

func (c *Config) EmailEnabled() bool { return c.EmailFrom != "" && c.EmailServer != "" }

// SecureCookies is next-auth's rule: secure cookies when NEXTAUTH_URL is https.
func (c *Config) SecureCookies() bool { return c.AuthURL.Scheme == "https" }

// Load reads the environment. Relative paths are relative to the working
// directory, which is the repository root (/data in the container image).
func Load() (*Config, error) {
	c := &Config{
		Port:         env("PORT", "3000"),
		DatabaseURL:  os.Getenv("DATABASE_URL"),
		Secret:       os.Getenv("NEXTAUTH_SECRET"),
		EmailFrom:    os.Getenv("EMAIL_FROM"),
		EmailServer:  os.Getenv("EMAIL_SERVER"),
		TemplatesDir: filepath.Join("apps", "server", "templates"),
		UIDir:        env("UI_DIR", filepath.Join("apps", "ui", "dist")),
		Public:       LoadPublic(os.Getenv),
		AdminID:      js.Number(env("NEXT_PUBLIC_ADMIN", "1")),
		Storage:      loadStorage(),
	}
	c.PaginationTake = 50
	if n := jsNumber(os.Getenv("PAGINATION_TAKE_COUNT")); n != nil {
		c.PaginationTake = int(*n)
	}

	var errs []error

	backup, err := loadBackup(os.Getenv)
	if err != nil {
		errs = append(errs, err)
	}
	c.Backup = backup

	version, err := packageVersion("package.json")
	if err != nil {
		errs = append(errs, fmt.Errorf("instance version: %w (run the server from the repository root)", err))
	}
	c.Version = version

	authURL, err := url.Parse(os.Getenv("NEXTAUTH_URL"))
	if err != nil || authURL.Scheme == "" || authURL.Host == "" {
		errs = append(errs, errors.New("NEXTAUTH_URL must be an absolute URL, e.g. https://example.com/api/v1/auth"))
	} else {
		authURL.Path = strings.TrimSuffix(authURL.Path, "/")
	}
	c.AuthURL = authURL

	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is not set"))
	}
	if c.Secret == "" {
		errs = append(errs, errors.New("NEXTAUTH_SECRET is not set"))
	}

	return c, errors.Join(errs...)
}

func packageVersion(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil || pkg.Version == "" {
		return "", fmt.Errorf("%s has no version", path)
	}
	return pkg.Version, nil
}

// LoadPublic reads the public settings with getenv (os.Getenv outside tests).
func LoadPublic(getenv func(string) string) PublicSettings {
	demo := getenv("NEXT_PUBLIC_DEMO") == "true"
	s := PublicSettings{
		DisableRegistration:       getenv("NEXT_PUBLIC_DISABLE_REGISTRATION") == "true",
		Admin:                     jsNumber(getenv("NEXT_PUBLIC_ADMIN")),
		RSSPollingIntervalMinutes: jsNumber(getenv("NEXT_PUBLIC_RSS_POLLING_INTERVAL_MINUTES")),
		EmailProvider:             getenv("NEXT_PUBLIC_EMAIL_PROVIDER") == "true",
		MaxFileBuffer:             jsNumber(getenv("NEXT_PUBLIC_MAX_FILE_BUFFER")),
		UserContentDomain:         getenv("NEXT_PUBLIC_USER_CONTENT_DOMAIN"),
		Demo:                      demo,
		GoogleDriveBackup:         getenv("GOOGLE_DRIVE_CLIENT_ID") != "" && getenv("GOOGLE_DRIVE_CLIENT_SECRET") != "",
		Chat:                      getenv("CHAT_API_KEY") != "",
	}
	if demo {
		s.DemoUsername = getenv("NEXT_PUBLIC_DEMO_USERNAME")
		s.DemoPassword = getenv("NEXT_PUBLIC_DEMO_PASSWORD")
	}
	// Analytics are only configured when both are set.
	if key, host := getenv("POSTHOG_KEY"), getenv("POSTHOG_HOST"); key != "" && host != "" {
		s.PostHogKey, s.PostHogHost = key, host
	}
	return s
}

// jsNumber mirrors `Number(value) || null` in JavaScript: nil for unset,
// non-numeric, zero and non-finite values.
func jsNumber(value string) *float64 {
	n := js.Number(value)
	if n == 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return nil
	}
	return &n
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
