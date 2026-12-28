// lock.test.js — one adapter at a time on one state folder: the lock is taken
// before the journal is opened, a second adapter waits for it, and nothing
// about the lock can keep WhatsApp down.
//
// Real adapter processes on one state folder, each with its own socket, as gc
// starts them when the pack's version changes.
//
// Run from whatsapp/adapter: node --test test/lock.test.js

import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { test } from 'node:test';

import { adapterRequest, CITY, rig, sleep, startAdapter, stays, waitFor } from './fakes.js';

const PHONE = '15551234567';
const WAITING = 'waiting for the adapter before me';
const OGG = Buffer.concat([Buffer.from('OggS'), Buffer.alloc(60, 3)]);

// The kernel's own list of a process's open files.
function hasJournalOpen(adapter) {
  const pid = String(adapter.child.pid);
  if (process.platform === 'linux') {
    return fs.readdirSync(`/proc/${pid}/fd`).some((fd) => {
      try { return fs.readlinkSync(`/proc/${pid}/fd/${fd}`).endsWith('/inbound_journal.jsonl'); } catch { return false; }
    });
  }
  return execFileSync('/usr/sbin/lsof', ['-nP', '-a', '-p', pid, '-Fn'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] })
    .includes('/inbound_journal.jsonl');
}

// A rig whose adapters all stay in hand: r.close() ends only the last one.
async function city(t, extra) {
  const r = await rig({ extra });
  const all = [];
  t.after(async () => {
    for (const a of all) await a.kill();
    await r.close();
  });
  r.another = (more = {}) => {
    const socket = path.join(r.dir, `s${all.length}.sock`);
    const adapter = startAdapter({ ...r.env, GC_SERVICE_SOCKET: socket, ...more });
    all.push(adapter);
    adapter.health = () => adapterRequest(socket, 'GET', '/healthz').catch(() => undefined);
    adapter.waits = async () => (await adapter.health())?.headers['x-gc-health'] === 'degraded';
    adapter.runs = async () => { const h = await adapter.health(); return h?.status === 200 && !h.headers['x-gc-health']; };
    adapter.socket = socket;
    adapter.message = (key) => ({
      conversation: { scope_id: CITY, provider: 'whatsapp', account_id: 'dynasty', conversation_id: PHONE, kind: 'dm' },
      text: `the report ${key} is ready`,
      session_id: 's-mayor',
      idempotency_key: key,
    });
    adapter.publish = (key) => adapterRequest(socket, 'POST', '/publish', adapter.message(key));
    return adapter;
  };
  return r;
}

for (const signal of ['SIGTERM', 'SIGKILL']) {
  test(`a second adapter waits, says so, and goes on when the first ends by ${signal}`, { timeout: 90000 }, async (t) => {
    const r = await city(t);
    const first = r.another();
    await waitFor(first.runs, { what: 'the first adapter' });
    assert.ok(hasJournalOpen(first));

    const second = r.another();
    const health = await waitFor(second.health, { what: 'the second adapter\'s health' });
    assert.equal(hasJournalOpen(second), false, 'two adapters have one journal open');
    assert.equal(health.status, 200, 'gc must see no failed start');
    assert.equal(health.headers['x-gc-health'], 'degraded');
    assert.equal(health.headers['x-gc-health-reason'], WAITING);
    // Past two of its tries it still waits, and has touched nothing.
    await stays(second.waits, { forMs: 2500, what: 'the second adapter waiting' });
    assert.equal(hasJournalOpen(second), false);
    assert.equal(r.gc.registrations.length, 1, 'only the first has registered with gc');
    assert.ok(await first.runs(), 'the first is not disturbed');

    first.child.kill(signal);
    await first.exited;
    const ended = Date.now();
    await waitFor(second.runs, { what: 'the second adapter going on' });
    const ms = Date.now() - ended;
    t.diagnostic(`went on ${ms} ms after the first one's end`);
    // One try a second, plus the start itself; the margin is for a busy host.
    assert.ok(ms < 5000, `went on only after ${ms} ms`);
    assert.ok(hasJournalOpen(second));
    r.gw.addText(PHONE, 'wamid.AFTER', 'hello');
    await waitFor(() => r.gc.count('wamid.AFTER') === 1, { what: 'the second adapter delivering' });
  });
}

test('a child of the first adapter that outlives it does not hold the lock', { timeout: 90000 }, async (t) => {
  const r = await city(t, { WHATSAPP_MEDIA_MIN_FREE_BYTES: '0' });
  // The command that writes out a voice note: a real child of the adapter.
  const command = path.join(r.dir, '.local', 'bin', 'voice-text');
  const pidFile = path.join(r.dir, 'child.pid');
  fs.mkdirSync(path.dirname(command), { recursive: true });
  fs.writeFileSync(command, `#!/bin/sh\necho $$ > '${pidFile}.new' && mv '${pidFile}.new' '${pidFile}'\nexec sleep 60\n`, { mode: 0o755 });
  fs.writeFileSync(path.join(r.dir, 'CLAUDE.md'), '# BEGIN teale voice notes\n# END teale voice notes\n');
  r.gw.media.set('media-1', { bytes: OGG, mime: 'audio/ogg' });
  const first = r.another();
  r.gw.addDelivery({
    wa_id: PHONE,
    message: {
      from: PHONE, id: 'wamid.VOICE', timestamp: String(Math.floor(r.clock.now() / 1000)), type: 'audio',
      audio: { id: 'media-1', mime_type: 'audio/ogg; codecs=opus', sha256: crypto.createHash('sha256').update(OGG).digest('base64'), voice: true },
    },
  });
  await waitFor(() => fs.existsSync(pidFile), { what: 'the child of the first adapter' });
  const child = Number(fs.readFileSync(pidFile, 'utf8'));
  t.after(() => { try { process.kill(child, 'SIGKILL'); } catch { /* ended */ } });

  await first.kill();
  process.kill(child, 0); // throws when the child is gone
  const second = r.another();
  await waitFor(second.runs, { what: 'the second adapter' });
  process.kill(child, 0);
  assert.doesNotMatch(second.log(), /another adapter holds/, 'it did not have to wait');
});

test('a send to a waiting adapter is held, and goes out once when its turn comes', { timeout: 90000 }, async (t) => {
  const r = await city(t);
  r.gw.addText(PHONE, 'wamid.OPEN', 'hello');
  const first = r.another();
  await waitFor(() => r.gc.count('wamid.OPEN') === 1, { what: 'the first adapter delivering' });
  const second = r.another({ WHATSAPP_GATEWAY_TIMEOUT_MS: '30000' });
  await waitFor(second.waits, { what: 'the second adapter waiting' });

  let answer;
  const sent = second.publish('key-held').then((a) => { answer = a; });
  // A caller that gives up while it is held.
  const gone = http.request({ socketPath: second.socket, method: 'POST', path: '/publish', headers: { 'Content-Type': 'application/json' } });
  gone.on('error', () => {});
  gone.end(JSON.stringify(second.message('key-gone')));
  await stays(() => !answer, { forMs: 1200, what: 'the send being held' });
  gone.destroy();
  assert.equal(r.gw.sends.length, 0);
  await first.kill();
  await sent;
  await sleep(300);
  assert.equal(answer.status, 200, JSON.stringify(answer.json));
  assert.equal(answer.json.delivered, true);
  assert.deepEqual(r.gw.sends.map((s) => s.text), ['the report key-held is ready']);
});

test('a send held past its time limit is answered as not ready, and never goes out', { timeout: 90000 }, async (t) => {
  const r = await city(t);
  r.gw.addText(PHONE, 'wamid.OPEN', 'hello');
  const first = r.another();
  await waitFor(() => r.gc.count('wamid.OPEN') === 1, { what: 'the first adapter delivering' });
  const second = r.another(); // the rig's limit is 600 ms
  await waitFor(second.waits, { what: 'the second adapter waiting' });

  const from = Date.now();
  const answer = await second.publish('key-late');
  assert.ok(Date.now() - from >= 590, 'held for the whole limit');
  assert.equal(answer.status, 503);
  assert.equal(answer.json.error, `service unavailable: ${WAITING}`);
  await first.kill();
  await waitFor(second.runs, { what: 'the second adapter going on' });
  await sleep(300);
  assert.equal(r.gw.sends.length, 0);
});

// What must never keep WhatsApp down: as before the lock, with one line.
for (const [name, prepare] of [
  ['neither flock nor lockf is on the PATH', (r) => {
    const empty = path.join(r.dir, 'no-programs');
    fs.mkdirSync(empty);
    return { PATH: empty };
  }],
  ['the lock file cannot be opened', (r) => {
    fs.mkdirSync(path.join(r.dir, '.gc', 'whatsapp', 'adapter.lock'), { recursive: true });
    return {};
  }],
]) {
  test(`${name}: the adapter starts all the same and says so once`, { timeout: 90000 }, async (t) => {
    const r = await city(t);
    const env = prepare(r);
    const adapters = [r.another(env), r.another(env)];
    for (const adapter of adapters) {
      await waitFor(adapter.runs, { what: 'an adapter without the lock' });
      assert.ok(hasJournalOpen(adapter));
      assert.equal(adapter.log().match(/starting without the lock/g)?.length, 1, adapter.log());
    }
    r.gw.addText(PHONE, 'wamid.NOLOCK', 'hello');
    await waitFor(() => r.gc.count('wamid.NOLOCK') >= 1, { what: 'a message delivered' });
  });
}
