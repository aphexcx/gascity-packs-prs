-- The check of a customer's own line (gp-tbnkv; src/health.ts): what it found, one row. Additive. A
-- gateway without LINE_MODE never reads or writes it. (0008 and 0009 belong to gp-gmlvx and gp-2drmu.)
-- What the check found goes back to nothing while the line is not signed up.
CREATE TABLE health (
  one INTEGER NOT NULL PRIMARY KEY DEFAULT 1 CHECK (one = 1),
  checked_at INTEGER,                       -- the last check that Meta answered in full
  silent_since INTEGER,                     -- the first check since then that it did not
  fault TEXT,                               -- what the last check found: a reason of src/health.ts
  mark TEXT,                                -- the last quality rating Meta gave: GREEN, YELLOW, RED; NULL: none yet
  red_accepted INTEGER NOT NULL DEFAULT 0,  -- we let go of the door at this RED
  card_missing INTEGER NOT NULL DEFAULT 0,  -- Meta blocks the account for want of a card
  reset_at INTEGER,                         -- when the gateway last set a lost address again
  no_training TEXT                          -- the day (YYYY-MM-DD) we last saw that the box's AI account does not train
);
INSERT INTO health (one) VALUES (1);
