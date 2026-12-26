// gc goals: the assistant's commands, and the hourly order's pass with the one
// word remind (goals.js). It calls one address, the site's, signed with the
// city key, which it reads where gc keeps it and copies nowhere.
//
//   GC_PACK_STATE_DIR   this pack's own folder in the city; gc sets it
//   GC_HOME             gc's folder, ~/.gc without it; the key is in its keys/
//   BOXBOXBOX_CITY_KID  the box's id on the site's registry. An order has it
//                       from gc's own environment, a session has not: there
//                       the command takes the id that the last pass left

import { spawn } from 'node:child_process';
import { closeSync, constants, fstatSync, mkdirSync, openSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { text as allOf } from 'node:stream/consumers';
import { boxOf, isZone, remind, run } from './goals.js';
import { BOX, freshJti, keyFrom } from './wire.js';

const LIMIT = 20_000; // the site's answer
const TELL = 120_000; // one mail to the mayor: gc waits up to half a minute for them to be idle
const ANSWER = 65_536; // the most of the site's answer kept: three goals and twelve lines fit
const FILE_MAX = 65_536; // the largest file read

const env = process.env;

/** A regular file's bytes, or a word for why not. Opened without blocking, so a pipe at the path holds nothing. */
function readBytes(path) {
  let fd;
  try {
    fd = openSync(path, constants.O_RDONLY | constants.O_NONBLOCK);
    const stat = fstatSync(fd);
    return stat.isFile() && stat.size <= FILE_MAX ? readFileSync(fd) : 'cannot be read';
  } catch (error) {
    return error.code === 'ENOENT' ? 'absent' : 'cannot be read';
  } finally {
    if (fd !== undefined) closeSync(fd);
  }
}

function cityKey() {
  const path = join(env.GC_HOME || join(homedir(), '.gc'), 'keys', 'city.ed25519');
  const file = readBytes(path);
  if (typeof file === 'string') return file === 'absent' ? `there is no city key at ${path}` : `the city key at ${path} ${file}`;
  try {
    return keyFrom(file);
  } finally {
    file.fill(0);
  }
}

async function send(method, url, grant, body) {
  try {
    const answer = await fetch(url, {
      method, redirect: 'manual', signal: AbortSignal.timeout(LIMIT),
      headers: { 'X-City-Grant': grant, ...(method === 'POST' ? { 'Content-Type': 'application/json' } : {}) },
      ...(method === 'POST' ? { body: new Uint8Array(body) } : {}),
    });
    const text = await answer.text();
    return text.length <= ANSWER ? { status: answer.status, text } : null;
  } catch {
    return null;
  }
}

/** One mail to the city's own mayor that asks for a turn; false when gc did not end well in time. No shell. */
function mail(subject, body, once) {
  return new Promise(done => {
    const args = ['mail', 'send', 'mayor', '--from', 'controller', '--notify', '--dedup', once, '-s', subject, '-m', body];
    const child = spawn(env.GC_BIN || 'gc', args, { stdio: 'ignore', timeout: TELL, killSignal: 'SIGKILL' });
    child.once('error', () => done(false));
    child.once('close', code => done(code === 0));
  });
}

async function main(args) {
  const dir = env.GC_PACK_STATE_DIR;
  if (!dir) throw new Error('GC_PACK_STATE_DIR is not set: run this as gc goals, or let gc run its order');
  // The pass writes the first, the assistant's commands the others: neither writes over the other's.
  const files = { state: join(dir, 'pass.json'), shown: join(dir, 'shown.json'), zone: join(dir, 'zone') };
  const read = path => { const got = readBytes(path); return typeof got === 'string' ? null : got.toString('utf8'); };
  const write = (path, text) => {
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    const part = `${path}.${process.pid}.part`;
    writeFileSync(part, text, { mode: 0o600 });
    renameSync(part, path);
  };
  const passes = args.length === 1 && args[0] === 'remind';
  const id = env.BOXBOXBOX_CITY_KID ?? '';
  const zone = (read(files.zone) ?? '').trim();
  const io = {
    now: () => Date.now(), jti: freshJti, key: cityKey, send, mail,
    // Only the assistant's commands may take the id out of the file: the pass writes it there.
    box: passes ? (BOX.test(id) ? id : '') : boxOf(id, read(files.state)),
    zone: isZone(zone) ? zone : '', writeZone: text => write(files.zone, `${text}\n`),
    // Read as it comes: a read at once ends in EAGAIN while a pipe's writer is still at work.
    stdin: () => (process.stdin.isTTY ? '' : allOf(process.stdin)),
    readState: () => read(files.state), writeState: text => write(files.state, text),
    readShown: () => read(files.shown), writeShown: text => write(files.shown, text),
  };
  if (!passes) return run(args, io);
  const line = await remind(io);
  return { code: 0, text: line === '' ? '' : `${line}\n` };
}

try {
  const { code, text } = await main(process.argv.slice(2));
  (code === 0 ? process.stdout : process.stderr).write(text);
  process.exitCode = code;
} catch (error) {
  process.stderr.write(`goals: ${error.message}\n`);
  process.exitCode = 1;
}
