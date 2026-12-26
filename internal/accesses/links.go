package accesses

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/files"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tools"
)

// The keys people read links with (spec 028). A key is of a person and of no agent: an agent asks for an address,
// and the core reads it with the key of who gave that address. It is no connection of an agent and the registry
// holds only the name of its value.

// LinkItem is a system whose links the caller may have read and the state of their own key to it.
type LinkItem struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// State: no_access – no key yet, ok, refused.
	State     string                    `json:"state"`
	Stopped   *string                   `json:"stopped,omitempty"`
	ActsAs    string                    `json:"acts_as,omitempty"`
	Address   string                    `json:"address,omitempty"`
	Addresses []string                  `json:"addresses"`
	Hint      string                    `json:"hint,omitempty"`
	Fields    []integration.SystemField `json:"fields"`
	CheckedAt *string                   `json:"checked_at,omitempty"`
}

type linkRow struct {
	id, address, actsAs, state string
	rev                        int
	fields                     map[string]string
	secrets                    []string
	checked                    time.Time
}

func (s *Systems) linkRow(ctx context.Context, q pgxQuerier, account uuid.UUID, system string, lock bool) (*linkRow, error) {
	sql := `SELECT id::text, address, acts_as, state, key_rev, fields, secrets, checked_at FROM account_systems
		WHERE account_id = $1 AND system = $2 AND org_id = charter_org()`
	if lock {
		sql += ` FOR UPDATE`
	}
	r := &linkRow{}
	err := q.QueryRow(ctx, sql, account, system).Scan(&r.id, &r.address, &r.actsAs, &r.state, &r.rev, &r.fields, &r.secrets, &r.checked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// linkSystems are the systems of the organization of ctx whose links are read.
func (s *Systems) linkSystems(ctx context.Context) []*integration.System {
	snap := s.Live()
	return snap.LinkSystems(snap.SystemOrgs[access.AgentOf(ctx, "").Norm().Org])
}

func (s *Systems) linkSystem(ctx context.Context, name string) (*integration.System, error) {
	all := s.linkSystems(ctx)
	if i := slices.IndexFunc(all, func(y *integration.System) bool { return y.Name == name }); i >= 0 {
		return all[i], nil
	}
	return nil, refuse(http.StatusNotFound, "system_unknown", "no links of a system %s are read here", name)
}

// HasLinks says whether any address is read here (run.Links).
func (s *Systems) HasLinks(ctx context.Context) bool { return len(s.linkSystems(ctx)) > 0 }

// LinkItems are the systems whose links the account may have read.
func (s *Systems) LinkItems(ctx context.Context, account uuid.UUID) ([]LinkItem, error) {
	out := []LinkItem{}
	for _, y := range s.linkSystems(ctx) {
		it, err := s.linkItem(ctx, account, y)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, nil
}

// LinkItem is one of them.
func (s *Systems) LinkItem(ctx context.Context, account uuid.UUID, system string) (LinkItem, error) {
	y, err := s.linkSystem(ctx, system)
	if err != nil {
		return LinkItem{}, err
	}
	return s.linkItem(ctx, account, y)
}

func (s *Systems) linkItem(ctx context.Context, account uuid.UUID, y *integration.System) (LinkItem, error) {
	it := LinkItem{Name: y.Name, Title: y.Title, State: StateNoAccess, Addresses: y.Addresses, Hint: y.Auth.Hint, Fields: y.Auth.Fields}
	if why, stopped := s.Live().Stopped(y.Name, access.AgentOf(ctx, "").Norm().Org); stopped {
		it.Stopped = &why
	}
	r, err := s.linkRow(ctx, s.Pool, account, y.Name, false)
	if err != nil || r == nil {
		return it, err
	}
	at := r.checked.UTC().Format(time.RFC3339)
	it.State, it.ActsAs, it.Address, it.CheckedAt = r.state, r.actsAs, r.address, &at
	return it, nil
}

// EnterLinkKey takes the key of a person: proved by a call and only then kept. One the system does not take leaves
// the key before it as it was.
func (s *Systems) EnterLinkKey(ctx context.Context, by audit.Actor, account uuid.UUID, system, address string, values map[string]string) (_ LinkItem, err error) {
	y, err := s.linkSystem(ctx, system)
	if err != nil {
		return LinkItem{}, err
	}
	if s.Values == nil {
		return LinkItem{}, refuse(http.StatusConflict, "backend_disabled", "%s", secret.ErrBackendOff.Error())
	}
	if address == "" && len(y.Addresses) == 1 {
		address = y.Addresses[0]
	}
	if !slices.Contains(y.Addresses, address) {
		return LinkItem{}, refuse(http.StatusUnprocessableEntity, "address_unknown", "choose one of the addresses of %s", y.Title)
	}
	secrets, plain, err := systemFields(y, values)
	if err != nil {
		return LinkItem{}, err
	}
	proved, err := s.typed(ctx, by, account, y, address, values)
	if err != nil {
		return LinkItem{}, err
	}
	saved := false
	defer s.kept(ctx, by, y, address, proved, &saved, &err)
	names := make([]string, 0, len(secrets))
	for n := range secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	fields, _ := json.Marshal(plain)
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var id string
		var rev int
		if err := tx.QueryRow(ctx, `
			INSERT INTO account_systems (account_id, system, address, fields, secrets, acts_as, state) VALUES ($1, $2, $3, $4, $5, $6, 'ok')
			ON CONFLICT (org_id, account_id, system) DO UPDATE SET address = $3, fields = $4, secrets = $5, acts_as = $6, state = 'ok',
				key_rev = account_systems.key_rev + 1, checked_at = now(), set_at = now()
			RETURNING id::text, key_rev`, account, y.Name, address, fields, names, proved.actsAs).Scan(&id, &rev); err != nil {
			return err
		}
		keep := make([]string, 0, len(secrets))
		for f, v := range secrets {
			name := integration.LinkSecretName(id, rev, f)
			keep = append(keep, name)
			if err := s.Values.Set(ctx, tx, name, v, by.Name); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM secret_values WHERE name LIKE $1 AND NOT (name = ANY($2))`, integration.LinkSecretPrefix+id+"-%", keep); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, by.Entry(audit.LinkKeySet, "system:"+y.Name, nil)); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
	if err != nil {
		return LinkItem{}, err
	}
	saved = true
	s.synced(ctx)
	return s.linkItem(ctx, account, y)
}

// linkValues reads the fields of a key.
func (s *Systems) linkValues(ctx context.Context, r *linkRow) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range r.fields {
		out[k] = v
	}
	for _, f := range r.secrets {
		ref, err := integration.LinkSecretRef(r.id, r.rev, f)
		if err != nil {
			return nil, err
		}
		if out[f], err = s.Store.Value(ctx, ref); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// RecheckLinkKey proves the kept key again.
func (s *Systems) RecheckLinkKey(ctx context.Context, by audit.Actor, account uuid.UUID, system string) (LinkItem, error) {
	y, err := s.linkSystem(ctx, system)
	if err != nil {
		return LinkItem{}, err
	}
	r, err := s.linkRow(ctx, s.Pool, account, y.Name, false)
	if err != nil {
		return LinkItem{}, err
	}
	if r == nil {
		return LinkItem{}, refuse(http.StatusNotFound, "not_found", "you gave no key of %s", y.Title)
	}
	values, err := s.linkValues(ctx, r)
	if err != nil {
		return LinkItem{}, refuse(http.StatusConflict, "no_value", "the key of %s cannot be read: enter it again", y.Title)
	}
	state := integration.ConnectionOK
	_, err = s.prove(ctx, y, r.address, values)
	var e *Error
	if errors.As(err, &e) && e.Code == "not_accepted" {
		state = integration.ConnectionRefused
	} else if err != nil {
		return LinkItem{}, err
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE account_systems SET state = $3, checked_at = now() WHERE id = $1 AND key_rev = $2`, r.id, r.rev, state); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by.Entry(audit.LinkKeyChecked, "system:"+y.Name, map[string]any{"state": state}))
	})
	if err != nil {
		return LinkItem{}, err
	}
	return s.linkItem(ctx, account, y)
}

// RevokeLinkKey takes the key away: the next address is read without it. A system that is gone from the file
// is no reason to keep one.
func (s *Systems) RevokeLinkKey(ctx context.Context, by audit.Actor, account uuid.UUID, system string) error {
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		r, err := s.linkRow(ctx, tx, account, system, true)
		if err != nil {
			return err
		}
		if r == nil {
			return refuse(http.StatusNotFound, "not_found", "you gave no key of %s", system)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM secret_values WHERE name LIKE $1`, integration.LinkSecretPrefix+r.id+"-%"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM account_systems WHERE id = $1`, r.id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, by.Entry(audit.LinkKeyRevoked, "system:"+system, nil)); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
	if err == nil {
		s.synced(ctx)
	}
	return err
}

// maxLinkReason bounds what a system says of a failure: its words go to a model and to people.
const maxLinkReason = 300

// ReadLink reads an address with the key of the account (run.Links). What did not work is a state and a reason; an
// error is of the core.
func (s *Systems) ReadLink(ctx context.Context, account uuid.UUID, raw string) (run.LinkText, error) {
	if s.Sync != nil {
		if err := s.Sync(ctx); err != nil { // a stop of a system holds at once
			return run.LinkText{State: run.LinkNotOpened, Reason: "the system cannot be checked now, try later"}, nil
		}
	}
	t, err := integration.FindLink(s.linkSystems(ctx), raw)
	out := run.LinkText{}
	if t.System != nil {
		out.System, out.SystemTitle = t.System.Name, t.System.Title
	}
	if err != nil {
		out.State, out.Reason = run.LinkUnsupported, err.Error()
		return out, nil
	}
	y := t.System
	if why, stopped := s.Live().Stopped(y.Name, access.AgentOf(ctx, "").Norm().Org); stopped {
		out.State, out.Reason = run.LinkNotOpened, y.Title+" is stopped here"
		if why != "" {
			out.Reason += ": " + why
		}
		return out, nil
	}
	// a person switches functions off for agents, and here they ask themselves; what an administrator closed is closed
	if s.Live().SwitchesOf(y.Name, access.AgentOf(ctx, "").Norm().Org, "").Closed[t.Link.Function] {
		out.State, out.Reason = run.LinkNotOpened, "an administrator closed the reading of "+y.Title+" here"
		return out, nil
	}
	r, err := s.linkRow(ctx, s.Pool, account, y.Name, false)
	if err != nil {
		return out, err
	}
	switch {
	case r == nil:
		out.State, out.Reason = run.LinkNoKey, "the person gave no key of "+y.Title
		return out, nil
	case r.address != t.Address:
		out.State, out.Reason = run.LinkNoKey, "the key of the person is for another address of "+y.Title
		return out, nil
	case r.state != integration.ConnectionOK:
		out.State, out.Reason = run.LinkRefused, y.Title+" refuses the key of the person"
		return out, nil
	}
	values, err := s.linkValues(ctx, r)
	if err != nil {
		out.State, out.Reason = run.LinkRefused, "the key of the person cannot be read: they enter it again"
		return out, nil
	}
	b, err := s.dialLink(y, t, values)
	if err != nil {
		return s.linkFailure(ctx, out, y, r, err)
	}
	defer func() { _ = b.Close() }()
	if t.Link.List != nil {
		return s.listLink(ctx, b, out, t, r)
	}
	answer, err := callLink(ctx, b, y, t.Link.Function, t.Args)
	if err != nil {
		return s.linkFailure(ctx, out, y, r, err)
	}
	got, err := t.Link.Take(answer)
	if errors.Is(err, integration.ErrLinkBinary) {
		out.State, out.Reason = run.LinkNotText, "what is there is not a text"
		return out, nil
	} else if err != nil {
		out.State, out.Reason = run.LinkNotOpened, s.linkWords(ctx, said(string(answer)))
		return out, nil
	}
	clean := func(v string) string {
		if s.Mask != nil {
			return s.Mask(ctx, v)
		}
		return v
	}
	out.State, out.Text, out.Version = run.LinkRead, clean(got.Text), clean(got.Version)
	if limit := min(y.MaxResultBytes, files.MaxFile); len(out.Text) > limit {
		out.State, out.Text = run.LinkPartial, driver.Cut(out.Text, limit)
	}
	if out.Title = clean(got.Title); out.Title == "" {
		out.Title = t.Name
	}
	return out, nil
}

func (s *Systems) dialLink(y *integration.System, t integration.LinkTarget, values map[string]string) (tools.Backend, error) {
	headers, err := y.Headers(t.Address, values)
	if err != nil {
		return nil, err
	}
	return s.Dial(y, t.Address, headers)
}

func callLink(ctx context.Context, b tools.Backend, y *integration.System, function string, args json.RawMessage) (json.RawMessage, error) {
	ctx, done := context.WithTimeout(ctx, y.CallTimeout)
	defer done()
	return b.Call(ctx, "", function, args)
}

const (
	// listPages bounds the calls for one list, listFiles the files of it: a person waits for them.
	listPages = 30
	listFiles = 3000
)

// listLink lists the files under an address, page by page. A list that ended by a bound, or whose last page is full
// with no way to ask for the next, is not whole and says so.
func (s *Systems) listLink(ctx context.Context, b tools.Backend, out run.LinkText, t integration.LinkTarget, r *linkRow) (run.LinkText, error) {
	y, l := t.System, t.Link.List
	args := map[string]any{}
	if err := json.Unmarshal(t.Args, &args); err != nil {
		return out, err
	}
	var files []string
	seen, asked, whole := map[string]bool{}, map[string]bool{}, false
	for page := 0; page < listPages && len(files) < listFiles; page++ {
		raw, err := json.Marshal(args)
		if err != nil {
			return out, err
		}
		answer, err := callLink(ctx, b, y, t.Link.Function, raw)
		if err != nil && page > 0 && ctx.Err() == nil {
			break // what is listed already is worth having: the list is not whole
		}
		if err != nil {
			return s.linkFailure(ctx, out, y, r, err)
		}
		p := l.Take(answer)
		if page == 0 && p.Entries == 0 {
			out.State, out.Reason = run.LinkNotOpened, s.linkWords(ctx, said(string(answer)))
			return out, nil
		}
		for _, f := range p.Items {
			if !seen[f] {
				seen[f] = true
				files = append(files, f)
			}
		}
		if !p.More {
			whole = true
			break
		}
		if p.Next == "" || asked[p.Next] {
			break
		}
		asked[p.Next], args[l.Arg] = true, p.Next
	}
	if len(files) > listFiles {
		files, whole = files[:listFiles], false
	}
	text := strings.Join(files, "\n")
	if s.Mask != nil {
		text = s.Mask(ctx, text)
	}
	out.State, out.Title, out.Text, out.Files, out.ItemURL, out.Incomplete = run.LinkList, t.Name, text, len(files), t.ItemURL, !whole
	return out, nil
}

// linkFailure is a read that failed; a key the system refuses is marked, so the person is asked for another.
func (s *Systems) linkFailure(ctx context.Context, out run.LinkText, y *integration.System, r *linkRow, err error) (run.LinkText, error) {
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	var u driver.Unauthorized
	if errors.As(err, &u) && u.Unauthorized() {
		out.State, out.Reason = run.LinkRefused, y.Title+" refuses the key of the person"
		_, err := s.Pool.Exec(ctx, `UPDATE account_systems SET state = 'refused', checked_at = now() WHERE id = $1 AND key_rev = $2`, r.id, r.rev)
		return out, err
	}
	out.State = run.LinkNotOpened
	var te *driver.ToolError
	switch {
	case errors.As(err, &te):
		out.Reason = s.linkWords(ctx, said(te.Text))
	case errors.Is(err, driver.ErrRefused):
		out.Reason = s.linkWords(ctx, err.Error())
	default:
		out.Reason = y.Title + " does not answer now" // the address of its server stays here
	}
	return out, nil
}

func (s *Systems) linkWords(ctx context.Context, text string) string {
	if s.Mask != nil {
		text = s.Mask(ctx, text)
	}
	if len(text) > maxLinkReason {
		text = driver.Cut(text, maxLinkReason) + "…"
	}
	if text == "" {
		return "the system gave no text at this address"
	}
	return "the system answered: " + text
}
