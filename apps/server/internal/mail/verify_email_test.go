package mail

import "testing"

// The Go rendering must give the HTML Handlebars gave.
func TestRenderVerifyEmailLikeHandlebars(t *testing.T) {
	for _, code := range []string{"012345", awkward} {
		got, err := renderVerifyEmail(templatesDir(t), code)
		if err != nil {
			t.Fatal(err)
		}
		if want := handlebars(t, "verifyEmail.html", map[string]string{"code": code}); got != want {
			t.Fatalf("rendering differs from Handlebars:\n%s\n---\n%s", got, want)
		}
	}
}
