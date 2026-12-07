package mail

import "testing"

// The Go rendering must give the HTML Handlebars gave.
func TestRenderEmailChangeLikeHandlebars(t *testing.T) {
	data := EmailChange{
		User:     awkward,
		BaseURL:  "http://localhost:3000",
		OldEmail: "Old@Example.com",
		NewEmail: "new@example.com",
		URL:      "http://localhost:3000/auth/verify-email?token=abc123",
	}

	got, err := renderEmailChange(templatesDir(t), data)
	if err != nil {
		t.Fatal(err)
	}
	want := handlebars(t, "verifyEmailChange.html", map[string]string{
		"user": data.User, "baseUrl": data.BaseURL, "oldEmail": data.OldEmail, "newEmail": data.NewEmail, "url": data.URL,
	})
	if got != want {
		t.Fatalf("rendering differs from Handlebars:\n%s\n---\n%s", got, want)
	}
}
