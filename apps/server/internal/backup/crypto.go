package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

// sealer encrypts small secrets with AES-256-GCM under a key derived from
// NEXTAUTH_SECRET. Each use gets its own key (purpose), so a sealed OAuth
// state can't pass for a sealed refresh token. additional binds a value to
// its owner (the user id), so it can't be moved to another row.
type sealer struct{ aead cipher.AEAD }

const sealedPrefix = "v1."

var errUnsealable = errors.New("the value can't be decrypted (was NEXTAUTH_SECRET changed?)")

func newSealer(secret, purpose string) (*sealer, error) {
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, "linkvault backup "+purpose, 32)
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
	return &sealer{aead}, nil
}

func (s *sealer) seal(plain []byte, additional string) string {
	nonce := make([]byte, s.aead.NonceSize(), s.aead.NonceSize()+len(plain)+s.aead.Overhead())
	rand.Read(nonce)
	return sealedPrefix + base64.RawURLEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plain, []byte(additional)))
}

func (s *sealer) open(sealed, additional string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(sealed, sealedPrefix))
	if err != nil || !strings.HasPrefix(sealed, sealedPrefix) || len(raw) < s.aead.NonceSize() {
		return nil, errUnsealable
	}
	plain, err := s.aead.Open(nil, raw[:s.aead.NonceSize()], raw[s.aead.NonceSize():], []byte(additional))
	if err != nil {
		return nil, errUnsealable
	}
	return plain, nil
}
