package auth

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/nextauth"
)

// Validation fails before the database is used.
func TestCreateSessionValidation(t *testing.T) {
	a := newApp(t, nil)
	cases := []struct {
		contentType, body, want string
	}{
		{"application/json", `{`, "Invalid JSON"},
		{"application/json", ``, "Error: Invalid input: expected string, received undefined [username]"},
		{"application/json", `null`, "Error: Invalid input: expected object, received null []"},
		{"text/plain", `hello`, "Error: Invalid input: expected object, received string []"},
		{"application/json", `{"username": "ab", "password": "12345678"}`, "Error: Too small: expected string to have >=3 characters [username]"},
		{"application/json", `{"username": "someone", "password": "short"}`, "Error: Too small: expected string to have >=8 characters [password]"},
		{"application/json", `{"username": "someone", "password": "12345678", "sessionName": 5}`, "Error: Invalid input: expected string, received number [sessionName]"},
		{"application/x-www-form-urlencoded", `username=someone&password=short`, "Error: Too small: expected string to have >=8 characters [password]"},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/session", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.contentType)
		rec := a.serve(r)
		if got := responseOf(t, rec); rec.Code != http.StatusBadRequest || !reflect.DeepEqual(got, map[string]any{"response": tc.want}) {
			t.Errorf("%s %q: %d %v", tc.contentType, tc.body, rec.Code, got)
		}
	}
}

func TestCreateSession(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool)
	user := createUser(t, pool, "create", userOptions{})

	cases := []struct {
		username string
		extra    map[string]any
		name     string
	}{
		{user.Username, map[string]any{"sessionName": "  Phone  "}, "Phone"},
		{strings.ToUpper(user.Username), nil, "Unknown Device"},
		{user.Username, map[string]any{"sessionName": "   "}, "Unknown Device"},
	}
	for i, tc := range cases {
		rec := a.apiLogin(tc.username, testPassword, tc.extra)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
		response := responseOf(t, rec)["response"].(map[string]any)
		claims, err := a.codec.Decode(response["token"].(string))
		if err != nil || claims.UserID() != user.ID || len(response) != 1 {
			t.Fatalf("%s: response %v, claims %v, %v", tc.name, response, claims, err)
		}

		tokens := accessTokens(t, pool, user.ID)
		if len(tokens) != i+1 {
			t.Fatalf("%d access tokens", len(tokens))
		}
		got := tokens[i]
		want := accessToken{Name: tc.name, Token: claims.String("jti"), IsSession: true, Expires: got.Expires}
		if !reflect.DeepEqual(got, want) || !got.Expires.Equal(a.clock.Now().AddDate(0, 0, 73000)) {
			t.Errorf("stored %+v, want %+v", got, want)
		}
		if !a.signedIn(bearer(httptest.NewRequest(http.MethodGet, "/", nil), response["token"].(string))) {
			t.Errorf("%s: token not accepted", tc.name)
		}
	}
}

func TestCreateSessionRejectsInvalidCredentials(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool)
	user := createUser(t, pool, "invalid", userOptions{})
	passwordless := createUser(t, pool, "passwordless", userOptions{noPassword: true})

	want := map[string]any{"response": invalidLogin}
	for _, login := range [][2]string{
		{user.Username, "wrong-password"},
		{"gotest-nobody-" + randomHex(4), testPassword},
		{passwordless.Username, testPassword},
		// Without email enabled an email address is not a username.
		{user.Email, testPassword},
	} {
		rec := a.apiLogin(login[0], login[1])
		if got := responseOf(t, rec); rec.Code != http.StatusBadRequest || !reflect.DeepEqual(got, want) {
			t.Errorf("%v: %d %v", login, rec.Code, got)
		}
	}
	if tokens := accessTokens(t, pool, user.ID); len(tokens) != 0 {
		t.Errorf("created %v", tokens)
	}
}

func TestPasswordRetriesThroughSessionAPI(t *testing.T) {
	pool := needDB(t)

	t.Run("right password after 14 wrong ones, twice in a row", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "typos", userOptions{})
		for range 2 {
			a.failAPILogins(user.Username, 14)
			if rec := a.apiLogin(user.Username, testPassword); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		}
	})

	t.Run("passwords too short to be valid aren't counted", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "short", userOptions{})
		for i := range 20 {
			rec := a.apiLogin(user.Username, "short"+string(rune('a'+i)))
			if rec.Code != http.StatusBadRequest || !strings.HasSuffix(responseOf(t, rec)["response"].(string), "[password]") {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		}
		if count, _ := retries(t, pool, user.ID); count != 0 {
			t.Fatalf("counted %d", count)
		}
		if rec := a.apiLogin(user.Username, testPassword); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})

	t.Run("429 with Retry-After and no session after 15 wrong ones", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "throttled", userOptions{})
		a.failAPILogins(user.Username, 15)

		rec := a.apiLogin(user.Username, testPassword)
		want := map[string]any{"response": waitMessage, "code": "TOO_MANY_ATTEMPTS"}
		if got := responseOf(t, rec); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "25" || !reflect.DeepEqual(got, want) {
			t.Fatalf("%d Retry-After %q %v", rec.Code, rec.Header().Get("Retry-After"), got)
		}
		if tokens := accessTokens(t, pool, user.ID); len(tokens) != 0 {
			t.Fatalf("created %v", tokens)
		}
	})

	t.Run("an account without a password is never counted", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "nopassword", userOptions{noPassword: true})
		for range 20 {
			if rec := a.apiLogin(user.Username, testPassword); rec.Code != http.StatusBadRequest {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		}
		if count, at := retries(t, pool, user.ID); count != 0 || at != nil {
			t.Fatalf("retries %d at %v", count, at)
		}
	})

	t.Run("15 logins at once with the right password all go through", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "parallel-right", userOptions{})
		codes := make([]int, 15)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Go(func() { codes[i] = a.apiLogin(user.Username, testPassword).Code })
		}
		wg.Wait()
		for i, code := range codes {
			if code != http.StatusOK {
				t.Errorf("login %d: %d", i, code)
			}
		}
	})
}

func TestCreateSessionWithEmailVerification(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool).withEmail()
	user := createUser(t, pool, "unverified", userOptions{unverified: true})

	// The password is checked before telling that the email is unverified, and
	// no code is checked or sent without it.
	for _, extra := range []map[string]any{nil, {"code": "123456"}} {
		rec := a.apiLogin(user.Email, "wrong-password", extra)
		if got := responseOf(t, rec); rec.Code != http.StatusBadRequest || got["response"] != invalidLogin {
			t.Fatalf("wrong password: %d %v", rec.Code, got)
		}
	}
	if sent := a.mailer.sent(user.Email); len(sent) != 0 {
		t.Fatalf("sent %v for a wrong password", sent)
	}

	// The right password sends a code; the email is found in any case.
	rec := a.apiLogin(strings.ToUpper(user.Email), testPassword)
	want := map[string]any{"response": "Please verify your email address before logging in.", "code": "EMAIL_NOT_VERIFIED", "email": user.Email}
	if got := responseOf(t, rec); rec.Code != http.StatusUnauthorized || !reflect.DeepEqual(got, want) {
		t.Fatalf("no code: %d %v", rec.Code, got)
	}
	sent := a.mailer.sent(user.Email)
	if len(sent) != 1 || len(sent[0]) != 6 {
		t.Fatalf("sent %v", sent)
	}
	code := sent[0]

	// Within a minute no other code is sent.
	if rec := a.apiLogin(user.Username, testPassword); rec.Code != http.StatusUnauthorized || len(a.mailer.sent(user.Email)) != 1 {
		t.Fatalf("resend: %d, sent %v", rec.Code, a.mailer.sent(user.Email))
	}

	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	rec = a.apiLogin(user.Username, testPassword, map[string]any{"code": wrong})
	if got := responseOf(t, rec); rec.Code != http.StatusBadRequest || !reflect.DeepEqual(got, map[string]any{"response": "Invalid or expired code.", "code": "INVALID_VERIFICATION_CODE"}) {
		t.Fatalf("wrong code: %d %v", rec.Code, got)
	}
	if tokens := accessTokens(t, pool, user.ID); len(tokens) != 0 {
		t.Fatalf("created %v", tokens)
	}

	// The code is trimmed, like the schema does.
	if rec := a.apiLogin(user.Username, testPassword, map[string]any{"code": " " + code + " "}); rec.Code != http.StatusOK {
		t.Fatalf("right code: %d %s", rec.Code, rec.Body)
	}
	fresh, err := a.store.FindUser(t.Context(), user.ID)
	if err != nil || fresh.EmailVerified == nil {
		t.Fatalf("email not verified: %+v, %v", fresh, err)
	}
	if stored, err := a.store.EmailCode(t.Context(), user.Email); err != nil || stored != nil {
		t.Fatalf("code kept: %+v, %v", stored, err)
	}

	// Verified accounts need no code.
	if rec := a.apiLogin(user.Username, testPassword); rec.Code != http.StatusOK {
		t.Fatalf("verified: %d %s", rec.Code, rec.Body)
	}
}

func TestEmailCodeLimits(t *testing.T) {
	pool := needDB(t)

	t.Run("a code expires after 20 minutes", func(t *testing.T) {
		a := newApp(t, pool).withEmail()
		user := createUser(t, pool, "expired-code", userOptions{unverified: true})
		a.apiLogin(user.Username, testPassword)
		code := a.mailer.sent(user.Email)[0]

		a.clock.Add(EmailCodeTTL + time.Second)
		rec := a.apiLogin(user.Username, testPassword, map[string]any{"code": code})
		if got := responseOf(t, rec); rec.Code != http.StatusBadRequest || got["response"] != "Invalid or expired code." {
			t.Fatalf("%d %v", rec.Code, got)
		}
	})

	t.Run("a new code can be sent after a minute", func(t *testing.T) {
		a := newApp(t, pool).withEmail()
		user := createUser(t, pool, "resend", userOptions{unverified: true})
		a.apiLogin(user.Username, testPassword)
		a.clock.Add(EmailCodeResendCooldown - time.Millisecond)
		a.apiLogin(user.Username, testPassword)
		a.clock.Add(time.Millisecond)
		a.apiLogin(user.Username, testPassword)

		sent := a.mailer.sent(user.Email)
		if len(sent) != 2 {
			t.Fatalf("sent %v", sent)
		}
		// Only the last code works.
		if rec := a.apiLogin(user.Username, testPassword, map[string]any{"code": sent[1]}); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})

	t.Run("parallel wrong guesses count once each against the limit", func(t *testing.T) {
		a := newApp(t, pool).withEmail()
		user := createUser(t, pool, "guesses", userOptions{unverified: true})
		if err := a.credentials.SendEmailCode(t.Context(), user.Email); err != nil {
			t.Fatal(err)
		}
		code := a.mailer.sent(user.Email)[0]
		found, err := a.store.FindUser(t.Context(), user.ID)
		if err != nil {
			t.Fatal(err)
		}

		messages := make([]string, 25)
		var wg sync.WaitGroup
		for i := range messages {
			wg.Go(func() {
				guess := []byte(code)
				guess[5] = '0' + (guess[5]-'0'+byte(i%9)+1)%10
				var err error
				messages[i], err = a.credentials.verifyEmailCode(t.Context(), found, string(guess))
				if err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()

		tally := map[string]int{}
		for _, m := range messages {
			tally[m]++
		}
		want := map[string]int{"Invalid or expired code.": MaxEmailCodeAttempts, "Too many incorrect codes. Please try again later.": 25 - MaxEmailCodeAttempts}
		if !reflect.DeepEqual(tally, want) {
			t.Fatalf("tally %v", tally)
		}
		stored, _ := a.store.EmailCode(t.Context(), user.Email)
		if stored.Attempts != MaxEmailCodeAttempts {
			t.Fatalf("attempts %d", stored.Attempts)
		}

		// Even the right code is refused now, and no new one is sent.
		rec := a.apiLogin(user.Username, testPassword, map[string]any{"code": code})
		if got := responseOf(t, rec); got["response"] != "Too many incorrect codes. Please try again later." {
			t.Fatalf("%d %v", rec.Code, got)
		}
		a.clock.Add(EmailCodeResendCooldown)
		if err := a.credentials.SendEmailCode(t.Context(), user.Email); err != ErrCodeAttempts {
			t.Fatalf("SendEmailCode = %v", err)
		}

		// The count starts over an hour after the first code.
		a.clock.Add(EmailCodeAttemptWindow)
		if err := a.credentials.SendEmailCode(t.Context(), user.Email); err != nil {
			t.Fatal(err)
		}
		if rec := a.apiLogin(user.Username, testPassword, map[string]any{"code": a.mailer.sent(user.Email)[1]}); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})

	t.Run("parallel first codes for an address", func(t *testing.T) {
		a := newApp(t, pool).withEmail()
		user := createUser(t, pool, "parallel-send", userOptions{unverified: true})

		errs := make([]error, 5)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = a.credentials.SendEmailCode(t.Context(), user.Email) })
		}
		wg.Wait()

		sent := 0
		for _, err := range errs {
			if err == nil {
				sent++
			} else if err != ErrCodeCooldown {
				t.Errorf("SendEmailCode = %v", err)
			}
		}
		var rows int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM "EmailVerificationCode" WHERE identifier = $1`, user.Email).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if sent == 0 || rows != 1 {
			t.Fatalf("%d sent, %d rows", sent, rows)
		}
	})

	t.Run("no code is sent while the password is locked", func(t *testing.T) {
		a := newApp(t, pool).withEmail()
		user := createUser(t, pool, "locked-unverified", userOptions{unverified: true})
		lockOut(t, pool, user.ID, 0)

		rec := a.apiLogin(user.Username, testPassword)
		if rec.Code != http.StatusTooManyRequests || len(a.mailer.sent(user.Email)) != 0 {
			t.Fatalf("%d %s, sent %v", rec.Code, rec.Body, a.mailer.sent(user.Email))
		}
	})
}

func TestDeleteSession(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool)
	user := createUser(t, pool, "signout", userOptions{})
	other := createUser(t, pool, "signout-other", userOptions{})

	phone := a.appSession(user.Username, "Phone")
	tablet := a.appSession(user.Username, "Tablet")
	key := a.apiKey(pool, user.ID)
	browser := a.webSession(user.ID, nil)
	otherPhone := a.appSession(other.Username, "Phone")

	del := func(r *http.Request) (int, any) {
		r.Method = http.MethodDelete
		r.URL.Path = "/api/v1/session"
		rec := a.serve(r)
		return rec.Code, responseOf(t, rec)["response"]
	}
	get := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) }
	cookie := func() *http.Request { return withCookie(a.cookies.SessionName(), browser) }

	if code, msg := del(bearer(get(), phone)); code != http.StatusOK || msg != "Session revoked." {
		t.Fatalf("signing out: %d %v", code, msg)
	}
	if a.signedIn(bearer(get(), phone)) {
		t.Error("the revoked session still works")
	}
	for name, r := range map[string]*http.Request{
		"other app session":      bearer(get(), tablet),
		"API key":                bearer(get(), key),
		"web session":            cookie(),
		"other user's session":   bearer(get(), otherPhone),
		"bearer over the cookie": bearer(cookie(), tablet),
	} {
		if !a.signedIn(r) {
			t.Errorf("%s signed out", name)
		}
	}

	if code, msg := del(bearer(get(), phone)); code != http.StatusUnauthorized || msg != "Your session has expired, please log in again." {
		t.Errorf("again: %d %v", code, msg)
	}

	// API keys and web sessions aren't app sessions.
	for name, r := range map[string]*http.Request{"API key": bearer(get(), key), "web session": cookie()} {
		if code, msg := del(r); code != http.StatusNotFound || msg != "Session not found." {
			t.Errorf("%s: %d %v", name, code, msg)
		}
		if !a.signedIn(r) {
			t.Errorf("%s signed out", name)
		}
	}

	// The stored rows: only the phone session is revoked.
	revoked := map[string]bool{}
	for _, token := range accessTokens(t, pool, user.ID) {
		revoked[token.Name] = token.Revoked
	}
	if revoked["Phone"] != true || revoked["Tablet"] != false || len(revoked) != 3 {
		t.Errorf("stored tokens %v", revoked)
	}
}

// Without a usable token, no database is needed.
func TestDeleteSessionNeedsAValidToken(t *testing.T) {
	a := newApp(t, nil)
	expiring, err := a.codec.Encode(nextauth.Token{"id": 7}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	noID, _ := a.codec.Encode(nextauth.Token{"name": "x"}, time.Hour)
	// Expired days ago, as a week-long API key some app still sends.
	longExpired, _ := a.codec.Encode(nextauth.Token{"id": 7}, -72*time.Hour)
	// A clock past exp, but still within the decoder's tolerance.
	a.clock.Set(time.Now().Add(time.Hour + 5*time.Second))

	cases := []struct {
		name, authorization, want string
	}{
		{"nothing", "", "You must be logged in."},
		{"garbage", "Bearer not-a-token", "You must be logged in."},
		{"other scheme", "Basic " + expiring, "You must be logged in."},
		{"no user id", "Bearer " + noID, "You must be logged in."},
		{"expired", "Bearer " + expiring, "Your session has expired, please log in again."},
		{"long expired", "Bearer " + longExpired, "Your session has expired, please log in again."},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodDelete, "/api/v1/session", nil)
		if tc.authorization != "" {
			r.Header.Set("Authorization", tc.authorization)
		}
		rec := a.serve(r)
		if got := responseOf(t, rec); rec.Code != http.StatusUnauthorized || got["response"] != tc.want {
			t.Errorf("%s: %d %v", tc.name, rec.Code, got)
		}
	}
}
