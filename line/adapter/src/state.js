// state.js — small file helpers shared by the adapter's state files. Every
// state file is 0600 in a 0700 directory: it can hold a LINE user id or the
// words of a message.

import fs from 'node:fs';
import path from 'node:path';

// Replace file with data so a reader, or a restart after a kill, sees the old
// content or the new, never a torn one: temp file, fsync, rename.
export function writeFileAtomic(file, data, { mode = 0o600, dirMode = 0o700 } = {}) {
  const dir = path.dirname(file);
  fs.mkdirSync(dir, { recursive: true, mode: dirMode });
  const tmp = path.join(dir, `.tmp-${process.pid}-${Math.random().toString(16).slice(2, 10)}`);
  let fd;
  try {
    fd = fs.openSync(tmp, 'w', mode);
    fs.writeSync(fd, data);
    fs.fsyncSync(fd);
    fs.closeSync(fd);
    fd = undefined;
    fs.renameSync(tmp, file);
  } catch (err) {
    if (fd !== undefined) { try { fs.closeSync(fd); } catch { /* already failing */ } }
    try { fs.rmSync(tmp, { force: true }); } catch { /* best effort */ }
    throw err;
  }
}

// The parsed file, or fallback when it is absent. An unreadable file is an
// error, never an empty start: it may hold the owners' list.
export function readJSON(file, fallback) {
  let text;
  try { text = fs.readFileSync(file, 'utf8'); } catch (err) {
    if (err.code === 'ENOENT') return fallback;
    throw err;
  }
  try { return JSON.parse(text); } catch {
    throw new Error(`${path.basename(file)} cannot be read as JSON; keep it for recovery`);
  }
}

// Logs and operator surfaces show an id's last four letters or digits.
export function lastFour(id) {
  return String(id ?? '').replace(/[^0-9A-Za-z]/g, '').slice(-4) || '????';
}

// A file name made only of an id's own letters and digits.
export function safeName(id) {
  const kept = String(id ?? '').replace(/[^0-9A-Za-z_-]/g, '');
  return kept || 'unknown';
}
