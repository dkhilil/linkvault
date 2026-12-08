// Package backup copies each user's data to their own Google Drive: every
// night (BACKUP_SCHEDULE) and on demand, the account's backup file (the
// GET /api/v1/migration export) and a mirror of their preserved files and
// avatar. Users connect their Drive with OAuth (scope drive.file: the app
// only sees the files it created). Restoring is a command-line tool
// (`linkvault-server backup restore`).
//
// Routes: GET /api/v1/backup (status), GET /api/v1/backup/google/connect
// and /callback (OAuth), DELETE /api/v1/backup/google (disconnect),
// POST /api/v1/backup/run.
package backup

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// Service is the backup: its routes, the nightly schedule and restores.
type Service struct {
	deps   *api.Deps
	cfg    config.BackupConfig
	google Endpoints
	oauth  *oauth2.Config
	sched  *Schedule
	http   *http.Client

	secrets *sealer // refresh tokens
	states  *sealer // OAuth states

	// Retries and uploads; tests make them small.
	retryDelay     time.Duration // the first backoff
	attempts       int           // per request
	resumableAbove int64         // larger files go up in a resumable upload
	chunkSize      int           // of a resumable upload, a multiple of 256 KiB

	ctx    context.Context // ends on Close
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New sets up the backup. Without the OAuth client configured, its routes
// answer that it isn't, and nothing is scheduled.
func New(deps *api.Deps, cfg config.BackupConfig, google Endpoints) (*Service, error) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{deps: deps, cfg: cfg, google: google, ctx: ctx, cancel: cancel,
		retryDelay: time.Second, attempts: 6, resumableAbove: 5 << 20, chunkSize: 8 << 20}
	if !cfg.Enabled() {
		return s, nil
	}
	var err error
	if s.sched, err = ParseSchedule(cfg.Schedule, time.Local); err != nil {
		return nil, err
	}
	if s.secrets, err = newSealer(deps.Config.Secret, "refresh token"); err != nil {
		return nil, err
	}
	if s.states, err = newSealer(deps.Config.Secret, "oauth state"); err != nil {
		return nil, err
	}
	s.oauth = &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: google.AuthURL, TokenURL: google.TokenURL, AuthStyle: oauth2.AuthStyleInParams},
		RedirectURL:  (&url.URL{Scheme: deps.Config.AuthURL.Scheme, Host: deps.Config.AuthURL.Host, Path: "/api/v1/backup/google/callback"}).String(),
		Scopes:       []string{driveScope},
	}
	s.http = &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 2 * time.Minute,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
		},
		// Drive answers a resumable upload in progress with 308 Resume
		// Incomplete, not a redirect.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return s, nil
}

func (s *Service) now() time.Time { return s.deps.Now().UTC().Truncate(time.Millisecond) }

// Start runs the nightly schedule until Close.
func (s *Service) Start() {
	if !s.cfg.Enabled() {
		return
	}
	s.wg.Go(func() { s.schedule(s.ctx) })
}

// Close cancels the runs in progress (recorded as interrupted) and waits
// for them to stop.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
}

func (s *Service) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/backup", api.Methods{"GET": s.status})
	api.Handle(mux, "/api/v1/backup/run", api.Methods{"POST": s.run})
	api.Handle(mux, "/api/v1/backup/google", api.Methods{"DELETE": s.disconnect})
	api.Handle(mux, "/api/v1/backup/google/connect", api.Methods{"GET": s.connect})
	api.Handle(mux, "/api/v1/backup/google/callback", api.Methods{"GET": s.callback})
}

// configured answers 404 when the OAuth client isn't configured.
func (s *Service) configured(w http.ResponseWriter) bool {
	if !s.cfg.Enabled() {
		httpx.Response(w, http.StatusNotFound, "Google Drive backup is not configured.")
		return false
	}
	return true
}

type statusResponse struct {
	Connected bool       `json:"connected"`
	Email     *string    `json:"email"`
	Running   bool       `json:"running"`
	LastRun   *runResult `json:"lastRun"`
	NextRunAt *js.Time   `json:"nextRunAt"`
}

func (s *Service) status(w http.ResponseWriter, r *http.Request) {
	if !s.configured(w) {
		return
	}
	user, ok := s.deps.User(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	c, err := s.loadConnection(ctx, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	var res statusResponse
	if c.connected() {
		res.Connected, res.Email = true, &c.Email
		if next := s.sched.Next(s.deps.Now()); !next.IsZero() {
			res.NextRunAt = &js.Time{Time: next}
		}
	}
	if res.Running, err = s.running(ctx, user.ID); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if res.LastRun, err = s.lastRun(ctx, user.ID); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, res)
}

func (s *Service) run(w http.ResponseWriter, r *http.Request) {
	if !s.configured(w) {
		return
	}
	user, ok := s.deps.User(w, r)
	if !ok || s.deps.DemoBlocked(w) {
		return
	}
	ctx := r.Context()
	c, err := s.loadConnection(ctx, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !c.connected() {
		httpx.Response(w, http.StatusBadRequest, "Google Drive is not connected.")
		return
	}
	lock, ok, err := s.tryLock(ctx, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !ok {
		httpx.Response(w, http.StatusConflict, "A backup is already running.")
		return
	}
	runID, err := s.startRun(ctx, user.ID, triggerManual, nil)
	if err != nil {
		lock.release()
		httpx.ServerError(w, r, err)
		return
	}
	s.wg.Go(func() {
		defer lock.release()
		s.execute(s.ctx, runID, user.ID)
	})
	httpx.Response(w, http.StatusAccepted, "Backup started.")
}

func (s *Service) connect(w http.ResponseWriter, r *http.Request) {
	if !s.configured(w) {
		return
	}
	user, ok := s.deps.User(w, r)
	if !ok || s.deps.DemoBlocked(w) {
		return
	}
	state, verifier := s.newState(user.ID)
	target := s.oauth.AuthCodeURL(state,
		oauth2.AccessTypeOffline,
		oauth2.ApprovalForce,
		oauth2.SetAuthURLParam("include_granted_scopes", "true"),
		oauth2.S256ChallengeOption(verifier))
	http.Redirect(w, r, target, http.StatusFound)
}

// settingsPage is where the callback sends the browser back to.
const settingsPage = "/settings/backup"

// callback finishes connecting: the code for a refresh token, the account's
// email, the backup folder. Failures go back to the settings page as
// ?error=access_denied (the user said no), invalid_state, token_exchange,
// no_refresh_token or drive_error.
func (s *Service) callback(w http.ResponseWriter, r *http.Request) {
	if !s.configured(w) {
		return
	}
	user, ok := s.deps.User(w, r)
	if !ok || s.deps.DemoBlocked(w) {
		return
	}
	fail := func(code string, err error) {
		if err != nil {
			slog.Error("connecting Google Drive failed", "userId", user.ID, "step", code, "error", err)
		}
		http.Redirect(w, r, settingsPage+"?error="+code, http.StatusFound)
	}
	q := r.URL.Query()
	verifier, ok := s.checkState(q.Get("state"), user.ID)
	switch {
	case !ok:
		fail("invalid_state", nil)
		return
	case q.Get("error") != "" || q.Get("code") == "":
		fail("access_denied", nil)
		return
	}

	ctx := r.Context()
	token, err := s.oauth.Exchange(s.httpContext(ctx), q.Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		fail("token_exchange", err)
		return
	}
	if token.RefreshToken == "" {
		fail("no_refresh_token", nil)
		return
	}
	d := &drive{s: s, tokens: s.tokens(ctx, token.RefreshToken, token)}
	email, err := d.email(ctx)
	if err != nil {
		fail("drive_error", err)
		return
	}
	root, files, err := d.folders(ctx)
	if err != nil {
		fail("drive_error", err)
		return
	}
	if err := s.saveConnection(ctx, user.ID, email, d.tokens.refreshToken(), root, files); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	http.Redirect(w, r, settingsPage+"?connected=1", http.StatusFound)
}

// disconnect forgets the user's Drive, after asking Google to revoke the
// token (best effort). The files on Drive stay.
func (s *Service) disconnect(w http.ResponseWriter, r *http.Request) {
	if !s.configured(w) {
		return
	}
	user, ok := s.deps.User(w, r)
	if !ok || s.deps.DemoBlocked(w) {
		return
	}
	ctx := r.Context()
	c, err := s.loadConnection(ctx, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if c != nil {
		if token, err := s.openToken(c); err == nil {
			if err := s.revoke(ctx, token); err != nil {
				slog.Warn("could not revoke a Google token", "userId", user.ID, "error", err)
			}
		}
		if err := s.deleteConnection(ctx, user.ID); err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}
	httpx.Response(w, http.StatusOK, "Disconnected.")
}
