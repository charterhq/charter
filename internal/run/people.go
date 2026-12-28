package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

// An address of direct messages is of one bot and one person. Packages and rights keep the address as it was chosen;
// whose it is, is kept beside (messenger_places), and a message goes to that person from the bot that writes now.

// errUnread wraps a failure of the chat to say whose an address is.
var errUnread = errors.New("the chat did not say whose the address is")

// personAt is the person whose direct messages an address is, "" for a channel. An address nobody has read yet is
// read by the bot that writes there and remembered. What is known stays: a bot that cannot read it changes nothing.
func (e *Engine) personAt(ctx context.Context, p driver.People, channel string, ids map[string]string) (string, error) {
	var person string
	var lost bool
	err := e.pool.QueryRow(ctx, `SELECT coalesce(person, ''), lost_at IS NOT NULL FROM messenger_places
		WHERE org_id = charter_org() AND server = $1 AND channel = $2`, p.Server(), channel).Scan(&person, &lost)
	if err == nil && !lost {
		return person, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	person, err = p.PersonOf(ctx, channel, ids)
	if errors.Is(err, driver.ErrPlaceNotFound) {
		if _, dbErr := e.pool.Exec(ctx, `INSERT INTO messenger_places (server, channel, lost_at) VALUES ($1, $2, now())
			ON CONFLICT DO NOTHING`, p.Server(), channel); dbErr != nil {
			return "", dbErr
		}
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", errUnread, err)
	}
	return person, e.rememberPlace(ctx, p, channel, person)
}

func (e *Engine) rememberPlace(ctx context.Context, p driver.People, channel, person string) error {
	_, err := e.pool.Exec(ctx, `INSERT INTO messenger_places (server, channel, person) VALUES ($1, $2, nullif($3, ''))
		ON CONFLICT (org_id, server, channel) DO UPDATE SET person = excluded.person, lost_at = NULL
		WHERE messenger_places.lost_at IS NOT NULL`, p.Server(), channel, person)
	return err
}

// address makes the target of a message the one to post to: the default channel when it has none, and for direct
// messages those of the same person with the bot that writes. A thread of other direct messages is not there.
func (e *Engine) address(ctx context.Context, c driver.Channel, m *driver.Message) error {
	if m.Target.Channel == "" {
		m.Target.Channel = e.drv.DefaultChannels[m.Target.System]
	}
	p, ok := c.(driver.People)
	if !ok || m.Target.Channel == "" {
		return nil
	}
	person, err := e.personAt(ctx, p, m.Target.Channel, m.Identities)
	if errors.Is(err, errUnread) {
		// the chat itself answers for an address nobody knows, as it does for a channel
		e.log.Warn("it is not known whose the address of a message is", "run_id", m.RunID, "agent", m.Agent, "err", err)
		return nil
	}
	if err != nil || person == "" {
		return err
	}
	at, err := p.Direct(ctx, person, m.Identities)
	if err != nil {
		return err
	}
	if at != m.Target.Channel {
		m.Target.Channel, m.Target.Thread = at, ""
	}
	return nil
}

// people is the chat of the installation when it knows its people, and its system; nil without one.
func (e *Engine) people() (driver.People, string) {
	m := driver.Message{}
	c, err := e.channelFor(&m)
	if err != nil {
		return nil, ""
	}
	p, _ := c.(driver.People)
	return p, m.Target.System
}

// linkOwn keeps which person of the chat an account is, when an address it proved by a code is of the direct messages
// with the person who has its login. again replaces the person kept before: only a code just given does that, else
// whoever takes over a login would become the account. It returns the person that was found.
func (e *Engine) linkOwn(ctx context.Context, p driver.People, account uuid.UUID, login, channel string, again bool) (string, error) {
	who, err := p.ByLogin(ctx, login)
	if errors.Is(err, driver.ErrNoPerson) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", errUnread, err)
	}
	person, err := e.personAt(ctx, p, channel, nil)
	if err != nil || person == "" || person != who.ID {
		return "", err
	}
	_, err = e.pool.Exec(ctx, `INSERT INTO messenger_people (account_id, server, person)
		SELECT account_id, $2, $3 FROM organization_members WHERE org_id = charter_org() AND account_id = $1
		ON CONFLICT (org_id, account_id, server) DO UPDATE SET person = excluded.person, confirmed_at = now()
		WHERE $4 AND messenger_people.person <> excluded.person`, account, p.Server(), person, again)
	return person, err
}

// linkByCode is linkOwn of a code that has just come back. The right to the channel is given already: a chat that does
// not answer leaves the rest to KeepPlaces.
func (e *Engine) linkByCode(ctx context.Context, channel string, by audit.Actor) {
	p, _ := e.people()
	if p == nil {
		return
	}
	var login, was string
	err := e.pool.QueryRow(ctx, `SELECT c.username, coalesce((SELECT person FROM messenger_people
			WHERE org_id = charter_org() AND account_id = c.id AND server = $2), '')
		FROM accounts c WHERE c.id = $1`, by.Account, p.Server()).Scan(&login, &was)
	var person string
	if err == nil {
		person, err = e.linkOwn(ctx, p, by.Account, login, channel, true)
	}
	if err == nil && person != "" && person != was {
		err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
			return audit.Write(ctx, tx, by.Entry(audit.MessengerLinked, by.Account.String(), map[string]any{"server": p.Server(), "person": person}))
		})
	}
	if err != nil {
		e.log.Warn("the person of a code is not kept", "err", err)
	}
}

// ownerDirect is the person the owner of an agent is in the chat and the address of their direct messages they proved
// by a code for this agent; "" – they did not. An owner whose person is not kept yet is found as the code found them.
func (e *Engine) ownerDirect(ctx context.Context, agent string) (person, channel string, err error) {
	p, _ := e.people()
	if p == nil {
		return "", "", nil
	}
	var owner uuid.UUID
	var login string
	var proved []string
	err = e.pool.QueryRow(ctx, `SELECT a.owner_id, c.username, coalesce((SELECT person FROM messenger_people l
			WHERE l.org_id = a.org_id AND l.account_id = a.owner_id AND l.server = $2), ''),
			array(SELECT p.channel FROM connection_places p WHERE p.agent = a.name AND p.org_id = a.org_id
				AND p.confirmed_at IS NOT NULL AND p.confirmed_by = a.owner_id ORDER BY p.confirmed_at DESC)
		FROM agents a JOIN accounts c ON c.id = a.owner_id WHERE a.name = $1 AND a.org_id = charter_org()`,
		agent, p.Server()).Scan(&owner, &login, &person, &proved)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && len(proved) == 0 {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var unread error
	for _, ch := range proved {
		var at string
		if person == "" {
			at, err = e.linkOwn(ctx, p, owner, login, ch, false)
		} else if at, err = e.personAt(ctx, p, ch, nil); at != person {
			at = ""
		}
		switch {
		case errors.Is(err, errUnread):
			unread = err
		case err != nil:
			return "", "", err
		case at != "":
			return at, ch, nil
		}
	}
	return "", "", unread
}

// pressedByOwner says whether who pressed a button in the chat is the owner of the agent of a wait, by the id the chat
// has for them. The account is that of the owner.
func (e *Engine) pressedByOwner(ctx context.Context, waitID string, by driver.Person) (uuid.UUID, bool, error) {
	var agent string
	var owner uuid.UUID
	if err := e.pool.QueryRow(ctx, `SELECT a.name, a.owner_id FROM waits w JOIN runs r ON r.id = w.run_id JOIN agents a ON a.name = r.agent AND a.org_id = r.org_id
		WHERE w.id = $1`, waitID).Scan(&agent, &owner); err != nil {
		return uuid.Nil, false, err
	}
	person, _, err := e.ownerDirect(ctx, agent)
	return owner, err == nil && person != "" && person == by.ID, err
}

// LostPlace is an address the bots of the installation cannot read.
type LostPlace struct {
	Org     uuid.UUID `json:"organization"`
	Agent   string    `json:"agent,omitempty"`
	Channel string    `json:"channel"`
}

// PlacesCheck is what the last pass over the addresses in use found: with Pending 0 the bot may be replaced, and the
// direct messages go on to the same people. Lost need a look: the bot was taken out of them, or they are gone.
type PlacesCheck struct {
	At      time.Time   `json:"checked_at"`
	Pending int         `json:"pending"`
	Lost    []LostPlace `json:"unreachable"`
}

// Places is the last check of the addresses; nil before the first one and without a chat.
func (e *Engine) Places() *PlacesCheck { return e.placesCheck.Load() }

const (
	placesEvery = time.Hour
	placesAgain = time.Minute
	// placesPause is between two questions to the chat: the pass is in no hurry, and people write there too
	placesPause = 50 * time.Millisecond
)

// KeepPlaces reads the addresses in use at the start and every hour, until ctx ends: once the bot is replaced, nobody
// can say whose direct messages an address was. Every core does it: what is known is not asked again.
func (e *Engine) KeepPlaces(ctx context.Context) {
	if p, _ := e.people(); p == nil {
		return
	}
	for {
		next := placesEvery
		was := e.Places()
		switch c, err := e.CheckPlaces(ctx); {
		case ctx.Err() != nil:
			return
		case err != nil:
			next = placesAgain
			e.log.Warn("the addresses of the chat are not checked, tried again in a minute", "err", err)
		case was == nil || len(was.Lost) != len(c.Lost) || was.Pending != c.Pending:
			e.log.Info("addresses of the chat checked", "pending", c.Pending, "unreachable", len(c.Lost))
			for _, l := range c.Lost {
				e.log.Warn("no bot of the installation reads an address", "org", l.Org, "agent", l.Agent, "channel", l.Channel)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
		}
	}
}

// usedPlace is an address messages go to.
type usedPlace struct {
	agent, channel string
	ids            map[string]string
}

// CheckPlaces reads every address in use nobody has read yet and finds which people the owners are. A chat that does
// not answer ends the pass, the check then says how many addresses are left.
func (e *Engine) CheckPlaces(ctx context.Context) (*PlacesCheck, error) {
	p, system := e.people()
	if p == nil {
		return nil, nil
	}
	rows, err := e.pool.Query(tenant.System(ctx, tenant.Work), `SELECT o.id, array(SELECT a.name FROM agents a WHERE a.org_id = o.id ORDER BY a.name)
		FROM organizations o ORDER BY o.id`)
	if err != nil {
		return nil, err
	}
	type org struct {
		ID     uuid.UUID
		Agents []string
	}
	orgs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[org])
	if err != nil {
		return nil, err
	}
	out := &PlacesCheck{At: e.now(), Lost: []LostPlace{}}
	var failed error
	for _, o := range orgs {
		ctx := tenant.With(ctx, o.ID)
		if failed == nil {
			// first: an address that is read counts as done, and the owner has to be found with the same bot
			failed = e.linkOwners(ctx, p)
		}
		used, err := e.usedPlaces(ctx, system, o.Agents)
		if err != nil {
			return nil, err
		}
		known := map[string]bool{}
		rows, err := e.pool.Query(ctx, `SELECT channel FROM messenger_places WHERE org_id = charter_org() AND server = $1 AND lost_at IS NULL`, p.Server())
		if err != nil {
			return nil, err
		}
		chs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, ch := range chs {
			known[ch] = true
		}
		for _, u := range used {
			if known[u.channel] {
				continue
			}
			if failed != nil {
				out.Pending++
				continue
			}
			_, err := e.personAt(ctx, p, u.channel, u.ids)
			switch {
			case errors.Is(err, driver.ErrPlaceNotFound):
				out.Lost = append(out.Lost, LostPlace{Org: o.ID, Agent: u.agent, Channel: u.channel})
			case err != nil:
				failed = err
				out.Pending++
			}
			if err := sleep(ctx, placesPause); err != nil {
				return nil, err
			}
		}
	}
	if ctx.Err() == nil {
		e.placesCheck.Store(out)
	}
	return out, failed
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// linkOwners finds the people of accounts that proved an address and are not known in the chat yet.
func (e *Engine) linkOwners(ctx context.Context, p driver.People) error {
	rows, err := e.pool.Query(ctx, `SELECT DISTINCT c.id, c.username, p.channel FROM connection_places p
		JOIN accounts c ON c.id = p.confirmed_by
		JOIN organization_members o ON o.org_id = p.org_id AND o.account_id = c.id
		LEFT JOIN messenger_places m ON m.org_id = p.org_id AND m.server = $1 AND m.channel = p.channel
		WHERE p.org_id = charter_org() AND p.confirmed_at IS NOT NULL
			AND (m.channel IS NULL OR m.person IS NOT NULL OR m.lost_at IS NOT NULL)
			AND NOT EXISTS (SELECT 1 FROM messenger_people l WHERE l.org_id = p.org_id AND l.account_id = c.id AND l.server = $1)
		ORDER BY c.id, p.channel`, p.Server())
	if err != nil {
		return err
	}
	type proved struct {
		Account        uuid.UUID
		Login, Channel string
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[proved])
	if err != nil {
		return err
	}
	for _, a := range all {
		if _, err := e.linkOwn(ctx, p, a.Account, a.Login, a.Channel, false); err != nil && !errors.Is(err, driver.ErrPlaceNotFound) {
			return err
		}
		if err := sleep(ctx, placesPause); err != nil {
			return err
		}
	}
	return nil
}

// usedPlaces are the addresses of the organization: those proved by a code, those of the versions at work and of
// their grants, those runs that have not ended answer to, and the default one. The system a place was kept under does not matter: an
// installation has one chat, and its name in the settings may change.
func (e *Engine) usedPlaces(ctx context.Context, system string, agents []string) ([]usedPlace, error) {
	var out []usedPlace
	seen := map[string]bool{}
	add := func(agent string, ids map[string]string, channels ...string) {
		for _, ch := range channels {
			if ch != "" && !seen[ch] {
				seen[ch] = true
				out = append(out, usedPlace{agent: agent, channel: ch, ids: ids})
			}
		}
	}
	conns, err := connectionVersionsOf(ctx, e.pool, agents, e.log.Warn)
	if err != nil {
		return nil, err
	}
	accounts := map[string]map[string]string{}
	for _, agent := range sortedNames(conns) {
		for _, c := range conns[agent] {
			ids := map[string]string{}
			for _, id := range c.cv.Package.Agent.Spec.Identities {
				ids[id.System] = id.Account
			}
			accounts[agent] = ids
			ch := c.cv.Package.Connections[c.connection].Channels
			add(agent, ids, ch["shadow"], ch["reply"])
			if g := c.cv.Grant; g != nil {
				add(agent, ids, g.Surface.ShadowChannel, g.Surface.Reply)
			}
		}
	}
	rows, err := e.pool.Query(ctx, `SELECT coalesce(agent, ''), channel FROM connection_places
			WHERE org_id = charter_org() AND confirmed_at IS NOT NULL
		UNION SELECT agent, envelope -> 'reply' ->> 'channel' FROM runs
			WHERE org_id = charter_org() AND state <> 'done' AND envelope -> 'reply' ->> 'channel' <> ''
		ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	pairs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Agent, Channel string }])
	if err != nil {
		return nil, err
	}
	for _, r := range pairs {
		add(r.Agent, accounts[r.Agent], r.Channel)
	}
	add("", nil, e.drv.DefaultChannels[system])
	return slices.Clip(out), nil
}
