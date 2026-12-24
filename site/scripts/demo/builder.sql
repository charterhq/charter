-- Part 3 of the demo data: a conversation with the builder. psql variable: talk (its id).
\set ON_ERROR_STOP on
SET charter.org_id = '00000000-0000-0000-0000-000000000001';

INSERT INTO conversation_messages (agent, connection, conversation, role, author, text, fields, status, parts, created_at)
VALUES
('builder', 'platform', :'talk', 'user', 'ops',
 'I want an agent that reads new alerts and tells the engineer on call where to start. Today they do it by hand, about fifteen minutes per alert.',
 '[]', 'done', '[]', now() - interval '6 minutes'),
('builder', 'platform', :'talk', 'agent', 'builder', '', '[]', 'done',
 jsonb_build_array(jsonb_build_object('type', 'text', 'text',
$$Got it: the agent takes the first fifteen minutes of an alert.

1. A new alert comes from `alertmanager`.
2. The agent reads the metrics of the last hour and the recent releases.
3. It writes to the thread **where to start and why**.

It only advises: it restarts nothing on its own.

Take the last alert you remember. What did it say, and what did you check first?$$)), now() - interval '5 minutes'),
('builder', 'platform', :'talk', 'user', 'ops',
 'Errors 5xx on the API gateway. I looked at the last release first, it was the cause.',
 '[]', 'done', '[]', now() - interval '3 minutes'),
('builder', 'platform', :'talk', 'agent', 'builder', '', '[]', 'done',
 jsonb_build_array(jsonb_build_object('type', 'text', 'text',
$$That is a good first case for the tests:

| Alert | Expected first step |
|---|---|
| 5xx on `api-gateway` | check the release made before it |

Should it answer every alert or only the critical ones?$$)), now() - interval '2 minutes');

UPDATE conversations SET title = 'First talk' WHERE id = :'talk'::uuid;
