// Package settings serves the instance settings clients read before signing
// in: /api/v1/config (web and mobile apps) and /api/v1/logins (sign-in options).
package settings

import (
	"net/http"

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
)

type Handler struct {
	Settings config.PublicSettings
	Version  string
}

func (h *Handler) Register(mux *http.ServeMux) {
	// Any method, like the Next.js routes these replace.
	mux.HandleFunc("/api/v1/config", h.config)
	mux.HandleFunc("/api/v1/logins", h.logins)
}

// Response of /api/v1/config. Unset values are null, never false or 0, which
// the mobile apps rely on.
type Config struct {
	DisableRegistration       *bool    `json:"DISABLE_REGISTRATION"`
	Admin                     *float64 `json:"ADMIN"`
	RSSPollingIntervalMinutes *float64 `json:"RSS_POLLING_INTERVAL_MINUTES"`
	EmailProvider             *bool    `json:"EMAIL_PROVIDER"`
	MaxFileBuffer             *float64 `json:"MAX_FILE_BUFFER"`
	UserContentDomain         *string  `json:"USER_CONTENT_DOMAIN"`
	InstanceVersion           string   `json:"INSTANCE_VERSION"`
	Demo                      *bool    `json:"DEMO"`
	DemoUsername              *string  `json:"DEMO_USERNAME"`
	DemoPassword              *string  `json:"DEMO_PASSWORD"`
	PostHogKey                *string  `json:"POSTHOG_KEY"`
	PostHogHost               *string  `json:"POSTHOG_HOST"`
	// LinkVault's own: always a boolean, so the web UI can hide the backup
	// settings page.
	GoogleDriveBackup bool `json:"GOOGLE_DRIVE_BACKUP"`
	// Likewise, so the web UI can show the chat.
	Chat bool `json:"CHAT"`
}

func trueOrNull(b bool) *bool {
	if !b {
		return nil
	}
	return &b
}

func stringOrNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (h *Handler) config(w http.ResponseWriter, r *http.Request) {
	s := h.Settings
	httpx.Response(w, http.StatusOK, Config{
		DisableRegistration:       trueOrNull(s.DisableRegistration),
		Admin:                     s.Admin,
		RSSPollingIntervalMinutes: s.RSSPollingIntervalMinutes,
		EmailProvider:             trueOrNull(s.EmailProvider),
		MaxFileBuffer:             s.MaxFileBuffer,
		UserContentDomain:         stringOrNull(s.UserContentDomain),
		InstanceVersion:           h.Version,
		Demo:                      trueOrNull(s.Demo),
		DemoUsername:              stringOrNull(s.DemoUsername),
		DemoPassword:              stringOrNull(s.DemoPassword),
		PostHogKey:                stringOrNull(s.PostHogKey),
		PostHogHost:               stringOrNull(s.PostHogHost),
		GoogleDriveBackup:         s.GoogleDriveBackup,
		Chat:                      s.Chat,
	})
}

func trueOrFalse(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (h *Handler) logins(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"credentialsEnabled":   "true",
		"emailEnabled":         trueOrFalse(h.Settings.EmailProvider),
		"registrationDisabled": trueOrFalse(h.Settings.DisableRegistration),
		"buttonAuths":          []any{},
	})
}
