package config

import (
	"fmt"
	"strconv"
)

// BackupConfig is the per-user Google Drive backup. Users can connect their
// Drive only when the OAuth client is configured.
type BackupConfig struct {
	ClientID     string // GOOGLE_DRIVE_CLIENT_ID
	ClientSecret string // GOOGLE_DRIVE_CLIENT_SECRET
	// Schedule is BACKUP_SCHEDULE, a cron expression in the server's time
	// zone ("0 3 * * *" by default), checked when the server starts.
	Schedule string
	// Keep is BACKUP_KEEP (14 by default): how many backup files are kept,
	// and for how many days a file deleted here stays on Drive.
	Keep int
}

// Enabled reports whether the OAuth client is configured.
func (b BackupConfig) Enabled() bool { return b.ClientID != "" && b.ClientSecret != "" }

func loadBackup(getenv func(string) string) (BackupConfig, error) {
	b := BackupConfig{
		ClientID:     getenv("GOOGLE_DRIVE_CLIENT_ID"),
		ClientSecret: getenv("GOOGLE_DRIVE_CLIENT_SECRET"),
		Schedule:     getenv("BACKUP_SCHEDULE"),
		Keep:         14,
	}
	if b.Schedule == "" {
		b.Schedule = "0 3 * * *"
	}
	if raw := getenv("BACKUP_KEEP"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return b, fmt.Errorf("BACKUP_KEEP must be a whole number of at least 1, got %q", raw)
		}
		b.Keep = n
	}
	return b, nil
}
