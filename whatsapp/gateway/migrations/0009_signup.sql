-- The sign-up of a customer's own number (gp-2drmu; the clients' mode, src/signup.ts). Additive. A
-- gateway without LINE_MODE never reads or writes this table.

-- One row: the ticket the owner's link carries, the customer's key, and how far it has got.
CREATE TABLE signup (
  one INTEGER NOT NULL PRIMARY KEY DEFAULT 1 CHECK (one = 1),
  -- none: no key. check: the key is here, Meta has not yet said that the number is the customer's.
  -- set: it has, and the addresses are being set. done: Meta read them back. Then the way out, in
  -- its order: overrides_gone, unsubscribed, wiped.
  stage TEXT NOT NULL DEFAULT 'none'
    CHECK (stage IN ('none', 'check', 'set', 'done', 'overrides_gone', 'unsubscribed', 'wiped')),
  ticket_sha256 TEXT,                    -- the one ticket that is good; never the ticket itself
  ticket_expires_at INTEGER,
  name TEXT,                             -- the business the ticket was made for; the page shows it
  sealed TEXT,                           -- the customer's key from Meta, sealed under WRAP_KEY
  accounts TEXT,                         -- the account ids the browser named, until Meta is asked
  waba_id TEXT,                          -- the account that holds the number, by Meta's own word
  phone_number_id TEXT,
  taken_at INTEGER,                      -- when Meta gave the key
  joined_at INTEGER,                     -- when everything was read back
  refused TEXT CHECK (refused IN ('number')), -- why the last key was given up
  not_taken TEXT NOT NULL DEFAULT '{}',  -- the way out: each step Meta did not take, and its answer, as JSON
  busy_until INTEGER NOT NULL DEFAULT 0, -- one act at Meta at a time
  CHECK ((sealed IS NULL) = (stage IN ('none', 'wiped')))
);
INSERT INTO signup (one) VALUES (1);
