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
// its cube, and who sees it (spec 036). They are not the package's: a new version and a transfer keep them.

var (
	// ErrAliasTaken means another agent has this alias in any case.
	ErrAliasTaken = errors.New("another agent has this alias")
	// ErrInvalidAlias means the alias is not 1–40 characters or has control characters.
	ErrInvalidAlias = errors.New("an alias is 1 to 40 characters without control characters")
	// ErrInvalidColor means the colour is not a slug of the palette of the UI.
	ErrInvalidColor = errors.New("a colour is a slug: a lowercase letter, then letters, digits or dashes, up to 32")
	// ErrInvalidVisibleTo means a word other than owner, org and installation.
	ErrInvalidVisibleTo = errors.New(`visible_to is "owner", "org" or "installation"`)
	// ErrShareOperator means the caller may not share an agent with the installation or take it back.
	ErrShareOperator = errors.New("for the platform team")
)

// shared is the visibility of an agent of every organization.
const shared = "installation"

var colorSlug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Optional is a field a change names (Set) or leaves alone.
type Optional struct {
	Set   bool
	Value string
}

// Change is what Settings changes.
type Change struct {
	Alias, Color Optional
	// VisibleTo is who besides the owner and the administrators sees the agent: owner (nobody), org, installation.
	VisibleTo Optional
}

// Settings changes the alias, the colour and the visibility of agent name the scope sees; a field not set stays, an
// empty alias or colour clears. Sharing with the installation and taking it back is the operator's. Under the lock of the row of the agent, with the audit agent.settings in the same
// transaction: {alias: {from, to}, color: {from, to}} of what changed; the visibility is agent.visible_to.
func (s *Store) Settings(ctx context.Context, scope access.Scope, name string, c Change, by audit.Actor) error {
	alias, color := c.Alias, c.Color
	if alias.Set {
		alias.Value = strings.TrimSpace(alias.Value)
		if n := utf8.RuneCountInString(alias.Value); n > 40 || strings.ContainsFunc(alias.Value, unicode.IsControl) {
			return ErrInvalidAlias
		}
	}
	if color.Set && color.Value != "" && !colorSlug.MatchString(color.Value) {
		return ErrInvalidColor
	}
	if v := c.VisibleTo; v.Set && v.Value != "owner" && v.Value != "org" && v.Value != shared {
		return ErrInvalidVisibleTo
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if c.VisibleTo.Value == shared && scope.Operator() {
		// the lock of the name goes before the lock of the row, as in a publication
		if err := nameFree(ctx, tx, name, true); err != nil {
			return err
		}
	}
	platform, owners := scopeArgs(scope)
	var oldAlias, oldColor, oldSeen string
	err = tx.QueryRow(ctx, `SELECT a.alias, a.color, a.visible_to FROM agents a WHERE a.name = $3 AND `+seen+` FOR UPDATE`, platform, owners, name).
		Scan(&oldAlias, &oldColor, &oldSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	newAlias, newColor, newSeen := oldAlias, oldColor, oldSeen
	if alias.Set {
		newAlias = alias.Value
	}
	if color.Set {
		newColor = color.Value
	}
	if c.VisibleTo.Set {
		newSeen = c.VisibleTo.Value
	}
	if newSeen != oldSeen && (newSeen == shared || oldSeen == shared) && !scope.Operator() {
		return ErrShareOperator
	}
	change := map[string]any{}
	if newAlias != oldAlias {
		change["alias"] = map[string]string{"from": oldAlias, "to": newAlias}
	}
	if newColor != oldColor {
		change["color"] = map[string]string{"from": oldColor, "to": newColor}
	}
	if len(change) == 0 && newSeen == oldSeen {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE agents SET alias = $2, color = $3, visible_to = $4 WHERE name = $1 AND org_id = charter_org()`, name, newAlias, newColor, newSeen); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "agents_alias_idx" {
			return ErrAliasTaken
		}
		if errors.As(err, &pg) && pg.ConstraintName == "agents_visible_to_check" {
			return ErrShareDefault
		}
		return err
	}
	if len(change) > 0 {
		if err := audit.Write(ctx, tx, by.Entry(audit.AgentSettings, name, change)); err != nil {
			return err
		}
	}
	if newSeen != oldSeen {
		if err := audit.Write(ctx, tx, by.Entry(audit.AgentVisibleTo, name, map[string]any{"visible_to": newSeen, "from": oldSeen})); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
