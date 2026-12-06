package nextauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

const testSecret = "test-secret"

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func newCodec(t *testing.T, secret string, now time.Time) *Codec {
	t.Helper()
	c, err := NewCodec(secret)
	if err != nil {
		t.Fatal(err)
	}
	if !now.IsZero() {
		c.now = func() time.Time { return now }
	}
	return c
}

func encode(t *testing.T, c *Codec, claims Token, maxAge time.Duration) string {
	t.Helper()
	token, err := c.Encode(claims, maxAge)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestNewCodecNeedsSecret(t *testing.T) {
	if _, err := NewCodec(""); err == nil {
		t.Fatal("NewCodec accepted an empty secret")
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	c := newCodec(t, testSecret, now)
	claims := Token{"id": 7, "sessionId": "abc", "name": "Ünïcødé <&>", "nested": map[string]any{"a": []any{1, "b"}}}

	token := encode(t, c, claims, time.Hour)

	if parts := strings.Split(token, "."); len(parts) != 5 || parts[1] != "" {
		t.Fatalf("token %q is not a compact JWE with direct encryption", token)
	}
	header, _ := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[0])
	if string(header) != `{"alg":"dir","enc":"A256GCM"}` {
		t.Fatalf("header = %s", header)
	}
	if _, ok := claims["jti"]; ok {
		t.Fatal("Encode modified the claims it was given")
	}

	got, err := c.Decode(token)
	if err != nil {
		t.Fatal(err)
	}
	if got.UserID() != 7 || got.String("sessionId") != "abc" || got.String("name") != "Ünïcødé <&>" {
		t.Fatalf("claims = %v", got)
	}
	if want := (map[string]any{"a": []any{json.Number("1"), "b"}}); !reflect.DeepEqual(got["nested"], want) {
		t.Fatalf("nested = %#v", got["nested"])
	}
	if got["iat"] != json.Number("1700000000") || got["exp"] != json.Number("1700003600") {
		t.Fatalf("iat, exp = %v, %v", got["iat"], got["exp"])
	}
	if !got.Expires().Equal(now.Add(time.Hour)) {
		t.Fatalf("Expires() = %v", got.Expires())
	}
	if !uuidPattern.MatchString(got.String("jti")) {
		t.Fatalf("jti %q is not a v4 UUID", got.String("jti"))
	}

	again, err := c.Decode(encode(t, c, claims, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if again.String("jti") == got.String("jti") {
		t.Fatal("two tokens share a jti")
	}
}

// A refreshed session is a decoded token encoded again: numbers must stay numbers.
func TestReencodeKeepsClaims(t *testing.T) {
	c := newCodec(t, testSecret, time.Time{})
	first, err := c.Decode(encode(t, c, Token{"id": 7, "sessionVersion": 2, "picture": "p"}, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Decode(encode(t, c, first, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if second.UserID() != 7 || second.SessionVersion() != 2 || second.String("picture") != "p" {
		t.Fatalf("claims = %v", second)
	}
}

func TestTokenAccessors(t *testing.T) {
	cases := []struct {
		token   Token
		id      int
		version int
	}{
		{Token{}, 0, 0},
		{Token{"id": json.Number("12"), "sessionVersion": json.Number("3")}, 12, 3},
		{Token{"id": 1.5}, 0, 0},
		{Token{"id": "12"}, 0, 0},
		{Token{"id": int64(9), "sessionVersion": 4}, 9, 4},
	}
	for _, tc := range cases {
		if tc.token.UserID() != tc.id || tc.token.SessionVersion() != tc.version {
			t.Errorf("%v: UserID() = %d, SessionVersion() = %d", tc.token, tc.token.UserID(), tc.token.SessionVersion())
		}
	}
}

func TestDecodeRejectsBadTokens(t *testing.T) {
	c := newCodec(t, testSecret, time.Time{})
	token := encode(t, c, Token{"id": 7}, time.Hour)
	parts := strings.Split(token, ".")

	// Flipping the first character changes the top bits of the first byte.
	flip := func(i int) string {
		p := append([]string(nil), parts...)
		b := []byte(p[i])
		if b[0] == 'A' {
			b[0] = 'B'
		} else {
			b[0] = 'A'
		}
		p[i] = string(b)
		return strings.Join(p, ".")
	}
	otherHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"dir","enc":"A128GCM"}`))

	cases := map[string]string{
		"empty":               "",
		"garbage":             "not-a-token",
		"four parts":          strings.Join(parts[:4], "."),
		"encrypted key":       parts[0] + ".a." + strings.Join(parts[2:], "."),
		"tampered iv":         flip(2),
		"tampered ciphertext": flip(3),
		"tampered tag":        flip(4),
		"other enc":           otherHeader + "." + strings.Join(parts[1:], "."),
		"bad base64":          parts[0] + "..!!!." + strings.Join(parts[3:], "."),
	}
	for name, bad := range cases {
		if _, err := c.Decode(bad); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}

	other := newCodec(t, "another-secret", time.Time{})
	if _, err := other.Decode(token); !errors.Is(err, ErrMalformed) {
		t.Errorf("wrong secret: err = %v, want ErrMalformed", err)
	}
}

func TestDecodeExpiry(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	token := encode(t, newCodec(t, testSecret, issued), Token{"id": 7}, time.Hour)
	exp := issued.Add(time.Hour)

	cases := []struct {
		now     time.Time
		expired bool
	}{
		{exp.Add(-time.Second), false},
		{exp, false},
		{exp.Add(14 * time.Second), false},
		{exp.Add(14*time.Second + 999*time.Millisecond), false},
		{exp.Add(15 * time.Second), true},
		{exp.Add(time.Hour), true},
	}
	for _, tc := range cases {
		_, err := newCodec(t, testSecret, tc.now).Decode(token)
		if tc.expired && !errors.Is(err, ErrExpired) || !tc.expired && err != nil {
			t.Errorf("%v after exp: err = %v, want expired %v", tc.now.Sub(exp), err, tc.expired)
		}
	}
}

func TestDecodeWithoutExp(t *testing.T) {
	c := newCodec(t, testSecret, time.Time{})
	token := encode(t, c, Token{"id": 7}, time.Hour)
	claims, _ := c.Decode(token)
	delete(claims, "exp")

	// Encode always sets exp, so seal the claims by hand.
	plaintext, _ := json.Marshal(claims)
	iv := make([]byte, c.aead.NonceSize())
	sealed := c.aead.Seal(nil, iv, plaintext, []byte(protectedHeader))
	enc := base64.RawURLEncoding
	tag := len(sealed) - c.aead.Overhead()
	raw := protectedHeader + ".." + enc.EncodeToString(iv) + "." + enc.EncodeToString(sealed[:tag]) + "." + enc.EncodeToString(sealed[tag:])

	got, err := c.Decode(raw)
	if err != nil || got.UserID() != 7 {
		t.Fatalf("Decode = %v, %v", got, err)
	}
}

// testdata/nextauth-v4-token.txt was made by next-auth v4's encode:
// encode({token: {id: 7, sessionId: "s"}, secret: "test-secret", maxAge: 200*365*86400})
func TestDecodesNextAuthToken(t *testing.T) {
	raw, err := os.ReadFile("testdata/nextauth-v4-token.txt")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := newCodec(t, testSecret, time.Time{}).Decode(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}

	if claims.UserID() != 7 || claims.String("sessionId") != "s" || !uuidPattern.MatchString(claims.String("jti")) {
		t.Fatalf("claims = %v", claims)
	}
	iat, _ := claims.number("iat")
	exp, _ := claims.number("exp")
	if exp-iat != 200*365*86400 {
		t.Fatalf("exp - iat = %v", exp-iat)
	}
}

// nextAuthWebDir returns the Next.js app when node can load next-auth from it.
func nextAuthWebDir(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	dir, err := filepath.Abs("../../../web")
	if err != nil {
		t.Fatal(err)
	}
	resolve := exec.Command("node", "-e", "require.resolve('next-auth/jwt')")
	resolve.Dir = dir
	if resolve.Run() != nil {
		t.Skip("next-auth is not installed in apps/web")
	}
	return dir
}

func TestNextAuthDecodesGoToken(t *testing.T) {
	dir := nextAuthWebDir(t)

	c := newCodec(t, testSecret, time.Time{})
	first, err := c.Decode(encode(t, c, Token{"id": 7, "sub": 7, "sessionId": "go", "sessionVersion": 3, "name": "Ünïcødé"}, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// What the session refresh sends: decoded claims encoded again.
	token := encode(t, c, first, time.Hour)
	want, err := c.Decode(token)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("node", "-e", `require("next-auth/jwt")
		.decode({ token: process.env.TOKEN, secret: process.env.SECRET })
		.then((claims) => console.log(JSON.stringify(claims)))`)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TOKEN="+token, "SECRET="+testSecret)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}

	var got Token
	dec := json.NewDecoder(strings.NewReader(string(out)))
	dec.UseNumber()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("node printed %q: %v", out, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("next-auth decoded %v, want %v", got, want)
	}
}
