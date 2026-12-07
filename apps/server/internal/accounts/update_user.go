package accounts

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/auth"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/mail"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// updateUserSchema is UpdateUserSchema(), which depends on whether email is enabled.
func updateUserSchema(emailEnabled bool) validate.Schema {
	email := validate.Nullish(validate.String())
	if emailEnabled {
		email = validate.String().Trim().Email().Lower()
	}
	password := func() validate.Schema { return validate.Optional(validate.String().Min(8).Max(2048)) }
	boolean := func() validate.Schema { return validate.Optional(validate.Bool()) }
	return validate.Object(
		validate.Field{Name: "name", Schema: validate.Nullish(validate.String().Trim().Max(50))},
		validate.Field{Name: "email", Schema: email},
		validate.Field{Name: "username", Schema: validate.String().Trim().Lower().Min(3).Max(50).Regex("/^[a-z0-9_-]{3,50}$/")},
		validate.Field{Name: "image", Schema: validate.Nullish(validate.String())},
		validate.Field{Name: "password", Schema: password()},
		validate.Field{Name: "newPassword", Schema: password()},
		validate.Field{Name: "oldPassword", Schema: password()},
		validate.Field{Name: "archiveAsScreenshot", Schema: boolean()},
		validate.Field{Name: "archiveAsMonolith", Schema: boolean()},
		validate.Field{Name: "archiveAsPDF", Schema: boolean()},
		validate.Field{Name: "archiveAsReadable", Schema: boolean()},
		validate.Field{Name: "archiveAsWaybackMachine", Schema: boolean()},
		validate.Field{Name: "locale", Schema: validate.Optional(validate.String().Max(20))},
		validate.Field{Name: "preventDuplicateLinks", Schema: boolean()},
		validate.Field{Name: "collectionOrder", Schema: validate.Optional(validate.Array(validate.Number()))},
		validate.Field{Name: "linksRouteTo", Schema: validate.Optional(validate.Enum("ORIGINAL", "PDF", "READABLE", "MONOLITH", "SCREENSHOT", "DETAILS"))},
	)
}

// languages and defaultLanguage are LANGUAGES and DEFAULT_LANGUAGE of
// packages/lib/languages.ts (a test keeps them the same).
var languages = []string{"en", "it", "fr", "zh", "zh-TW", "uk", "pt-BR", "ja", "es", "de", "nl", "tr", "pl", "ru"}

const defaultLanguage = "en"

// maxAvatarLength is the longest avatar data URL accepted, in UTF-16 code
// units like JavaScript's string length.
const maxAvatarLength = 1572864

const avatarTooLarge = "A file larger than 1.5MB was uploaded."

const noPassword = "User has no password. Please set one by resetting your password."

func (h *Handler) updateUser(w http.ResponseWriter, r *http.Request) {
	id, t, ok := h.itemRequest(w, r)
	if !ok {
		return
	}
	if float64(t.UserID) != id && !t.IsAdmin {
		httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
		return
	}
	if h.DemoBlocked(w) {
		return
	}
	body, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}

	// Like the Next.js route, the token's own account is updated, even for the admin.
	status, response, err := h.updateUserByID(r.Context(), t.UserID, body)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	// Changing the password revokes this web session too, so it gets a new cookie to stay signed in.
	raw, _ := body.(map[string]any)
	if status == http.StatusOK && jsTruthy(raw["newPassword"]) && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		var version int
		if err := h.Pool.QueryRow(r.Context(), `SELECT "sessionVersion" FROM "User" WHERE id = $1`, t.UserID).Scan(&version); err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		token := maps.Clone(t.Token)
		token["sessionVersion"] = version
		encoded, err := h.Tokens.Codec.Encode(token, auth.SessionMaxAge)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		h.Tokens.Cookies.SetSession(w, r, encoded, h.Now().Add(auth.SessionMaxAge))
	}

	httpx.Response(w, status, response)
}

// jsTruthy is JavaScript truthiness for a decoded body value.
func jsTruthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, err := v.Float64()
		return err != nil || (f != 0 && !math.IsNaN(f))
	case float64:
		return v != 0 && !math.IsNaN(v)
	}
	return true
}

// jsLength is a string's JavaScript length.
func jsLength(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// promptUser is what updateUserById and deleteUserById read of the account
// before checking a password.
type promptUser struct {
	ID       int
	Name     *string
	Email    *string
	Password *string
}

func (h *Handler) findPromptUser(ctx context.Context, id int) (*promptUser, error) {
	var u promptUser
	err := h.Pool.QueryRow(ctx, `SELECT id, name, email, password FROM "User" WHERE id = $1`, id).
		Scan(&u.ID, &u.Name, &u.Email, &u.Password)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

// updateUserByID is updateUserById: the status and response of a settings change.
func (h *Handler) updateUserByID(ctx context.Context, userID int, body any) (int, any, error) {
	emailEnabled := h.Config.EmailEnabled()
	parsed, message := validate.Parse(updateUserSchema(emailEnabled), body)
	if message != "" {
		return http.StatusBadRequest, message, nil
	}
	data := parsed.(map[string]any)
	raw := body.(map[string]any)

	username := data["username"].(string)
	email, _ := data["email"].(string)
	image, hasImage := data["image"].(string)
	name, _ := data["name"].(string)
	password, _ := data["password"].(string)
	newPassword, _ := data["newPassword"].(string)
	oldPassword, _ := data["oldPassword"].(string)

	var takenUsername, takenEmail *string
	err := h.Pool.QueryRow(ctx, `
		SELECT username, email FROM "User"
		WHERE id <> $1 AND (username = $2 OR ($3 AND email = $4)) LIMIT 1`,
		userID, username, emailEnabled, email).Scan(&takenUsername, &takenEmail)
	if err == nil {
		// Compared like the Next.js controller, where a missing email on both sides counts as the same.
		sameEmail := (data["email"] == nil && takenEmail == nil) ||
			(data["email"] != nil && takenEmail != nil && strings.ToLower(strings.TrimSpace(email)) == strings.TrimSpace(*takenEmail))
		switch {
		case sameEmail:
			return http.StatusBadRequest, "Email is taken.", nil
		case takenUsername != nil && strings.TrimSpace(username) == strings.TrimSpace(*takenUsername):
			return http.StatusBadRequest, "Username is taken.", nil
		}
		return http.StatusBadRequest, "Username/Email is taken.", nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, err
	}

	// The avatar is saved (or removed) before anything else is checked, as in the Next.js controller.
	avatarPath := fmt.Sprintf("uploads/avatar/%d.jpg", userID)
	switch {
	case hasImage && strings.HasPrefix(image, "data:image/jpeg;base64") && jsLength(image) < maxAvatarLength:
		if err := h.saveAvatar(ctx, avatarPath, strings.TrimPrefix(image, "data:image/jpeg;base64,")); err != nil {
			slog.Error("could not save the avatar", "error", err)
		}
	case hasImage && jsLength(image) >= maxAvatarLength:
		return http.StatusBadRequest, avatarTooLarge, nil
	case hasImage && image == "":
		if err := h.Storage.Remove(ctx, avatarPath); err != nil {
			slog.Error("could not remove the avatar", "error", err)
		}
	}

	account, err := h.findPromptUser(ctx, userID)
	if err != nil {
		return 0, nil, err
	}

	// The email arrives lowercased, but an older account's can be stored with
	// capitals, so one sent back the way it was loaded is unchanged too.
	if account != nil && account.Email != nil && *account.Email != "" && email != "" && email != *account.Email && raw["email"] != any(*account.Email) {
		if password == "" {
			return http.StatusBadRequest, "Invalid password.", nil
		}
		if account.Password == nil {
			return http.StatusBadRequest, noPassword, nil
		}
		check, err := h.Credentials.CheckPassword(ctx, account.ID, *account.Password, password)
		if err != nil {
			return 0, nil, err
		}
		switch check.Status {
		case auth.LoginTooManyAttempts:
			return http.StatusTooManyRequests, check.Message, nil
		case auth.LoginInvalidCredentials:
			return http.StatusBadRequest, "Password is incorrect.", nil
		}

		greeting := strings.TrimSpace(name)
		if greeting == "" && account.Name != nil {
			greeting = *account.Name
		}
		if greeting == "" {
			greeting = "LinkVault User"
		}
		h.requestEmailChange(ctx, *account.Email, email, greeting)
	}

	if newPassword != "" || oldPassword != "" {
		if account == nil || account.Password == nil {
			return http.StatusBadRequest, noPassword, nil
		}
		if newPassword == "" || oldPassword == "" {
			return http.StatusBadRequest, "Please fill out all the fields.", nil
		}
		check, err := h.Credentials.CheckPassword(ctx, account.ID, *account.Password, oldPassword)
		if err != nil {
			return 0, nil, err
		}
		switch {
		case check.Status == auth.LoginTooManyAttempts:
			return http.StatusTooManyRequests, check.Message, nil
		case check.Status == auth.LoginInvalidCredentials:
			return http.StatusBadRequest, "Old password is incorrect.", nil
		case newPassword == oldPassword:
			return http.StatusBadRequest, "New password must be different from the old password.", nil
		}
	}

	var set updateSet
	set.setPresent(data, "name", "name")
	set.set("username", username)
	switch {
	case strings.HasPrefix(image, "http"):
		set.set("image", image)
	case image != "":
		set.set("image", avatarPath)
	default:
		set.set("image", "")
	}
	if order, ok := data["collectionOrder"].([]any); ok {
		ids, err := uniqueIDs(order)
		if err != nil {
			return 0, nil, err
		}
		set.set(`"collectionOrder"`, ids)
	}
	locale, _ := data["locale"].(string)
	if !slices.Contains(languages, locale) {
		locale = defaultLanguage
	}
	set.set("locale", locale)
	for _, column := range []string{"archiveAsScreenshot", "archiveAsMonolith", "archiveAsPDF", "archiveAsReadable", "archiveAsWaybackMachine", "preventDuplicateLinks"} {
		set.setPresent(data, column, `"`+column+`"`)
	}
	if route, ok := data["linksRouteTo"]; ok {
		set.args = append(set.args, route)
		set.columns = append(set.columns, `"linksRouteTo" = $`+strconv.Itoa(len(set.args))+`::"LinksRouteTo"`)
	}
	if newPassword != "" {
		hash, err := auth.HashPassword(newPassword)
		if err != nil {
			return 0, nil, err
		}
		set.set("password", hash)
		// A new password starts with no wrong attempts.
		set.set(`"passwordRetries"`, 0)
		set.set(`"passwordRetryAt"`, nil)
	}

	now := h.Now().UTC().Truncate(time.Millisecond)
	query, args := set.sql(userID, now)
	var updated user
	var hasPassword bool
	var sections []dashboardSection
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		var err error
		if updated, hasPassword, err = scanUser(tx.QueryRow(ctx, query, args...)); err != nil {
			return err
		}
		if sections, err = loadDashboardSections(ctx, tx, userID); err != nil {
			return err
		}
		// A changed password signs out every session and revokes every access token.
		if newPassword != "" {
			return revokeUserSessions(ctx, tx, userID, now)
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}

	if updated.Image != nil && *updated.Image != "" {
		withTime := *updated.Image + "?" + strconv.FormatInt(h.Now().UnixMilli(), 10)
		updated.Image = &withTime
	} else {
		empty := ""
		updated.Image = &empty
	}
	return http.StatusOK, accountUser{updated, sections, hasPassword}, nil
}

// uniqueIDs drops repeated collection ids, keeping the first of each, then
// stores them like Prisma's Int[]: fractions truncated (so 2.5 and 2 both
// become 2) and anything outside 32 bits refused.
func uniqueIDs(values []any) ([]int32, error) {
	seen := make([]float64, 0, len(values))
	ids := make([]int32, 0, len(values))
	for _, v := range values {
		f := v.(float64)
		if slices.Contains(seen, f) {
			continue
		}
		seen = append(seen, f)
		n := math.Trunc(f)
		if n > math.MaxInt32 || n < math.MinInt32 {
			return nil, fmt.Errorf("collection order: %v is not a 32-bit integer", f)
		}
		ids = append(ids, int32(n))
	}
	return ids, nil
}

// saveAvatar writes the base64 JPEG, decoded like Node's Buffer.from(data, "base64").
func (h *Handler) saveAvatar(ctx context.Context, path, data string) error {
	if err := h.Storage.CreateFolder(ctx, "uploads/avatar"); err != nil {
		return err
	}
	return h.Storage.Write(ctx, path, decodeBase64Loose(data))
}

// decodeBase64Loose decodes like Node: both alphabets, other characters
// skipped, the first "=" ends the data and a dangling last character is dropped.
func decodeBase64Loose(s string) []byte {
	clean := make([]byte, 0, len(s))
loop:
	for _, c := range []byte(s) {
		switch {
		case c == '=':
			break loop
		case c == '-':
			clean = append(clean, '+')
		case c == '_':
			clean = append(clean, '/')
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/':
			clean = append(clean, c)
		}
	}
	if len(clean)%4 == 1 {
		clean = clean[:len(clean)-1]
	}
	out := make([]byte, base64.RawStdEncoding.DecodedLen(len(clean)))
	n, _ := base64.RawStdEncoding.Decode(out, clean)
	return out[:n]
}

// revokeUserSessions signs the user out everywhere: web sessions issued
// before the version bump stop working, and every access token (app
// sessions included) is revoked.
func revokeUserSessions(ctx context.Context, q api.Querier, userID int, now time.Time) error {
	if _, err := q.Exec(ctx, `UPDATE "User" SET "sessionVersion" = "sessionVersion" + 1, "updatedAt" = $2 WHERE id = $1`, userID, now); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `UPDATE "AccessToken" SET revoked = true, "updatedAt" = $2 WHERE "userId" = $1 AND revoked = false`, userID, now)
	return err
}

// emailChangeMailer is the mail.Sender behind Credentials.Mailer when email is enabled.
type emailChangeMailer interface {
	SendEmailChangeVerification(ctx context.Context, data mail.EmailChange) error
}

// requestEmailChange is sendChangeEmailVerificationRequest: it records the
// pending address with a one-day token for the current one, and emails the
// verification link (to /auth/verify-email) to the new address. Like the
// Next.js controller, the settings are saved whether or not this works, so
// failures are only logged, and the mail goes out after the response.
func (h *Handler) requestEmailChange(ctx context.Context, oldEmail, newEmail, user string) {
	b := make([]byte, 32)
	rand.Read(b)
	token := hex.EncodeToString(b)
	now := h.Now().UTC().Truncate(time.Millisecond)

	// oldEmail is the account's email as stored, which can have capitals on
	// an older account; the verification finds the account by the token's identifier.
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		// Updating the user first locks the row, so concurrent requests run one
		// after another and each one sees the tokens the previous one created.
		tag, err := tx.Exec(ctx, `UPDATE "User" SET "unverifiedNewEmail" = $2, "updatedAt" = $3 WHERE email = $1`,
			oldEmail, strings.ToLower(newEmail), now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("no user with the email %q", oldEmail)
		}
		// Tokens from earlier requests were sent to a different address, so
		// they must not be able to verify the new one.
		if _, err := tx.Exec(ctx, `DELETE FROM "VerificationToken" WHERE identifier = $1`, oldEmail); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO "VerificationToken" (identifier, token, expires, "createdAt", "updatedAt") VALUES ($1, $2, $3, $4, $4)`,
			oldEmail, token, now.Add(24*time.Hour), now)
		return err
	})
	if err != nil {
		slog.Error("could not request the email change", "error", err)
		return
	}

	mailer, ok := h.Credentials.Mailer.(emailChangeMailer)
	if !ok {
		slog.Error("could not send the email change verification: email is not configured")
		return
	}
	data := mail.EmailChange{
		User:     user,
		BaseURL:  h.BaseURL,
		OldEmail: oldEmail,
		NewEmail: newEmail,
		URL:      h.BaseURL + "/auth/verify-email?token=" + token,
	}
	go func() {
		if err := mailer.SendEmailChangeVerification(context.WithoutCancel(ctx), data); err != nil {
			slog.Error("could not send the email change verification", "error", err)
		}
	}()
}
