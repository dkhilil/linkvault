package auth

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/db"
)

func (a *app) login(username, password string) LoginResult {
	a.t.Helper()
	result, err := a.credentials.Verify(context.Background(), username, password, "")
	if err != nil {
		a.t.Fatal(err)
	}
	return result
}

func (a *app) failLogins(username string, count int) {
	a.t.Helper()
	for i := range count {
		if got := a.login(username, fmt.Sprintf("wrong-%d", i)); got.Status != LoginInvalidCredentials {
			a.t.Fatalf("wrong password %d: %+v", i, got)
		}
	}
}

func tooMany(seconds int) LoginResult {
	plural := "s"
	if seconds == 1 {
		plural = ""
	}
	return LoginResult{
		Status:     LoginTooManyAttempts,
		Message:    fmt.Sprintf("Too many incorrect passwords. Please try again in %d second%s.", seconds, plural),
		RetryAfter: seconds,
	}
}

func tally(results []LoginResult) map[LoginStatus]int {
	counts := map[LoginStatus]int{}
	for _, r := range results {
		counts[r.Status]++
	}
	return counts
}

func TestTooManyAttemptsWait(t *testing.T) {
	for _, tc := range []struct {
		wait time.Duration
		want int
	}{
		{25 * time.Second, 25},
		{15 * time.Second, 15},
		{14001 * time.Millisecond, 15},
		{500 * time.Millisecond, 1},
		{time.Millisecond, 1},
		{0, 1},
		{-time.Second, 1},
		// The last attempt ahead of the clock: no more than the delay.
		{45 * time.Second, 25},
	} {
		if got := tooManyAttempts(tc.wait); !reflect.DeepEqual(got, tooMany(tc.want)) {
			t.Errorf("%s: %+v, want %d seconds", tc.wait, got, tc.want)
		}
	}
}

// The limit goes by the database's clock, so the cases set the last attempt
// relative to it. The login runs a moment after lockOut, up to seconds on a
// busy test machine, so no case is within 5 seconds of a boundary; the
// boundaries of the shown wait are TestTooManyAttemptsWait's.
func TestPasswordRetryTiming(t *testing.T) {
	pool := needDB(t)

	cases := []struct {
		name     string
		ago      time.Duration // the last attempt, before now
		status   LoginStatus
		min, max int // the wait shown
		after    int // retry count afterwards
	}{
		{"right away", 0, LoginTooManyAttempts, 20, 25, MaxPasswordRetries},
		{"10 seconds later", 10 * time.Second, LoginTooManyAttempts, 10, 15, MaxPasswordRetries},
		{"30 seconds later", 30 * time.Second, LoginSuccess, 0, 0, 0},
		// A last attempt in the future (the database's clock went back) counts
		// as recent up to the delay, with no more than the delay shown...
		{"last attempt 20 seconds ahead", -20 * time.Second, LoginTooManyAttempts, 25, 25, MaxPasswordRetries},
		{"last attempt 25 seconds ahead", -PasswordRetryDelay, LoginTooManyAttempts, 25, 25, MaxPasswordRetries},
		// ...and doesn't lock the account when it's further ahead.
		{"last attempt 30 seconds ahead", -30 * time.Second, LoginSuccess, 0, 0, 0},
		{"last attempt an hour ahead", -time.Hour, LoginSuccess, 0, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp(t, pool)
			user := createUser(t, pool, "timing", userOptions{})
			lockOut(t, pool, user.ID, tc.ago)

			got := a.login(user.Username, testPassword)
			if (got.User != nil) != (tc.status == LoginSuccess) {
				t.Errorf("user %+v", got.User)
			}
			if got.Status != tc.status || got.RetryAfter < tc.min || got.RetryAfter > tc.max {
				t.Errorf("got %+v, want status %d and a wait of %d to %d seconds", got, tc.status, tc.min, tc.max)
			}
			if count, _ := retries(t, pool, user.ID); count != tc.after {
				t.Errorf("%d retries", count)
			}
		})
	}
}

func TestPasswordRetries(t *testing.T) {
	pool := needDB(t)

	t.Run("one attempt gets through every 25 seconds", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "window", userOptions{})
		a.failLogins(user.Username, 15)
		if got := a.login(user.Username, "wrong-again"); got.Status != LoginTooManyAttempts {
			t.Fatalf("%+v", got)
		}

		passTime(t, pool, user.ID, 26*time.Second)
		if got := a.login(user.Username, "wrong-again"); got.Status != LoginInvalidCredentials {
			t.Fatalf("%+v", got)
		}
		if got := a.login(user.Username, testPassword); got.Status != LoginTooManyAttempts || got.RetryAfter < 20 {
			t.Fatalf("%+v", got)
		}
		if count, _ := retries(t, pool, user.ID); count != 16 {
			t.Fatalf("%d retries", count)
		}
	})

	t.Run("the right password after the wait starts the count over", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "recovered", userOptions{})
		a.failLogins(user.Username, 15)
		passTime(t, pool, user.ID, 26*time.Second)

		if got := a.login(user.Username, testPassword); got.Status != LoginSuccess {
			t.Fatalf("%+v", got)
		}
		if count, at := retries(t, pool, user.ID); count != 0 || at != nil {
			t.Fatalf("%d retries at %v", count, at)
		}
		a.failLogins(user.Username, 15)
	})

	t.Run("other accounts aren't slowed down", func(t *testing.T) {
		a := newApp(t, pool)
		target := createUser(t, pool, "target", userOptions{})
		other := createUser(t, pool, "bystander", userOptions{})
		a.failLogins(target.Username, 15)

		if got := a.login(other.Username, "wrong"); got.Status != LoginInvalidCredentials {
			t.Fatalf("%+v", got)
		}
		if got := a.login(other.Username, testPassword); got.Status != LoginSuccess {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("only 15 of 40 parallel wrong passwords are checked", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "parallel", userOptions{})
		got := parallelLogins(a, user.Username, 40, func(i int) string { return fmt.Sprintf("parallel-%d", i) })
		if want := (map[LoginStatus]int{LoginInvalidCredentials: 15, LoginTooManyAttempts: 25}); !reflect.DeepEqual(got, want) {
			t.Fatalf("%v", got)
		}
	})

	t.Run("only one of 20 parallel wrong passwords is checked after the wait", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "parallel-window", userOptions{})
		a.failLogins(user.Username, 15)
		passTime(t, pool, user.ID, 26*time.Second)

		got := parallelLogins(a, user.Username, 20, func(i int) string { return fmt.Sprintf("parallel-%d", i) })
		if want := (map[LoginStatus]int{LoginInvalidCredentials: 1, LoginTooManyAttempts: 19}); !reflect.DeepEqual(got, want) {
			t.Fatalf("%v", got)
		}
		if count, _ := retries(t, pool, user.ID); count != 16 {
			t.Fatalf("%d retries", count)
		}
	})

	// A correct password starts the count over, so attempts still in flight
	// can go through too; only the right password can do that.
	t.Run("the right password gets through among parallel attempts after the wait", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "parallel-right", userOptions{})
		a.failLogins(user.Username, 15)
		passTime(t, pool, user.ID, 26*time.Second)

		got := parallelLogins(a, user.Username, 20, func(int) string { return testPassword })
		if got[LoginSuccess] < 1 || got[LoginSuccess]+got[LoginTooManyAttempts] != 20 {
			t.Fatalf("%v", got)
		}
		if count, _ := retries(t, pool, user.ID); count != 0 {
			t.Fatalf("%d retries", count)
		}
	})

	// By the servers' own clocks, b's attempts an hour ahead would get through,
	// and a would then take them for a clock that was off and let its own through.
	t.Run("servers whose clocks disagree share the limit", func(t *testing.T) {
		a := newApp(t, pool)
		b := newApp(t, pool)
		b.clock.Add(time.Hour)
		user := createUser(t, pool, "skewed", userOptions{})
		a.failLogins(user.Username, 15)

		for i, server := range []*app{b, a, b} {
			if got := server.login(user.Username, testPassword); got.Status != LoginTooManyAttempts {
				t.Fatalf("login %d: %+v", i, got)
			}
		}
		if count, _ := retries(t, pool, user.ID); count != 15 {
			t.Fatalf("%d retries", count)
		}
	})

	t.Run("attempts by username and by email in any case count together", func(t *testing.T) {
		a := newApp(t, pool).withEmail()
		user := createUser(t, pool, "email-or-username", userOptions{})
		for i, login := range []string{user.Username, user.Email, strings.ToUpper(user.Email)} {
			for j := range 5 {
				if got := a.login(login, fmt.Sprintf("wrong-%d-%d", i, j)); got.Status != LoginInvalidCredentials {
					t.Fatalf("%s: %+v", login, got)
				}
			}
		}
		if got := a.login(strings.ToUpper(user.Username), testPassword); got.Status != LoginTooManyAttempts {
			t.Fatalf("%+v", got)
		}
	})
}

func parallelLogins(a *app, username string, n int, password func(i int) string) map[LoginStatus]int {
	results := make([]LoginResult, n)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			result, err := a.credentials.Verify(context.Background(), username, password(i), "")
			if err != nil {
				a.t.Error(err)
			}
			results[i] = result
		})
	}
	wg.Wait()
	return tally(results)
}

// The demo's password is shown on its login page, so the limit would only let
// anyone keep every visitor from signing in.
func TestDemoAccount(t *testing.T) {
	pool := needDB(t)

	t.Run("signs in after any number of wrong passwords, without counting them", func(t *testing.T) {
		a := newApp(t, pool)
		demo := createUser(t, pool, "demo", userOptions{})
		a.credentials.DemoUsername = demo.Username
		b := newBrowser(a)

		for i := range 10 {
			if got := webLoginError(t, b.signIn(demo.Username, fmt.Sprintf("wrong-web-%d", i))); got != "Invalid credentials." {
				t.Fatalf("web: %q", got)
			}
		}
		a.failAPILogins(demo.Username, 10)

		if rec := b.signIn(demo.Username, testPassword); webLoginError(t, rec) != "" || b.sessionToken() == "" {
			t.Fatalf("web: %d %s", rec.Code, rec.Body)
		}
		if rec := a.apiLogin(demo.Username, testPassword); rec.Code != http.StatusOK {
			t.Fatalf("api: %d %s", rec.Code, rec.Body)
		}
		if count, at := retries(t, pool, demo.ID); count != 0 || at != nil {
			t.Fatalf("%d retries at %v", count, at)
		}
	})

	t.Run("signs in when locked before demo mode", func(t *testing.T) {
		a := newApp(t, pool)
		demo := createUser(t, pool, "demo-locked", userOptions{})
		execSQL(t, pool, `UPDATE "User" SET "passwordRetries" = 40, "passwordRetryAt" = $2 WHERE id = $1`, demo.ID, a.clock.Now())
		a.credentials.DemoUsername = demo.Username

		if got := webLoginError(t, newBrowser(a).signIn(demo.Username, testPassword)); got != "" {
			t.Fatalf("%q", got)
		}
	})

	t.Run("the demo username matches in any case", func(t *testing.T) {
		a := newApp(t, pool)
		demo := createUser(t, pool, "demo-case", userOptions{})
		a.credentials.DemoUsername = strings.ToUpper(demo.Username)
		a.failAPILogins(demo.Username, 15)

		if rec := a.apiLogin(demo.Username, testPassword); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})

	t.Run("no password field is a wrong password", func(t *testing.T) {
		a := newApp(t, pool)
		demo := createUser(t, pool, "demo-no-password", userOptions{})
		a.credentials.DemoUsername = demo.Username

		b := newBrowser(a)
		if got := webLoginError(t, b.post("/api/v1/auth/callback/credentials", map[string]string{"username": demo.Username, "csrfToken": b.csrf(), "json": "true"})); got != "Invalid credentials." {
			t.Fatalf("%q", got)
		}
	})

	t.Run("other accounts keep the limit, and so does the demo name without demo mode", func(t *testing.T) {
		for _, demoMode := range []bool{true, false} {
			a := newApp(t, pool)
			demo := createUser(t, pool, "demo-owner", userOptions{})
			other := createUser(t, pool, "demo-other", userOptions{})
			if demoMode {
				a.credentials.DemoUsername = demo.Username
			}
			limited := other
			if !demoMode {
				limited = demo
			}

			a.failAPILogins(limited.Username, 15)
			if rec := a.apiLogin(limited.Username, testPassword); rec.Code != http.StatusTooManyRequests {
				t.Fatalf("demo mode %v: %d %s", demoMode, rec.Code, rec.Body)
			}
		}
	})
}

// Prisma writes UTC timestamps without a time zone, so the database's own time
// zone mustn't shift the 25 seconds.
func TestPasswordRetriesWithDatabaseInAnotherTimeZone(t *testing.T) {
	needDB(t)
	const zone = "Pacific/Kiritimati" // UTC+14
	databaseURL := os.Getenv("DATABASE_URL")
	sep := "?"
	if strings.Contains(databaseURL, "?") {
		sep = "&"
	}
	pool, err := db.Open(t.Context(), databaseURL+sep+"timezone="+zone)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	var setting string
	if err := pool.QueryRow(t.Context(), `SELECT current_setting('TimeZone')`).Scan(&setting); err != nil || setting != zone {
		t.Fatalf("TimeZone %q, %v", setting, err)
	}

	a := newApp(t, pool)
	user := createUser(t, pool, "timezone", userOptions{})
	a.failLogins(user.Username, 15)

	if _, at := retries(t, pool, user.ID); at == nil || time.Since(*at).Abs() > time.Minute {
		t.Fatalf("last attempt stored as %v, want about %v", at, time.Now().UTC())
	}
	if got := a.login(user.Username, testPassword); got.Status != LoginTooManyAttempts || got.RetryAfter < 20 {
		t.Fatalf("%+v", got)
	}
	passTime(t, pool, user.ID, 26*time.Second)
	if got := a.login(user.Username, testPassword); got.Status != LoginSuccess {
		t.Fatalf("%+v", got)
	}
}
