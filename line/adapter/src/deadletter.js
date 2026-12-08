// deadletter.js — <state>/<name>/<conversation_id>.jsonl (0700/0600), one
// line per message the adapter gave up on, holding everything needed to act
// on it by hand: an inbound message gc would not take (inbound_dead_letter),
// or an answer LINE would not take or that waited too long
// (outbound_dead_letter). Modeled on the WhatsApp pack's dead letter.
//
// A line is written before the journal says the message is finished, and the
// write is idempotent per id: the index of every id already in a file is
// loaded at start, so a kill between the two steps writes no second line.

import fs from 'node:fs';
import path from 'node:path';

import { readLines } from './journal.js';
import { safeName } from './state.js';

export function createDeadLetters({ stateDir, name }) {
  const dir = path.join(stateDir, name);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const index = new Map();
  for (const file of fs.readdirSync(dir)) {
    if (!file.endsWith('.jsonl')) continue;
    const full = path.join(dir, file);
    const { lines, tornAt } = readLines(full);
    if (tornAt >= 0) fs.truncateSync(full, tornAt);
    for (const line of lines) if (line?.id && !index.has(line.id)) index.set(line.id, line);
  }

  return {
    dir,
    has: (id) => index.has(id),
    entries: () => [...index.values()],
    count: () => index.size,
    // True when a line was written, false when the id already had one.
    write(conversationId, line) {
      if (index.has(line.id)) return false;
      const file = path.join(dir, `${safeName(conversationId)}.jsonl`);
      const fd = fs.openSync(file, 'a', 0o600);
      try {
        const before = fs.fstatSync(fd).size;
        try {
          fs.writeSync(fd, `${JSON.stringify(line)}\n`);
          fs.fsyncSync(fd);
        } catch (err) {
          try { fs.ftruncateSync(fd, before); } catch { /* dropped as a torn tail at the next start */ }
          throw err;
        }
      } finally {
        fs.closeSync(fd);
      }
      index.set(line.id, line);
      return true;
    },
  };
}
