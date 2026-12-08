// The process itself: index.js started as a child with its env, on loopback.
// It serves the private listener and the one public route, refuses a bad
// signature, and stops on SIGTERM. No LINE host is reachable from it: its
// LINE API base is a closed loopback port.

import test from 'node:test';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import net from 'node:net';
import path from 'node:path';

import { CHANNEL_ID, CITY, SECRET, TEST_DIR, signed, tempDir, waitFor } from './fakes.js';

function freePort() {
  return new Promise((resolve, reject) => {
    const probe = net.createServer();
    probe.once('error', reject);
    probe.listen(0, '127.0.0.1', () => { const { port } = probe.address(); probe.close(() => resolve(port)); });
  });
}

const WEBHOOK_PATH = '/line/webhook/boot-test-0123456789';

function start(env) {
  const child = spawn(process.execPath, [path.join(TEST_DIR, '..', 'src', 'index.js')], {
    env: { PATH: process.env.PATH, HOME: tempDir('line-home-'), ...env },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let output = '';
  child.stdout.on('data', (chunk) => { output += chunk; });
  child.stderr.on('data', (chunk) => { output += chunk; });
  const exited = new Promise((resolve) => child.once('exit', (code) => resolve(code)));
  return { child, exited, output: () => output };
}

test('the process boots, serves its two listeners apart, refuses a bad signature, and stops on SIGTERM', async (t) => {
  const [internalPort, webhookPort] = [await freePort(), await freePort()];
  const run = start({
    GC_CITY_NAME: CITY,
    GC_API_BASE_URL: 'http://127.0.0.1:9',
    REGISTER_ON_START: 'false',
    LISTEN_INTERNAL: `127.0.0.1:${internalPort}`,
    LINE_STATE_DIR: tempDir('line-boot-'),
    LINE_MEDIA_DIR: tempDir('line-boot-media-'),
    LINE_CHANNEL_ID: CHANNEL_ID,
    LINE_CHANNEL_SECRET: SECRET,
    LINE_API_BASE_URL: 'http://127.0.0.1:9',
    LINE_DATA_API_BASE_URL: 'http://127.0.0.1:9',
    LINE_WEBHOOK_LISTEN: `127.0.0.1:${webhookPort}`,
    LINE_WEBHOOK_PATH: WEBHOOK_PATH,
    LINE_TICK_MS: '50',
  });
  t.after(() => run.child.kill('SIGKILL'));
  const internal = `http://127.0.0.1:${internalPort}`;
  const webhook = `http://127.0.0.1:${webhookPort}`;
  await waitFor(async () => { try { return (await fetch(`${internal}/healthz`)).status === 200; } catch { return false; } }, `the adapter to answer /healthz (${run.output()})`, 15000);

  const health = await (await fetch(`${internal}/healthz`)).json();
  assert.deepEqual(health, { ok: true, city: CITY, account: 'main', push: true, never_silent: false });

  const check = signed('empty.json');
  const post = (base, route, headers) => fetch(base + route, { method: 'POST', body: check.raw, headers }).then((r) => r.status);
  assert.equal(await post(webhook, WEBHOOK_PATH, { 'x-line-signature': check.signature }), 200);
  assert.equal(await post(webhook, WEBHOOK_PATH, { 'x-line-signature': signed('empty.json', undefined, 'another-secret').signature }), 401);
  assert.equal(await post(webhook, WEBHOOK_PATH, {}), 401);
  // The public listener serves no private route, and the private one no webhook.
  assert.equal((await fetch(`${webhook}/status`)).status, 404);
  assert.equal(await post(webhook, '/publish', { 'x-line-signature': check.signature }), 404);
  assert.equal(await post(internal, WEBHOOK_PATH, { 'x-line-signature': check.signature }), 404);

  const status = await (await fetch(`${internal}/status`)).json();
  assert.equal(status.inbound.webhooks, 1);
  assert.equal(status.inbound.signatures_refused, 2);
  assert.doesNotMatch(run.output(), new RegExp(WEBHOOK_PATH), 'the webhook path is not logged');
  assert.doesNotMatch(run.output(), new RegExp(SECRET), 'the channel secret is not logged');

  run.child.kill('SIGTERM');
  assert.equal(await run.exited, 0);
});

test('the process refuses to start without its required names, on a short webhook path, or on a LINE base that is not loopback', async () => {
  const base = {
    GC_CITY_NAME: CITY, GC_API_BASE_URL: 'http://127.0.0.1:9', REGISTER_ON_START: 'false',
    LINE_STATE_DIR: tempDir('line-boot-'), LINE_CHANNEL_ID: CHANNEL_ID, LINE_CHANNEL_SECRET: SECRET,
    LINE_WEBHOOK_LISTEN: '127.0.0.1:1', LINE_WEBHOOK_PATH: WEBHOOK_PATH,
  };
  const cases = [
    [{ ...base, LINE_CHANNEL_SECRET: '' }, /missing required env vars: LINE_CHANNEL_SECRET/],
    [{ ...base, LINE_WEBHOOK_PATH: '/line/webhook/short' }, /LINE_WEBHOOK_PATH must be/],
    [{ ...base, LINE_PUSH: 'false' }, /LINE_PUSH must be on or off/],
    [{ ...base, LINE_API_BASE_URL: 'https://elsewhere.invalid' }, /only be http on loopback/],
  ];
  for (const [env, message] of cases) {
    const run = start(env);
    assert.equal(await run.exited, 1, run.output());
    assert.match(run.output(), message);
    assert.doesNotMatch(run.output(), new RegExp(SECRET));
  }
});
