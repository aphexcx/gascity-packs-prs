// gc gmail-watch: the assistant's commands, and the order's pass with the one
// word pass (watch.js). It runs two programs of the box, gws and gc, each by a
// list of words and without a shell. It opens no file but its own two, in
// GC_PACK_STATE_DIR, the pack's own folder in the city, which gc names.

import { spawn } from 'node:child_process';
import { closeSync, constants, fstatSync, mkdirSync, openSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { pass, run } from './watch.js';

const GWS_MS = 45_000; // one read of Gmail, the token's renewal with it
const GC_MS = 30_000; // one question to gc
const SEND_MS = 90_000; // one mail: gc tries for up to 40 seconds to ask for its turn
const OUT_MAX = 4 << 20; // the most of an answer kept
const FILE_MAX = 1 << 20; // the largest file read

const env = process.env;

/** A program's end and what it printed. Past the limit its whole group is ended, so nothing it started is waited for. */
function call(program, words, limit, how = {}) {
  return new Promise(done => {
    const child = spawn(program, words, { stdio: ['ignore', 'pipe', 'ignore'], detached: true, ...how });
    const chunks = [];
    let size = 0;
    const timer = setTimeout(() => {
      try {
        process.kill(-child.pid, 'SIGKILL');
      } catch {
        // It ended by itself just now.
      }
      child.stdout.destroy();
      done({ code: null, out: '' });
    }, limit);
    child.stdout.on('data', chunk => {
      size += chunk.length;
      if (size <= OUT_MAX) chunks.push(chunk);
    });
    child.once('error', error => { clearTimeout(timer); done({ code: error.code === 'ENOENT' ? 'absent' : null, out: '' }); });
    child.once('close', code => { clearTimeout(timer); done({ code, out: size <= OUT_MAX ? Buffer.concat(chunks).toString('utf8') : '' }); });
  });
}

function parsed(text) {
  try {
    return JSON.parse(text);
  } catch {
    return null;
  }
}

/** A read as the box's own user. A token that a session holds for somebody else is not handed on. */
function gws(words) {
  const { GOOGLE_WORKSPACE_CLI_TOKEN: _, ...rest } = env;
  return call('gws', words, GWS_MS, { env: rest });
}
/** A whole gc command, its first word too. gc may have named itself by another path. */
const gc = ([, ...words], limit) => call(env.GC_BIN || 'gc', words, limit);

/** Mail to the city's own mayor that asks for a turn. True when gc says that it asked, or that this very mail lies there already. */
async function send({ key, subject, body }) {
  const { out } = await gc(['gc', 'mail', 'send', 'mayor', '--from', 'controller', '--notify', '--dedup', key, '-s', subject, '-m', body, '--json'], SEND_MS);
  const answer = parsed(out);
  return answer?.ok === true && (answer.notified === true || answer.already_done === true);
}

/** Whether gc stored the mail with this key: "none", "unread", "read" (an archived one too), or null when gc does not say. */
async function find(key) {
  const { code, out } = await gc(['gc', 'bd', 'list', '--all', '--include-infra', '--include-ephemeral', '--metadata-field', `mail.dedup_key=${key}`, '--json'], GC_MS);
  const rows = code === 0 ? parsed(out) : null;
  if (!Array.isArray(rows)) return null;
  if (rows.length === 0) return 'none';
  return rows.some(row => row.status === 'closed' || row.labels?.includes('read')) ? 'read' : 'unread';
}

const nudge = async text => (await gc(['gc', 'session', 'nudge', 'mayor', '--delivery', 'queue', text], GC_MS)).code === 0;

/** A file's text, or null when there is none. One that is there and cannot be read ends the run: nothing is asked, sent or thrown away. */
function read(path) {
  let fd;
  try {
    fd = openSync(path, constants.O_RDONLY | constants.O_NONBLOCK);
    const stat = fstatSync(fd);
    if (stat.isFile() && stat.size <= FILE_MAX) return readFileSync(fd, 'utf8');
  } catch (error) {
    if (error.code === 'ENOENT') return null;
  } finally {
    if (fd !== undefined) closeSync(fd);
  }
  throw new Error(`${path} cannot be read`);
}

async function main(args) {
  const dir = env.GC_PACK_STATE_DIR;
  if (!dir) throw new Error('GC_PACK_STATE_DIR is not set: run this as gc gmail-watch, or let gc run its order');
  const write = (path, text) => {
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    const part = `${path}.${process.pid}.part`;
    writeFileSync(part, text, { mode: 0o600 });
    renameSync(part, path);
  };
  const files = { turned: join(dir, 'switch.json'), state: join(dir, 'pass.json') };
  const io = {
    now: () => Date.now(), gws, send, find, nudge,
    readSwitch: () => read(files.turned), writeSwitch: text => write(files.turned, text),
    readState: () => read(files.state), writeState: text => write(files.state, text),
  };
  if (args.length !== 1 || args[0] !== 'pass') return run(args, io);
  const line = await pass(io);
  return { code: 0, text: line === '' ? '' : `${line}\n` };
}

try {
  const { code, text } = await main(process.argv.slice(2));
  (code === 0 ? process.stdout : process.stderr).write(text);
  process.exitCode = code;
} catch (error) {
  process.stderr.write(`gmail-watch: ${error.message}\n`);
  process.exitCode = 1;
}
