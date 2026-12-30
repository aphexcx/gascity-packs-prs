// The door through all its parts: the real command (commands/door.sh), gc's proxy,
// and the line's own process as gc starts it (run.sh). The gateway and gc are the
// stand-in of owner-rig.js.

import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';

import { CITY, OWNER, doorRig } from './owner-rig.js';
import { ADAPTER_DIR, adapterRequest, waitFor } from './fakes.js';

test('the owner\'s "close the door" closes it within seconds, and nobody ran a command', async (t) => {
  const r = await doorRig(t);
  const real = () => r.later(Math.floor(Date.now() / 1000) - r.now());
  real();
  const root = path.join(r.dir, '.gc', 'services', 'whatsapp-clients');
  fs.mkdirSync(path.join(root, 'secrets'), { recursive: true });
  fs.writeFileSync(path.join(root, 'secrets', 'env'), `GC_CITY_NAME=${CITY}\nGC_API_BASE_URL=${r.url}\nWHATSAPP_GATEWAY_URL=${r.url}\nWHATSAPP_GATEWAY_CREDENTIAL=c\n`, { mode: 0o600 });
  const socket = path.join(r.dir, 'line.sock');
  const env = { PATH: process.env.PATH, HOME: r.dir, GC_CITY_PATH: r.dir, GC_CITY_NAME: CITY, GC_API_BASE_URL: r.url };
  const child = spawn(path.join(ADAPTER_DIR, 'run.sh'), [], {
    stdio: 'ignore', env: { ...env, GC_SERVICE_NAME: 'whatsapp-clients', GC_SERVICE_STATE_ROOT: root, GC_SERVICE_SECRETS_DIR: path.join(root, 'secrets'), GC_SERVICE_SOCKET: socket },
  });
  const gone = new Promise((resolve) => { child.on('exit', resolve); });
  t.after(async () => { child.kill('SIGKILL'); await gone; });
  await waitFor(async () => (await adapterRequest(socket, 'GET', '/healthz').catch(() => undefined))?.json, { what: 'the line to answer' });
  r.socket = socket;

  // gc's own id for the session that runs the command goes with the question.
  const door = (...args) => new Promise((resolve) => {
    execFile(path.join(ADAPTER_DIR, '..', 'commands', 'door.sh'), args, { env: { ...env, GC_SESSION_ID: 's-7' } }, (err, stdout, stderr) => resolve({ code: err?.code ?? 0, stdout, stderr }));
  });
  r.owner('hello');
  const owner = await door('owner', '--to', `whatsapp/${OWNER}`, '--lang', 'pt');
  assert.deepEqual([owner.code, owner.stderr], [0, ''], owner.stdout);
  const first = await door('open');
  assert.equal(first.code, 0, first.stderr);
  assert.equal(r.s.door.state, 'open');
  real();
  r.owner('pare tudo');
  await waitFor(() => r.s.door.state === 'closed', { what: 'the door to close by itself' });

  assert.equal((await door('open')).code, 0);
  assert.equal(r.s.published[0].session_id, 's-7');
  const waits = await door('open');
  assert.deepEqual([waits.code, waits.stdout], [4, '']);
  assert.match(waits.stderr, /has not answered yet/);
  real();
  r.owner(waits.stderr.match(/the code ([A-Z\d]{4})/)[1]);
  await waitFor(() => r.s.door.state === 'open', { what: 'the door to open by the owner\'s code' });
  assert.equal((await door('close')).code, 0);
  assert.equal(r.s.door.state, 'closed');
});
