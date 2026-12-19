package journal

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// neighborCount is how many runs on each side the neighbors show.
const neighborCount = 5

// Neighbors are the runs just before and just after a run that share its conversation or, without
// one, its object; both lists go nearest first.
type Neighbors struct {
	By     *NeighborKey `json:"by"`
	Before []Run        `json:"before"`
	After  []Run        `json:"after"`
}

// NeighborKey is what the neighbors share: a conversation by its id or an object by its key.
type NeighborKey struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

// Neighbors reads the neighbors of run id. A run of neither an object nor a conversation has none.
func (j *Reader) neighbors(ctx context.Context, id string) (Neighbors, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Neighbors{}, ErrNotFound
	}
	n := Neighbors{Before: []Run{}, After: []Run{}}
	err := j.read(ctx, func(tx pgx.Tx) error {
		var agent, connection, objectKey string
		var conversation *string
		var at any
		err := tx.QueryRow(ctx, `SELECT agent, connection, object_key, envelope -> 'conversation' ->> 'id', received_at
			FROM runs WHERE id = $1::uuid`, id).Scan(&agent, &connection, &objectKey, &conversation, &at)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		q := &query{args: []any{id}}
		same := "r.agent = " + q.arg(agent)
		switch {
		case conversation != nil && *conversation != "":
			same += " AND r.connection = " + q.arg(connection) + " AND r.envelope -> 'conversation' ->> 'id' = " + q.arg(*conversation)
			n.By = &NeighborKey{Kind: "conversation", Key: *conversation}
			if objectKey != "" { // the runs of a conversation share its object: the index of objects narrows them
				same += " AND r.object_key = " + q.arg(objectKey)
			}
		case objectKey != "":
			same += " AND r.object_key = " + q.arg(objectKey)
			n.By = &NeighborKey{Kind: "object", Key: objectKey}
		default:
			return nil
		}
		stuck, err := j.stuck(ctx, tx)
		if err != nil {
			return err
		}
		cols := runColumns(q, stuck)
		t, lim := q.arg(at), q.arg(neighborCount)
		for _, side := range []struct {
			cmp, order string
			out        *[]Run
		}{{"<", "DESC", &n.Before}, {">", "ASC", &n.After}} {
			rows, err := tx.Query(ctx, `SELECT `+cols+` FROM runs r WHERE `+same+` AND r.id <> $1::uuid
				AND (r.received_at, r.id) `+side.cmp+` (`+t+`, $1::uuid)
				ORDER BY r.received_at `+side.order+`, r.id `+side.order+` LIMIT `+lim+`::int`, q.args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				r, err := scanRun(rows)
				if err != nil {
					rows.Close()
					return err
				}
				*side.out = append(*side.out, r)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}
