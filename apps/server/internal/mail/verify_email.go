package mail

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// SendVerificationCode emails the 6-digit code that verifies an address.
func (s *Sender) SendVerificationCode(ctx context.Context, to, code string) error {
	body, err := renderVerifyEmail(s.templatesDir, code)
	if err != nil {
		return err
	}
	text := "Your LinkVault verification code is " + code + "\n\n" +
		"Log in to LinkVault on the web or in the mobile app and enter this code. If the app doesn't ask for a code, update it or use the web.\n\n" +
		"This code expires in 20 minutes. If you didn't try to sign up or log in to LinkVault, you can ignore this email.\n"

	return s.send(ctx, to, "Your LinkVault verification code: "+code, text, body)
}

func renderVerifyEmail(templatesDir, code string) (string, error) {
	template, err := os.ReadFile(filepath.Join(templatesDir, "verifyEmail.html"))
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(template), "{{code}}", handlebarsEscape(code)), nil
}
