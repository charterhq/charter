package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/account"
)

// accounts is the store of accounts.
func (s *Server) accounts() *account.Store { return &account.Store{Pool: s.Pool} }

// listAccounts: GET /v1/accounts – every account with its last login and platform role. The platform only.
func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	rows, err := s.accounts().List(r.Context(), s.PlatformGroup)
	if err != nil {
		s.Log.Error("list accounts", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": rows})
}

// platformRole: PUT|DELETE /v1/accounts/{id}/platform – gives or takes the platform role in the
// core. Nobody gives it to or takes it from themselves; a role from the provider's group is taken
// away in the provider.
func (s *Server) platformRole(grant bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeNotFound(w)
			return
		}
		if grant {
			err = s.accounts().Grant(r.Context(), id, actor(r.Context()))
		} else {
			err = s.accounts().Revoke(r.Context(), id, actor(r.Context()), s.PlatformGroup)
		}
		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, map[string]any{"account": id, "platform": grant})
		case errors.Is(err, account.ErrNotFound):
			writeNotFound(w)
		case errors.Is(err, account.ErrSelfGrant):
			writeErrCode(w, http.StatusConflict, "self_grant", err.Error())
		case errors.Is(err, account.ErrSelfRevoke):
			writeErrCode(w, http.StatusConflict, "self_revoke", err.Error())
		case errors.Is(err, account.ErrGroupRole):
			writeErrCode(w, http.StatusConflict, "group_role", err.Error())
		case errors.Is(err, account.ErrServiceAccount):
			writeErrCode(w, http.StatusUnprocessableEntity, "service_account", err.Error())
		default:
			s.Log.Error("platform role", "account", id, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
		}
	}
}
