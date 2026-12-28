package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
)

func (s *Server) settingsBy(r *http.Request) publish.SettingsBy {
	return publish.SettingsBy{Actor: actor(r.Context()), Admin: s.scope(r.Context()).Admin()}
}

// settingsDoc is a connection as the settings of its agent show it.
type settingsDoc struct {
	run.ConnectionState
	// Off: the owner turned it off, no version brings it back.
	Off           bool           `json:"off_by_owner"`
	Granted       bool           `json:"granted"`
	ShadowChannel *settingsPlace `json:"shadow_channel"`
	Needs         []publish.Need `json:"needs"`
	Surface       run.Surface    `json:"surface"`
}

type settingsPlace struct {
	Value string `json:"value"`
	// Allowed: the agent writes there, by its grant or by a code of its owner.
	Allowed bool `json:"allowed"`
}

// getSettings says how the connections of an agent run, who sees it, what is changed here and what each lacks to go live.
//
//	GET /v1/agents/{name}/settings
func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	name, ctx := chi.URLParam(r, "name"), r.Context()
	if !s.ownAgent(w, r, name) || !s.settingsOn(w) {
		return
	}
	set, err := s.Engine.SettingsOf(ctx, name)
	if errors.Is(err, run.ErrNoVersion) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.settingsFailed(w, err)
		return
	}
	docs := []settingsDoc{}
	for _, st := range set.States {
		g := set.Grants[st.Name]
		d := settingsDoc{ConnectionState: st, Granted: g != nil, Off: g != nil && g.OffByOwner, Surface: run.SurfaceOf(set.Package, st.Name)}
		if d.Needs, err = s.Settings.Needs(ctx, name, st.Name, set.CurrentPackage, g, s.settingsBy(r)); err != nil {
			s.settingsFailed(w, err)
			return
		}
		if ch := d.Surface.ShadowChannel; ch != "" {
			d.ShadowChannel = &settingsPlace{Value: ch, Allowed: set.Places[st.Name]}
		}
		docs = append(docs, d)
	}
	seen, err := s.Engine.WebAccess(ctx, name)
	if err != nil {
		s.settingsFailed(w, err)
		return
	}
	out := map[string]any{"version": set.Version, "editable": nil, "live_by": set.LiveBy, "connections": docs, "access": seen}
	if set.Editable != nil {
		out["editable"] = map[string]string{"code": set.Editable.Code, "message": set.Editable.Msg}
	}
	writeJSON(w, http.StatusOK, out)
}

type settingsReq struct {
	Base    string                  `json:"base"`
	Changes []publish.SettingChange `json:"changes"`
	Digest  string                  `json:"digest"`
}

// previewSettings says what a change of the settings does before it is saved: the lines of the package, the
// version, how the connections run after it and what is missing. A change that cannot be saved is shown
// too, with the reason in problem.
//
//	POST /v1/agents/{name}/settings/preview   {"base": "0.3.0", "changes": [{"connection", "field", "value"}]}
func (s *Server) previewSettings(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	var req settingsReq
	if !s.ownAgent(w, r, name) || !s.settingsOn(w) || !readJSON(w, r, &req) {
		return
	}
	plan, err := s.Settings.PreviewSettings(r.Context(), name, req.Base, req.Changes, s.settingsBy(r))
	if err != nil {
		s.settingsRefused(w, err)
		return
	}
	out := planDoc(plan)
	if plan.Problem != nil {
		out["problem"] = problemDoc(plan.Problem)
	}
	writeJSON(w, http.StatusOK, out)
}

func planDoc(p *publish.SettingsPlan) map[string]any {
	return map[string]any{"base": p.Base, "version": nilIfEmpty(p.Version), "files": p.Files, "effects": p.Effects, "needs": p.Needs,
		"warnings": p.Warnings, "digest": p.Digest, "problem": nil}
}

func problemDoc(p *run.PublishError) map[string]any {
	return map[string]any{"code": p.Code, "message": p.Msg, "problems": append([]string{}, p.Problems...)}
}

// saveSettings makes the version the preview showed. A connection turned off stops first, by its grant:
// whatever then keeps the version from being made is a problem of a 200, not a refusal.
//
//	POST /v1/agents/{name}/settings   {"base", "changes", "digest"}
func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	name, ctx, by := chi.URLParam(r, "name"), r.Context(), s.settingsBy(r)
	var req settingsReq
	if !s.ownAgent(w, r, name) || !s.settingsOn(w) || !readJSON(w, r, &req) {
		return
	}
	// a stop goes alone: a change beside it is seen and saved for itself
	off := []string{}
	for _, c := range req.Changes {
		if c.Field == publish.FieldStatus && c.Value == run.ConnShadow {
			off = append(off, c.Connection)
		}
	}
	if len(off) > 0 && len(off) < len(req.Changes) {
		writeErrCode(w, http.StatusUnprocessableEntity, "field_unknown", "a connection is turned off in a request of its own")
		return
	}
	for _, conn := range off {
		if _, err := s.Engine.TurnOff(ctx, name, conn, by.Actor); err != nil {
			s.settingsFailed(w, err)
			return
		}
	}
	digest := req.Digest
	if len(off) > 0 {
		digest = "" // the grant changed already, and nothing keeps a stop from being written down
	} else if digest == "" {
		writeErrCode(w, http.StatusConflict, "digest_mismatch", "digest is of the preview: look at the change first")
		return
	}
	plan, err := s.Settings.SaveSettings(ctx, name, req.Base, req.Changes, digest, by)
	if err != nil {
		if len(off) > 0 {
			var pe *run.PublishError
			if !errors.As(err, &pe) {
				s.Log.Error("settings: turned off, no version made", "agent", name, "err", err)
				pe = &run.PublishError{Code: "internal", Msg: "the version was not made"}
			}
			writeJSON(w, http.StatusOK, map[string]any{"version": nil, "problem": problemDoc(pe), "connections": s.statesOf(r, name)})
			return
		}
		s.settingsRefused(w, err)
		return
	}
	code := http.StatusOK
	if plan.Version != "" {
		code = http.StatusCreated
	}
	writeJSON(w, code, map[string]any{"version": nilIfEmpty(plan.Version), "problem": nil, "connections": s.statesOf(r, name)})
}

func (s *Server) statesOf(r *http.Request, agent string) []run.ConnectionState {
	states, err := s.agents().ConnectionStates(r.Context(), agent)
	if err != nil {
		s.Log.Error("settings: states", "agent", agent, "err", err)
		return []run.ConnectionState{}
	}
	return states
}

func (s *Server) settingsOn(w http.ResponseWriter) bool {
	if s.Settings == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "this core does not publish packages")
		return false
	}
	return true
}

func (s *Server) settingsFailed(w http.ResponseWriter, err error) {
	s.Log.Error("settings", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

func (s *Server) settingsRefused(w http.ResponseWriter, err error) {
	var pe *run.PublishError
	switch {
	case errors.Is(err, publish.ErrNotOwner), errors.Is(err, run.ErrNoVersion):
		writeNotFound(w)
	case errors.As(err, &pe):
		status := http.StatusConflict
		switch {
		case pe.Code == "live_by_admin" || pe.Code == "entitlement_denied":
			status = http.StatusForbidden
		case pe.Code == "skills_unavailable":
			status = http.StatusServiceUnavailable
		case slices.Contains([]string{"field_unknown", "invalid_package", "edit_unsupported"}, pe.Code):
			status = http.StatusUnprocessableEntity
		}
		writeJSON(w, status, map[string]any{"error": pe.Msg, "code": pe.Code, "problems": append([]string{}, pe.Problems...)})
	default:
		s.settingsFailed(w, err)
	}
}

// holderOf is whose channel a request is about: the agent it names, or with ?object= the draft of one; false –
// answered.
func (s *Server) holderOf(w http.ResponseWriter, r *http.Request) (run.Holder, bool) {
	name := chi.URLParam(r, "name")
	object := r.URL.Query().Get("object")
	if object == "" {
		return run.Holder{Agent: name}, s.ownAgent(w, r, name)
	}
	id, ok := s.ownDraft(w, r, object)
	return run.Holder{Object: id}, ok
}

// sendPlaceCode sends a code to a channel the owner wants the agent to write to: 202, and the code comes back to
// /channels/confirm. 200 with confirmed is a right the agent has already, or gets with no code: the direct messages
// of a person who proved them once.
//
//	POST /v1/agents/{name}/channels   {"channel": "...", "check": true}
//
// With check nothing is sent: 200 says which channel it is and whether a code sent before still waits. channel is a link to the channel, its name or its id; channelMe is the direct messages of the bot with the caller.
const channelMe = "@me"

func (s *Server) sendPlaceCode(w http.ResponseWriter, r *http.Request) {
	h, ok := s.holderOf(w, r)
	var req struct {
		Channel string `json:"channel"`
		Check   bool   `json:"check"`
	}
	if !ok || !readJSON(w, r, &req) {
		return
	}
	req.Channel = strings.TrimSpace(req.Channel)
	if req.Channel == "" || len(req.Channel) > 500 {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_channel", "channel is a link to a channel, its name or its id")
		return
	}
	// only one's own: the login is the one of the session, a token has none
	c := who(r.Context())
	login := ""
	if c.Kind == KindPerson {
		login = c.Name
	}
	direct, title := req.Channel == channelMe, ""
	if direct {
		ch, err := s.Engine.DirectPlace(r.Context(), login)
		if err != nil {
			s.Log.Warn("settings: no direct messages", "of", h.String(), "err", err)
			writeErrCode(w, http.StatusConflict, "no_direct", "the bot cannot write to you directly: choose a channel")
			return
		}
		req.Channel, title = ch, s.Engine.PlaceTitle(r.Context(), ch)
	} else {
		p, err := s.Engine.FindPlace(r.Context(), req.Channel, login)
		switch {
		case errors.Is(err, driver.ErrPlaceNotFound):
			// the same words whatever is wrong: a closed channel is not told from one that is not there
			writeJSON(w, http.StatusNotFound, map[string]any{"code": "channel_not_found", "bot": s.Engine.ChatBot(r.Context()),
				"error": "no such channel, or the bot is not in it: check the name and add the bot to the channel"})
			return
		case errors.Is(err, driver.ErrPlaceAmbiguous):
			writeErrCode(w, http.StatusConflict, "channel_ambiguous", "several channels have this name: give a link to the channel")
			return
		case err != nil:
			s.Log.Warn("settings: the chat did not find a channel", "of", h.String(), "err", err)
			writeErrCode(w, http.StatusConflict, "not_delivered", "the chat does not answer: try again")
			return
		}
		req.Channel, title = p.ID, p.Title
	}
	if has, err := s.Engine.HasPlace(r.Context(), h, req.Channel, direct && c.Kind == KindPerson, actor(r.Context())); err != nil {
		s.settingsFailed(w, err)
		return
	} else if has != "" {
		req.Channel = has
		if title == "" {
			title = s.Engine.PlaceTitle(r.Context(), req.Channel)
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": req.Channel, "title": title, "confirmed": true})
		return
	}
	if req.Check {
		waits, err := s.Engine.PlaceWaits(r.Context(), h, req.Channel)
		if err != nil {
			s.settingsFailed(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": req.Channel, "title": title, "confirmed": false, "waiting": waits})
		return
	}
	switch err := s.Engine.SendPlaceCode(r.Context(), h, req.Channel); {
	case errors.Is(err, run.ErrTooManyCodes):
		w.Header().Set("Retry-After", "30")
		writeErrCode(w, http.StatusTooManyRequests, "rate_limited", err.Error())
	case errors.Is(err, run.ErrPlaceFailed):
		s.Log.Warn("settings: code not delivered", "of", h.String(), "err", err)
		writeErrCode(w, http.StatusConflict, "not_delivered", run.ErrPlaceFailed.Error()+": check the id and that the bot of the installation is there")
	case err != nil:
		s.settingsFailed(w, err)
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"channel": req.Channel, "title": title, "expires_in": int(run.PlaceCodeTTL.Seconds())})
	}
}

// confirmPlace takes the code back.
//
//	POST /v1/agents/{name}/channels/confirm   {"channel": "...", "code": "123456"}
func (s *Server) confirmPlace(w http.ResponseWriter, r *http.Request) {
	h, ok := s.holderOf(w, r)
	var req struct {
		Channel string `json:"channel"`
		Code    string `json:"code"`
	}
	if !ok || !readJSON(w, r, &req) {
		return
	}
	switch err := s.Engine.ConfirmPlace(r.Context(), h, strings.TrimSpace(req.Channel), req.Code, actor(r.Context())); {
	case errors.Is(err, run.ErrBadCode):
		writeErrCode(w, http.StatusConflict, "bad_code", err.Error())
	case errors.Is(err, run.ErrCodeGone):
		writeErrCode(w, http.StatusGone, "expired", err.Error())
	case err != nil:
		s.settingsFailed(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"channel": strings.TrimSpace(req.Channel), "confirmed": true})
	}
}

// putOrgSettings says who turns the agents of the organization live.
//
//	PUT /v1/organization/settings   {"live_by": "owner" | "admin"}
func (s *Server) putOrgSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LiveBy string `json:"live_by"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.LiveBy != "owner" && req.LiveBy != "admin" {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_settings", "live_by is owner or admin")
		return
	}
	if err := s.accounts().SetLiveBy(r.Context(), orgOf(r.Context()), req.LiveBy, actor(r.Context())); err != nil {
		s.settingsFailed(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"live_by": req.LiveBy})
}
