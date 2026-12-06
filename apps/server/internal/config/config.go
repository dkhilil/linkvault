// Package config reads the server's settings from the environment. It uses
// the same variables as the Next.js app, so one .env serves both.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	Port        string
	NextURL     *url.URL // where requests this server doesn't handle yet go
	DatabaseURL string

	Secret  string   // NEXTAUTH_SECRET
	AuthURL *url.URL // NEXTAUTH_URL, the base of the /api/v1/auth routes

	// Email is enabled when both are set (EMAIL_SERVER is a nodemailer-style smtp(s):// URL).
	EmailFrom   string
	EmailServer string
	// Directory of the email templates shared with the Next.js app.
	TemplatesDir string

	// INSTANCE_VERSION reported to clients: the Next.js app's package.json
	// version, which the mobile apps use to tell what the server supports.
	Version string

	Public PublicSettings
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
}

func (c *Config) EmailEnabled() bool { return c.EmailFrom != "" && c.EmailServer != "" }

// SecureCookies is next-auth's rule: secure cookies when NEXTAUTH_URL is https.
func (c *Config) SecureCookies() bool { return c.AuthURL.Scheme == "https" }

// Load reads the environment. WEB_DIR (default apps/web, relative to the
// working directory) is the Next.js app, whose package.json version and email
// templates this server shares.
func Load() (*Config, error) {
	webDir := env("WEB_DIR", "apps/web")
	c := &Config{
		Port:         env("PORT", "3000"),
		DatabaseURL:  os.Getenv("DATABASE_URL"),
		Secret:       os.Getenv("NEXTAUTH_SECRET"),
		EmailFrom:    os.Getenv("EMAIL_FROM"),
		EmailServer:  os.Getenv("EMAIL_SERVER"),
		TemplatesDir: filepath.Join(webDir, "templates"),
		Public:       LoadPublic(os.Getenv),
	}

	var errs []error

	version, err := packageVersion(filepath.Join(webDir, "package.json"))
	if err != nil {
		errs = append(errs, fmt.Errorf("instance version: %w (set WEB_DIR to the apps/web directory)", err))
	}
	c.Version = version

	nextURL, err := url.Parse(env("NEXT_URL", "http://127.0.0.1:3001"))
	if err != nil {
		errs = append(errs, errors.New("NEXT_URL is not a valid URL"))
	}
	c.NextURL = nextURL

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
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}

	var n float64
	lower := strings.ToLower(value)
	if base, ok := map[string]int{"0x": 16, "0o": 8, "0b": 2}[lower[:min(2, len(lower))]]; ok {
		i, err := strconv.ParseUint(lower[2:], base, 64)
		if err != nil {
			return nil
		}
		n = float64(i)
	} else {
		f, err := strconv.ParseFloat(value, 64)
		// ParseFloat also accepts forms JavaScript doesn't, like "inf" and "1_000".
		if err != nil || strings.ContainsAny(value, "_iInN") {
			return nil
		}
		n = f
	}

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
