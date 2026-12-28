package run

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/outage"
)

// maxMessages is how many messages one answer posts: the main one, 48 parts of its thread and a last
// message that says how many parts did not go out.
const maxMessages = 50

// postedMessage is a message of the answer a channel took in an earlier attempt (run_messages).
type postedMessage struct {
	system, id string
}

// deliver posts the answer: the main message first, then each part of the thread under it, in order.
// Each message the channel took is written to run_messages right after the post, so a repeated attempt
// posts only what did not go out, under the same main message, through the same channel driver. The
// journal gets a delivery step named after the channel driver and a message step for each post.
func (e *Engine) deliver(ctx context.Context, r runRow, w *stepWriter, m driver.Message, parts []string) error {
	msgs := e.messages(w, m, parts)
	posted, err := e.postedMessages(ctx, r)
	if err != nil {
		return err
	}
	if p, ok := posted[0]; ok {
		m.Target.System = p.system // the thread stays with the driver that took the main message
	}
	c, err := e.channelFor(&m)
	if err == nil {
		err = e.address(ctx, c, &m)
	}
	if err != nil {
		w.start(ctx, kindDelivery, "delivery", m.Target.System, time.Time{}, "")
		w.end(ctx, kindDelivery, "delivery", m.Target.System, stepFailed, err.Error(), time.Time{}, "")
		return err
	}
	sys := m.Target.System
	w.start(ctx, kindDelivery, "delivery", sys, time.Time{}, "")
	root := m.Target.Thread
	if p, ok := posted[0]; ok && root == "" {
		root = p.id
	}
	for i, msg := range msgs {
		if _, ok := posted[i]; ok {
			continue // went out in an earlier attempt
		}
		if driver.HandingOver(ctx) {
			w.end(ctx, kindDelivery, "delivery", sys, stepInterrupted, driver.ErrHandover.Error(), time.Time{}, "")
			return driver.ErrHandover // the other core posts the rest under the same message
		}
		if err := own(ctx, e.pool, r); err != nil {
			return err
		}
		msg.Target = m.Target
		if i > 0 {
			msg.Data = nil
			msg.Target.Thread = root
		}
		id, name := fmt.Sprintf("message-%d", i), messageName(i, len(msgs), len(parts))
		w.startUnder(ctx, "delivery", kindMessage, id, name, time.Time{}, answerText(msg.Text, msg.Data))
		// a message is posted and remembered whole: cut between the two, it would be posted twice
		pctx, sent := driver.Finish(ctx, handoverGrace)
		ref, err := c.Post(pctx, msg)
		if err == nil {
			err = e.rememberMessage(ctx, r, i, sys, ref.ID)
		}
		sent()
		if err != nil {
			w.end(ctx, kindMessage, id, name, stepFailed, err.Error(), time.Time{}, "")
			w.end(ctx, kindDelivery, "delivery", sys, stepFailed, err.Error(), time.Time{}, "")
			return err
		}
		out, _ := json.Marshal(map[string]string{"system": ref.System, "id": ref.ID})
		w.end(ctx, kindMessage, id, name, stepOK, "", time.Time{}, string(out))
		if i == 0 && root == "" {
			root = ref.ID
		}
	}
	w.end(ctx, kindDelivery, "delivery", sys, stepOK, "", time.Time{}, "")
	return nil
}

// messages are the messages of an answer: one without pieces, else the main one and the parts, cut
// to maxMessages with a last message that counts the rest.
func (e *Engine) messages(w *stepWriter, m driver.Message, parts []string) []driver.Message {
	if len(parts) <= 1 {
		return []driver.Message{m}
	}
	if len(parts) > maxMessages {
		rest := len(parts) - (maxMessages - 1)
		if w != nil {
			w.mu.Lock()
			w.threadCut = len(parts) - 1
			w.mu.Unlock()
		}
		parts = append(parts[:maxMessages-1:maxMessages-1], fmt.Sprintf("… and %d more – see the run journal", rest))
	}
	out := make([]driver.Message, len(parts))
	for i, p := range parts {
		out[i] = m
		out[i].Text = p
	}
	return out
}

// messageName is the name of the step of message i: main, thread-<i>, or more for the last one of a
// cut answer.
func messageName(i, n, pieces int) string {
	switch {
	case i == 0:
		return "main"
	case pieces > maxMessages && i == n-1:
		return "more"
	}
	return fmt.Sprintf("thread-%d", i)
}

// postedMessages reads what earlier attempts of the run posted.
func (e *Engine) postedMessages(ctx context.Context, r runRow) (map[int]postedMessage, error) {
	rows, err := e.pool.Query(ctx, `SELECT part, system, message_id FROM run_messages WHERE run_id = $1`, r.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]postedMessage{}
	for rows.Next() {
		var part int
		var p postedMessage
		if err := rows.Scan(&part, &p.system, &p.id); err != nil {
			return nil, err
		}
		out[part] = p
	}
	return out, rows.Err()
}

// rememberMessage writes that the channel took message part, on its own and even when the attempt was
// cut right after the post: a lost row is a message posted twice.
func (e *Engine) rememberMessage(ctx context.Context, r runRow, part int, system, id string) error {
	err := outage.Patiently(context.WithoutCancel(ctx), outage.Patience, stepWriteTimeout, func(ctx context.Context) error {
		_, err := e.pool.Exec(ctx, `
			INSERT INTO run_messages (run_id, part, system, message_id) VALUES ($1, $2, $3, $4)
			ON CONFLICT (run_id, part) DO NOTHING`, r.ID, part, system, id)
		return err
	})
	if err != nil {
		return fmt.Errorf("remember the posted message: %w", err)
	}
	return nil
}
