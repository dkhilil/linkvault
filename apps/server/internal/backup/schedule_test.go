package backup

import (
	"testing"
	"time"
)

func TestScheduleNext(t *testing.T) {
	riga, err := time.LoadLocation("Europe/Riga")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 8, 12, 30, 0, 0, time.UTC) // a Tuesday
	cases := []struct {
		expr string
		loc  *time.Location
		from time.Time
		want time.Time
	}{
		{"0 3 * * *", time.UTC, from, time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)},
		{"0 3 * * *", time.UTC, time.Date(2026, 12, 9, 2, 59, 59, 0, time.UTC), time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)},
		// Strictly after.
		{"0 3 * * *", time.UTC, time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)},
		{"*/15 * * * *", time.UTC, from, time.Date(2026, 12, 8, 12, 45, 0, 0, time.UTC)},
		{"5,35 */6 * * *", time.UTC, from, time.Date(2026, 12, 8, 12, 35, 0, 0, time.UTC)},
		{"0 0 1 * *", time.UTC, from, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"30 9 * * mon-fri", time.UTC, time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)},
		{"0 0 * * 7", time.UTC, from, time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)},
		// Both day fields restricted: either day.
		{"0 0 13 * fri", time.UTC, from, time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)},
		{"0 0 29 feb *", time.UTC, from, time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)},
		{"@daily", time.UTC, from, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)},
		{"@hourly", time.UTC, from, time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)},
		// In the server's time zone: 03:00 in Riga is 01:00 UTC in winter.
		{"0 3 * * *", riga, from, time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)},
		{"0 0 30 2 *", time.UTC, from, time.Time{}},
	}
	for _, c := range cases {
		s, err := ParseSchedule(c.expr, c.loc)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if got := s.Next(c.from); !got.Equal(c.want) {
			t.Errorf("%s after %s = %s, want %s", c.expr, c.from, got, c.want)
		}
	}
}

func TestParseScheduleErrors(t *testing.T) {
	for _, expr := range []string{"", "0 3 * *", "0 3 * * * *", "60 3 * * *", "0 24 * * *", "0 3 0 * *", "0 3 * 13 *",
		"0 3 * * 8", "a 3 * * *", "0 3-1 * * *", "*/0 * * * *", "0 3 * * mon-", "@nightly"} {
		if _, err := ParseSchedule(expr, time.UTC); err == nil {
			t.Errorf("%q accepted", expr)
		}
	}
}

func TestSealer(t *testing.T) {
	a, _ := newSealer("secret", "refresh token")
	sealed := a.seal([]byte("token"), "1")
	if plain, err := a.open(sealed, "1"); err != nil || string(plain) != "token" {
		t.Errorf("open = %q, %v", plain, err)
	}
	if again := a.seal([]byte("token"), "1"); again == sealed {
		t.Error("the same value sealed twice looks the same")
	}
	other, _ := newSealer("secret", "oauth state")
	rotated, _ := newSealer("another secret", "refresh token")
	tampered := sealed[:len(sealed)-2] + "AA"
	for name, try := range map[string]func() ([]byte, error){
		"another owner":   func() ([]byte, error) { return a.open(sealed, "2") },
		"another purpose": func() ([]byte, error) { return other.open(sealed, "1") },
		"another secret":  func() ([]byte, error) { return rotated.open(sealed, "1") },
		"tampered":        func() ([]byte, error) { return a.open(tampered, "1") },
		"garbage":         func() ([]byte, error) { return a.open("v1.!!", "1") },
	} {
		if _, err := try(); err != errUnsealable {
			t.Errorf("%s: %v", name, err)
		}
	}
}
