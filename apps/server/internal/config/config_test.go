package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestJSNumber(t *testing.T) {
	num := func(f float64) *float64 { return &f }
	cases := []struct {
		in   string
		want *float64
	}{
		{"", nil},
		{"5", num(5)},
		{" 7 ", num(7)},
		{"-5", num(-5)},
		{"1.5", num(1.5)},
		{".5", num(0.5)},
		{"5.", num(5)},
		{"1e3", num(1000)},
		{"0x10", num(16)},
		{"0X1f", num(31)},
		{"0b101", num(5)},
		{"0o17", num(15)},
		{"0", nil},
		{"-0", nil},
		{"0.0", nil},
		{"0x0", nil},
		{"abc", nil},
		{"5abc", nil},
		{"Infinity", nil},
		{"-Infinity", nil},
		{"inf", nil},
		{"NaN", nil},
		{"1e1000", nil},
		{"1_000", nil},
		{"0x", nil},
		{"-0x10", nil},
		{"0x1g", nil},
	}
	for _, tc := range cases {
		got := jsNumber(tc.in)
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("jsNumber(%q) = %v, want %v", tc.in, deref(got), deref(tc.want))
		}
	}
}

func deref(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

func getenv(env map[string]string) func(string) string {
	return func(key string) string { return env[key] }
}

func TestLoadPublic(t *testing.T) {
	num := func(f float64) *float64 { return &f }

	if got := LoadPublic(getenv(nil)); !reflect.DeepEqual(got, PublicSettings{}) {
		t.Errorf("empty environment: %+v", got)
	}

	got := LoadPublic(getenv(map[string]string{
		"NEXT_PUBLIC_DISABLE_REGISTRATION":         "true",
		"NEXT_PUBLIC_ADMIN":                        "1",
		"NEXT_PUBLIC_RSS_POLLING_INTERVAL_MINUTES": "15",
		"NEXT_PUBLIC_EMAIL_PROVIDER":               "true",
		"NEXT_PUBLIC_MAX_FILE_BUFFER":              "10",
		"NEXT_PUBLIC_USER_CONTENT_DOMAIN":          "https://content.example.com/view/",
		"NEXT_PUBLIC_DEMO":                         "true",
		"NEXT_PUBLIC_DEMO_USERNAME":                "demo",
		"NEXT_PUBLIC_DEMO_PASSWORD":                "demo-password",
		"POSTHOG_KEY":                              "phc_test",
		"POSTHOG_HOST":                             "https://eu.i.posthog.com",
	}))
	want := PublicSettings{
		DisableRegistration:       true,
		Admin:                     num(1),
		RSSPollingIntervalMinutes: num(15),
		EmailProvider:             true,
		MaxFileBuffer:             num(10),
		UserContentDomain:         "https://content.example.com/view/",
		Demo:                      true,
		DemoUsername:              "demo",
		DemoPassword:              "demo-password",
		PostHogKey:                "phc_test",
		PostHogHost:               "https://eu.i.posthog.com",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("all set:\n got %+v\nwant %+v", got, want)
	}

	// Only exactly "true" turns a flag on; the demo login is only public in demo mode.
	got = LoadPublic(getenv(map[string]string{
		"NEXT_PUBLIC_DISABLE_REGISTRATION": "TRUE",
		"NEXT_PUBLIC_EMAIL_PROVIDER":       "1",
		"NEXT_PUBLIC_DEMO":                 "false",
		"NEXT_PUBLIC_DEMO_USERNAME":        "demo",
		"NEXT_PUBLIC_DEMO_PASSWORD":        "demo-password",
	}))
	if !reflect.DeepEqual(got, PublicSettings{}) {
		t.Errorf("flags not \"true\": %+v", got)
	}

	for _, env := range []map[string]string{
		{"POSTHOG_KEY": "phc_test"},
		{"POSTHOG_HOST": "https://eu.i.posthog.com"},
	} {
		if got := LoadPublic(getenv(env)); got.PostHogKey != "" || got.PostHogHost != "" {
			t.Errorf("%v: PostHog configured as %q, %q", env, got.PostHogKey, got.PostHogHost)
		}
	}
}

func TestLoad(t *testing.T) {
	web := t.TempDir()
	if err := os.WriteFile(filepath.Join(web, "package.json"), []byte(`{"name": "web", "version": "2.13.1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEB_DIR", web)
	t.Setenv("DATABASE_URL", "postgresql://localhost/db")
	t.Setenv("NEXTAUTH_SECRET", "secret")
	t.Setenv("NEXTAUTH_URL", "https://example.com/api/v1/auth/")
	t.Setenv("NEXT_URL", "")
	t.Setenv("PORT", "")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != "2.13.1" || c.TemplatesDir != filepath.Join(web, "templates") || c.Port != "3000" {
		t.Errorf("Version %q, TemplatesDir %q, Port %q", c.Version, c.TemplatesDir, c.Port)
	}
	if c.AuthURL.String() != "https://example.com/api/v1/auth" || !c.SecureCookies() {
		t.Errorf("AuthURL %v, SecureCookies %v", c.AuthURL, c.SecureCookies())
	}
	if c.NextURL.String() != "http://127.0.0.1:3001" {
		t.Errorf("NextURL %v", c.NextURL)
	}

	t.Setenv("NEXTAUTH_URL", "http://localhost:3000/api/v1/auth")
	if c, err := Load(); err != nil || c.SecureCookies() {
		t.Errorf("http NEXTAUTH_URL: SecureCookies %v, err %v", c.SecureCookies(), err)
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	t.Setenv("WEB_DIR", t.TempDir())
	t.Setenv("DATABASE_URL", "")
	t.Setenv("NEXTAUTH_SECRET", "")
	t.Setenv("NEXTAUTH_URL", "/api/v1/auth")

	_, err := Load()
	if err == nil {
		t.Fatal("Load accepted an empty environment")
	}
	for _, want := range []string{"package.json", "NEXTAUTH_URL", "DATABASE_URL", "NEXTAUTH_SECRET"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't mention %s", err, want)
		}
	}
}
