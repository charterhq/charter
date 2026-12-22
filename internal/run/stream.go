package run

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// stream is a log of events people follow: of an object, or of a talk, which is about none.
type stream struct {
	id   uuid.UUID
	talk bool
}

func objectStream(id uuid.UUID) stream { return stream{id: id} }

// streamOf is where people follow a run: the object it is about, else its talk. A message from a
// channel and a run without an object have none.
func streamOf(env Envelope) (stream, bool) {
	id, talk := env.Object.ID, false
	if id == "" && env.Talk && env.Conversation != nil {
		id, talk = env.Conversation.ID, true
	}
	u, err := uuid.Parse(id)
	return stream{id: u, talk: talk}, err == nil
}

// tables are the table of what the stream is of, the log and its key.
func (s stream) tables() (of, log, key string) {
	if s.talk {
		return "conversations", "conversation_events", "conversation_id"
	}
	return "objects", "object_events", "object_id"
}

// append writes an event in tx: the number is issued under the lock of the row of the object or the
// talk, so its events are numbered without gaps in commit order. Streams wake on commit.
func (s stream) append(ctx context.Context, tx pgx.Tx, typ string, data any) (int64, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	of, log, key := s.tables()
	var seq int64
	if err := tx.QueryRow(ctx, `UPDATE `+of+` SET last_seq = last_seq + 1, updated_at = now() WHERE id = $1 RETURNING last_seq`,
		s.id).Scan(&seq); err != nil {
		return 0, fmt.Errorf("event %s: %w", typ, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+log+` (`+key+`, seq, type, data) VALUES ($1, $2, $3, $4)`, s.id, seq, typ, b); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, NotifyChannel, fmt.Sprintf("%s:%d", s.id, seq)); err != nil {
		return 0, err
	}
	return seq, nil
}
