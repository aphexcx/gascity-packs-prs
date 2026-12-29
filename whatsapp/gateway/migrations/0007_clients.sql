-- The clients' mode (gp-qet27; LINE_MODE, src/clients.ts): one gateway on a customer's own number.
-- Additive. A gateway without LINE_MODE never reads or writes these two tables. (0006 is the open
-- pull request 176's.)

-- The door: whether people who write first are answered, and the owner's two figures. One row.
CREATE TABLE door (
  one INTEGER NOT NULL PRIMARY KEY DEFAULT 1 CHECK (one = 1),
  -- closed: at birth, and by the owner's word. held: closed by us or by a check of Meta's side; the
  -- box cannot open it.
  state TEXT NOT NULL DEFAULT 'closed' CHECK (state IN ('closed', 'open', 'held')),
  opened_at INTEGER,                    -- the last opening: only lines stamped after it count
  changed_at INTEGER,
  why TEXT NOT NULL DEFAULT 'never_opened',
  city_id TEXT REFERENCES cities(id),   -- the one box: the first that opened the door
  dropped INTEGER NOT NULL DEFAULT 0,   -- lines not taken since the last close; a number only
  lines INTEGER NOT NULL DEFAULT 3,     -- our lines after a person's last one
  day INTEGER DEFAULT 500               -- our answers in 24 hours, to all people; NULL: no limit
);
INSERT INTO door (one) VALUES (1);

-- Whose chat it is: the office's, or the assistant's again. id is a binding's conversation_id, or,
-- for somebody who has not written yet, the user id or the number the mark was made under. No row:
-- the assistant's. Of all the marks that name one person the newest wins.
CREATE TABLE chats (
  id TEXT NOT NULL PRIMARY KEY,
  whose TEXT NOT NULL CHECK (whose IN ('office', 'assistant')),
  since INTEGER NOT NULL
);

-- Every send asks for our lines to one person and for our answers of the last 24 hours.
CREATE INDEX sends_person ON sends(conversation_id, created_at);
CREATE INDEX sends_created ON sends(created_at);
