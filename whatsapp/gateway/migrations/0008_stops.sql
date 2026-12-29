-- Who said stop (gp-gmlvx; src/stops.ts, README.md "Who said stop"): on a customer's own number a
-- person who says it is not answered again until the owner allows them. Additive. A gateway without
-- LINE_MODE never writes or reads the table or the column.

-- One row for each name a person goes by here. Nothing deletes a row, and a row needs no other
-- table: it outlives all else that is kept of the person.
CREATE TABLE stops (
  key TEXT NOT NULL PRIMARY KEY, -- the hash of a number (marks.stop_key), or a user id of Meta's as it is
  person TEXT NOT NULL,          -- the key of the row that stands for the person: the number's where Meta shows one
  ends TEXT NOT NULL,            -- the last four digits, or signs, that the owner knows them by
  since INTEGER NOT NULL,        -- when they said stop; 0: never, only allowed
  off INTEGER NOT NULL DEFAULT 0, -- the minute of the owner's last "allow". It holds while since >= off
  said_by TEXT NOT NULL CHECK (said_by IN ('person', 'box'))
);
CREATE INDEX stops_person ON stops(person);

-- The number's name in the list: that of its file in the box's own stop list, so that the two are one.
-- A pair from before this column has no key, and a stop by key would not find that person. There is
-- none: all migrations are in before a customer's gateway takes its first message.
ALTER TABLE marks ADD COLUMN stop_key TEXT;
CREATE INDEX marks_stop ON marks(stop_key) WHERE stop_key IS NOT NULL;
