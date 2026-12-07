package mail

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// EmailChange fills the verifyEmailChange.html template.
type EmailChange struct {
	User     string // the name to greet
	BaseURL  string
	OldEmail string
	NewEmail string
	URL      string // the verification link
}

// SendEmailChangeVerification emails the link that confirms a new address
// to that address.
func (s *Sender) SendEmailChangeVerification(ctx context.Context, data EmailChange) error {
	body, err := renderEmailChange(s.templatesDir, data)
	if err != nil {
		return err
	}
	text := "Hi " + data.User + "!\n\n" +
		"You recently requested to change the email address of your LinkVault account from " + data.OldEmail + " to " + data.NewEmail + ".\n\n" +
		"To verify your new email address, open this link:\n" + data.URL + "\n\n" +
		"If you didn't request this change, you can ignore this email.\n"

	return s.send(ctx, data.NewEmail, "Verify your new LinkVault email address", text, body)
}

func renderEmailChange(templatesDir string, data EmailChange) (string, error) {
	template, err := os.ReadFile(filepath.Join(templatesDir, "verifyEmailChange.html"))
	if err != nil {
		return "", err
	}
	return strings.NewReplacer(
		"{{user}}", handlebarsEscape(data.User),
		"{{baseUrl}}", handlebarsEscape(data.BaseURL),
		"{{oldEmail}}", handlebarsEscape(data.OldEmail),
		"{{newEmail}}", handlebarsEscape(data.NewEmail),
		"{{url}}", handlebarsEscape(data.URL),
	).Replace(string(template)), nil
}

// handlebarsEscape escapes like Handlebars' {{value}}, which the Next.js app
// used to fill the template (so "=" in the link becomes &#x3D;).
var handlebarsEscape = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;", "`", "&#x60;", "=", "&#x3D;",
).Replace
