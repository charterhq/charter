package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/webhook"
)

var secretName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// listSecrets lists the secrets of the registry and the db values: metadata, never a value.
//
//	GET /v1/secrets
func (s *Server) listSecrets(w http.ResponseWriter, r *http.Request) {
	list, err := integration.Secrets(r.Context(), s.Pool, time.Now())
	if err != nil {
		s.Log.Error("secrets read", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	store := s.Integrations.Store
	writeJSON(w, http.StatusOK, map[string]any{"secrets": list, "backends": map[string]bool{
		secret.BackendEnv: store.On(secret.BackendEnv), secret.BackendFile: store.On(secret.BackendFile),
		secret.BackendDB: s.Values != nil, secret.BackendVault: store.On(secret.BackendVault)}})
}

// getSecret is the metadata of one secret or db value.
//
//	GET /v1/secrets/{name}
func (s *Server) getSecret(w http.ResponseWriter, r *http.Request) {
	list, err := integration.Secrets(r.Context(), s.Pool, time.Now())
	if err != nil {
		s.Log.Error("secrets read", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	name := chi.URLParam(r, "name")
	for _, v := range list {
		if v.Name == name {
			writeJSON(w, http.StatusOK, v)
			return
		}
	}
	writeErrCode(w, http.StatusNotFound, "not_found", "no secret "+name)
}

// changeValues runs a write of db values with its audit and tells the replicas: values_generation + 1.
func (s *Server) changeValues(r *http.Request, action audit.Action, name string, write func(tx pgx.Tx) error) error {
	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(tx); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, actor(ctx).Entry(action, "db:"+name, map[string]string{"name": name})); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE integrations_state SET values_generation = values_generation + 1`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// putSecretValue stores the value of a db secret. Neither the body nor an error of reading it is logged
// or answered: the error is a fixed text.
//
//	PUT /v1/secrets/{name}/value   {"value": "..."}, up to 64 KiB
func (s *Server) putSecretValue(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !secretName.MatchString(name) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "a db secret name is [a-z0-9][a-z0-9-]*")
		return
	}
	if strings.HasPrefix(name, webhook.SecretPrefix) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "names "+webhook.SecretPrefix+"* are the keys of webhooks: they change with the webhook")
		return
	}
	if strings.HasPrefix(name, integration.ConnectionSecretPrefix) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "names "+integration.ConnectionSecretPrefix+"* are the keys of connections to systems: they change with the connection")
		return
	}
	if integration.IsKeySecret(name) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "this name is of a key a person has for a system: it changes through /v1/me/keys")
		return
	}
	if accesses.IsClientSecret(name) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "this name is of a registration at a server where people sign in")
		return
	}
	if strings.HasPrefix(name, integration.LinkSecretPrefix) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "names "+integration.LinkSecretPrefix+"* are of keys people have for systems: they change through /v1/me/keys")
		return
	}
	if strings.HasPrefix(name, "acc-") {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "names acc-* are the keys of accesses of owners: they change through /v1/accesses")
		return
	}
	if s.Values == nil {
		writeErrCode(w, http.StatusConflict, "backend_disabled", secret.ErrBackendOff.Error())
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, secret.MaxValueBytes+1024+1))
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	if len(raw) > secret.MaxValueBytes+1024 {
		writeErrCode(w, http.StatusRequestEntityTooLarge, "too_large", "a value is up to 64 KiB")
		return
	}
	var body struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(raw, &body) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	switch {
	case len(body.Value) > secret.MaxValueBytes:
		writeErrCode(w, http.StatusRequestEntityTooLarge, "too_large", "a value is up to 64 KiB")
		return
	case len(body.Value) < secret.MinValueLen:
		writeErrCode(w, http.StatusUnprocessableEntity, "too_short", "a value is at least 8 characters: a shorter one could not be masked")
		return
	}
	if err := s.changeValues(r, audit.SecretSet, name, func(tx pgx.Tx) error {
		return s.Values.Set(r.Context(), tx, name, body.Value, caller(r.Context()))
	}); err != nil {
		s.Log.Error("secret value not stored", "name", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteSecretValue deletes the value of a db secret; a secret of the file that names it is missing then.
//
//	DELETE /v1/secrets/{name}/value
func (s *Server) deleteSecretValue(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if strings.HasPrefix(name, webhook.SecretPrefix) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "names "+webhook.SecretPrefix+"* are the keys of webhooks: they change with the webhook")
		return
	}
	if strings.HasPrefix(name, integration.ConnectionSecretPrefix) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "names "+integration.ConnectionSecretPrefix+"* are the keys of connections to systems: they change with the connection")
		return
	}
	if integration.IsKeySecret(name) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "this name is of a key a person has for a system: it changes through /v1/me/keys")
		return
	}
	if accesses.IsClientSecret(name) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "this name is of a registration at a server where people sign in")
		return
	}
	if strings.HasPrefix(name, integration.LinkSecretPrefix) {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "names "+integration.LinkSecretPrefix+"* are of keys people have for systems: they change through /v1/me/keys")
		return
	}
	if strings.HasPrefix(name, "acc-") {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "names acc-* are the keys of accesses of owners: they change through /v1/accesses")
		return
	}
	errNone := errors.New("no value")
	err := s.changeValues(r, audit.SecretDelete, name, func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `DELETE FROM secret_values WHERE name = $1`, name)
		if err == nil && tag.RowsAffected() == 0 {
			return errNone
		}
		return err
	})
	switch {
	case errors.Is(err, errNone):
		writeErrCode(w, http.StatusNotFound, "not_found", "no value of db:"+name)
	case err != nil:
		s.Log.Error("secret value not deleted", "name", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// rekeySecrets re-encrypts the db values under the old master key with the current one.
//
//	POST /v1/secrets/rekey
func (s *Server) rekeySecrets(w http.ResponseWriter, r *http.Request) {
	if s.Values == nil {
		writeErrCode(w, http.StatusConflict, "backend_disabled", secret.ErrBackendOff.Error())
		return
	}
	n, left, err := s.Values.Rekey(r.Context())
	switch {
	case errors.Is(err, secret.ErrNoOldKey):
		writeErrCode(w, http.StatusConflict, "no_old_key", err.Error())
		return
	case err != nil:
		s.Log.Error("secrets rekey", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// the rekey commits by itself: its row follows in a transaction of its own
	if err := pgx.BeginFunc(r.Context(), s.Pool, func(tx pgx.Tx) error {
		return audit.Write(r.Context(), tx, actor(r.Context()).Entry(audit.SecretRekey, "", map[string]int{"rekeyed": n, "remaining_old": left}))
	}); err != nil {
		s.Log.Error("audit of a rekey", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]int{"rekeyed": n, "remaining_old": left})
}
