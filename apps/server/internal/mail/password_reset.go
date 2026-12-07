package mail

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// PasswordReset fills the passwordReset.html template.
type PasswordReset struct {
	User string // the name to greet
	URL  string // the reset link
}

// SendPasswordReset emails the link that sets a new password.
func (s *Sender) SendPasswordReset(ctx context.Context, to string, data PasswordReset) error {
	body, err := renderPasswordReset(s.templatesDir, data)
	if err != nil {
		return err
	}
	text := "Hi " + data.User + "!\n\n" +
		"Someone has requested a link to change your password. To change it, open this link:\n" + data.URL + "\n\n" +
		"If you didn't request this, you can safely ignore this email and your password will not be changed.\n"

	return s.send(ctx, to, "LinkVault: Reset password instructions", text, body)
}

func renderPasswordReset(templatesDir string, data PasswordReset) (string, error) {
	template, err := os.ReadFile(filepath.Join(templatesDir, "passwordReset.html"))
	if err != nil {
		return "", err
	}
	return strings.NewReplacer(
		"{{user}}", handlebarsEscape(data.User),
		"{{url}}", handlebarsEscape(data.URL),
	).Replace(string(template)), nil
}
