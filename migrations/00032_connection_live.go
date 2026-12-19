package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/pressly/goose/v3"

	"github.com/charterhq/charter/internal/run"
)

// A connection is live, or in shadow with its channel, by a grant of the platform: the version and
// the surface it was given on (run.SurfaceOf), the mode and whether a launch may send the answer
// elsewhere. The grants are sown from what runs now, so the installation works after it as before:
// a connection active now gets live, one in shadow with a shadow channel gets shadow, each with the
// surface of its current version and reply_redirect, granted by the service account. A connection in
// shadow without a channel gets none: until then only the journal and its owner see it.
var connectionLive = goose.NewGoMigration(32,
	&goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			CREATE TABLE connection_live (
			    agent          text NOT NULL REFERENCES agents (name),
			    connection     text NOT NULL,
			    version_id     uuid NOT NULL REFERENCES agent_versions (id),
			    mode           text NOT NULL CHECK (mode IN ('live', 'shadow')),
			    reply_redirect boolean NOT NULL DEFAULT false,
			    surface        jsonb NOT NULL,
			    approved_by    uuid NOT NULL REFERENCES accounts (id) ON DELETE RESTRICT,
			    approved_at    timestamptz NOT NULL DEFAULT now(),
			    PRIMARY KEY (agent, connection)
			)`); err != nil {
			return fmt.Errorf("create connection_live: %w", err)
		}
		return sowGrants(ctx, tx)
	}},
	&goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TABLE connection_live`)
		return err
	}})

func sowGrants(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT ON (agent) agent, id, package FROM agent_versions
		WHERE applied_at IS NOT NULL ORDER BY agent, applied_at DESC`)
	if err != nil {
		return fmt.Errorf("current versions: %w", err)
	}
	type grant struct {
		agent, connection, version, mode string
		surface                          []byte
	}
	var grants []grant
	for rows.Next() {
		var agent, id string
		var raw []byte
		if err := rows.Scan(&agent, &id, &raw); err != nil {
			_ = rows.Close()
			return err
		}
		var p run.Package
		if err := json.Unmarshal(raw, &p); err != nil {
			_ = rows.Close()
			return fmt.Errorf("package of %s: %w", agent, err)
		}
		for name, c := range p.Connections {
			mode := ""
			switch {
			case c.Status == run.ConnActive:
				mode = run.GrantLive
			case c.Status == run.ConnShadow && c.Channels["shadow"] != "":
				mode = run.GrantShadow
			default:
				continue
			}
			s, err := json.Marshal(run.SurfaceOf(p, name))
			if err != nil {
				_ = rows.Close()
				return err
			}
			grants = append(grants, grant{agent, name, id, mode, s})
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, g := range grants {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO connection_live (agent, connection, version_id, mode, reply_redirect, surface, approved_by)
			VALUES ($1, $2, $3, $4, true, $5,
			        (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform'))`,
			g.agent, g.connection, g.version, g.mode, g.surface); err != nil {
			return fmt.Errorf("grant of %s/%s: %w", g.agent, g.connection, err)
		}
	}
	return nil
}
