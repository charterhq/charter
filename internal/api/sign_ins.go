package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/audit"
)

// signInCookie binds a sign-in to the browser that began it: each has a cookie of its own, for a person may have several
// open. It goes to the address the browser comes back to and to the one that takes a pasted address.
func signInCookie(id uuid.UUID) string {
	return "charter_sign_in_" + strings.ReplaceAll(id.String(), "-", "")
}

func (s *Server) setSignInCookie(w http.ResponseWriter, id uuid.UUID, verifier string) {
	age := int(accesses.SignInTime.Seconds())
	if verifier == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: signInCookie(id), Value: verifier, Path: s.OIDC.CookiePath + "v1/", MaxAge: age, HttpOnly: true,
		Secure: s.OIDC.secure(), SameSite: http.SameSiteLaxMode})
}

func verifierOf(r *http.Request) func(uuid.UUID) string {
	return func(id uuid.UUID) string {
		if c, err := r.Cookie(signInCookie(id)); err == nil {
			return c.Value
		}
		return ""
	}
}

// beginSignIn begins a sign-in of the caller to a system and says where the browser goes.
//
//	POST /v1/me/sign-ins   {"system": "tracker", "return_to": "/ui/..."}
func (s *Server) beginSignIn(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	var b struct {
		System   string `json:"system"`
		ReturnTo string `json:"return_to"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&b) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	in, err := s.Systems.BeginSignIn(r.Context(), actor(r.Context()), account, b.System, safeReturn(b.ReturnTo, s.OIDC.home()))
	s.signInBegun(w, in, err)
}

func (s *Server) signInBegun(w http.ResponseWriter, in *accesses.SignInBegun, err error) {
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.setSignInCookie(w, in.ID, in.Verifier)
	writeJSON(w, http.StatusCreated, in)
}

// getSignIn says what became of a sign-in of the caller.
//
//	GET /v1/me/sign-ins/{id}
func (s *Server) getSignIn(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeErrCode(w, http.StatusNotFound, "sign_in_expired", "no such sign-in")
		return
	}
	st, err := s.Systems.SignIn(r.Context(), account, id)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// pasteSignIn takes the address the browser stopped at, where it could not come back to Charter by itself.
//
//	POST /v1/me/sign-ins/{id}/return   {"address": "http://localhost:47813/..."}
func (s *Server) pasteSignIn(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	var b struct {
		Address string `json:"address"`
	}
	if err != nil || json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&b) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	came, err := accesses.Pasted(b.Address)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	// the address of another sign-in of the same person is a wrong one here
	verifier := verifierOf(r)
	came.Operator = s.platform(r.Context())
	came.Account, came.Verifier = account, func(of uuid.UUID) string {
		if of != id {
			return ""
		}
		return verifier(of)
	}
	st, err := s.Systems.EndSignIn(r.Context(), actor(r.Context()), came)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.setSignInCookie(w, id, "")
	writeJSON(w, http.StatusOK, st)
}

// signInCallback takes the browser back from the page of a service and sends it where the person was. It stands outside
// auth: the browser may come by the other name of this computer, where it has no cookie.
//
//	GET /v1/oauth/callback/{as}?code=&state=
//	GET /v1/oauth/callback/{as}/{sign-in}?code=&state=
func (s *Server) signInCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer") // the address has the code
	w.Header().Set("Cache-Control", "no-store")
	as := chi.URLParam(r, "as")
	if id := chi.URLParam(r, "id"); id != "" {
		as += "/" + id
	}
	own, _ := url.Parse(s.OIDC.origin())
	if came := (&url.URL{Host: r.Host}).Hostname(); came != own.Hostname() && accesses.Loopback(came) && accesses.Loopback(own.Hostname()) {
		http.Redirect(w, r, s.OIDC.origin()+strings.TrimSuffix(s.OIDC.CookiePath, "/")+"/"+accesses.CallbackPath+(&url.URL{Path: as}).EscapedPath()+"?"+r.URL.RawQuery, http.StatusSeeOther)
		return
	}
	home := func(code string) {
		http.Redirect(w, r, s.OIDC.home()+"?sign_in_error="+url.QueryEscape(code), http.StatusSeeOther)
	}
	r = r.WithContext(callerCtx(r.Context()))
	ck, err := r.Cookie(sessionCookie)
	if err != nil || s.Systems == nil {
		home("login_required")
		return
	}
	c, err := s.session(w, r, ck.Value)
	if err != nil || c.Account == uuid.Nil {
		home("login_required")
		return
	}
	c.source = audit.SourceUI
	came, err := accesses.Brought(as, r.URL.Query())
	var st *accesses.SignInState
	if err == nil {
		came.Account, came.Verifier = c.Account, verifierOf(r)
		ctx := context.WithValue(r.Context(), ctxKey{}, c)
		came.Operator = s.platform(ctx)
		st, err = s.Systems.EndSignIn(r.Context(), actor(ctx), came)
	}
	if err != nil {
		var e *accesses.Error
		if !errors.As(err, &e) {
			s.Log.Error("sign-in", "err", err)
			home("internal")
			return
		}
		home(e.Code)
		return
	}
	s.setSignInCookie(w, st.ID, "")
	to, _ := url.Parse(st.ReturnTo) // looked at when it began
	q := to.Query()
	q.Set("sign_in", st.ID.String())
	to.RawQuery = q.Encode()
	http.Redirect(w, r, to.String(), http.StatusSeeOther)
}
