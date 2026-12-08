package config

import (
	"strings"
	"testing"
)

func TestLoadBackup(t *testing.T) {
	b, err := loadBackup(getenv(nil))
	if err != nil || b != (BackupConfig{Schedule: "0 3 * * *", Keep: 14}) || b.Enabled() {
		t.Errorf("defaults: %+v, %v", b, err)
	}

	b, err = loadBackup(getenv(map[string]string{
		"GOOGLE_DRIVE_CLIENT_ID":     "id.apps.googleusercontent.com",
		"GOOGLE_DRIVE_CLIENT_SECRET": "secret",
		"BACKUP_SCHEDULE":            "30 1 * * 1-5",
		"BACKUP_KEEP":                "7",
	}))
	want := BackupConfig{ClientID: "id.apps.googleusercontent.com", ClientSecret: "secret", Schedule: "30 1 * * 1-5", Keep: 7}
	if err != nil || b != want || !b.Enabled() {
		t.Errorf("all set: %+v, %v", b, err)
	}

	if b, _ := loadBackup(getenv(map[string]string{"GOOGLE_DRIVE_CLIENT_ID": "id"})); b.Enabled() {
		t.Error("enabled without a client secret")
	}

	for _, keep := range []string{"0", "-1", "two", "1.5"} {
		_, err := loadBackup(getenv(map[string]string{"BACKUP_KEEP": keep}))
		if err == nil || !strings.Contains(err.Error(), "BACKUP_KEEP") {
			t.Errorf("BACKUP_KEEP=%s: %v", keep, err)
		}
	}
}

func TestLoadPublicGoogleDriveBackup(t *testing.T) {
	both := map[string]string{"GOOGLE_DRIVE_CLIENT_ID": "id", "GOOGLE_DRIVE_CLIENT_SECRET": "secret"}
	if !LoadPublic(getenv(both)).GoogleDriveBackup {
		t.Error("not enabled with a client id and secret")
	}
	for _, env := range []map[string]string{{"GOOGLE_DRIVE_CLIENT_ID": "id"}, {"GOOGLE_DRIVE_CLIENT_SECRET": "secret"}} {
		if LoadPublic(getenv(env)).GoogleDriveBackup {
			t.Errorf("%v: enabled", env)
		}
	}
}
