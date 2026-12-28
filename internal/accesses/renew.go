package accesses

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/oauth"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

const (
	// renewTime bounds the request that renews, renewLease is how long nobody else may send one: a core that went down
	// holds the others no longer than that.
	renewTime  = 15 * time.Second
	renewLease = 30 * time.Second
	// renewWait is how long a call waits for a renewal somebody else makes.
	renewWait = renewLease + 5*time.Second
	renewLook = 250 * time.Millisecond
	// renewAhead is how long before its end a token is renewed: a call and what goes before it fit in.
	renewAhead = 150 * time.Second
	// renewSettles is how long a service may not know yet what it has just given: its servers hear of it one after another.
	// What it says of a new token or right in this time is no last word.
	renewSettles = 2 * time.Minute
	// renewRefusals is how many times a server may say no for a reason of its own before a person has to look.
	renewRefusals = 3
)

// renewPause is how long nobody asks a server that failed n times in a row.
func renewPause(n int) time.Duration {
	pauses := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute}
	return pauses[min(max(n, 1), len(pauses))-1]
}

// signInGone is a sign-in the service takes no more. It reads as a refused key everywhere: nothing was sent, and nothing
// will be until the person signs in again.
type signInGone struct{}

func (signInGone) Error() string        { return "the sign-in is over: the person signs in again" }
func (signInGone) Unauthorized() bool   { return true }
func (signInGone) Is(target error) bool { return target == driver.ErrRefused }

var errNotNow = fmt.Errorf("%w: the access cannot be renewed now", driver.ErrNotSent)

// heldSignIn is the sign-in a key is, as the base has it.
type heldSignIn struct {
	key                 uuid.UUID
	values, system      string
	revoked, renews     bool
	rev                 int64
	expires, nextTry    *time.Time
	renewed, now, lease time.Time
	fails               int
	resource            string
	client              clientRow
	account             uuid.UUID
	// server is where the system is, once it was asked for.
	server  string
	private bool
}

// due is when the token is to be renewed, zero – it does not end as far as anybody knows.
func (h *heldSignIn) due() time.Time {
	if h.expires == nil {
		return time.Time{}
	}
	return h.expires.Add(-min(renewAhead, h.expires.Sub(h.renewed)/5))
}

// settling says that the service gave the token a moment ago.
func (h *heldSignIn) settling() bool { return h.now.Sub(h.renewed) < renewSettles }

func (h *heldSignIn) alive() bool { return h.expires == nil || h.now.Before(*h.expires) }

func (s *Systems) heldSignIn(ctx context.Context, key uuid.UUID) (*heldSignIn, error) {
	h := &heldSignIn{key: key}
	var lease *time.Time
	err := s.Pool.QueryRow(ctx, `SELECT k.values_name, k.system, k.state = 'revoked', i.renews, i.rev, i.expires_at, i.next_try_at, i.renewed_at, now(), i.lease_until, i.fails, i.resource, k.account_id, `+clientColumns+`
		FROM system_keys k JOIN key_sign_ins i ON i.key_id = k.id AND i.values_name = k.values_name JOIN oauth_clients c ON c.org_id = i.org_id AND c.id = i.client
		WHERE k.id = $1 AND k.org_id = charter_org()`, key).
		Scan(append([]any{&h.values, &h.system, &h.revoked, &h.renews, &h.rev, &h.expires, &h.nextTry, &h.renewed, &h.now, &lease, &h.fails, &h.resource, &h.account}, h.client.into()...)...)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && h.revoked {
		return nil, signInGone{}
	}
	if lease != nil {
		h.lease = *lease
	}
	return h, err
}

func (s *Systems) signInValue(ctx context.Context, h *heldSignIn, field string) (string, error) {
	return s.Store.Fresh(ctx, secret.Ref{Backend: secret.BackendDB, Path: h.values + "-" + field})
}

// Token gives the token of a key that is a sign-in (tools.Connections), renewed when it is about to end or was refused.
func (s *Systems) Token(ctx context.Context, key string, refused int64) (tools.Token, error) {
	id, err := uuid.Parse(key)
	if err != nil {
		return tools.Token{}, signInGone{}
	}
	give := func(h *heldSignIn, until time.Time) (tools.Token, error) {
		v, err := s.signInValue(ctx, h, "access")
		if err != nil {
			return tools.Token{}, errNotNow
		}
		return tools.Token{Value: v, Rev: h.rev, Until: until}, nil
	}
	for end := time.Now().Add(renewWait); ; {
		h, err := s.heldSignIn(ctx, id)
		if err != nil {
			return tools.Token{}, err
		}
		due := h.due()
		good := h.rev > refused && h.alive()
		if good && (due.IsZero() || h.now.Before(due)) {
			return give(h, due)
		}
		busy, later := h.lease.After(h.now), h.nextTry != nil && h.nextTry.After(h.now)
		switch {
		case h.rev <= refused && h.settling():
			// the newest one, and refused: another right after it would only be spent
			return tools.Token{}, errNotNow
		case !h.renews && good:
			return give(h, *h.expires)
		case !h.renews:
			return tools.Token{}, signInGone{}
		case good && (busy || later):
			// it works for a while yet: nobody waits for the next one
			return give(h, h.now.Add(renewPause(1)))
		case later:
			return tools.Token{}, errNotNow
		case !busy:
			// one request of this core at a time, whoever waits for it and whoever of them goes away
			res := s.renewing.DoChan(key, func() (any, error) {
				return nil, s.renew(context.WithoutCancel(ctx), h)
			})
			select {
			case r := <-res:
				if r.Err != nil {
					return tools.Token{}, r.Err
				}
			case <-ctx.Done():
				return tools.Token{}, ctx.Err()
			}
			if time.Now().After(end) {
				return tools.Token{}, errNotNow
			}
			continue
		}
		if time.Now().After(end) {
			return tools.Token{}, errNotNow
		}
		select {
		case <-time.After(renewLook):
		case <-ctx.Done():
			return tools.Token{}, ctx.Err()
		}
	}
}

// renew asks the server for the next token. The lease is a row and not a lock: the request is out of any transaction. nil
// says to look again: there is a new token, somebody else renews, or the one there is works on after a failure.
func (s *Systems) renew(ctx context.Context, h *heldSignIn) error {
	lease := uuid.New()
	tag, err := s.Pool.Exec(ctx, `UPDATE key_sign_ins SET lease = $4, lease_until = now() + make_interval(secs => $5)
		WHERE key_id = $1 AND org_id = charter_org() AND values_name = $2 AND rev = $3 AND (lease IS NULL OR lease_until < now())`, h.key, h.values, h.rev, lease, renewLease.Seconds())
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	until := time.Now().Add(renewLease - 2*time.Second)
	tok, err := s.askRenewal(ctx, h)
	if err != nil {
		return s.renewalFailed(ctx, h, lease, err)
	}
	// the right that was used may be spent: what came instead is written whatever it takes
	for {
		err = s.keepToken(ctx, h, lease, tok)
		if errors.As(err, new(signInGone)) {
			// the key was erased meanwhile, and what was asked to be forgotten then is not what the service has just given
			s.askToForget(ctx, &heldRight{account: h.account, key: h.key, system: h.system, server: h.server, private: h.private, client: h.client, access: tok.Access, refresh: tok.Renew})
			return err
		}
		if err == nil || time.Now().After(until) {
			return err
		}
		time.Sleep(time.Second)
	}
}

func (s *Systems) askRenewal(ctx context.Context, h *heldSignIn) (*oauth.Token, error) {
	ctx, stop := context.WithTimeout(ctx, renewTime)
	defer stop()
	y := s.Live().Named(tenant.Org(ctx), h.system)
	if y == nil {
		return nil, signInGone{}
	}
	right, err := s.signInValue(ctx, h, "refresh")
	if err != nil {
		return nil, err
	}
	if err := s.secretOf(ctx, &h.client); err != nil {
		return nil, err
	}
	h.server, h.private = y.URL, y.OfOrg() && y.Added.Private
	srv := h.client.srv
	srv.Resource, srv.Errors = h.resource, s.errorsOf(y.URL)
	return oauth.Renew(ctx, s.signInHTTP(h.server, h.private), &srv, &h.client.reg, right)
}

// keepToken writes what a renewal gave, before anybody uses it.
func (s *Systems) keepToken(ctx context.Context, h *heldSignIn, lease uuid.UUID, tok *oauth.Token) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM system_keys WHERE id = $1 AND org_id = charter_org() AND values_name = $2 AND state <> 'revoked' FOR SHARE`, h.key, h.values).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return signInGone{} // the person took the key away meanwhile
		}
		if err != nil {
			return err
		}
		var expires *time.Time
		if !tok.Until.IsZero() {
			expires = &tok.Until
		}
		tag, err := tx.Exec(ctx, `UPDATE key_sign_ins SET rev = rev + 1, expires_at = $4, renewed_at = now(), lease = NULL, lease_until = NULL, next_try_at = NULL, fails = 0, told_refused_at = NULL,
			scopes = CASE WHEN cardinality($5::text[]) > 0 THEN $5 ELSE scopes END WHERE key_id = $1 AND values_name = $2 AND lease = $3`, h.key, h.values, lease, expires, append([]string{}, tok.Scopes...))
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if err := clientWorks(ctx, tx, &h.client); err != nil {
			return err
		}
		if err := s.Values.Set(ctx, tx, h.values+"-access", tok.Access, "renewal"); err != nil {
			return err
		}
		if tok.Renew == "" {
			return nil // the right goes on
		}
		return s.Values.Set(ctx, tx, h.values+"-refresh", tok.Renew, "renewal")
	})
}

// renewalFailed writes what a failure means: try later, or the person has to sign in again.
func (s *Systems) renewalFailed(ctx context.Context, h *heldSignIn, lease uuid.UUID, why error) error {
	kind := oauth.KindOf(why)
	if kind == oauth.Client {
		// another secret of the application came while this one was asked with the one before
		tag, err := s.Pool.Exec(ctx, `UPDATE key_sign_ins SET lease = NULL, lease_until = NULL WHERE key_id = $1 AND lease = $2 AND client <> $3`, h.key, lease, h.client.id)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
	}
	// the application of the organization is not let in, and that says nothing of what this person allowed
	app := kind == oauth.Client && h.client.person && h.client.current
	gone := kind == oauth.Gone || kind == oauth.Client && !app || errors.As(why, new(signInGone))
	if kind == oauth.Gone && h.settling() {
		gone = false
	}
	if kind == oauth.Refused || kind == oauth.Invalid || kind == oauth.Changed {
		gone = h.fails+1 >= renewRefusals && !h.alive()
	}
	if s.Log != nil {
		s.Log.Warn("a sign-in is not renewed", "key", h.key, "system", h.system, "again", !gone, "err", why)
	}
	if app {
		if _, err := s.Pool.Exec(ctx, `UPDATE oauth_clients SET state = 'refused' WHERE id = $1 AND org_id = charter_org()`, h.client.id); err != nil {
			return err
		}
	}
	if !gone {
		_, err := s.Pool.Exec(ctx, `UPDATE key_sign_ins SET lease = NULL, lease_until = NULL, fails = fails + 1, next_try_at = now() + make_interval(secs => $3) WHERE key_id = $1 AND lease = $2`,
			h.key, lease, renewPause(h.fails+1).Seconds())
		return err
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE key_sign_ins SET lease = NULL, lease_until = NULL, renews = false, expires_at = least(expires_at, now()) WHERE key_id = $1 AND lease = $2`, h.key, lease)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if kind == oauth.Client {
			// the next sign-in introduces Charter anew
			if _, err := tx.Exec(ctx, `UPDATE oauth_clients SET state = 'refused' WHERE id = $1 AND org_id = charter_org()`, h.client.id); err != nil {
				return err
			}
		}
		return markKey(ctx, tx, h.key, h.values, integration.ConnectionRefused, "not_accepted", "")
	})
	if err != nil {
		return err
	}
	if err := s.raise(ctx); err != nil {
		return err
	}
	return signInGone{}
}

// open is the client of a system for the values of a key, of a sign-in too.
func (s *Systems) open(y *integration.System, address string, values map[string]string) (tools.Backend, error) {
	return tools.Dial(s.Dial, y, address, values, func(key string) tools.TokenFunc {
		return func(ctx context.Context, refused int64) (tools.Token, error) { return s.Token(ctx, key, refused) }
	})
}

// comeIn is a sign-in that is ready to become a key.
type comeIn struct {
	id, client     uuid.UUID
	issuer         string
	values, access string
	resource       string
	scopes         []string
	until          *time.Time
	renews         bool
	endsAfter      int
}

// readySignIn is the sign-in the person has just ended. It stays ready until a key takes it: the system may ask whose it is.
// system is ” for one that is being added.
func (s *Systems) readySignIn(ctx context.Context, person uuid.UUID, system, server string, id uuid.UUID) (*comeIn, error) {
	c := &comeIn{id: id}
	err := s.Pool.QueryRow(ctx, `SELECT i.client, c.issuer, i.values_name, i.resource, i.scopes, i.token_until, i.renews, i.ends_after FROM sign_ins i JOIN oauth_clients c ON c.org_id = i.org_id AND c.id = i.client
		WHERE i.id = $1 AND i.account_id = $2 AND i.org_id = charter_org() AND i.system = $3 AND i.server = $4 AND i.state = 'ready' AND i.expires_at > now()`, id, person, system, server).
		Scan(&c.client, &c.issuer, &c.values, &c.resource, &c.scopes, &c.until, &c.renews, &c.endsAfter)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, signInOver()
	}
	if err != nil {
		return nil, err
	}
	if c.access, err = s.Store.Fresh(ctx, secret.Ref{Backend: secret.BackendDB, Path: c.values + "-access"}); err != nil {
		return nil, signInOver()
	}
	return c, nil
}

// take makes the key be the sign-in; nil – a key that was pasted, whatever it was before.
func (c *comeIn) take(ctx context.Context, tx pgx.Tx, key uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM key_sign_ins WHERE key_id = $1`, key); err != nil || c == nil {
		return err
	}
	// the registration of now: another may have taken the place of the one it began with
	err := tx.QueryRow(ctx, `UPDATE sign_ins SET state = 'used' WHERE id = $1 AND org_id = charter_org() AND state = 'ready' RETURNING client`, c.id).Scan(&c.client)
	if errors.Is(err, pgx.ErrNoRows) {
		return signInOver()
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO key_sign_ins (key_id, values_name, client, resource, scopes, expires_at, renews, ends_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, CASE WHEN $8 > 0 THEN now() + make_interval(days => $8) END)`, key, c.values, c.client, c.resource, c.scopes, c.until, c.renews, c.endsAfter)
	return err
}

var errBothKeys = refuse(http.StatusUnprocessableEntity, "invalid", "a key or a sign-in, not both")
