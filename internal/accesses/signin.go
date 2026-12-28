package accesses

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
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
	"github.com/charterhq/charter/internal/netguard"
	"github.com/charterhq/charter/internal/oauth"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

const (
	// signInsSince is the migration after which a key may be a sign-in.
	signInsSince = 97
	// SignInTime is how long a person has to come back from the page of the service, and then to keep what came.
	SignInTime = 10 * time.Minute
	// exchangeTime bounds turning a code into a token: the browser waits.
	exchangeTime = 20 * time.Second
	// PastePort is where the browser is sent when it cannot come back to Charter: nobody listens there, and the person
	// copies the address. It is a part of the registration, so it never changes.
	PastePort = "47813"
	// CallbackPath is where a browser comes back, before the name of the server it was at.
	CallbackPath = "v1/oauth/callback/"
	// clientSecretPrefix starts the names of the secrets of registrations.
	clientSecretPrefix = "oac-"
)

// IsClientSecret says whether a value is the secret of a registration.
func IsClientSecret(name string) bool { return strings.HasPrefix(name, clientSecretPrefix) }

// Ways of a sign-in that is over or not yet.
const (
	SignInStarted    = "started"
	SignInExchanging = "exchanging"
	SignInReady      = "ready"
	SignInUsed       = "used"
	SignInFailed     = "failed"
	SignInExpired    = "expired"
)

// SignInWay is what a person is told of the page of a service before they go there.
type SignInWay struct {
	Host string `json:"host"`
	// Only: the service takes no key, there is nothing to paste.
	Only bool `json:"only,omitempty"`
	// Disconnect is where the person takes the access back at the service.
	Disconnect string `json:"disconnect,omitempty"`
}

// signInTo is how people sign in to a system: as it was found out when the system was added, or as the catalogue has it.
// nil – they enter a key.
func (s *Systems) signInTo(y *integration.System) (*integration.SignIn, *SignInWay) {
	if !y.OfOrg() || y.Keyless() {
		return nil, nil
	}
	in, way := y.Added.SignIn, &SignInWay{}
	if e := s.entryOf(y.URL); e != nil {
		way.Only, way.Disconnect = e.Only, e.Disconnect
		if in == nil && e.As == catalog.AsSelf {
			in = &integration.SignIn{Issuer: e.Issuer, Resource: e.Resource, Scopes: e.Scopes, EndsAfter: e.EndsAfter}
		}
	}
	if in == nil {
		return nil, nil
	}
	at := in.Issuer
	if at == "" {
		at = y.URL
	}
	if u, err := url.Parse(at); err == nil {
		way.Host = u.Host
	}
	return in, way
}

// SignInWay is what the interface offers for a system, nil – a key.
func (s *Systems) SignInWay(y *integration.System) *SignInWay {
	if s.Values == nil || s.PublicURL == "" {
		return nil
	}
	_, way := s.signInTo(y)
	return way
}

// SignInBegun is where a person goes to sign in.
type SignInBegun struct {
	ID uuid.UUID `json:"id"`
	// URL is the page of the service, Host is what the person reads before they go there.
	URL       string    `json:"url"`
	Host      string    `json:"host"`
	Issuer    string    `json:"issuer"`
	ExpiresAt time.Time `json:"expires_at"`
	// Paste: the browser cannot come back here, the person copies the address it ends at.
	Paste bool `json:"paste,omitempty"`
	// Verifier is for the browser that began it and for nobody else.
	Verifier string `json:"-"`
}

// SignInState is what became of it.
type SignInState struct {
	ID        uuid.UUID  `json:"id"`
	System    string     `json:"system"`
	State     string     `json:"state"`
	Error     string     `json:"error,omitempty"`
	TokenEnds *time.Time `json:"token_ends_at,omitempty"`
	Renews    bool       `json:"renews"`
	ReturnTo  string     `json:"-"`
}

// CameBack is what a browser brought from the page of the service.
type CameBack struct {
	// As is the server by the address the browser came to, and the sign-in when it has an address of its own.
	As, State, Code, Issuer, Error string
	Account                        uuid.UUID
	// Operator: who runs the installation.
	Operator bool
	// Verifier gives what the browser keeps for a sign-in.
	Verifier func(id uuid.UUID) string
}

// issuerKey is the name of a server in the address a browser comes back to. Each server has its own: a hostile one cannot
// pass off the code of another as given by itself, though not every server says who it is.
func issuerKey(issuer string) string {
	h := sha256.Sum256([]byte(issuer))
	return hex.EncodeToString(h[:8])
}

func hashed(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func challengeOf(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func randomWord() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Loopback says whether a host is this computer.
func Loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// comeBack is where the browser is sent from the page of the service. Services let it be https, or http on the computer of
// the person, and many of those only by the name localhost.
// secure: the service lets it be https only, on this computer too, and then the person copies the address.
func (s *Systems) comeBack(issuer string, secure bool) (back string, paste bool, err error) {
	u, err := url.Parse(s.PublicURL)
	if err != nil || u.Host == "" {
		return "", false, refuse(http.StatusConflict, "no_public_url", "CHARTER_PUBLIC_URL is not set: there is nowhere to come back to")
	}
	path := strings.TrimSuffix(u.Path, "/") + "/" + CallbackPath + issuerKey(issuer)
	switch {
	case u.Scheme == "https":
		return "https://" + u.Host + path, false, nil
	case secure:
		return "https://localhost:" + PastePort + path, true, nil
	case Loopback(u.Hostname()):
		host := "localhost"
		if p := u.Port(); p != "" {
			host += ":" + p
		}
		return "http://" + host + path, false, nil
	}
	return "http://localhost:" + PastePort + path, true, nil
}

// signInHTTP is the client for an address of a sign-in. A person let the core go to a private address of the system, and
// that is no word about any other address its server names.
func (s *Systems) signInHTTP(server string, private bool) oauth.HTTP {
	own, _, _, _ := netguard.Server(server, true)
	return func(address string) (*http.Client, error) {
		origin, _, _, _ := netguard.Server(address, true)
		_, _, policy, err := netguard.Server(address, origin == own && private && s.PrivateAddresses != PrivateOff)
		if err != nil {
			return nil, err
		}
		return policy.Client(15*time.Second, s.Resolver), nil
	}
}

// signInFailure says to a person what is wrong with the server they were to sign in at.
func signInFailure(y *integration.System, err error) error {
	var e *oauth.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Kind {
	case oauth.Temporary:
		return refuse(http.StatusBadGateway, "server_unreachable", "%s does not answer: try again later", e.Host)
	case oauth.Unsupported:
		return refuse(http.StatusUnprocessableEntity, "no_sign_in", "%s lets nobody sign in from here", y.Title)
	case oauth.AppNeeded:
		return refuse(http.StatusConflict, "app_needed", "%s knows no Charter: an application has to be made there first", y.Title)
	case oauth.Changed:
		return refuse(http.StatusConflict, "server_changed", "%s names another server to sign in at than it did: ask an administrator", y.Title)
	case oauth.Closed:
		return refuse(http.StatusConflict, "address_closed", "%s sends to an address Charter does not go to", y.Title)
	}
	return refuse(http.StatusBadGateway, "server_invalid", "%s answers in a way Charter does not understand", e.Host)
}

// BeginSignIn finds the page where a person signs in to a system and remembers that they went there.
func (s *Systems) BeginSignIn(ctx context.Context, by audit.Actor, account uuid.UUID, system, returnTo string) (*SignInBegun, error) {
	if s.Values == nil {
		return nil, refuse(http.StatusConflict, "backend_disabled", "keys of people cannot be kept: CHARTER_SECRETS_KEY is not set")
	}
	y := s.named(ctx, system)
	if y == nil || !y.OfOrg() || y.Keyless() {
		return nil, refuse(http.StatusUnprocessableEntity, "no_sign_in", "nobody signs in to this system")
	}
	how, _ := s.signInTo(y)
	if how == nil {
		return nil, refuse(http.StatusUnprocessableEntity, "no_sign_in", "%s takes a key", y.Title)
	}
	return s.beginSignIn(ctx, by, account, y, y.Name, how, nil, returnTo)
}

// BeginNewSignIn is BeginSignIn to a system an administrator is adding: nothing of it is kept yet, and what the server says
// of itself is found out, unless the catalogue has it. app is an application they entered, nil – there is one or none is
// needed.
func (s *Systems) BeginNewSignIn(ctx context.Context, by audit.Actor, account uuid.UUID, n NewSystem, app *SignInApp, operator bool, returnTo string) (*SignInBegun, error) {
	if s.Values == nil {
		return nil, refuse(http.StatusConflict, "backend_disabled", "keys of people cannot be kept: CHARTER_SECRETS_KEY is not set")
	}
	n.NoKey = false
	y, err := s.draft(ctx, n, operator)
	if err != nil {
		return nil, err
	}
	return s.beginSignIn(ctx, by, account, y, "", s.signInOrApp(y), app, returnTo)
}

// signInAt is a server where people sign in to a system, looked at now.
type signInAt struct {
	http   oauth.HTTP
	srv    *oauth.Server
	scopes []string
	back   string
	paste  bool
}

// whereToSignIn asks a system where people sign in and refuses what does not fit how.
func (s *Systems) whereToSignIn(ctx context.Context, y *integration.System, how *integration.SignIn) (*signInAt, error) {
	at := &signInAt{http: s.signInHTTP(y.URL, y.Added.Private)}
	var err error
	if at.srv, err = oauth.Discover(ctx, at.http, y.URL, how.Issuer); err != nil {
		return nil, signInFailure(y, err)
	}
	if how.Resource != "" && how.Resource != at.srv.Resource {
		return nil, signInFailure(y, &oauth.Error{Kind: oauth.Changed})
	}
	foreign, err := catalog.Foreign(y.URL, at.srv.Issuer, at.srv.AuthURL)
	if err != nil {
		return nil, err
	}
	if foreign {
		return nil, refuse(http.StatusConflict, "foreign_server", "%s sends to sign in at %s and is not of that service: what you allow there would go to somebody else", y.Title, at.srv.Host())
	}
	at.scopes = at.srv.Scopes
	if len(how.Scopes) > 0 {
		at.scopes = slices.Clone(how.Scopes)
		if slices.Contains(at.srv.Scopes, "offline_access") && !slices.Contains(at.scopes, "offline_access") {
			at.scopes = append(at.scopes, "offline_access")
		}
	}
	e := s.entryOf(y.URL)
	at.back, at.paste, err = s.comeBack(at.srv.Issuer, e != nil && e.Returns == catalog.ReturnsHTTPS)
	return at, err
}

func (s *Systems) beginSignIn(ctx context.Context, by audit.Actor, account uuid.UUID, y *integration.System, system string, how *integration.SignIn, app *SignInApp, returnTo string) (*SignInBegun, error) {
	if err := s.coresKnow(ctx, signInsSince); err != nil {
		return nil, err
	}
	at, err := s.whereToSignIn(ctx, y, how)
	if err != nil {
		return nil, err
	}
	srv, scopes, back, paste := at.srv, at.scopes, at.back, at.paste
	var c *clientRow
	if app != nil {
		c, err = s.enterApp(ctx, by, y, srv, back, app)
	} else {
		c, err = s.registration(ctx, by, y, at.http, srv, back, scopes)
	}
	if err != nil {
		return nil, err
	}
	b := &SignInBegun{ID: uuid.New(), Host: srv.Host(), Issuer: srv.Issuer, ExpiresAt: time.Now().Add(SignInTime), Paste: paste, Verifier: randomWord()}
	state := randomWord()
	if b.URL, err = oauth.Page(srv, &c.reg, oauth.Ask{Back: c.back + s.ownBack(y.URL, b.ID), State: state, Challenge: challengeOf(b.Verifier), Scopes: scopes}); err != nil {
		return nil, signInFailure(y, err)
	}
	return b, pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := stillMember(ctx, tx, account); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO sign_ins (id, account_id, state_hash, challenge, system, server, private, client, resource, scopes, ends_after, return_to, values_name, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`, b.ID, account, hashed(state), challengeOf(b.Verifier), system, y.URL, y.Added.Private, c.id,
			srv.Resource, scopes, how.EndsAfter, returnTo, integration.KeySecretPrefix+uuid.NewString(), b.ExpiresAt)
		return err
	})
}

// clientRow is a registration as the base has it.
type clientRow struct {
	id     uuid.UUID
	srv    oauth.Server
	reg    oauth.Registration
	back   string
	values string
	// person: somebody of the organization made it at the service, and only a person can mend it.
	person, current bool
	// fresh: nobody has signed in by it yet.
	fresh bool
}

const clientColumns = `c.id, c.issuer, c.auth_url, c.token_url, c.revoke_url, c.names_itself, c.client_id, c.auth_method, c.redirect_uri, c.values_name, c.source = 'person', c.current, c.state = 'new'`

func (c *clientRow) into() []any {
	return []any{&c.id, &c.srv.Issuer, &c.srv.AuthURL, &c.srv.TokenURL, &c.srv.RevokeURL, &c.srv.NamesItself, &c.reg.ID, &c.reg.Method, &c.back, &c.values, &c.person, &c.current, &c.fresh}
}

// secretOf reads the secret of a registration.
func (s *Systems) secretOf(ctx context.Context, c *clientRow) error {
	if c.reg.Method == "none" {
		return nil
	}
	var err error
	c.reg.Secret, err = s.Store.Fresh(ctx, secret.Ref{Backend: secret.BackendDB, Path: c.values + "-secret"})
	return err
}

// registration is how the server knows this organization: the one there is, or a new one when the server lets Charter
// introduce itself.
func (s *Systems) registration(ctx context.Context, by audit.Actor, y *integration.System, h oauth.HTTP, srv *oauth.Server, back string, scopes []string) (*clientRow, error) {
	current := func(q pgxQuerier) (*clientRow, error) {
		c := &clientRow{}
		err := q.QueryRow(ctx, `SELECT `+clientColumns+` FROM oauth_clients c WHERE c.org_id = charter_org() AND c.issuer = $1 AND c.current
			AND (c.source = 'person' OR c.state = 'ok' AND c.redirect_uri = $2) AND (c.secret_until IS NULL OR c.secret_until > now() + interval '1 hour')`, srv.Issuer, back).Scan(c.into()...)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err == nil && c.srv.TokenURL != srv.TokenURL {
			// the right to renew of everybody who signed in would go to the new address
			err = signInFailure(y, &oauth.Error{Kind: oauth.Changed})
		}
		if err == nil && c.back != back {
			err = refuse(http.StatusConflict, "app_address", "Charter has another address than the application at %s knows: an administrator has to add it there", y.Title)
		}
		return c, err
	}
	if c, err := current(s.Pool); c != nil || err != nil {
		return c, err
	}
	reg, err := oauth.Register(ctx, h, srv, back, scopes)
	if e, ok := errors.AsType[*oauth.Error](err); ok && e.Kind == oauth.Refused {
		e.Kind = oauth.AppNeeded // it says that clients introduce themselves, and lets in those it knows
	}
	if err != nil {
		return nil, signInFailure(y, err)
	}
	var c *clientRow
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// two people at once: the second one takes what the first one made, and its own stays unused at the server
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('oauth_clients/' || charter_org()::text || '/' || $1, 0))`, srv.Issuer); err != nil {
			return err
		}
		if c, err = current(tx); c != nil || err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE oauth_clients SET current = false WHERE org_id = charter_org() AND issuer = $1 AND current`, srv.Issuer); err != nil {
			return err
		}
		values := clientSecretPrefix + uuid.NewString()
		var until *time.Time
		if !reg.SecretUntil.IsZero() {
			until = &reg.SecretUntil
		}
		c = &clientRow{}
		if err := tx.QueryRow(ctx, `INSERT INTO oauth_clients AS c (issuer, auth_url, token_url, revoke_url, names_itself, client_id, auth_method, redirect_uri, values_name, secret_until, source, made_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'self', $11) RETURNING `+clientColumns, srv.Issuer, srv.AuthURL, srv.TokenURL, srv.RevokeURL, srv.NamesItself,
			reg.ID, reg.Method, back, values, until, nullID(by.Account)).Scan(c.into()...); err != nil {
			return err
		}
		if reg.Secret != "" {
			if err := s.Values.Set(ctx, tx, values+"-secret", reg.Secret, by.Name); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, by.Entry(audit.SignInClient, "server:"+y.Origin, map[string]any{"issuer": srv.Issuer}))
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// clientWorks takes the mark off an application the service has just let in: whoever made it has mended it.
func clientWorks(ctx context.Context, tx pgx.Tx, c *clientRow) error {
	if !c.person {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE oauth_clients SET state = 'ok' WHERE id = $1 AND org_id = charter_org() AND state = 'refused'`, c.id)
	return err
}

func nullID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// signInRow is a sign-in somebody began.
type signInRow struct {
	SignInState
	org, account uuid.UUID
	challenge    string
	server       string
	private      bool
	values       string
	resource     string
	scopes       []string
	endsAfter    int
	expires      time.Time
	client       clientRow
}

func signInOver() error {
	return refuse(http.StatusGone, "sign_in_expired", "this sign-in is over: begin again")
}

// EndSignIn takes what the browser brought and turns the code into a token. Until everything about it is right nothing
// happens to the sign-in: a wrong address does not end it.
func (s *Systems) EndSignIn(ctx context.Context, by audit.Actor, b CameBack) (*SignInState, error) {
	r, err := s.cameBack(ctx, b)
	if err != nil {
		return nil, err
	}
	ctx = tenant.With(ctx, r.org)
	st := &r.SignInState
	if b.Error != "" || b.Code == "" {
		st.State, st.Error = SignInFailed, "refused"
		if oauth.Code(b.Error) != "access_denied" {
			st.Error = "server"
		}
		return st, s.signInEnds(ctx, r, SignInStarted)
	}
	// one of two that come at once goes on
	tag, err := s.Pool.Exec(ctx, `UPDATE sign_ins SET state = 'exchanging', expires_at = now() + interval '1 minute' WHERE id = $1 AND org_id = charter_org() AND state = 'started'`, r.ID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, refuse(http.StatusConflict, "sign_in_used", "the browser has come back with this already")
	}
	// the code works once: a browser that is closed now does not take the token away
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), exchangeTime)
	defer stop()
	tok, err := s.exchange(ctx, r, b)
	if err != nil {
		st.State, st.Error = SignInFailed, "server"
		if oauth.KindOf(err) == "" {
			return nil, errors.Join(err, s.signInEnds(ctx, r, SignInExchanging))
		}
		if oauth.KindOf(err) == oauth.Client {
			if r.client.person {
				st.Error = "app"
			}
			// a registration the server has forgotten: the next sign-in makes another
			if _, err := s.Pool.Exec(ctx, `UPDATE oauth_clients SET state = 'refused' WHERE id = $1 AND org_id = charter_org() AND state <> 'new'`, r.client.id); err != nil {
				return nil, err
			}
		}
		return st, s.signInEnds(ctx, r, SignInExchanging)
	}
	st.State, st.Renews = SignInReady, tok.Renew != ""
	if !tok.Until.IsZero() {
		st.TokenEnds = &tok.Until
	}
	scopes := r.scopes
	if len(tok.Scopes) > 0 {
		scopes = tok.Scopes
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if r.client.fresh {
			if err := s.appProved(ctx, tx, by, r, b.Operator); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE sign_ins SET state = 'ready', token_until = $2, renews = $3, scopes = $4, expires_at = now() + make_interval(secs => $5)
			WHERE id = $1 AND org_id = charter_org() AND state = 'exchanging'`, r.ID, st.TokenEnds, st.Renews, scopes, SignInTime.Seconds())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return signInOver() // the person left the organization meanwhile
		}
		if err := clientWorks(ctx, tx, &r.client); err != nil {
			return err
		}
		for field, v := range map[string]string{"access": tok.Access, "refresh": tok.Renew} {
			if v == "" {
				continue
			}
			if err := s.Values.Set(ctx, tx, r.values+"-"+field, v, by.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errNotAdmin) {
		st.State, st.Error, st.TokenEnds, st.Renews = SignInFailed, "not_admin", nil, false
		return st, s.signInEnds(ctx, r, SignInExchanging)
	}
	if err == nil && r.client.fresh {
		s.synced(ctx)
	}
	return st, err
}

// cameBack finds the sign-in the browser speaks of and checks that it is the one that began it.
func (s *Systems) cameBack(ctx context.Context, b CameBack) (*signInRow, error) {
	r := &signInRow{}
	err := s.Pool.QueryRow(tenant.System(ctx, tenant.IntakeLookup), `SELECT s.id, s.system, s.state, s.return_to, s.org_id, s.account_id, s.challenge, s.server, s.private, s.values_name, s.resource, s.scopes, s.ends_after, s.expires_at, `+clientColumns+`
		FROM sign_ins s JOIN oauth_clients c ON c.org_id = s.org_id AND c.id = s.client WHERE s.state_hash = $1`, hashed(b.State)).
		Scan(append([]any{&r.ID, &r.System, &r.State, &r.ReturnTo, &r.org, &r.account, &r.challenge, &r.server, &r.private, &r.values, &r.resource, &r.scopes, &r.endsAfter, &r.expires}, r.client.into()...)...)
	if errors.Is(err, pgx.ErrNoRows) || b.State == "" {
		return nil, signInOver()
	}
	if err != nil {
		return nil, err
	}
	switch {
	case b.Account != r.account, subtle.ConstantTimeCompare([]byte(challengeOf(b.Verifier(r.ID))), []byte(r.challenge)) != 1:
		return nil, refuse(http.StatusForbidden, "other_browser", "this browser did not begin the sign-in: begin it here")
	case r.State != SignInStarted:
		return nil, refuse(http.StatusConflict, "sign_in_used", "the browser has come back with this already")
	case time.Now().After(r.expires):
		return nil, signInOver()
	case b.As != issuerKey(r.client.srv.Issuer)+s.ownBack(r.server, r.ID), b.Error == "" && !oauth.NamedRight(&r.client.srv, b.Issuer):
		return nil, refuse(http.StatusForbidden, "server_changed", "another server answered than the one you went to")
	}
	return r, nil
}

func (s *Systems) exchange(ctx context.Context, r *signInRow, b CameBack) (*oauth.Token, error) {
	if err := s.secretOf(ctx, &r.client); err != nil {
		return nil, err
	}
	srv := r.client.srv
	srv.Resource, srv.Errors = r.resource, s.errorsOf(r.server)
	return oauth.Exchange(ctx, s.signInHTTP(r.server, r.private), &srv, &r.client.reg, r.client.back+s.ownBack(r.server, r.ID), b.Code, b.Verifier(r.ID))
}

// errorsOf is what the errors of the service of an address mean in the words of the protocol.
func (s *Systems) errorsOf(system string) map[string]string {
	if e := s.entryOf(system); e != nil {
		return e.Errors
	}
	return nil
}

// ownBack is what the address of one sign-in has after that of its application. The code of a sign-in is given for its
// address: put into another one it is no good, also at a service that does not look at the verifier.
func (s *Systems) ownBack(system string, id uuid.UUID) string {
	if e := s.entryOf(system); e != nil && e.OwnReturn {
		return "/" + id.String()
	}
	return ""
}

// signInEnds writes that nothing came of a sign-in.
func (s *Systems) signInEnds(ctx context.Context, r *signInRow, from string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE sign_ins SET state = 'failed', error = $3 WHERE id = $1 AND org_id = charter_org() AND state = $2`, r.ID, from, r.Error)
	return err
}

// SignIn is what became of a sign-in of the person.
func (s *Systems) SignIn(ctx context.Context, account, id uuid.UUID) (*SignInState, error) {
	st := &SignInState{}
	var late bool
	err := s.Pool.QueryRow(ctx, `SELECT id, system, state, error, token_until, renews, expires_at < now() FROM sign_ins WHERE id = $1 AND account_id = $2 AND org_id = charter_org()`, id, account).
		Scan(&st.ID, &st.System, &st.State, &st.Error, &st.TokenEnds, &st.Renews, &late)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, signInOver()
	}
	if err != nil {
		return nil, err
	}
	switch {
	case late && st.State == SignInExchanging: // the core went down in the middle
		st.State, st.Error = SignInFailed, "server"
	case late && (st.State == SignInStarted || st.State == SignInReady):
		st.State = SignInExpired
	}
	return st, nil
}

// Pasted reads the address a person copied from the browser. Only its parts are taken, nobody goes there.
func Pasted(address string) (CameBack, error) {
	wrong := refuse(http.StatusUnprocessableEntity, "wrong_address", "this is not the address the browser stopped at: copy it whole")
	address = strings.TrimSpace(address)
	if len(address) > 8<<10 {
		return CameBack{}, wrong
	}
	if !strings.Contains(address, "://") {
		address = "http://" + address // Safari shows it so
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host != "localhost:"+PastePort {
		return CameBack{}, wrong
	}
	_, as, ok := strings.Cut(u.Path, "/"+CallbackPath)
	q, err := url.ParseQuery(u.RawQuery)
	if !ok || err != nil {
		return CameBack{}, wrong
	}
	return Brought(as, q)
}

// Brought is what is in the address a browser came to. A parameter that is there twice is nobody's.
func Brought(as string, q url.Values) (CameBack, error) {
	for _, k := range []string{"state", "code", "iss", "error"} {
		if len(q[k]) > 1 {
			return CameBack{}, refuse(http.StatusUnprocessableEntity, "wrong_address", "the address has %s twice", k)
		}
	}
	if q.Get("state") == "" || q.Get("code") == "" && q.Get("error") == "" {
		return CameBack{}, refuse(http.StatusUnprocessableEntity, "wrong_address", "this is not the address the browser stopped at: copy it whole")
	}
	return CameBack{As: as, State: q.Get("state"), Code: q.Get("code"), Issuer: q.Get("iss"), Error: q.Get("error")}, nil
}

// RunSignIns looks after sign-ins until ctx ends: it tells their owners what they have to do, renews those nobody uses and
// cleans up. Every core does it: what is told or renewed by one is seen by the others.
func (s *Systems) RunSignIns(ctx context.Context, log *slog.Logger) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for n := 0; ; n++ {
		does := []func(context.Context) error{s.TellSignIns}
		if n%10 == 0 {
			does = append(does, s.RenewIdle, s.SweepSignIns)
		}
		for _, f := range does {
			if err := f(ctx); err != nil && ctx.Err() == nil {
				log.Warn("sign-ins are not looked after for now", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

const (
	// idleBatch is how many sign-ins one look renews: the next one goes on.
	idleBatch = 50
	// endsSoon is how long before the end of a sign-in its owner is reminded.
	endsSoon = 7 * 24 * time.Hour
)

// RenewIdle renews what nobody asked for in a week: a service forgets a right to renew that lies idle, and an agent that
// works once a month would find it gone. Each has its own hour of the last half a day, so that they do not go at once.
func (s *Systems) RenewIdle(ctx context.Context) error {
	rows, err := s.Pool.Query(tenant.System(ctx, tenant.Work), `SELECT k.id, k.org_id, i.rev FROM key_sign_ins i JOIN system_keys k ON k.id = i.key_id AND k.values_name = i.values_name
			JOIN organizations o ON o.id = k.org_id
		WHERE i.renews AND k.state = 'ok' AND o.state = 'active' AND (i.next_try_at IS NULL OR i.next_try_at < now())
			AND i.renewed_at < now() - interval '156 hours' - make_interval(mins => abs(hashtext(k.id::text) % 720))
			AND EXISTS (SELECT 1 FROM system_connections c WHERE c.key_id = k.id AND c.agent <> '' AND c.state = 'ok' AND c.functions <> '{}')
		ORDER BY i.renewed_at LIMIT $1`, idleBatch)
	if err != nil {
		return err
	}
	type idle struct {
		Key, Org uuid.UUID
		Rev      int64
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[idle])
	if err != nil {
		return err
	}
	for _, k := range list {
		// what came of it is written where the key is
		if _, err := s.Token(tenant.With(ctx, k.Org), k.Key.String(), k.Rev); err != nil && ctx.Err() != nil {
			return err
		}
	}
	return nil
}

// TellSignIns tells the owners of keys, each thing once: the service lets them in no more, or will not in a few days. It is
// marked before it is sent: a message that did not go is not sent twice, and the interface shows the same.
func (s *Systems) TellSignIns(ctx context.Context) error {
	for _, w := range []struct{ mark, when, words string }{
		{"told_refused_at", `k.state = 'refused'`, "%s does not let your agent in any more. Sign in again: %s"},
		{"told_ending_at", `k.state = 'ok' AND i.ends_at > now() AND i.ends_at < now() + make_interval(secs => $1)`, "The sign-in to %s ends soon, and your agent will stop there. Sign in again: %s"},
	} {
		args := []any{}
		if strings.Contains(w.when, "$1") {
			args = append(args, endsSoon.Seconds())
		}
		rows, err := s.Pool.Query(tenant.System(ctx, tenant.Work), `UPDATE key_sign_ins i SET `+w.mark+` = now() FROM system_keys k, organizations o
			WHERE k.id = i.key_id AND k.values_name = i.values_name AND o.id = i.org_id AND o.state = 'active' AND i.`+w.mark+` IS NULL AND `+w.when+`
			RETURNING k.org_id, k.system, ARRAY(SELECT c.agent FROM system_connections c WHERE c.key_id = k.id AND c.agent <> '' AND c.state <> 'revoked' ORDER BY c.agent)`, args...)
		if err != nil {
			return err
		}
		type told struct {
			Org    uuid.UUID
			System string
			Agents []string
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[told])
		if err != nil {
			return err
		}
		for _, k := range list {
			if len(k.Agents) == 0 || s.Tell == nil {
				continue
			}
			title := k.System
			if y := s.Live().Named(k.Org, k.System); y != nil {
				title = y.Title
			}
			link := strings.TrimSuffix(s.PublicURL, "/") + "/ui/?view=settings&part=integrations&system=" + url.QueryEscape(k.System)
			if err := s.Tell(tenant.With(ctx, k.Org), k.Agents, fmt.Sprintf(w.words, title, link)); err != nil && s.Log != nil {
				s.Log.Warn("the owner of a sign-in is not told", "system", k.System, "err", err)
			}
		}
	}
	return nil
}

// SweepSignIns removes the sign-ins that are over and the registrations nobody signed in by.
func (s *Systems) SweepSignIns(ctx context.Context) error {
	if err := s.letLeftGo(ctx); err != nil {
		return err
	}
	ctx = tenant.System(ctx, tenant.Cleanup)
	if _, err := s.Pool.Exec(ctx, `DELETE FROM sign_ins WHERE expires_at < now() - interval '1 hour'`); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, `DELETE FROM oauth_clients c WHERE c.made_at < now() - interval '1 day'
		AND (c.source = 'self' OR NOT c.current OR NOT EXISTS (SELECT 1 FROM org_systems y WHERE y.org_id = c.org_id AND y.sign_in ->> 'issuer' = c.issuer))
		AND NOT EXISTS (SELECT 1 FROM key_sign_ins k WHERE k.org_id = c.org_id AND k.client = c.id)
		AND NOT EXISTS (SELECT 1 FROM sign_ins i WHERE i.org_id = c.org_id AND i.client = c.id)`)
	return err
}
