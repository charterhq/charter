-- The waiting list of Charter Cloud (Cloudflare D1). Times are milliseconds since 1970.
CREATE TABLE IF NOT EXISTS waitlist (
  email        TEXT PRIMARY KEY,
  token        TEXT NOT NULL UNIQUE, -- in the links of the letter: confirms and removes the address
  place        TEXT NOT NULL,        -- the form the person used: hero or end of the page
  created_at   INTEGER NOT NULL,
  sent_at      INTEGER NOT NULL,     -- the last letter; 0 when it did not go out
  confirmed_at INTEGER,
  answer       TEXT                  -- what the person wants to hand to an agent
);

-- The people who wait in Telegram (functions/api/telegram.ts).
CREATE TABLE IF NOT EXISTS telegram (
  chat_id    INTEGER PRIMARY KEY,
  place      TEXT NOT NULL, -- hero or end of the page, or bot when the person found the bot without the site
  created_at INTEGER NOT NULL,
  answer     TEXT
);

-- Sign-ups by network for one day, against floods: a keyed hash and no IP address.
CREATE TABLE IF NOT EXISTS tries (
  mark TEXT NOT NULL,
  at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS tries_mark ON tries (mark);

-- Every letter of the last day, for the cap of letters a day.
CREATE TABLE IF NOT EXISTS letters (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL
);
