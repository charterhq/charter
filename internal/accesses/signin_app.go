package accesses

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/catalog"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/oauth"
	"github.com/charterhq/charter/internal/tenant"
)

// signInAppsSince is the migration after which an application waits for the sign-in that proves it.
const signInAppsSince = 101

// States of an application of the organization, as its administrators see them.
const (
	appOK      = "ok"
	appRefused = "refused"
	// appAddress: it was made for another address of Charter.
	appAddress = "address"
)

// SignInApp is an application somebody of the organization made at the service, as it is entered.
type SignInApp struct {
	ClientID string `json:"client_id"`
	Secret   string `json:"client_secret"`
	// Same: the one there is, at the address Charter has now. Nothing is entered again.
	Same bool `json:"same"`
}

// SignInAppForm is what an administrator needs to make an application and to enter it.
type SignInAppForm struct {
	// Host is where people sign in, TokenHost is where the secret goes.
	Host      string `json:"host"`
	TokenHost string `json:"token_host"`
	// Callback is the address of Charter the application has to know.
	Callback string `json:"callback"`
	Paste    bool   `json:"paste,omitempty"`
	// Secret is required or optional.
	Secret string    `json:"secret"`
	Steps  []AppStep `json:"steps"`
	// App is the one there is, without its data.
	App *SignInAppNow `json:"app"`
}

// AppStep is one thing to do at the service.
type AppStep struct {
	Text catalog.Words `json:"text"`
	Open string        `json:"open,omitempty"`
	// Callback: the address is entered at this step.
	Callback bool `json:"callback,omitempty"`
}

// SignInAppNow is who entered the application the organization has, and how many people signed in by it.
type SignInAppNow struct {
	State     string    `json:"state"`
	EnteredBy string    `json:"entered_by,omitempty"`
	EnteredAt time.Time `json:"entered_at"`
	People    int       `json:"people"`
}

// entryOf is the sign-in of the catalogue for the address of a server, nil – it has none.
func (s *Systems) entryOf(address string) *catalog.SignIn {
	at := s.Catalog
	if at == nil {
		at = catalog.At
	}
	if e, err := at(address); err == nil && e != nil {
		return e.SignIn
	}
	return nil
}

// signInOrApp is signInTo for an administrator: to a service that wants an application too.
func (s *Systems) signInOrApp(y *integration.System) *integration.SignIn {
	if in, _ := s.signInTo(y); in != nil {
		return in
	}
	if e := s.entryOf(y.URL); e != nil && e.As == catalog.AsApp {
		return &integration.SignIn{Issuer: e.Issuer, Resource: e.Resource, Scopes: e.Scopes, EndsAfter: e.EndsAfter}
	}
	return &integration.SignIn{}
}

// ofOrgNow is a system of the organization people may sign in to.
func (s *Systems) ofOrgNow(ctx context.Context, system string) (*integration.System, error) {
	y := s.named(ctx, system)
	if y == nil {
		return nil, refuse(http.StatusNotFound, "system_unknown", "the organization has no system %s", system)
	}
	if !y.OfOrg() || y.Keyless() {
		return nil, refuse(http.StatusUnprocessableEntity, "no_sign_in", "nobody signs in to this system")
	}
	return y, nil
}

// AppForm is what to do for people to sign in to a system of the organization by an application.
func (s *Systems) AppForm(ctx context.Context, system string) (*SignInAppForm, error) {
	y, err := s.ofOrgNow(ctx, system)
	if err != nil {
		return nil, err
	}
	return s.appForm(ctx, y)
}

// NewAppForm is AppForm of a system that is being added.
func (s *Systems) NewAppForm(ctx context.Context, n NewSystem, operator bool) (*SignInAppForm, error) {
	n.NoKey = false
	y, err := s.draft(ctx, n, operator)
	if err != nil {
		return nil, err
	}
	return s.appForm(ctx, y)
}

func (s *Systems) appForm(ctx context.Context, y *integration.System) (*SignInAppForm, error) {
	if s.Values == nil {
		return nil, refuse(http.StatusConflict, "backend_disabled", "keys of people cannot be kept: CHARTER_SECRETS_KEY is not set")
	}
	at, err := s.whereToSignIn(ctx, y, s.signInOrApp(y))
	if err != nil {
		return nil, err
	}
	f := &SignInAppForm{Host: at.srv.Host(), TokenHost: at.srv.TokenHost(), Callback: at.back, Paste: at.paste, Secret: "required", Steps: []AppStep{}}
	if slices.Contains(at.srv.Methods, "none") {
		f.Secret = "optional"
	}
	if e := s.entryOf(y.URL); e != nil && e.App != nil {
		for _, st := range e.App.Steps {
			step := AppStep{Text: st.Text, Callback: st.Callback}
			if st.Open != nil {
				step.Open = st.Open.At(at.back)
			}
			f.Steps = append(f.Steps, step)
		}
	}
	f.App, err = appNow(ctx, s.Pool, at.srv.Issuer, at.back)
	return f, err
}

// appNow is the application the organization has at a server, nil – none.
func appNow(ctx context.Context, q pgxQuerier, issuer, back string) (*SignInAppNow, error) {
	now, knows := &SignInAppNow{}, ""
	err := q.QueryRow(ctx, `SELECT c.state, c.redirect_uri, c.made_at, coalesce(nullif(a.name, ''), a.username, ''),
			(SELECT count(DISTINCT k.account_id) FROM key_sign_ins i JOIN system_keys k ON k.id = i.key_id AND k.values_name = i.values_name WHERE i.org_id = c.org_id AND i.client = c.id AND k.state <> 'revoked')
		FROM oauth_clients c LEFT JOIN accounts a ON a.id = c.made_by WHERE c.org_id = charter_org() AND c.issuer = $1 AND c.current AND c.source = 'person'`, issuer).
		Scan(&now.State, &knows, &now.EnteredAt, &now.EnteredBy, &now.People)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if back != "" && knows != back {
		now.State = appAddress
	}
	return now, nil
}

// BeginSignInByApp is BeginSignIn of an administrator to a system of the organization, by an application they entered.
func (s *Systems) BeginSignInByApp(ctx context.Context, by audit.Actor, account uuid.UUID, system string, app *SignInApp, returnTo string) (*SignInBegun, error) {
	if s.Values == nil {
		return nil, refuse(http.StatusConflict, "backend_disabled", "keys of people cannot be kept: CHARTER_SECRETS_KEY is not set")
	}
	y, err := s.ofOrgNow(ctx, system)
	if err != nil {
		return nil, err
	}
	return s.beginSignIn(ctx, by, account, y, y.Name, s.signInOrApp(y), app, returnTo)
}

// enterApp keeps an application until somebody signs in by it. Nothing else changes: the one before works on.
func (s *Systems) enterApp(ctx context.Context, by audit.Actor, y *integration.System, srv *oauth.Server, back string, app *SignInApp) (*clientRow, error) {
	if err := s.coresKnow(ctx, signInAppsSince); err != nil {
		return nil, err
	}
	reg := oauth.Registration{ID: strings.TrimSpace(app.ClientID), Secret: strings.TrimSpace(app.Secret)}
	if app.Same {
		was := &clientRow{}
		err := s.Pool.QueryRow(ctx, `SELECT `+clientColumns+` FROM oauth_clients c WHERE c.org_id = charter_org() AND c.issuer = $1 AND c.current AND c.source = 'person'`, srv.Issuer).Scan(was.into()...)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, refuse(http.StatusConflict, "app_needed", "%s knows no Charter: an application has to be made there first", y.Title)
		}
		if err != nil {
			return nil, err
		}
		if was.srv.TokenURL != srv.TokenURL { // the secret goes to the address it was entered for
			return nil, signInFailure(y, &oauth.Error{Kind: oauth.Changed})
		}
		if err := s.secretOf(ctx, was); err != nil {
			return nil, err
		}
		reg = was.reg
	} else {
		word := func(v string, most int) bool {
			return len(v) <= most && !strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r > '~' })
		}
		if reg.ID == "" || !word(reg.ID, 512) {
			return nil, invalid("client_id", "this is no Client ID")
		}
		if !word(reg.Secret, 4096) {
			return nil, invalid("client_secret", "this is no secret of an application")
		}
		if reg.Method = srv.MethodOf(reg.Secret != ""); reg.Method == "" {
			return nil, invalid("client_secret", "the service wants a secret of the application")
		}
	}
	c := &clientRow{}
	return c, pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		values := clientSecretPrefix + uuid.NewString()
		if err := tx.QueryRow(ctx, `INSERT INTO oauth_clients AS c (issuer, auth_url, token_url, revoke_url, names_itself, client_id, auth_method, redirect_uri, values_name, source, current, state, made_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'person', false, 'new', $10) RETURNING `+clientColumns, srv.Issuer, srv.AuthURL, srv.TokenURL, srv.RevokeURL, srv.NamesItself,
			reg.ID, reg.Method, back, values, nullID(by.Account)).Scan(c.into()...); err != nil {
			return err
		}
		if reg.Secret == "" {
			return nil
		}
		return s.Values.Set(ctx, tx, values+"-secret", reg.Secret, by.Name)
	})
}

var errNotAdmin = errors.New("the person is no administrator any more")

// appProved puts an application in the place of the one before: somebody has just signed in by it. The same application with
// another secret takes everybody with it; those who signed in by another one stay with that.
func (s *Systems) appProved(ctx context.Context, tx pgx.Tx, by audit.Actor, r *signInRow, operator bool) error {
	c := &r.client
	// the state of the registry first, as every change of keys does: nobody waits in a circle
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('oauth_clients/' || charter_org()::text || '/' || $1, 0))`, c.srv.Issuer); err != nil {
		return err
	}
	var may bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM organization_members WHERE org_id = charter_org() AND account_id = $1 AND (role = 'admin' OR $2))`, r.account, operator && r.org == tenant.DefaultOrg).Scan(&may); err != nil {
		return err
	}
	if !may {
		return errNotAdmin
	}
	was, before := &clientRow{}, true
	err := tx.QueryRow(ctx, `UPDATE oauth_clients c SET current = false WHERE c.org_id = charter_org() AND c.issuer = $1 AND c.current RETURNING `+clientColumns, c.srv.Issuer).Scan(was.into()...)
	if errors.Is(err, pgx.ErrNoRows) {
		before = false
	} else if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE oauth_clients SET current = true, state = 'ok' WHERE id = $1 AND org_id = charter_org()`, c.id); err != nil {
		return err
	}
	details := map[string]any{"issuer": c.srv.Issuer, "app": "entered"}
	if before && was.person {
		same := was.reg.ID == c.reg.ID && was.srv.TokenURL == c.srv.TokenURL
		var people int
		if err := tx.QueryRow(ctx, `SELECT count(DISTINCT k.account_id) FROM key_sign_ins i JOIN system_keys k ON k.id = i.key_id AND k.values_name = i.values_name WHERE i.org_id = charter_org() AND i.client = $1 AND k.state <> 'revoked'`, was.id).Scan(&people); err != nil {
			return err
		}
		details["app"], details["same_client"], details["people"] = "replaced", same, people
		if same {
			// what waited for the new secret goes on at once. A sign-in on the way stays with the address it left from
			if _, err := tx.Exec(ctx, `UPDATE key_sign_ins SET client = $2, next_try_at = NULL, fails = 0 WHERE org_id = charter_org() AND client = $1`, was.id, c.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE sign_ins SET client = $2 WHERE org_id = charter_org() AND client = $1 AND state = 'ready'`, was.id, c.id); err != nil {
				return err
			}
		}
	}
	if r.System != "" {
		// the rights are those the application was made for: another release may ask for more
		if _, err := tx.Exec(ctx, `UPDATE org_systems SET sign_in = jsonb_strip_nulls(jsonb_build_object('issuer', $2::text, 'resource', $3::text, 'scopes', to_jsonb($4::text[]), 'ends_after', nullif($5::int, 0)))
			WHERE org_id = charter_org() AND name = $1`, r.System, c.srv.Issuer, r.resource, r.scopes, r.endsAfter); err != nil {
			return err
		}
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.SignInClient, "server:"+hostOnly(r.server), details)); err != nil {
		return err
	}
	return bump(ctx, tx)
}

func hostOnly(address string) string {
	if u, err := url.Parse(address); err == nil && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return address
}

// forgetApp takes away the applications of the service of a system that is gone, when no other system is of that service.
func (s *Systems) forgetApp(ctx context.Context, tx pgx.Tx, y *integration.System) (bool, error) {
	how := s.signInOrApp(y)
	if how.Issuer == "" {
		return false, nil
	}
	const theirs = `org_id = charter_org() AND issuer = $1 AND source = 'person' AND NOT EXISTS (SELECT 1 FROM org_systems y WHERE y.org_id = charter_org() AND y.sign_in ->> 'issuer' = $1)
		AND NOT EXISTS (SELECT 1 FROM key_sign_ins i WHERE i.org_id = charter_org() AND i.client = oauth_clients.id)`
	if _, err := tx.Exec(ctx, `DELETE FROM sign_ins WHERE org_id = charter_org() AND client IN (SELECT id FROM oauth_clients WHERE `+theirs+`)`, how.Issuer); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM oauth_clients WHERE `+theirs, how.Issuer)
	return tag.RowsAffected() > 0, err
}
