-- The demo data behind the screenshots of the site, on its own database (charter_demo).
-- Part 1 (before journalgen): the agents with real names, descriptions, colours and the package of
-- examples/ticket-triage. psql variables: pkg (the package, shadow), active (the same, its connection
-- declared active).
\set ON_ERROR_STOP on

CREATE TEMP TABLE demo (name text, team text, color text, description text, live bool, scenario text);
INSERT INTO demo VALUES
  ('alert-triage',     'sre',      'teal',   'reads a new alert, checks metrics and logs and drafts the first step for the on-call', true, 'drafts the first step for a new alert'),
  ('ticket-router',    'support',  'sky',    'classifies an incoming support ticket and suggests the queue', true, 'classifies a ticket and returns a category and a queue'),
  ('refund-review',    'finance',  'amber',  'checks a refund request against the order and the policy, a person approves the refund', false, 'refunds an order after a person approves'),
  ('release-notes',    'platform', 'violet', 'writes release notes from the merged changes of the week', true, 'drafts the release notes of the week'),
  ('access-requests',  'security', 'orchid', 'checks an access request against the role matrix, the owner approves the grant', false, 'grants a role after the owner approves'),
  ('invoice-match',    'finance',  'green',  'matches an incoming invoice to the purchase order and flags the differences', true, 'matches an invoice to its purchase order'),
  ('onboarding-guide', 'people',   'rose',   'answers the questions of a new hire from the handbook, in the chat', false, 'answers a question of a new hire'),
  ('incident-digest',  'sre',      'sky',    'sends the morning digest of the incidents of the last day', true, 'sends the morning incident digest');

INSERT INTO agents (name, team, owner_id, color)
SELECT name, team, (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform'), color FROM demo;

INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
SELECT gen_random_uuid(), d.name, '1.0.0', 'demo', 'demo-' || d.name,
       jsonb_set(jsonb_set(jsonb_set(CASE WHEN d.live THEN :'active'::jsonb ELSE :'pkg'::jsonb END,
                           '{agent,metadata,name}', to_jsonb(d.name)),
                 '{agent,spec,description}', to_jsonb(d.description)),
                 '{scenarios,classify,description}', to_jsonb(d.scenario)),
       now() - interval '20 days'
FROM demo d;
