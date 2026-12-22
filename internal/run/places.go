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

// confirmedPlace is the channel of an agent its owner proved by the code the core sent there; nil – not
// proved. The right alone is kept here: which channel is written to is said by the package.
func confirmedPlace(ctx context.Context, q Querier, agent, channel string) (*driver.Target, error) {
	t := driver.Target{Channel: channel}
	err := q.QueryRow(ctx, `SELECT system FROM connection_places
		WHERE agent = $1 AND org_id = charter_org() AND channel = $2 AND confirmed_at IS NOT NULL
		ORDER BY confirmed_at DESC LIMIT 1`, agent, channel).Scan(&t.System)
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

// SendPlaceCode sends a code to a channel as the common bot of the installation: whoever reads it back
// sees the channel. The answer never says whether the channel exists for others.
func (e *Engine) SendPlaceCode(ctx context.Context, agent, channel string) error {
	m := driver.Message{Agent: agent, Target: driver.Target{Channel: channel}}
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
	if err := lockAgent(ctx, tx, agent); err != nil {
		return err
	}
	var waiting int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM connection_places WHERE agent = $1 AND org_id = charter_org() AND expires_at > now()
		AND NOT (system = $2 AND channel = $3)`, agent, m.Target.System, channel).Scan(&waiting); err != nil {
		return err
	}
	if waiting >= placeCodesMax {
		return ErrTooManyCodes
	}
	// a channel proved before stays proved while a new code waits
	tag, err := tx.Exec(ctx, `
		INSERT INTO connection_places (agent, system, channel, code_hash, expires_at) VALUES ($1, $2, $3, $4, now() + $5::interval)
		ON CONFLICT (org_id, agent, system, channel) DO UPDATE SET code_hash = excluded.code_hash, expires_at = excluded.expires_at, attempts = 0
		WHERE connection_places.expires_at IS NULL OR connection_places.expires_at < now() + $5::interval - interval '30 seconds'`,
		agent, m.Target.System, channel, codeHash(agent, channel, code), PlaceCodeTTL.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrTooManyCodes // one went out less than 30 seconds ago
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	m.Text = fmt.Sprintf("Charter: code %s lets the agent %s write to this channel. It works for 10 minutes. If you did not ask for it, do nothing.", code, agent)
	if _, err := c.Post(ctx, m); err != nil {
		return fmt.Errorf("%w: %w", ErrPlaceFailed, err)
	}
	return nil
}

// ConfirmPlace takes the code back: the agent may write to the channel from now on.
func (e *Engine) ConfirmPlace(ctx context.Context, agent, channel, code string, by audit.Actor) error {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var system string
	var hash []byte
	err = tx.QueryRow(ctx, `SELECT system, code_hash FROM connection_places
		WHERE agent = $1 AND org_id = charter_org() AND channel = $2 AND code_hash IS NOT NULL AND expires_at > now() AND attempts < $3
		ORDER BY expires_at DESC LIMIT 1 FOR UPDATE`, agent, channel, placeCodeAttempts).Scan(&system, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCodeGone
	}
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(hash, codeHash(agent, channel, strings.TrimSpace(code))) != 1 {
		if _, err := tx.Exec(ctx, `UPDATE connection_places SET attempts = attempts + 1
			WHERE agent = $1 AND org_id = charter_org() AND system = $2 AND channel = $3`, agent, system, channel); err != nil {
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
	if _, err := tx.Exec(ctx, `UPDATE connection_places SET code_hash = NULL, expires_at = NULL, attempts = 0, confirmed_by = $4, confirmed_at = now()
		WHERE agent = $1 AND org_id = charter_org() AND system = $2 AND channel = $3`, agent, system, channel, account); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.ChannelConfirm, agent, map[string]any{"system": system, "channel": channel})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func codeHash(agent, channel, code string) []byte {
	sum := sha256.Sum256([]byte(agent + "\x00" + channel + "\x00" + code))
	return sum[:]
}
