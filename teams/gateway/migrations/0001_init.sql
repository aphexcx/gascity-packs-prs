-- teams-gateway, schema v1 (gp-p1i5). Every time is Unix epoch seconds.
-- A notification's body is Graph's POST exactly as received. Graph encrypts each message's content
-- to the box's certificate, so nothing here can read it. A row is deleted on the city's ack, or by
-- the daily cron 72 hours after receipt. No body is ever logged.

-- A city: one box, enrolled once on an operator's enrollment code. hook is the random path segment
-- of the city's two Graph addresses (/graph/<hook>/notifications and /graph/<hook>/lifecycle).
CREATE TABLE cities (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,          -- the operator's name for the city
  box_name TEXT NOT NULL,      -- the name the box gave at enrollment
  hook TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL,
  last_received_at INTEGER,    -- the last notification stored for this city
  dropped INTEGER NOT NULL DEFAULT 0,  -- POSTs answered 202 and not stored (no registered clientState)
  last_dropped_at INTEGER
);

-- A city's bearer, stored as its sha256 only.
CREATE TABLE credentials (
  token_sha256 TEXT PRIMARY KEY,
  city_id TEXT NOT NULL REFERENCES cities(id),
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
);
CREATE INDEX credentials_city ON credentials(city_id);

-- One-time enrollment codes the operator mints, one per city.
CREATE TABLE enroll_codes (
  code TEXT PRIMARY KEY,
  city_name TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  used_at INTEGER,
  city_id TEXT
);

-- The sha256 (lowercase hex) of each clientState the box gave Graph. A POST in which no item
-- carries one of these is answered 202 and not stored (README.md, "Rule A").
CREATE TABLE client_states (
  city_id TEXT NOT NULL REFERENCES cities(id),
  state_sha256 TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (city_id, state_sha256)
);

-- What a city is owed: one row per POST Graph made to one of its addresses.
CREATE TABLE notifications (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  city_id TEXT NOT NULL,
  received_at INTEGER NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('notification', 'lifecycle')),
  bytes INTEGER NOT NULL,      -- the body's length in bytes, for the per-city byte bound
  body TEXT NOT NULL           -- Graph's POST body exactly as received (UTF-8 JSON)
);
CREATE INDEX notifications_city ON notifications(city_id, id);
CREATE INDEX notifications_received ON notifications(received_at);

-- Counters and last_notification_at; numbers only.
CREATE TABLE stats (
  name TEXT PRIMARY KEY,
  value INTEGER NOT NULL
);
