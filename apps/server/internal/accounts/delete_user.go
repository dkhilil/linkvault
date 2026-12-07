package accounts

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/auth"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
)

func (h *Handler) deleteUser(w http.ResponseWriter, r *http.Request) {
	id, t, ok := h.itemRequest(w, r)
	if !ok {
		return
	}
	if h.DemoBlocked(w) {
		return
	}
	body, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}

	user, err := h.findPromptUser(r.Context(), t.UserID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if user == nil {
		httpx.Response(w, http.StatusNotFound, "Invalid credentials.")
		return
	}

	if !t.IsAdmin {
		if float64(t.UserID) != id {
			httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
			return
		}
		if user.Password == nil {
			httpx.Response(w, http.StatusUnauthorized, noPassword)
			return
		}
		// Next.js crashed (500) on a missing password after counting the
		// attempt; here it counts as a wrong one.
		fields, _ := body.(map[string]any)
		password, _ := fields["password"].(string)
		check, err := h.Credentials.CheckPassword(r.Context(), user.ID, *user.Password, password)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		switch check.Status {
		case auth.LoginTooManyAttempts:
			httpx.Response(w, http.StatusTooManyRequests, check.Message)
			return
		case auth.LoginInvalidCredentials:
			httpx.Response(w, http.StatusUnauthorized, "Invalid credentials.")
			return
		}
	}

	// As in the Next.js controller, a failed deletion (such as the admin
	// deleting an id nobody has) is only logged.
	if id != math.Trunc(id) || id > math.MaxInt32 || id < math.MinInt32 {
		slog.Error("could not delete the user: the id is not a 32-bit integer", "user", id)
	} else if err := h.deleteAccount(r.Context(), int(id)); err != nil {
		slog.Error("could not delete the user", "user", id, "error", err)
	}
	httpx.Response(w, http.StatusOK, "User account and all related data deleted successfully.")
}

// deleteAccount removes the files of the user's collections and avatar, then
// the user, whose rows cascade.
func (h *Handler) deleteAccount(ctx context.Context, id int) error {
	return pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM "Collection" WHERE "ownerId" = $1`, id)
		if err != nil {
			return err
		}
		collections, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return err
		}
		for _, c := range collections {
			for _, folder := range []string{fmt.Sprintf("archives/%d", c), fmt.Sprintf("archives/preview/%d", c)} {
				if err := h.Storage.RemoveFolder(ctx, folder); err != nil {
					slog.Error("could not remove a collection's files", "folder", folder, "error", err)
				}
			}
		}
		if err := h.Storage.Remove(ctx, fmt.Sprintf("uploads/avatar/%d.jpg", id)); err != nil {
			slog.Error("could not remove the avatar", "user", id, "error", err)
		}

		tag, err := tx.Exec(ctx, `DELETE FROM "User" WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("no user %d", id)
		}
		return nil
	})
}
