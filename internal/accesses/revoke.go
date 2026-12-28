package accesses

import (
	"context"
	"net/url"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/oauth"
	"github.com/charterhq/charter/internal/tenant"
)

// What became of a sign-in at its service after Charter erased it.
const (
	// ServiceEnded: the service has forgotten it too.
	ServiceEnded = "ended"
	// ServiceKept: the person has another key by the same sign-in page, and to end one there may end both.
	ServiceKept = "kept"
	// ServiceUnknown: the service cannot be asked, or did not agree. The person ends it there.
	ServiceUnknown = "unknown"
)

const (
	// revokeTime bounds one question to a service: a person waits.
	revokeTime = 8 * time.Second
	// revokesAtOnce is how many services are asked at a time when many sign-ins go.
	revokesAtOnce = 4
)

// heldRight is what a sign-in that is about to be erased holds.
type heldRight struct {
	account, key    uuid.UUID
	system, server  string
	private         bool
	client          clientRow
	resource        string
	access, refresh string
}

// held reads the rights of the keys that are to be erased, in the transaction that erases them: a renewal waits for its end.
// where is a condition on k. What cannot be read is not asked about.
func (s *Systems) held(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]heldRight, error) {
	rows, err := tx.Query(ctx, `SELECT k.account_id, k.id, k.system, i.resource, k.values_name, `+clientColumns+` FROM system_keys k JOIN key_sign_ins i ON i.key_id = k.id AND i.values_name = k.values_name
		JOIN oauth_clients c ON c.org_id = i.org_id AND c.id = i.client WHERE k.org_id = charter_org() AND k.state = 'ok' AND `+where+` FOR UPDATE OF k`, args...)
	if err != nil {
		return nil, err
	}
	var out []heldRight
	var names []string
	for rows.Next() {
		var r heldRight
		var values string
		if err := rows.Scan(append([]any{&r.account, &r.key, &r.system, &r.resource, &values}, r.client.into()...)...); err != nil {
			rows.Close()
			return nil, err
		}
		out, names = append(out, r), append(names, values)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		r := &out[i]
		if y := s.Live().Named(tenant.Org(ctx), r.system); y != nil {
			r.server, r.private = y.URL, y.OfOrg() && y.Added.Private
		}
		s.readRight(ctx, r, names[i])
	}
	return out, nil
}

// readRight reads the values of a sign-in and of the client it was made by, both leave with the rows.
func (s *Systems) readRight(ctx context.Context, r *heldRight, values string) {
	h := &heldSignIn{values: values}
	r.access, _ = s.signInValue(ctx, h, "access")
	r.refresh, _ = s.signInValue(ctx, h, "refresh")
	if err := s.secretOf(ctx, &r.client); err != nil {
		r.client.srv.RevokeURL = ""
	}
}

// letGo asks the service to forget a right, once, when nothing of Charter holds it any more. It is after the erasing: whatever
// the service says, the right is not here.
func (s *Systems) letGo(ctx context.Context, by audit.Actor, r *heldRight) string {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), revokeTime)
	defer stop()
	became := s.askToForget(ctx, r)
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		return audit.Write(ctx, tx, by.Entry(audit.SignInRevoked, "key:"+r.key.String(), map[string]any{"system": r.system, "service": became}))
	})
	if err != nil && s.Log != nil {
		s.Log.Warn("what became of a sign-in is not in the audit log", "key", r.key, "err", err)
	}
	return became
}

func (s *Systems) askToForget(ctx context.Context, r *heldRight) string {
	// a service may end everything the person allowed Charter, and not this one alone
	var another bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM system_keys k JOIN key_sign_ins i ON i.key_id = k.id AND i.values_name = k.values_name JOIN oauth_clients c ON c.org_id = i.org_id AND c.id = i.client
			WHERE k.org_id = charter_org() AND k.account_id = $1 AND k.state = 'ok' AND c.issuer = $2 AND c.client_id = $3)
		OR EXISTS (SELECT 1 FROM sign_ins i JOIN oauth_clients c ON c.org_id = i.org_id AND c.id = i.client
			WHERE i.org_id = charter_org() AND i.account_id = $1 AND i.state IN ('exchanging', 'ready') AND i.expires_at > now() AND c.issuer = $2 AND c.client_id = $3)`,
		r.account, r.client.srv.Issuer, r.client.reg.ID).Scan(&another); err != nil {
		return ServiceUnknown
	}
	if another {
		return ServiceKept
	}
	srv, reg := r.client.srv, &r.client.reg
	right, hint := r.refresh, "refresh_token"
	if right == "" {
		right, hint = r.access, "access_token"
	}
	if e := s.entryOf(r.server); e != nil && e.Revoke != "" {
		srv.RevokeURL, reg, right, hint = e.Revoke, nil, r.access, ""
	}
	if srv.RevokeURL == "" || right == "" || r.server == "" {
		return ServiceUnknown
	}
	if reg != nil && reg.Secret != "" && hostOnly(srv.RevokeURL) != hostOnly(srv.TokenURL) {
		return ServiceUnknown // the secret was entered for one place
	}
	if err := oauth.Revoke(ctx, s.signInHTTP(r.server, r.private), &srv, reg, right, hint); err != nil {
		if s.Log != nil {
			s.Log.Warn("a service did not forget a sign-in", "key", r.key, "system", r.system, "err", err)
		}
		return ServiceUnknown
	}
	return ServiceEnded
}

// letAllGo is letGo of many, while nobody waits. A core that stops meanwhile leaves the rest to the person.
func (s *Systems) letAllGo(ctx context.Context, by audit.Actor, rights []heldRight) {
	if len(rights) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		var wg sync.WaitGroup
		free := make(chan struct{}, revokesAtOnce)
		for i := range rights {
			free <- struct{}{}
			wg.Go(func() {
				defer func() { <-free }()
				s.letGo(ctx, by, &rights[i])
			})
		}
		wg.Wait()
	}()
}

// ServiceSaid is what the person is told of the service after a key is erased.
type ServiceSaid struct {
	Service string `json:"service"`
	// Host is where the person signed in, Disconnect the page where they end it themselves.
	Host       string `json:"host,omitempty"`
	Disconnect string `json:"disconnect,omitempty"`
}

func (s *Systems) said(r *heldRight, became string) *ServiceSaid {
	out := &ServiceSaid{Service: became}
	if u, err := url.Parse(r.client.srv.AuthURL); err == nil {
		out.Host = u.Host
	}
	if e := s.entryOf(r.server); e != nil {
		out.Disconnect = e.Disconnect
	}
	return out
}

// HoldRights reads what a person holds before they leave the organization; the answer asks the services to forget it, and is
// called once they have left. Until then nothing happens.
func (s *Systems) HoldRights(ctx context.Context, by audit.Actor, account uuid.UUID) (func(), error) {
	var rights []heldRight
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) (err error) {
		rights, err = s.held(ctx, tx, `k.account_id = $1`, account)
		return err
	})
	return func() { s.letAllGo(ctx, by, rights) }, err
}

// letLeftGo ends the sign-ins that came and became no key: the person closed the form, or only proved an application.
func (s *Systems) letLeftGo(ctx context.Context) error {
	rows, err := s.Pool.Query(tenant.System(ctx, tenant.Cleanup), `SELECT i.org_id, i.account_id, i.id, i.system, i.server, i.private, i.resource, i.values_name, `+clientColumns+`
		FROM sign_ins i JOIN oauth_clients c ON c.org_id = i.org_id AND c.id = i.client WHERE i.state = 'ready' AND i.expires_at < now() ORDER BY i.expires_at LIMIT $1`, idleBatch)
	if err != nil {
		return err
	}
	defer rows.Close()
	type left struct {
		org    uuid.UUID
		values string
		r      heldRight
	}
	var list []left
	for rows.Next() {
		var l left
		if err := rows.Scan(append([]any{&l.org, &l.r.account, &l.r.key, &l.r.system, &l.r.server, &l.r.private, &l.r.resource, &l.values}, l.r.client.into()...)...); err != nil {
			return err
		}
		list = append(list, l)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range list {
		l := &list[i]
		ctx := tenant.With(ctx, l.org)
		s.readRight(ctx, &l.r, l.values)
		// one core of several asks
		tag, err := s.Pool.Exec(ctx, `UPDATE sign_ins SET state = 'expired' WHERE id = $1 AND org_id = charter_org() AND state = 'ready' AND expires_at < now()`, l.r.key)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			s.askToForget(ctx, &l.r)
		}
	}
	return nil
}

var _ = integration.TokenField
