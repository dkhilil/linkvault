package settings

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
)

func serve(t *testing.T, h *Handler, method, path string) any {
	t.Helper()
	mux := http.NewServeMux()
	h.Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Header().Get("Content-Type"))
	}
	var body any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s %s: %v in %s", method, path, err, rec.Body)
	}
	return body
}

func parse(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestConfigUnsetValuesAreNull(t *testing.T) {
	h := &Handler{Version: "2.13.1"}

	want := parse(t, `{"response": {
		"DISABLE_REGISTRATION": null,
		"ADMIN": null,
		"RSS_POLLING_INTERVAL_MINUTES": null,
		"EMAIL_PROVIDER": null,
		"MAX_FILE_BUFFER": null,
		"USER_CONTENT_DOMAIN": null,
		"INSTANCE_VERSION": "2.13.1",
		"DEMO": null,
		"DEMO_USERNAME": null,
		"DEMO_PASSWORD": null,
		"POSTHOG_KEY": null,
		"POSTHOG_HOST": null,
		"GOOGLE_DRIVE_BACKUP": false,
		"CHAT": false
	}}`)
	// Any method, like the Next.js route.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if got := serve(t, h, method, "/api/v1/config"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v", method, got)
		}
	}
}

func TestConfigValues(t *testing.T) {
	num := func(f float64) *float64 { return &f }
	h := &Handler{Version: "2.13.1", Settings: config.PublicSettings{
		DisableRegistration:       true,
		Admin:                     num(1),
		RSSPollingIntervalMinutes: num(15),
		EmailProvider:             true,
		MaxFileBuffer:             num(10.5),
		UserContentDomain:         "https://content.example.com/view/?a=1&b=<2>",
		Demo:                      true,
		DemoUsername:              "demo",
		DemoPassword:              "demo-password",
		PostHogKey:                "phc_test",
		PostHogHost:               "https://eu.i.posthog.com",
		GoogleDriveBackup:         true,
		Chat:                      true,
	}}

	want := parse(t, `{"response": {
		"DISABLE_REGISTRATION": true,
		"ADMIN": 1,
		"RSS_POLLING_INTERVAL_MINUTES": 15,
		"EMAIL_PROVIDER": true,
		"MAX_FILE_BUFFER": 10.5,
		"USER_CONTENT_DOMAIN": "https://content.example.com/view/?a=1&b=<2>",
		"INSTANCE_VERSION": "2.13.1",
		"DEMO": true,
		"DEMO_USERNAME": "demo",
		"DEMO_PASSWORD": "demo-password",
		"POSTHOG_KEY": "phc_test",
		"POSTHOG_HOST": "https://eu.i.posthog.com",
		"GOOGLE_DRIVE_BACKUP": true,
		"CHAT": true
	}}`)
	if got := serve(t, h, http.MethodGet, "/api/v1/config"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestLogins(t *testing.T) {
	cases := []struct {
		settings config.PublicSettings
		want     string
	}{
		{config.PublicSettings{}, `{"credentialsEnabled": "true", "emailEnabled": "false", "registrationDisabled": "false", "buttonAuths": []}`},
		{config.PublicSettings{EmailProvider: true, DisableRegistration: true}, `{"credentialsEnabled": "true", "emailEnabled": "true", "registrationDisabled": "true", "buttonAuths": []}`},
	}
	for _, tc := range cases {
		got := serve(t, &Handler{Settings: tc.settings}, http.MethodGet, "/api/v1/logins")
		if want := parse(t, tc.want); !reflect.DeepEqual(got, want) {
			t.Errorf("%+v: got %v", tc.settings, got)
		}
	}
}
