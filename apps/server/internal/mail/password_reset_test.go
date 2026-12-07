package mail

import "testing"

// The Go rendering must give the HTML Handlebars gave.
func TestRenderPasswordResetLikeHandlebars(t *testing.T) {
	for _, data := range []PasswordReset{
		{User: awkward, URL: "http://localhost:3000/auth/reset-password?token=0123456789abcdef"},
		{User: "LinkVault User", URL: "/auth/reset-password?token=abc"},
	} {
		got, err := renderPasswordReset(templatesDir(t), data)
		if err != nil {
			t.Fatal(err)
		}
		want := handlebars(t, "passwordReset.html", map[string]string{"user": data.User, "url": data.URL})
		if got != want {
			t.Fatalf("rendering differs from Handlebars:\n%s\n---\n%s", got, want)
		}
	}
}
