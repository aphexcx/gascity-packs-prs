-- The office's own lines and the owner's quiet days (gp-wotjw; src/echoes.ts), for the clients' mode.
-- A gateway without LINE_MODE never reads or writes either table. (0010 is another piece's.)

-- So many days without a line from either side, and a chat of the office's is the assistant's again
-- with the client's next line. NULL, as at birth: never.
ALTER TABLE door ADD COLUMN quiet_days INTEGER;

-- What is known of each chat, without any text. One row for each id and kind in place of one for each
-- id, so that no kind writes over another: 0007's rows are copied. since is the newest hour of its kind:
--   office     a line the office typed, or a chat handed over
--   kept       the owner keeps the chat from the assistant by name; no quiet day ends it
--   assistant  given back by the owner
--   quiet      given back by the quiet days; it has no say where the owner keeps the chat
--   client     the client's own last line, noted with the door shut too; it says nothing of whose it is
-- A typed line has a row of its own for a day: wamid is Meta's id of it, heard our clock when Meta
-- reported it. Every other row has '' and 0.
CREATE TABLE chats_by_kind (
  id TEXT NOT NULL,
  whose TEXT NOT NULL CHECK (whose IN ('office', 'kept', 'assistant', 'quiet', 'client')),
  since INTEGER NOT NULL,
  wamid TEXT NOT NULL DEFAULT '',
  heard INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (id, whose, wamid)
);
INSERT INTO chats_by_kind (id, whose, since) SELECT id, whose, since FROM chats;
DROP TABLE chats;
ALTER TABLE chats_by_kind RENAME TO chats;
CREATE INDEX chats_wamid ON chats(wamid) WHERE wamid <> '';
