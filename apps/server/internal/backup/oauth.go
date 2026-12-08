package backup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

// Endpoints are where Google's OAuth and Drive APIs are; tests and manual
// checks point them at a stand-in.
type Endpoints struct {
	AuthURL   string // the consent page
	TokenURL  string
	RevokeURL string
	DriveURL  string // Drive API v3
	UploadURL string // Drive API v3 uploads
}

// Google is Google.
var Google = Endpoints{
	AuthURL:   "https://accounts.google.com/o/oauth2/v2/auth",
	TokenURL:  "https://oauth2.googleapis.com/token",
	RevokeURL: "https://oauth2.googleapis.com/revoke",
	DriveURL:  "https://www.googleapis.com/drive/v3",
	UploadURL: "https://www.googleapis.com/upload/drive/v3",
}

// EndpointsAt are Google's endpoints under base (a stand-in for Google
// serving Google's paths).
func EndpointsAt(base string) Endpoints {
	return Endpoints{
		AuthURL:   base + "/o/oauth2/v2/auth",
		TokenURL:  base + "/token",
		RevokeURL: base + "/revoke",
		DriveURL:  base + "/drive/v3",
		UploadURL: base + "/upload/drive/v3",
	}
}

// driveScope lets the app see only the files it created, which needs no
// verification of the app by Google.
const driveScope = "https://www.googleapis.com/auth/drive.file"

// stateTTL is how long the consent page may take.
const stateTTL = 10 * time.Minute

// errRevoked is Google refusing the stored token: the user revoked the
// app's access, or the token expired.
var errRevoked = errors.New("Google Drive access was revoked")

// oauthState is what the state parameter carries, sealed: whom the consent
// is for, until when, and the PKCE verifier, so the callback needs nothing
// stored.
type oauthState struct {
	UserID   int    `json:"u"`
	Expires  int64  `json:"e"`
	Verifier string `json:"v"`
}

func (s *Service) newState(userID int) (state, verifier string) {
	verifier = oauth2.GenerateVerifier()
	raw, _ := json.Marshal(oauthState{UserID: userID, Expires: s.now().Add(stateTTL).Unix(), Verifier: verifier})
	return s.states.seal(raw, "state"), verifier
}

// checkState returns the PKCE verifier of a state made for userID that
// hasn't expired.
func (s *Service) checkState(state string, userID int) (string, bool) {
	raw, err := s.states.open(state, "state")
	if err != nil {
		return "", false
	}
	var st oauthState
	if json.Unmarshal(raw, &st) != nil || st.UserID != userID || s.now().Unix() > st.Expires || st.Verifier == "" {
		return "", false
	}
	return st.Verifier, true
}

// httpContext makes oauth2 send its requests with the service's client.
func (s *Service) httpContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, s.http)
}

// tokenSource hands out access tokens from a refresh token, refreshing
// them when they expire or after Drive turned one down.
type tokenSource struct {
	conf *oauth2.Config
	ctx  context.Context

	mu      sync.Mutex
	refresh string
	token   *oauth2.Token
}

func (s *Service) tokens(ctx context.Context, refresh string, token *oauth2.Token) *tokenSource {
	return &tokenSource{conf: s.oauth, ctx: s.httpContext(ctx), refresh: refresh, token: token}
}

func (t *tokenSource) Token() (*oauth2.Token, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token.Valid() {
		return t.token, nil
	}
	token, err := t.conf.TokenSource(t.ctx, &oauth2.Token{RefreshToken: t.refresh}).Token()
	var retrieve *oauth2.RetrieveError
	if errors.As(err, &retrieve) && (retrieve.ErrorCode == "invalid_grant" || retrieve.ErrorCode == "unauthorized_client" ||
		retrieve.Response != nil && retrieve.Response.StatusCode == http.StatusUnauthorized) {
		return nil, errRevoked
	}
	if err != nil {
		return nil, err
	}
	// Google may hand out a new refresh token; the old one then stops working.
	if token.RefreshToken != "" {
		t.refresh = token.RefreshToken
	}
	t.token = token
	return token, nil
}

// invalidate drops the access token, so the next request gets a new one.
func (t *tokenSource) invalidate() {
	t.mu.Lock()
	t.token = nil
	t.mu.Unlock()
}

func (t *tokenSource) refreshToken() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.refresh
}

// revoke asks Google to forget a token (and the grant behind it).
func (s *Service) revoke(ctx context.Context, token string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.google.RevokeURL,
		strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	// 400 is a token Google doesn't know (any more): nothing left to revoke.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusBadRequest {
		return errors.New("revoke: " + strconv.Itoa(resp.StatusCode))
	}
	return nil
}
