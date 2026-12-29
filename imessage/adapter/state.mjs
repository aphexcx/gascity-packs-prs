import fs from 'node:fs';
import path from 'node:path';
import { createHash, randomUUID } from 'node:crypto';

export const hash = data => createHash('sha256').update(data).digest('hex');
export const present = value => typeof value === 'string' && !!value.trim();
export const same = (a, b) => a?.account === b.account && a?.line === b.line;
export function check(condition, kind) {
  if (!condition) throw new Error(kind);
}

// A refusal whose words name a setting, never a value. It may be printed.
export class Refusal extends Error {}
export function need(values) {
  for (const [name, value] of Object.entries(values)) {
    if (!present(value)) throw new Refusal('Missing ' + name + '.');
  }
}

function syncDir(dir) {
  const fd = fs.openSync(dir, 'r');
  try { fs.fsyncSync(fd); } finally { fs.closeSync(fd); }
}

// One supervised writer. No fallback to empty state on corruption or write failure.
export function storage(dir, { settingsOnly = false } = {}) {
  const stat = fs.lstatSync(dir);
  check(stat.isDirectory() && !(stat.mode & 0o077) && stat.uid === process.getuid(), 'private directory');
  const file = name => path.join(dir, name + '.json');
  function read(name, optional = false) {
    try {
      const st = fs.lstatSync(file(name));
      check(st.isFile() && st.uid === process.getuid() && !(st.mode & 0o077), name);
      const data = JSON.parse(fs.readFileSync(file(name), 'utf8'));
      check(data && typeof data === 'object' && !Array.isArray(data), name);
      return data;
    } catch (e) {
      if (optional && e.code === 'ENOENT') return null;
      throw new Error(name);
    }
  }
  function write(name, value, exclusive = false) {
    const temp = exclusive ? file(name) : path.join(dir, '.' + randomUUID());
    const fd = fs.openSync(temp, 'wx', 0o600);
    try {
      fs.writeFileSync(fd, JSON.stringify(value));
      fs.fsyncSync(fd);
    } finally { fs.closeSync(fd); }
    if (!exclusive) fs.renameSync(temp, file(name));
    syncDir(dir);
  }

  const pin = read('pin');
  const minute = Date.parse(pin.minute);
  check(present(pin.account) && present(pin.line) && Number.isFinite(minute)
    && /(?:Z|[+-]\d\d:\d\d)$/.test(pin.minute) && minute % 60000 === 0, 'pin');
  const policy = read('policy');
  for (const k of ['founders', 'company', 'types']) {
    check(Array.isArray(policy[k]) && policy[k].length && policy[k].every(present), 'policy');
  }
  for (const k of ['day', 'chatHour', 'firstDay', 'firstWeek', 'gapMs', 'unsureDay',
    'maxBytes', 'proofDelayMs', 'staleMs']) {
    check(Number.isSafeInteger(policy[k]) && policy[k] > 0, 'policy');
  }
  check(present(policy.opening) && present(policy.zone) && present(policy.version)
    && Number.isInteger(policy.from) && Number.isInteger(policy.until)
    && policy.from >= 0 && policy.from < policy.until && policy.until <= 24, 'policy');
  const stamp = hash(JSON.stringify(pin));
  const verify = () => {
    check(hash(JSON.stringify(read('pin'))) === stamp, 'pin');
    check(JSON.stringify(read('policy')) === JSON.stringify(policy), 'policy changed');
  };
  const arm = () => {
    const value = read('arm');
    check(same(value, pin) && value.minute === pin.minute && present(value.word)
      && present(value.epoch) && ['normal', 'watched'].includes(value.mode), 'arm');
    return value;
  };
  if (settingsOnly) return { pin, policy, minute, read, write, arm, verify };
  let state = read('state', true);
  if (!state) {
    check(!read('established', true), 'state missing');
    state = { stamp, journal: {}, chats: {}, sends: [], held: {}, cursor: null, floor: null, rejected: 0 };
    write('state', state, true);
  }
  check(state.stamp === stamp && state.journal && state.chats && state.held
    && Array.isArray(state.sends) && (state.floor === null ||
      (Number.isSafeInteger(state.floor) && state.cursor >= state.floor)), 'state');
  const marker = read('established', true);
  if (!marker) write('established', { stamp }, true);
  else check(marker.stamp === stamp, 'state pin mismatch');
  return { state, pin, policy, minute, read, write, arm, verify };
}

export function fileBytes(file, policy) {
  check(policy.types.includes(file?.type) && present(file.data)
    && file.data.length <= 4 * Math.ceil(policy.maxBytes / 3), 'file');
  const bytes = Buffer.from(file.data, 'base64');
  check(bytes.length > 0 && bytes.length <= policy.maxBytes && bytes.toString('base64') === file.data, 'file');
  return bytes;
}

export function copyMedia(dir, file, policy) {
  const bytes = fileBytes(file, policy);
  const media = path.join(dir, 'media');
  fs.mkdirSync(media, { recursive: true, mode: 0o700 });
  const st = fs.lstatSync(media);
  check(st.isDirectory() && !(st.mode & 0o077), 'media');
  const dest = path.join(media, randomUUID());
  fs.writeFileSync(dest, bytes, { mode: 0o600, flag: 'wx', flush: true });
  syncDir(media);
  return dest;
}
