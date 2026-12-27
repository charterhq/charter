-- The runs of support-desk: a day of finished ones, one that works now and one that waits for a person.
-- They are copies of runs of ticket-router under another agent and with other steps.
\set ON_ERROR_STOP on
SET charter.org_id = '00000000-0000-0000-0000-000000000001';
UPDATE agents SET color = 'sky' WHERE name = 'support-desk';

CREATE TEMP TABLE pick AS
SELECT r.id AS old, gen_random_uuid() AS id, row_number() OVER (ORDER BY r.received_at DESC) AS n
FROM runs r WHERE r.agent = 'ticket-router' AND r.state = 'done' AND r.status = 'ok' ORDER BY r.received_at DESC LIMIT 66;

CREATE TEMP TABLE fresh AS
SELECT r.* FROM runs r JOIN pick p ON p.old = r.id;
UPDATE fresh f SET id = p.id, agent = 'support-desk', connection = 'support', object_key = '', idempotency_key = '',
  agent_version_id = (SELECT id FROM agent_versions WHERE agent = 'support-desk' ORDER BY applied_at DESC LIMIT 1),
  scenario = CASE WHEN p.n = 3 THEN 'digest' WHEN p.n = 2 OR p.n % 4 = 0 THEN 'reply' ELSE 'triage' END,
  trigger_type = CASE WHEN p.n = 3 THEN 'schedule' ELSE 'event' END,
  received_at = now() - make_interval(mins => (CASE WHEN p.n = 3 THEN 190 ELSE p.n * 20 END)::int),
  started_at = now() - make_interval(mins => (CASE WHEN p.n = 3 THEN 190 ELSE p.n * 20 END)::int),
  finished_at = now() - make_interval(mins => (CASE WHEN p.n = 3 THEN 190 ELSE p.n * 20 END)::int) + interval '14 seconds'
FROM pick p WHERE p.old = f.id;
UPDATE fresh SET state = 'model', status = '', finished_at = NULL, received_at = now() - interval '6 seconds', started_at = now() - interval '6 seconds'
WHERE id = (SELECT id FROM pick WHERE n = 1);
UPDATE fresh SET state = 'approving', status = '', finished_at = NULL, received_at = now() - interval '4 minutes', started_at = now() - interval '4 minutes'
WHERE id = (SELECT id FROM pick WHERE n = 2);
-- a run that has not moved for long counts as hung: take the picture within a few minutes
UPDATE fresh SET state_changed_at = now() WHERE state <> 'done';
DELETE FROM runs WHERE agent = 'support-desk';
INSERT INTO runs SELECT * FROM fresh;

INSERT INTO run_steps (run_id, state, attempt, started_at, finished_at, kind, name, model, status)
SELECT p.id, 'model', 1, now() - interval '3 seconds', now() - interval '2 seconds', s.kind, s.name, s.model, 'ok'
FROM pick p JOIN (VALUES
  (1, 1, 'model_call', '', 'fast'), (1, 2, 'tool_call', 'tickets.get_ticket', NULL), (1, 3, 'model_call', '', 'fast'), (1, 4, 'tool_call', 'kb.search', NULL),
  (2, 1, 'model_call', '', 'fast'), (2, 2, 'tool_call', 'kb.search', NULL), (2, 3, 'tool_call', 'crm.get_customer', NULL)) s(n, ord, kind, name, model) ON s.n = p.n
ORDER BY s.n, s.ord;

WITH d AS (
  INSERT INTO drafts (id, run_id, action, fingerprint, initiator)
  SELECT gen_random_uuid(), id, '{"function": "tickets.reply", "params": {"ticket": "T-1042", "body": "Your invoice is corrected."}}', 'fp-' || id, 'demo'
  FROM pick WHERE n = 2 RETURNING id, run_id)
INSERT INTO waits (id, run_id, kind, draft_id, deadline, on_timeout, state)
SELECT gen_random_uuid(), run_id, 'approval', id, now() + interval '4 hours', 'cancel', 'open' FROM d;
