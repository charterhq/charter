-- Part 2 of the demo data (after journalgen filled the runs): a believable picture.
-- psql variables: surface (the surface of a grant of the support connection).
\set ON_ERROR_STOP on

-- every run takes the scenario and the connection of the package
UPDATE runs SET scenario = 'classify', connection = 'support';

-- no stuck runs: what is not finished is done and ok
UPDATE runs SET state = 'done', status = 'ok', started_at = coalesce(started_at, received_at),
  finished_at = coalesce(started_at, received_at) + make_interval(secs => 4 + abs(hashtext(id::text)) % 210 / 10.0)
WHERE state <> 'done';

-- versions: not all at 1.0.0
UPDATE agent_versions SET version = v.version
FROM (VALUES ('alert-triage', '1.4.0'), ('ticket-router', '2.1.0'), ('refund-review', '1.1.0'), ('release-notes', '1.2.0'),
             ('access-requests', '1.0.3'), ('invoice-match', '1.3.1'), ('onboarding-guide', '0.9.0'), ('incident-digest', '1.0.2')) v(agent, version)
WHERE agent_versions.agent = v.agent;

-- grants: live for the agents whose package declares the connection active, shadow for the rest
INSERT INTO connection_live (agent, connection, version_id, mode, reply_redirect, surface, approved_by, approved_at)
SELECT v.agent, 'support', v.id, CASE WHEN v.package->'connections'->'support'->>'status' = 'active' THEN 'live' ELSE 'shadow' END,
       true, :'surface'::jsonb, (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform'), now() - interval '10 days'
FROM agent_versions v;

-- two decisions wait for a person: a refund and a role grant
WITH r AS (
  UPDATE runs SET state = 'approving', status = '', finished_at = NULL, received_at = now() - interval '12 minutes', started_at = now() - interval '12 minutes'
  WHERE id IN (SELECT DISTINCT ON (agent) id FROM runs WHERE agent IN ('refund-review', 'access-requests') ORDER BY agent, received_at DESC)
  RETURNING id, agent),
d AS (
  INSERT INTO drafts (id, run_id, action, fingerprint, initiator)
  SELECT gen_random_uuid(), r.id,
         CASE r.agent WHEN 'refund-review' THEN '{"function": "payments.refund", "params": {"order": "5512", "amount": "42.00"}}'
                      ELSE '{"function": "iam.grant_role", "params": {"user": "m.lee", "role": "billing-reader"}}' END::jsonb,
         'fp-' || r.id, 'demo'
  FROM r RETURNING id, run_id)
INSERT INTO waits (id, run_id, kind, draft_id, deadline, on_timeout, state)
SELECT gen_random_uuid(), d.run_id, 'approval', d.id, now() + interval '1 day', 'cancel', 'open' FROM d;

-- one agent rests on purpose
INSERT INTO switches (agent, state, reason, changed_by)
VALUES ('incident-digest', 'paused_owner', 'Holiday change freeze until January 5', 'ops');

-- steps read like a real run: tools of a tracker and a knowledge base, the model by its class
UPDATE run_steps SET name = CASE name WHEN 'tool.f0' THEN 'tickets.read' WHEN 'tool.f1' THEN 'kb.search' WHEN 'tool.f2' THEN 'tickets.history'
                                      WHEN 'tool.f4' THEN 'crm.customer' WHEN 'tool.f5' THEN 'tracker.comment' ELSE name END
WHERE kind = 'tool_call';
UPDATE run_steps SET model = 'fast' WHERE kind = 'model_call';

-- the last finished run of every agent is ok: an agent whose last run failed shows as broken
UPDATE runs SET status = 'ok', error = ''
WHERE id IN (SELECT DISTINCT ON (agent) id FROM runs WHERE state = 'done' ORDER BY agent, received_at DESC)
  AND status <> 'ok';

-- steps follow one another along their run: the stages share its time, the calls share the time of the
-- model stage
CREATE FUNCTION pg_temp.lay(calls boolean) RETURNS void LANGUAGE sql AS $$
  WITH box AS (
    SELECT s.run_id, s.seq, coalesce(p.started_at, r.started_at) AS from_at,
           coalesce(p.finished_at, r.finished_at) - coalesce(p.started_at, r.started_at) AS total,
           CASE WHEN s.kind = 'model_call' THEN 6 WHEN s.kind <> 'stage' THEN 1 + abs(hashtext(s.name)) % 5
                ELSE CASE s.state WHEN 'model' THEN 80 WHEN 'preparing' THEN 5 WHEN 'checking' THEN 9 WHEN 'responding' THEN 3 ELSE 1 END END AS w
    FROM run_steps s JOIN runs r ON r.id = s.run_id LEFT JOIN run_steps p ON p.run_id = s.run_id AND p.seq = s.parent_seq
    WHERE r.state = 'done' AND (s.parent_seq IS NOT NULL) = calls),
  laid AS (
    SELECT *, sum(w) OVER (PARTITION BY run_id ORDER BY seq) AS upto, sum(w) OVER (PARTITION BY run_id) AS whole FROM box)
  UPDATE run_steps s SET started_at = l.from_at + l.total * ((l.upto - l.w)::float8 / l.whole),
                         finished_at = l.from_at + l.total * (l.upto::float8 / l.whole)
  FROM laid l WHERE s.run_id = l.run_id AND s.seq = l.seq
$$;
SELECT pg_temp.lay(false);
SELECT pg_temp.lay(true);
