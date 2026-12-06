// Package nextauth reads and writes the session tokens and cookies of
// next-auth v4, so sessions stay valid in both directions while the API moves
// from Next.js to this server: the remaining Next.js routes accept tokens
// issued here, and tokens issued by Next.js keep working here.
package nextauth

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Claims of a decoded token. Numbers are kept as json.Number so claims this
// server doesn't know about are written back unchanged on refresh.
type Token map[string]any

// clockTolerance matches the tolerance next-auth's decode allows on exp.
const clockTolerance = 15 * time.Second

// Header of every token: direct encryption with the derived key, AES-256-GCM.
var protectedHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"dir","enc":"A256GCM"}`))

var (
	ErrMalformed = errors.New("malformed token")
	ErrExpired   = errors.New("token expired")
)

// Codec encrypts and decrypts tokens with a key derived from NEXTAUTH_SECRET.
type Codec struct {
	aead cipher.AEAD
	now  func() time.Time
}

func NewCodec(secret string) (*Codec, error) {
	if secret == "" {
		return nil, errors.New("NEXTAUTH_SECRET is not set")
	}

	// Same derivation as next-auth: HKDF-SHA256, empty salt, fixed info, 32 bytes.
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, "NextAuth.js Generated Encryption Key", 32)
	if err != nil {
		return nil, err
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	return &Codec{aead: aead, now: time.Now}, nil
}

// Encode sets iat, exp (now + maxAge) and a fresh jti on a copy of the claims,
// then encrypts it, as next-auth's encode does.
func (c *Codec) Encode(claims Token, maxAge time.Duration) (string, error) {
	now := c.now()
	payload := make(Token, len(claims)+3)
	for k, v := range claims {
		payload[k] = v
	}
	payload["iat"] = now.Unix()
	payload["exp"] = now.Add(maxAge).Unix()
	payload["jti"] = NewUUID()

	plaintext, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	iv := make([]byte, c.aead.NonceSize())
	rand.Read(iv)

	sealed := c.aead.Seal(nil, iv, plaintext, []byte(protectedHeader))
	tagStart := len(sealed) - c.aead.Overhead()
	enc := base64.RawURLEncoding

	return protectedHeader + ".." + enc.EncodeToString(iv) + "." +
		enc.EncodeToString(sealed[:tagStart]) + "." + enc.EncodeToString(sealed[tagStart:]), nil
}

// Decode decrypts a token and checks its expiry.
func (c *Codec) Decode(token string) (Token, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 5 || parts[1] != "" {
		return nil, ErrMalformed
	}

	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrMalformed
	}
	var h struct {
		Alg string `json:"alg"`
		Enc string `json:"enc"`
	}
	if json.Unmarshal(header, &h) != nil || h.Alg != "dir" || h.Enc != "A256GCM" {
		return nil, ErrMalformed
	}

	var iv, ciphertext, tag []byte
	for i, dst := range []*[]byte{&iv, &ciphertext, &tag} {
		if *dst, err = base64.RawURLEncoding.DecodeString(parts[i+2]); err != nil {
			return nil, ErrMalformed
		}
	}
	if len(iv) != c.aead.NonceSize() || len(tag) != c.aead.Overhead() {
		return nil, ErrMalformed
	}

	plaintext, err := c.aead.Open(nil, iv, append(ciphertext, tag...), []byte(parts[0]))
	if err != nil {
		return nil, ErrMalformed
	}

	dec := json.NewDecoder(bytes.NewReader(plaintext))
	dec.UseNumber()
	var claims Token
	if dec.Decode(&claims) != nil || claims == nil {
		return nil, ErrMalformed
	}

	// Like jose: expired once exp <= now - tolerance.
	if exp, ok := claims.number("exp"); ok && float64(c.now().Add(-clockTolerance).Unix()) >= exp {
		return nil, ErrExpired
	}

	return claims, nil
}

func (t Token) number(key string) (float64, bool) {
	switch v := t[key].(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

// UserID is the id claim, 0 when missing.
func (t Token) UserID() int {
	if v, ok := t.number("id"); ok && v == math.Trunc(v) {
		return int(v)
	}
	return 0
}

// Expires is the exp claim.
func (t Token) Expires() time.Time {
	v, _ := t.number("exp")
	return time.Unix(int64(v), 0)
}

// SessionVersion is the user's session version when a web session was
// issued; sessions from before versions existed count as 0.
func (t Token) SessionVersion() int {
	v, _ := t.number("sessionVersion")
	return int(v)
}

func (t Token) String(key string) string {
	s, _ := t[key].(string)
	return s
}

// NewUUID returns a random (version 4) UUID.
func NewUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
