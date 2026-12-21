package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

// A key of an object and a delivery are per connection (spec 017): an event with a key finds or makes
// the object of its agent and connection, and two connections of one agent that get the same event
// run it twice. Three steps, each safe to run again, as in 00053:
//
//  1. a transaction: deliveries.connection, filled from the run of the delivery;
//  2. the new unique indexes, concurrently;
//  3. a transaction: the old keys swapped for the new indexes.
//
// Down refuses while a key of an object or a delivery is in two connections of an agent.

var objectKeyConnection = goose.NewGoMigration(57,
	&goose.GoFunc{RunDB: objectKeyConnectionUp},
	&goose.GoFunc{RunDB: objectKeyConnectionDown})

const (
	objectsKey    = "objects_agent_connection_key_org"
	deliveriesKey = "deliveries_agent_connection_source_delivery_org"
)

func objectKeyConnectionUp(ctx context.Context, db *sql.DB) error {
	if err := inTx(ctx, db,
		`SET LOCAL charter.mode = 'system'`,
		`ALTER TABLE deliveries ADD COLUMN IF NOT EXISTS connection text NOT NULL DEFAULT ''`,
		`UPDATE deliveries d SET connection = r.connection FROM runs r WHERE r.id = d.run_id AND d.connection = ''`,
	); err != nil {
		return err
	}
	if err := concurrently(ctx, db, objectsKey,
		`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS `+objectsKey+` ON objects (agent, connection, key, org_id)`); err != nil {
		return err
	}
	if err := concurrently(ctx, db, deliveriesKey,
		`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS `+deliveriesKey+` ON deliveries (agent, connection, source, delivery_id, org_id)`); err != nil {
		return err
	}
	// the old constraints take their indexes with them (00053 renamed each index to its constraint)
	return inTx(ctx, db,
		`ALTER TABLE objects DROP CONSTRAINT IF EXISTS objects_agent_key_key`,
		`DO $$ BEGIN
			IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = '`+objectsKey+`') THEN
				ALTER TABLE objects ADD CONSTRAINT `+objectsKey+` UNIQUE USING INDEX `+objectsKey+`;
			END IF;
		END $$`,
		`DO $$ BEGIN
			IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = '`+deliveriesKey+`') THEN
				ALTER TABLE deliveries DROP CONSTRAINT IF EXISTS deliveries_pkey;
				ALTER TABLE deliveries ADD CONSTRAINT deliveries_pkey PRIMARY KEY USING INDEX `+deliveriesKey+`;
			END IF;
		END $$`,
	)
}

func objectKeyConnectionDown(ctx context.Context, db *sql.DB) error {
	for _, q := range []struct{ what, query string }{
		{"a key of an object", `SELECT count(*) FROM (SELECT 1 FROM objects GROUP BY agent, key, org_id HAVING count(*) > 1) x`},
		{"a delivery", `SELECT count(*) FROM (SELECT 1 FROM deliveries GROUP BY agent, source, delivery_id, org_id HAVING count(*) > 1) x`},
	} {
		var n int
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SET LOCAL charter.mode = 'system'`); err != nil {
			_ = tx.Rollback()
			return err
		}
		err = tx.QueryRowContext(ctx, q.query).Scan(&n)
		_ = tx.Rollback()
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%d times %s is in two connections of an agent: down to before 00057 would merge them", n, q.what)
		}
	}
	return inTx(ctx, db,
		`ALTER TABLE objects DROP CONSTRAINT IF EXISTS `+objectsKey,
		`ALTER TABLE objects ADD CONSTRAINT objects_agent_key_key UNIQUE (agent, key, org_id)`,
		`ALTER TABLE deliveries DROP CONSTRAINT IF EXISTS deliveries_pkey`,
		`ALTER TABLE deliveries ADD CONSTRAINT deliveries_pkey PRIMARY KEY (agent, source, delivery_id, org_id)`,
		`ALTER TABLE deliveries DROP COLUMN IF EXISTS connection`,
	)
}
