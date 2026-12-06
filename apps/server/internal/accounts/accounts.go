// Package accounts serves sign up, the admin's user list, the signed-in
// user, public profiles and API keys.
package accounts

import (
	"net/http"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
)

type Handler struct{ *api.Deps }

func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/tokens", api.Methods{"GET": h.listTokens, "POST": h.createToken})
	api.Handle(mux, "/api/v1/tokens/{id}", api.Methods{"DELETE": h.revokeToken})
	api.Handle(mux, "/api/v1/users", api.Methods{"GET": h.listUsers, "POST": h.createUser})
	api.Handle(mux, "/api/v1/users/me", api.Methods{"GET": h.me})
	api.Handle(mux, "/api/v1/public/users/{id}", api.Methods{"GET": h.publicUser})
}
