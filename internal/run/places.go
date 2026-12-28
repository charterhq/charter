package run

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
)

// Holder is who has the right to write to a channel: an agent, or with Object the draft of one.
type Holder struct {
	Agent  string
	Object uuid.UUID
}

func (h Holder) of() (agent *string, object *uuid.UUID) {
	if h.Object != uuid.Nil {
		return nil, &h.Object
	}
	return &h.Agent, nil
}

func (h Holder) String() string {
	if h.Object != uuid.Nil {
		return "draft:" + h.Object.String()
	}
	return h.Agent
}

// ofHolder is the condition of the rows of a holder, with the two values of Holder.of as $1 and $2.
const ofHolder = `agent IS NOT DISTINCT FROM $1::text AND object_id IS NOT DISTINCT FROM $2::uuid AND org_id = charter_org()`

// lock takes the row of the holder first, as a publication does.
func (h Holder) lock(ctx context.Context, tx pgx.Tx) error {
	if h.Object == uuid.Nil {
		return lockAgent(ctx, tx, h.Agent)
	}
	_, err := tx.Exec(ctx, `SELECT 1 FROM objects WHERE id = $1 FOR UPDATE`, h.Object)
	return err
}

// confirmedPlace is the channel of an agent its owner proved by the code the core sent there; nil – not
// proved. The right alone is kept here: which channel is written to is said by the package.
func confirmedPlace(ctx context.Context, q Querier, h Holder, channel string) (*driver.Target, error) {
	t := driver.Target{Channel: channel}
	agent, object := h.of()
	err := q.QueryRow(ctx, `SELECT system FROM connection_places
		WHERE `+ofHolder+` AND channel = $3 AND confirmed_at IS NOT NULL
		ORDER BY confirmed_at DESC LIMIT 1`, agent, object, channel).Scan(&t.System)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// The code of a channel: how long it waits and how many wrong answers it takes.
const (
	PlaceCodeTTL      = 10 * time.Minute
	placeCodeAttempts = 5
	// placeCodesMax is how many codes an agent has on their way at once: the core writes to channels
	// nobody has proved yet, so it does not do it often.
	placeCodesMax = 5
)

var (
	// ErrBadCode means the code is not the one sent to the channel.
	ErrBadCode = errors.New("the code is not the one sent to the channel")
	// ErrCodeGone means no code waits for the channel: none was sent, it expired, or wrong ones came.
	ErrCodeGone = errors.New("no code waits for this channel: ask for a new one")
	// ErrTooManyCodes means several codes of the agent wait already.
	ErrTooManyCodes = errors.New("several codes wait already: enter them or try in 10 minutes")
	// ErrPlaceFailed means the message with the code did not get to the channel.
	ErrPlaceFailed = errors.New("the code was not delivered to the channel")
)

// DirectPlace is the channel of the direct messages of the bot with a person, by their login; ErrPlaceFailed when
// the chat has no such person or cannot open them.
func (e *Engine) DirectPlace(ctx context.Context, login string) (string, error) {
	p, _ := e.people()
	if p == nil || login == "" {
		return "", fmt.Errorf("%w: this chat has no direct messages", ErrPlaceFailed)
	}
	who, err := p.ByLogin(ctx, login)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrPlaceFailed, err)
	}
	ch, err := p.Direct(ctx, who.ID, nil)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrPlaceFailed, err)
	}
	return ch, e.rememberPlace(ctx, p, ch, who.ID)
}

// finder is the chat of the installation when it finds channels by a link or a name; nil without one.
func (e *Engine) finder() driver.PlaceFinder {
	c, err := e.channelFor(&driver.Message{})
	if err != nil {
		return nil
	}
	f, _ := c.(driver.PlaceFinder)
	return f
}

// FindPlace is the channel a person means by a link, a name or an id; login is the one of who is signed in, "" for
// a token: it finds public channels only. A chat that finds nothing takes the reference for an id.
func (e *Engine) FindPlace(ctx context.Context, ref, login string) (driver.Place, error) {
	f := e.finder()
	if f == nil {
		return driver.Place{ID: ref}, nil
	}
	p, err := f.Find(ctx, ref, login)
	if err != nil && !errors.Is(err, driver.ErrPlaceNotFound) && !errors.Is(err, driver.ErrPlaceAmbiguous) {
		return p, fmt.Errorf("%w: %w", ErrPlaceFailed, err)
	}
	return p, err
}

// ChatBot is the login of the bot people add to a channel; "" when the chat does not say.
func (e *Engine) ChatBot(ctx context.Context) string {
	if f := e.finder(); f != nil {
		if name, err := f.Bot(ctx); err == nil {
			return name
		}
	}
	return ""
}

// PlaceTitle is the name of a channel the caller has a right to; "" when the chat does not say.
func (e *Engine) PlaceTitle(ctx context.Context, channel string) string {
	if p, _ := e.people(); p != nil && channel != "" {
		var person string
		_ = e.pool.QueryRow(ctx, `SELECT person FROM messenger_places WHERE org_id = charter_org() AND server = $1 AND channel = $2 AND person IS NOT NULL`,
			p.Server(), channel).Scan(&person)
		if person != "" {
			// another bot may write to them now, and it cannot read the address
			if who, err := p.Person(ctx, person); err == nil {
				return "@" + who.Login
			}
		}
	}
	f := e.finder()
	if f == nil || channel == "" {
		return ""
	}
	title, err := f.Title(ctx, channel)
	if err != nil {
		e.log.Warn("the name of a channel is not known", "err", err)
		return ""
	}
	return title
}

// HasPlace is the channel the holder may write to already when channel is asked for, "" – none. For direct, the direct
// messages of the bot with who asks as the chat gives them now, it gives the right when the same account has proved the
// direct messages of this very person before, with whatever bot: they are of a person and not of a login, so one code
// is enough for all their agents. The channel is then the one that was proved, as packages name it. A login that went
// to somebody else is another person, and they ask for a code again.
func (e *Engine) HasPlace(ctx context.Context, h Holder, channel string, direct bool, who audit.Actor) (string, error) {
	if t, err := confirmedPlace(ctx, e.pool, h, channel); err != nil {
		return "", err
	} else if t != nil {
		return channel, nil
	}
	if !direct || who.Account == uuid.Nil {
		return "", nil
	}
	p, system := e.people()
	if p == nil {
		return "", nil
	}
	person, err := e.personAt(ctx, p, channel, nil)
	if err != nil && !errors.Is(err, errUnread) {
		return "", err
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := h.lock(ctx, tx); err != nil {
		return "", err
	}
	agent, object := h.of()
	var proved string
	var own bool
	err = tx.QueryRow(ctx, `
		SELECT p.channel, p.agent IS NOT DISTINCT FROM $1::text AND p.object_id IS NOT DISTINCT FROM $2::uuid FROM connection_places p
		LEFT JOIN messenger_places m ON m.org_id = p.org_id AND m.server = $5 AND m.channel = p.channel
		WHERE p.org_id = charter_org() AND p.system = $3 AND p.confirmed_by = $4 AND p.confirmed_at IS NOT NULL
			AND (p.channel = $6 OR m.person = nullif($7, ''))
		ORDER BY 2 DESC, p.confirmed_at DESC LIMIT 1`, agent, object, system, who.Account, p.Server(), channel, person).Scan(&proved, &own)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil || own {
		return proved, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO connection_places (agent, object_id, system, channel, confirmed_by, confirmed_at) VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT ON CONSTRAINT connection_places_key DO UPDATE SET code_hash = NULL, expires_at = NULL, attempts = 0,
			confirmed_by = excluded.confirmed_by, confirmed_at = excluded.confirmed_at`,
		agent, object, system, proved, who.Account); err != nil {
		return "", err
	}
	if err := audit.Write(ctx, tx, who.Entry(audit.ChannelConfirm, h.String(),
		map[string]any{"system": system, "channel": proved, "by": "direct_proved"})); err != nil {
		return "", err
	}
	return proved, tx.Commit(ctx)
}

// PlaceWaits says whether a code sent to the channel still waits for an answer.
func (e *Engine) PlaceWaits(ctx context.Context, h Holder, channel string) (bool, error) {
	agent, object := h.of()
	var waits bool
	err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM connection_places
		WHERE `+ofHolder+` AND channel = $3 AND code_hash IS NOT NULL AND expires_at > now() AND attempts < $4)`,
		agent, object, channel, placeCodeAttempts).Scan(&waits)
	return waits, err
}

// SendPlaceCode sends a code to a channel as the common bot of the installation: whoever reads it back
// sees the channel. The answer never says whether the channel exists for others.
func (e *Engine) SendPlaceCode(ctx context.Context, h Holder, channel string) error {
	m := driver.Message{Agent: h.Agent, Target: driver.Target{Channel: channel}}
	c, err := e.channelFor(&m)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPlaceFailed, err)
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return err
	}
	code := fmt.Sprintf("%06d", n)
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := h.lock(ctx, tx); err != nil {
		return err
	}
	agent, object := h.of()
	var waiting int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM connection_places WHERE `+ofHolder+` AND expires_at > now()
		AND NOT (system = $3 AND channel = $4)`, agent, object, m.Target.System, channel).Scan(&waiting); err != nil {
		return err
	}
	if waiting >= placeCodesMax {
		return ErrTooManyCodes
	}
	// a channel proved before stays proved while a new code waits
	tag, err := tx.Exec(ctx, `
		INSERT INTO connection_places (agent, object_id, system, channel, code_hash, expires_at) VALUES ($1, $2, $3, $4, $5, now() + $6::interval)
		ON CONFLICT ON CONSTRAINT connection_places_key DO UPDATE SET code_hash = excluded.code_hash, expires_at = excluded.expires_at, attempts = 0
		WHERE connection_places.expires_at IS NULL OR connection_places.expires_at < now() + $6::interval - interval '30 seconds'`,
		agent, object, m.Target.System, channel, codeHash(h, channel, code), PlaceCodeTTL.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrTooManyCodes // one went out less than 30 seconds ago
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	whose := "the agent " + h.Agent
	if h.Object != uuid.Nil {
		whose = "an agent that is being made"
	}
	m.Text = fmt.Sprintf("Charter: code %s lets %s write to this channel. It works for 10 minutes. If you did not ask for it, do nothing.", code, whose)
	if err := e.address(ctx, c, &m); err != nil {
		return fmt.Errorf("%w: %w", ErrPlaceFailed, err)
	}
	if _, err := c.Post(ctx, m); err != nil {
		return fmt.Errorf("%w: %w", ErrPlaceFailed, err)
	}
	return nil
}

// ConfirmPlace takes the code back: the agent may write to the channel from now on.
func (e *Engine) ConfirmPlace(ctx context.Context, h Holder, channel, code string, by audit.Actor) error {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	agent, object := h.of()
	var system string
	var hash []byte
	err = tx.QueryRow(ctx, `SELECT system, code_hash FROM connection_places
		WHERE `+ofHolder+` AND channel = $3 AND code_hash IS NOT NULL AND expires_at > now() AND attempts < $4
		ORDER BY expires_at DESC LIMIT 1 FOR UPDATE`, agent, object, channel, placeCodeAttempts).Scan(&system, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCodeGone
	}
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(hash, codeHash(h, channel, strings.TrimSpace(code))) != 1 {
		if _, err := tx.Exec(ctx, `UPDATE connection_places SET attempts = attempts + 1
			WHERE `+ofHolder+` AND system = $3 AND channel = $4`, agent, object, system, channel); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return ErrBadCode
	}
	var account *uuid.UUID
	if by.Account != uuid.Nil {
		account = &by.Account
	}
	if _, err := tx.Exec(ctx, `UPDATE connection_places SET code_hash = NULL, expires_at = NULL, attempts = 0, confirmed_by = $5, confirmed_at = now()
		WHERE `+ofHolder+` AND system = $3 AND channel = $4`, agent, object, system, channel, account); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.ChannelConfirm, h.String(), map[string]any{"system": system, "channel": channel})); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if by.Account != uuid.Nil {
		e.linkByCode(ctx, channel, by)
	}
	return nil
}

func codeHash(h Holder, channel, code string) []byte {
	sum := sha256.Sum256([]byte(h.String() + "\x00" + channel + "\x00" + code))
	return sum[:]
}
