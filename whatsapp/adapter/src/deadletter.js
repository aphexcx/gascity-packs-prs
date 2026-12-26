// deadletter.js — <city>/.gc/whatsapp/inbound_dead_letter/<conversation_id>.jsonl
// (0700/0600), one line per dead-lettered request id holding its envelope.
// The file is named by the entry's conversation (its received line's key);
// files the PR 74 adapter named by wa_id are read the same way (the index
// below loads every file, whatever its name).
//
// The dead-letter file line is written BEFORE the dead journal line (the
// gate r7's second rule), and the write is idempotent per rid: the index of
// every rid already in a file is loaded at start, so a kill between the file
// line and the journal line is repeated on restart with no second file line.

import fs from 'node:fs';
import path from 'node:path';

import { readLines } from './journal.js';

export const DEAD_LETTER_DIR = 'inbound_dead_letter';

// Every id the gateway gives keeps its name: a number's digits, a user id's
// letters, digits and periods (US.ENT.A123 and US.ENTA123 are two owners;
// codex self-review r1 MINOR 2). Anything else is dropped, and a leading
// period is escaped, so the name never leaves the directory or hides.
export function safeConversationId(conversationId) {
  const kept = String(conversationId ?? '').replace(/[^0-9A-Za-z_.-]/g, '');
  if (!kept) return 'unknown';
  return kept.startsWith('.') ? `_${kept}` : kept;
}

// A line the PR 74 adapter wrote names its conversation by wa_id (journal.js).
const named = (line) => (line && line.conversation_id === undefined ? { ...line, conversation_id: line.wa_id } : line);

// Every line on disk, a message once, for a reader beside the running adapter:
// it changes nothing, and a line still being written is left out.
export function readDeadLetters({ stateDir }) {
  const dir = path.join(stateDir, DEAD_LETTER_DIR);
  let names = [];
  try { names = fs.readdirSync(dir); } catch (err) { if (err.code !== 'ENOENT') throw err; }
  const index = new Map();
  for (const name of names.filter((n) => n.endsWith('.jsonl'))) {
    for (const line of readLines(path.join(dir, name)).lines.map(named)) if (line?.rid && !index.has(line.rid)) index.set(line.rid, line);
  }
  return [...index.values()];
}

export function createDeadLetters({ stateDir }) {
  const dir = path.join(stateDir, DEAD_LETTER_DIR);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  try { fs.chmodSync(dir, 0o700); } catch { /* best effort */ }
  const index = new Map();
  for (const name of fs.readdirSync(dir)) {
    if (!name.endsWith('.jsonl')) continue;
    const file = path.join(dir, name);
    const { lines, tornAt } = readLines(file);
    if (tornAt >= 0) fs.truncateSync(file, tornAt);
    for (const line of lines.map(named)) if (line?.rid && !index.has(line.rid)) index.set(line.rid, line);
  }

  return {
    dir,
    has: (rid) => index.has(rid),
    get: (rid) => index.get(rid),
    entries: () => [...index.values()],
    count: () => index.size,
    // When the newest was given up (epoch ms), so a count that has stopped can
    // be told from one that grows.
    newestAt: () => [...index.values()].reduce((at, line) => (Number.isFinite(line.at) && line.at > at ? line.at : at), 0) || null,
    // Returns true when a line was written, false when the rid already had one.
    write(conversationId, line) {
      if (index.has(line.rid)) return false;
      const file = path.join(dir, `${safeConversationId(conversationId)}.jsonl`);
      const fd = fs.openSync(file, 'a', 0o600);
      try {
        // All of the line or none of it (a short write on ENOSPC is cut back).
        const buf = Buffer.from(`${JSON.stringify(line)}\n`);
        const before = fs.fstatSync(fd).size;
        try {
          let off = 0;
          while (off < buf.length) off += fs.writeSync(fd, buf, off, buf.length - off);
          fs.fsyncSync(fd);
        } catch (err) {
          try { fs.ftruncateSync(fd, before); } catch { /* dropped as a torn tail at the next start */ }
          throw err;
        }
      } finally {
        fs.closeSync(fd);
      }
      fs.chmodSync(file, 0o600);
      index.set(line.rid, line);
      return true;
    },
  };
}
