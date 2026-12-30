-- The gateway's own lines (the welcome, the fixed line to a stranger, a code's answer) that Meta took or
-- refused (gp-8ks0n; src/gateway.ts, tell), so that a refusal is seen, and one Meta reports later finds
-- its line. Additive. A gateway with LINE_MODE writes no line of its own, and so nothing here.
CREATE TABLE own_lines (
  id TEXT NOT NULL PRIMARY KEY, -- Meta's id of the line; a line refused at once has one of ours
  canned_for TEXT,              -- the stranger the fixed line was for (unknown_senders.sender_key); else NULL
  at INTEGER NOT NULL,          -- when it was tried; of a fixed line, its unknown_senders.last_replied_at
  refused_at INTEGER,           -- when Meta refused it, or reported it failed; NULL: it did not
  code INTEGER                  -- Meta's error code of that, where it gave one
);
CREATE INDEX own_lines_refused ON own_lines(refused_at) WHERE refused_at IS NOT NULL;
-- A stranger's next text asks whether the line of its last try was refused.
CREATE INDEX own_lines_canned ON own_lines(canned_for, at) WHERE canned_for IS NOT NULL;
