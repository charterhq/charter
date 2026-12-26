package accesses

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/files"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tools"
)

// Links are read with the keys of people (specs 028 and 037): an agent asks for an address, and the core reads it with a
// key of who gave that address, whatever agents work with it. No agent gets the key by that.

// The states of an address for the person whose key reads it, beside those of a key.
const (
	LinkNoKey  = "no_key"
	LinkChoose = "choose" // they have several keys and have not said which
)

// LinkItem is a system whose links the caller may have read, and what reads them at each of its addresses.
type LinkItem struct {
	Name      string                    `json:"name"`
	Title     string                    `json:"title"`
	Stopped   *string                   `json:"stopped,omitempty"`
	Hint      string                    `json:"hint,omitempty"`
	Fields    []integration.SystemField `json:"fields"`
	Addresses []string                  `json:"addresses"`
	Reads     []LinkReads               `json:"reads"`
}

// LinkReads is what reads the links to an address: State is ok, refused, choose or no_key; Key goes with the first two.
type LinkReads struct {
	Address string  `json:"address"`
	State   string  `json:"state"`
	Key     *KeyRef `json:"key,omitempty"`
}

// readKey is the key links to the address are read with: the one the person chose, else the only one they have there.
// many says that they have several and chose none.
func (s *Systems) readKey(ctx context.Context, q pgxRows, account uuid.UUID, system, address string) (k *keyRow, many bool, err error) {
	rows, err := q.Query(ctx, `SELECT `+keyColumns+` FROM system_keys WHERE org_id = charter_org() AND account_id = $1 AND system = $2 AND address = $3
		AND state <> 'revoked' ORDER BY reads_links DESC, set_at, id LIMIT 2`, account, system, address)
	if err != nil {
		return nil, false, err
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*keyRow, error) { return scanKey(row) })
	switch {
	case err != nil || len(keys) == 0:
		return nil, false, err
	case len(keys) > 1 && !keys[0].readsLinks:
		return nil, true, nil
	}
	return keys[0], false, nil
}

// goOnReading keeps the links to the address with the only key the person has there, before another one comes next to
// it: a key given to an agent does not change what reads links. except is the key that comes, when there is a row of it.
func goOnReading(ctx context.Context, tx pgx.Tx, owner uuid.UUID, system, address string, except uuid.UUID) error {
	_, err := tx.Exec(ctx, `WITH there AS (SELECT id FROM system_keys WHERE org_id = charter_org() AND account_id = $1 AND system = $2 AND address = $3
			AND state <> 'revoked' AND id <> $4)
		UPDATE system_keys SET reads_links = true WHERE id IN (SELECT id FROM there) AND (SELECT count(*) FROM there) = 1`, owner, system, address, except)
	return err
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
	it := LinkItem{Name: y.Name, Title: y.Title, Addresses: y.Addresses, Hint: y.Auth.Hint, Fields: y.Auth.Fields, Reads: []LinkReads{}}
	if why, stopped := s.Live().Stopped(y.Name, access.AgentOf(ctx, "").Norm().Org); stopped {
		it.Stopped = &why
	}
	for _, address := range y.Addresses {
		k, many, err := s.readKey(ctx, s.Pool, account, y.Name, address)
		if err != nil {
			return it, err
		}
		r := LinkReads{Address: address, State: LinkNoKey}
		if many {
			r.State = LinkChoose
		} else if k != nil {
			r.State, r.Key = k.state, &KeyRef{ID: k.id.String(), Name: k.name}
		}
		it.Reads = append(it.Reads, r)
	}
	return it, nil
}

// ChooseLinkKey reads the links to the address of the key with it from now on.
func (s *Systems) ChooseLinkKey(ctx context.Context, by audit.Actor, account uuid.UUID, system string, id uuid.UUID) (LinkItem, error) {
	y, err := s.linkSystem(ctx, system)
	if err != nil {
		return LinkItem{}, err
	}
	tx, err := s.beginKeys(ctx, account)
	if err != nil {
		return LinkItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	k, err := s.key(ctx, tx, account, id, true)
	if err != nil {
		return LinkItem{}, err
	}
	if k.system != y.Name || k.state != integration.ConnectionOK || !slices.Contains(y.Addresses, k.address) {
		return LinkItem{}, refuse(http.StatusUnprocessableEntity, "key_unfit", "links of %s are read with a key of it that works", y.Title)
	}
	if _, err := tx.Exec(ctx, `UPDATE system_keys SET reads_links = false WHERE org_id = charter_org() AND account_id = $1 AND system = $2 AND address = $3 AND reads_links AND id <> $4`,
		account, k.system, k.address, id); err != nil {
		return LinkItem{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE system_keys SET reads_links = true WHERE id = $1`, id); err != nil {
		return LinkItem{}, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.LinkKeySet, "system:"+y.Name, map[string]any{"key": id, "address": k.address})); err != nil {
		return LinkItem{}, err
	}
	if err := tx.Commit(ctx); err != nil { // the registry has not changed: a link looks the key up itself
		return LinkItem{}, err
	}
	return s.linkItem(ctx, account, y)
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
	out.Address = t.Address
	r, many, err := s.readKey(ctx, s.Pool, account, y.Name, t.Address)
	if err != nil {
		return out, err
	}
	switch {
	case many:
		out.State, out.Reason = run.LinkNoKey, "the person has several keys of "+y.Title+" and chooses in the card which one reads links"
		return out, nil
	case r == nil:
		out.State, out.Reason = run.LinkNoKey, "the person gave no key of "+y.Title
		return out, nil
	case r.state != integration.ConnectionOK:
		out.State, out.Reason = run.LinkRefused, y.Title+" refuses the key of the person"
		return out, nil
	}
	values, err := s.keyValues(ctx, y, r)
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
func (s *Systems) listLink(ctx context.Context, b tools.Backend, out run.LinkText, t integration.LinkTarget, k *keyRow) (run.LinkText, error) {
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
			return s.linkFailure(ctx, out, y, k, err)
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

// linkFailure is a read that failed; a key the system refuses is marked, and its agents with it.
func (s *Systems) linkFailure(ctx context.Context, out run.LinkText, y *integration.System, k *keyRow, err error) (run.LinkText, error) {
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	var u driver.Unauthorized
	if errors.As(err, &u) && u.Unauthorized() {
		out.State, out.Reason = run.LinkRefused, y.Title+" refuses the key of the person"
		return out, s.keyRefused(ctx, k)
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
