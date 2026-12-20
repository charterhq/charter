package registry

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
)

// Settings of an agent in this installation (spec 012, FR-040): an alias for people and the colour of
// its cube. They are not the package's: a new version and a transfer keep them.

var (
	// ErrAliasTaken means another agent has this alias in any case.
	ErrAliasTaken = errors.New("another agent has this alias")
	// ErrInvalidAlias means the alias is not 1–40 characters or has control characters.
	ErrInvalidAlias = errors.New("an alias is 1 to 40 characters without control characters")
	// ErrInvalidColor means the colour is not a slug of the palette of the UI.
	ErrInvalidColor = errors.New("a colour is a slug: a lowercase letter, then letters, digits or dashes, up to 32")
)

var colorSlug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Optional is a field a change names (Set) or leaves alone.
type Optional struct {
	Set   bool
	Value string
}

// Settings changes the alias and the colour of agent name the scope sees; a field not set stays, an
// empty one clears. Under the lock of the row of the agent, with the audit agent.settings in the same
// transaction: {alias: {from, to}, color: {from, to}} of what changed.
func (s *Store) Settings(ctx context.Context, scope access.Scope, name string, alias, color Optional, by audit.Actor) error {
	if alias.Set {
		alias.Value = strings.TrimSpace(alias.Value)
		if n := utf8.RuneCountInString(alias.Value); n > 40 || strings.ContainsFunc(alias.Value, unicode.IsControl) {
			return ErrInvalidAlias
		}
	}
	if color.Set && color.Value != "" && !colorSlug.MatchString(color.Value) {
		return ErrInvalidColor
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	platform, owners := scopeArgs(scope)
	var oldAlias, oldColor string
	err = tx.QueryRow(ctx, `SELECT a.alias, a.color FROM agents a WHERE a.name = $3 AND `+seen+` FOR UPDATE`, platform, owners, name).
		Scan(&oldAlias, &oldColor)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	newAlias, newColor := oldAlias, oldColor
	if alias.Set {
		newAlias = alias.Value
	}
	if color.Set {
		newColor = color.Value
	}
	change := map[string]any{}
	if newAlias != oldAlias {
		change["alias"] = map[string]string{"from": oldAlias, "to": newAlias}
	}
	if newColor != oldColor {
		change["color"] = map[string]string{"from": oldColor, "to": newColor}
	}
	if len(change) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE agents SET alias = $2, color = $3 WHERE name = $1`, name, newAlias, newColor); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "agents_alias_idx" {
			return ErrAliasTaken
		}
		return err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.AgentSettings, name, change)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
