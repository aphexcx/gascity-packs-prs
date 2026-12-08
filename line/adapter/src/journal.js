// journal.js — <state>/inbound_journal.jsonl, the write-ahead record that
// makes a webhook safe before LINE gets its 200.
//
// One line per step, each written with its newline in one write and fsynced
// before the caller moves on:
//   {t: "received", id, event, at}   the event as LINE sent it, before the 200
//   {t: "arrival", id}               the arrival signals were started (at most once)
//   {t: "tried", id, attempts, due}  a post to gc failed; when to try again
//   {t: "done", id, as}              finished: delivered, dead, dropped
// The id is LINE's webhookEventId, the same on a redelivery, so a second copy
// of an event is known and dropped. LINE keeps no history a bot can read, so
// an event lost here is lost for good.
//
// At each start the file is rewritten: a finished event keeps its id (to
// know a late redelivery) and loses its body, so the words of a delivered
// message do not stay on disk in this file. Ids older than a week are dropped.

import fs from 'node:fs';
import path from 'node:path';

export const JOURNAL_FILE = 'inbound_journal.jsonl';
export const ID_RETENTION_MS = 7 * 24 * 60 * 60 * 1000;

export function readLines(file) {
  let text;
  try { text = fs.readFileSync(file, 'utf8'); } catch (err) {
    if (err.code === 'ENOENT') return { lines: [], tornAt: -1 };
    throw err;
  }
  // Only a tail with no newline (a kill mid-write) is torn; that step was
  // never confirmed and is dropped. A non-JSON line elsewhere is corruption.
  const end = text.lastIndexOf('\n') + 1;
  const body = text.slice(0, end);
  const tornAt = end < text.length ? Buffer.byteLength(body) : -1;
  const lines = [];
  body.split('\n').forEach((raw, i) => {
    if (raw === '') return;
    try { lines.push(JSON.parse(raw)); } catch {
      throw new Error(`${path.basename(file)} line ${i + 1} is not JSON; refusing to start on a corrupt journal`);
    }
  });
  return { lines, tornAt };
}

function apply(entries, line) {
  if (!line || typeof line.id !== 'string') return;
  if (line.t === 'received') {
    if (!entries.has(line.id)) entries.set(line.id, { id: line.id, event: line.event, at: line.at, attempts: 0, due: 0, arrival: false, done: line.done ?? null });
    return;
  }
  const entry = entries.get(line.id);
  if (!entry) return;
  if (line.t === 'arrival') entry.arrival = true;
  else if (line.t === 'tried') { entry.attempts = line.attempts; entry.due = line.due; }
  else if (line.t === 'done') { entry.done = line.as; entry.event = undefined; }
}

export function openJournal({ stateDir, clock = () => Date.now() }) {
  fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
  const file = path.join(stateDir, JOURNAL_FILE);
  const { lines, tornAt } = readLines(file);
  if (tornAt >= 0) fs.truncateSync(file, tornAt);
  const entries = new Map();
  for (const line of lines) apply(entries, line);

  // Compact: the body of a finished event goes, old finished ids go.
  const now = clock();
  const kept = [];
  for (const entry of [...entries.values()]) {
    if (entry.done && now - (entry.at ?? 0) > ID_RETENTION_MS) { entries.delete(entry.id); continue; }
    if (entry.done) kept.push({ t: 'received', id: entry.id, at: entry.at, done: entry.done });
    else {
      kept.push({ t: 'received', id: entry.id, event: entry.event, at: entry.at });
      if (entry.arrival) kept.push({ t: 'arrival', id: entry.id });
      if (entry.attempts) kept.push({ t: 'tried', id: entry.id, attempts: entry.attempts, due: entry.due });
    }
  }
  const tmp = `${file}.tmp-${process.pid}`;
  fs.writeFileSync(tmp, kept.map((line) => `${JSON.stringify(line)}\n`).join(''), { mode: 0o600 });
  fs.renameSync(tmp, file);

  let fd = fs.openSync(file, 'a', 0o600);
  function append(line) {
    if (fd === undefined) throw new Error('journal is closed');
    fs.writeSync(fd, `${JSON.stringify(line)}\n`);
    fs.fsyncSync(fd);
    apply(entries, line);
  }

  return {
    file,
    has: (id) => entries.has(id),
    get: (id) => entries.get(id),
    count: () => entries.size,
    pending: () => [...entries.values()].filter((entry) => !entry.done),
    received: (id, event, at = clock()) => append({ t: 'received', id, event, at }),
    arrival: (id) => append({ t: 'arrival', id }),
    tried: (id, attempts, due) => append({ t: 'tried', id, attempts, due }),
    conclude: (id, as) => append({ t: 'done', id, as }),
    close() { if (fd !== undefined) { fs.closeSync(fd); fd = undefined; } },
  };
}
