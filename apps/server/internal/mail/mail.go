// Package mail sends the verification code email over SMTP, configured like
// the Next.js app's nodemailer transport (EMAIL_SERVER and EMAIL_FROM).
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"html"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const sendTimeout = 30 * time.Second

// Sender delivers mail through the server of a smtp:// or smtps:// URL
// (smtps uses TLS from the start, smtp upgrades with STARTTLS when offered).
type Sender struct {
	server       *url.URL
	from         string
	templatesDir string
}

func NewSender(serverURL, from, templatesDir string) (*Sender, error) {
	u, err := url.Parse(serverURL)
	if err != nil || (u.Scheme != "smtp" && u.Scheme != "smtps") || u.Hostname() == "" {
		return nil, fmt.Errorf("EMAIL_SERVER must be a smtp:// or smtps:// URL")
	}
	if _, err := mail.ParseAddress(from); err != nil {
		return nil, fmt.Errorf("EMAIL_FROM: %w", err)
	}
	return &Sender{server: u, from: from, templatesDir: templatesDir}, nil
}

// SendVerificationCode emails the 6-digit code that verifies an address.
func (s *Sender) SendVerificationCode(ctx context.Context, to, code string) error {
	template, err := os.ReadFile(filepath.Join(s.templatesDir, "verifyEmail.html"))
	if err != nil {
		return err
	}

	// The template is shared with the Next.js app, which fills it with Handlebars.
	body := strings.ReplaceAll(string(template), "{{code}}", html.EscapeString(code))
	text := "Your LinkVault verification code is " + code + "\n\n" +
		"Log in to LinkVault on the web or in the mobile app and enter this code. If the app doesn't ask for a code, update it or use the web.\n\n" +
		"This code expires in 20 minutes. If you didn't try to sign up or log in to LinkVault, you can ignore this email.\n"

	return s.send(ctx, to, "Your LinkVault verification code: "+code, text, body)
}

func (s *Sender) send(ctx context.Context, to, subject, text, htmlBody string) error {
	message, err := s.compose(to, subject, text, htmlBody)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	host := s.server.Hostname()
	secure := s.server.Scheme == "smtps"
	port := s.server.Port()
	if port == "" {
		port = "587"
		if secure {
			port = "465"
		}
	}

	dialer := &net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	if secure {
		conn = tls.Client(conn, &tls.Config{ServerName: host})
	}

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return err
	}
	defer client.Close()

	if !secure {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: host}); err != nil {
				return err
			}
		}
	}

	if user := s.server.User; user != nil && user.Username() != "" {
		password, _ := user.Password()
		if err := client.Auth(smtp.PlainAuth("", user.Username(), password, host)); err != nil {
			return err
		}
	}

	if err := client.Mail(s.fromAddress()); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(message); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return client.Quit()
}

func (s *Sender) fromAddress() string {
	addr, _ := mail.ParseAddress(s.from)
	return addr.Address
}

// compose builds a multipart/alternative message with a text and an HTML part.
func (s *Sender) compose(to, subject, text, htmlBody string) ([]byte, error) {
	boundary := randomHex(16)
	from := mail.Address{Name: "LinkVault", Address: s.fromAddress()}
	domain := s.fromAddress()[strings.LastIndex(s.fromAddress(), "@")+1:]

	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	header("From", from.String())
	header("To", to)
	header("Subject", mime.QEncoding.Encode("utf-8", subject))
	header("Date", time.Now().Format(time.RFC1123Z))
	header("Message-ID", "<"+randomHex(16)+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	b.WriteString("\r\n")

	for _, part := range []struct{ contentType, body string }{
		{"text/plain; charset=utf-8", text},
		{"text/html; charset=utf-8", htmlBody},
	} {
		fmt.Fprintf(&b, "--%s\r\nContent-Type: %s\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", boundary, part.contentType)
		qp := quotedprintable.NewWriter(&b)
		if _, err := qp.Write([]byte(part.body)); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes(), nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
