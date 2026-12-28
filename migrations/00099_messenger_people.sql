-- +goose Up
-- Whose direct messages an address is and which person of the chat an account is (spec 047): the address of direct
-- messages is of one bot and one person, so another bot has another one for the same person.

-- What an address of a chat is, as a bot that was in it read it. A row is never taken away: once the bot is another
-- one, nobody can read it again.
CREATE TABLE messenger_places (
    org_id  uuid NOT NULL DEFAULT charter_org() REFERENCES organizations (id) ON DELETE CASCADE,
    -- the chat, as its driver names it: "mattermost:https://chat.example.com"
    server  text NOT NULL,
    channel text NOT NULL,
    -- the person of these direct messages, by the id the chat has for them; NULL – a channel
    person  text,
    -- no bot of the installation could read it, so it is not known what it is
    lost_at timestamptz,
    PRIMARY KEY (org_id, server, channel),
    CHECK (person IS NULL OR lost_at IS NULL)
);

-- The person of the chat an account proved to be, by a code from their direct messages.
CREATE TABLE messenger_people (
    org_id       uuid NOT NULL DEFAULT charter_org(),
    account_id   uuid NOT NULL,
    server       text NOT NULL,
    person       text NOT NULL,
    confirmed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, account_id, server),
    FOREIGN KEY (org_id, account_id) REFERENCES organization_members (org_id, account_id) ON DELETE CASCADE
);

ALTER TABLE messenger_places ENABLE ROW LEVEL SECURITY;
ALTER TABLE messenger_places FORCE ROW LEVEL SECURITY;
CREATE POLICY messenger_places_org ON messenger_places FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));
ALTER TABLE messenger_people ENABLE ROW LEVEL SECURITY;
ALTER TABLE messenger_people FORCE ROW LEVEL SECURITY;
CREATE POLICY messenger_people_org ON messenger_people FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE messenger_people;
DROP TABLE messenger_places;
