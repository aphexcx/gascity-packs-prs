// check.mjs — the line pack's doctor rows. Exit 0 green, 1 yellow, 2 red.
// Diagnostic only: never sources the env file, never prints a value, a
// message text or a LINE id. No row calls LINE.

import { execFileSync } from 'node:child_process';
import { readFileSync, statSync } from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

function finish(code, message) {
  console.log(message);
  process.exitCode = code;
}

function envFile() {
  // Execute only the pack's resolver, never the selected env file.
  return execFileSync('sh', [fileURLToPath(new URL('../adapter/env-file.sh', import.meta.url))], { encoding: 'utf8' });
}

// Literal assignments only: an expansion or a command is reported, never run.
function readEnvFile(names) {
  const file = envFile();
  let text;
  try { text = readFileSync(file, 'utf8'); } catch { return { missingFile: file }; }
  const values = Object.fromEntries(names.map((name) => [name, process.env[name] || '']));
  const dynamic = new Set();
  for (const line of text.split('\n')) {
    const match = line.match(/^\s*(?:export\s+)?([A-Z_]+)=(.*)$/);
    if (!match || !names.includes(match[1])) continue;
    const [, name, raw] = match;
    const literal = raw.trim().match(/^(?:'([^']*)'|"([^"$`\\]*)"|([^\s'"$`\\;|&<>#()]*))\s*(?:#.*)?$/);
    if (!literal) { dynamic.add(name); continue; }
    dynamic.delete(name);
    values[name] = literal[1] ?? literal[2] ?? literal[3];
  }
  let mode;
  try { mode = statSync(file).mode & 0o777; } catch { mode = undefined; }
  return { file, values, dynamic, mode };
}

function env() {
  const names = ['LINE_CHANNEL_ID', 'LINE_CHANNEL_SECRET', 'LINE_WEBHOOK_LISTEN', 'LINE_WEBHOOK_PATH', 'GC_CITY_NAME', 'GC_API_BASE_URL'];
  const read = readEnvFile(names);
  if (read.missingFile) return finish(2,
    'adapter env file missing or unreadable; use the same GC_LINE_ADAPTER_ENV or GC_SERVICE_SECRETS_DIR as the line service '
    + '(otherwise the GC_CITY_PATH per-city file, then the HOME default)');
  const missing = names.filter((name) => !read.values[name] && !read.dynamic.has(name));
  if (missing.length) return finish(2, `missing adapter env vars: ${missing.join(' ')}`);
  const webhookPath = read.values.LINE_WEBHOOK_PATH;
  if (webhookPath && !/^\/line\/webhook\/[A-Za-z0-9_-]{16,}$/.test(webhookPath)) {
    return finish(2, 'LINE_WEBHOOK_PATH must be /line/webhook/ followed by 16 or more letters, digits, - or _ (value withheld)');
  }
  if (read.mode !== undefined && (read.mode & 0o077) !== 0) return finish(2, 'the adapter env file holds the channel secret and is readable by others; chmod 600 it');
  if (read.dynamic.size) return finish(1, `cannot verify shell expressions without executing them: ${[...read.dynamic].join(' ')}`);
  finish(0, `adapter env vars present: ${names.join(' ')} (values withheld)`);
}

function dependencies() {
  const major = Number(process.versions.node.split('.')[0]);
  if (major < 20) return finish(2, `Node.js 20 or newer is required (found ${process.versions.node})`);
  finish(0, `node ${process.versions.node}; the adapter has no package dependency (plain fetch)`);
}

function runtime() {
  const socketPath = process.env.GC_SERVICE_SOCKET;
  if (!socketPath) return finish(1, 'GC_SERVICE_SOCKET is unset; pass the running service socket path from its startup log to check /healthz');
  if (!path.isAbsolute(socketPath) || Buffer.byteLength(socketPath) >= 104) {
    return finish(2, 'GC_SERVICE_SOCKET must be an absolute Unix socket path shorter than 104 bytes');
  }
  try {
    if (!statSync(socketPath).isSocket()) throw new Error('not a socket');
  } catch { return finish(2, 'GC_SERVICE_SOCKET does not name an existing Unix socket'); }
  let done = false;
  const end = (code, message) => {
    if (done) return;
    done = true;
    clearTimeout(timer);
    finish(code, message);
    request.destroy();
  };
  const request = http.get({ socketPath, path: '/healthz' }, (response) => {
    response.resume();
    response.on('end', () => end(response.statusCode === 200 ? 0 : 2, response.statusCode === 200 ? 'Unix socket /healthz returns 200' : 'Unix socket /healthz did not return 200'));
  });
  const timer = setTimeout(() => end(2, 'Unix socket /healthz timed out'), 2000);
  request.on('error', () => end(2, 'Unix socket /healthz connection failed'));
}

const rows = { env, dependencies, runtime };
const row = rows[process.argv[2]];
if (!row) finish(2, `unknown doctor row: ${process.argv[2] ?? ''}`);
else row();
