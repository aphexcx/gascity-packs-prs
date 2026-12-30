// clients.test.js — a clients' line (the pack whatsapp-clients) beside the
// Dynasty number's: both adapters are real processes in one city folder,
// started from their pack.toml with the environment gc gives a service. The
// supervisor's own environment is the same for both, and here it holds the
// Dynasty number's values.

import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { test } from 'node:test';

import { createListener, createWaitingListener } from '../src/clients.js';
import { conversationRef, createGcClient } from '../src/gc.js';
import {
  ADAPTER_DIR, CITY, CREDENTIAL, adapterRequest, createTestClock, sleep, startFakeGateway, startFakeGc, stays, tempDir, waitFor,
} from './fakes.js';

const PACKS = path.resolve(ADAPTER_DIR, '..', '..');
const CLIENTS_CREDENTIAL = 'cred-clients-0123456789';
const OWNER = '15550100001';
const CLIENT = '15550100002';
const GONE = '15550100003';
const LATE = '15550100004';
const WAITING = 'waiting for the adapter before me';

// name and command of the one service in a pack.toml
function serviceOf(pack) {
  const toml = fs.readFileSync(path.join(PACKS, pack, 'pack.toml'), 'utf8').split('[[service]]');
  assert.equal(toml.length, 2, `${pack} has one service`);
  return { name: toml[1].match(/^name = "(.+)"$/m)[1], command: toml[1].match(/^command = \["(.+)"\]$/m)[1] };
}

function filesUnder(dir) {
  if (!fs.existsSync(dir)) return {};
  return Object.fromEntries(fs.readdirSync(dir, { recursive: true, withFileTypes: true })
    .filter((e) => e.isFile())
    .map((e) => path.join(e.parentPath, e.name))
    .map((f) => [path.relative(dir, f), fs.readFileSync(f, 'utf8')]));
}

// One city with both services; nothing runs before start().
async function twoLines(t, { clientsSettings = {}, settings = (own) => own } = {}) {
  const dir = tempDir();
  const clock = createTestClock(dir);
  const dynasty = await startFakeGateway({ clock });
  const clients = await startFakeGateway({ clock });
  clients.credential = CLIENTS_CREDENTIAL;
  const gc = await startFakeGc({ clock });
  const mailed = path.join(dir, 'gc-was-called');
  const gcBin = path.join(dir, 'gc');
  fs.writeFileSync(gcBin, `#!/bin/sh\necho "$@" >> '${mailed}'\n`, { mode: 0o755 });

  const root = (name) => path.join(dir, '.gc', 'services', name);
  const write = (name, values) => {
    fs.mkdirSync(path.join(root(name), 'secrets'), { recursive: true });
    const file = path.join(root(name), 'secrets', 'env');
    fs.writeFileSync(file, Object.entries(values).map(([k, v]) => `${k}='${v}'\n`).join(''), { mode: 0o600 });
    return file;
  };
  const common = { GC_CITY_NAME: CITY, GC_API_BASE_URL: gc.url, WHATSAPP_TEST_CLOCK: clock.file };
  const ownersFile = write('whatsapp', {
    ...common, WHATSAPP_GATEWAY_URL: dynasty.url, WHATSAPP_GATEWAY_CREDENTIAL: CREDENTIAL,
    WHATSAPP_TICK_MS: '10', WHATSAPP_POLL_MS: '0', WHATSAPP_HELD_CONNECTION: 'off',
  });
  const settle = (more) => write('whatsapp-clients', settings({
    ...common, WHATSAPP_GATEWAY_URL: clients.url, WHATSAPP_GATEWAY_CREDENTIAL: CLIENTS_CREDENTIAL, ...clientsSettings, ...more,
  }));
  settle();

  const running = [];
  const start = (pack, ambient = {}, own = '') => {
    const { name, command } = serviceOf(pack);
    const socket = path.join(dir, `${name}${own}.sock`);
    const out = [];
    const child = spawn(path.resolve(PACKS, pack, command), [], {
      cwd: path.join(PACKS, pack),
      stdio: ['ignore', 'pipe', 'pipe'],
      env: {
        PATH: process.env.PATH, HOME: dir, GC_BIN: gcBin,
        GC_WHATSAPP_ADAPTER_ENV: ownersFile, WHATSAPP_GATEWAY_URL: dynasty.url, WHATSAPP_GATEWAY_CREDENTIAL: CREDENTIAL,
        WHATSAPP_STATE_DIR: path.join(dir, '.gc', 'whatsapp'), NEVER_SILENT: 'on',
        ...ambient,
        GC_CITY_PATH: dir, GC_SERVICE_NAME: name, GC_SERVICE_STATE_ROOT: root(name),
        GC_SERVICE_SECRETS_DIR: path.join(root(name), 'secrets'), GC_SERVICE_SOCKET: socket,
        GC_SERVICE_URL_PREFIX: `/v0/city/${CITY}/svc/${name}`,
      },
    });
    child.stdout.on('data', (d) => out.push(String(d)));
    child.stderr.on('data', (d) => out.push(String(d)));
    const exited = new Promise((resolve) => child.on('exit', (code, signal) => resolve({ code, signal })));
    const line = {
      gone: () => Promise.race([exited, new Promise((_, no) => { setTimeout(no, 20000, new Error(`${name} still runs`)).unref(); })]),
      log: () => out.join(''),
      ask: (method, route, body) => adapterRequest(socket, method, route, body),
      up: () => waitFor(async () => (await line.ask('GET', '/healthz').catch(() => undefined))?.json, { what: `${name} to answer /healthz: ${line.log()}` }),
      stop: (signal = 'SIGTERM') => { child.kill(signal); return exited; },
    };
    running.push(() => line.stop('SIGKILL'));
    return line;
  };
  t.after(async () => {
    for (const stop of running) await stop();
    for (const fake of [dynasty, clients, gc]) await fake.close();
    fs.rmSync(dir, { recursive: true, force: true });
  });
  return { dir, clock, dynasty, clients, gc, start, root, settle, gcCalls: () => (fs.existsSync(mailed) ? fs.readFileSync(mailed, 'utf8') : '') };
}

test('side by side: the owner reaches the mayor as before; a client\'s message goes into the line\'s own folder, and gc hears only that somebody waits', async (t) => {
  const city = await twoLines(t, { clientsSettings: { WHATSAPP_POLL_MS: '20' } });
  const plain = city.clients.windowFor;
  city.clients.windowFor = (id) => ({ ...plain(id), whose: 'assistant', refused: null });
  const waiting = city.clients.addText(CLIENT, 'wamid.client-1', 'What does it cost?');
  const heard = city.dynasty.addText(OWNER, 'wamid.owner-1', 'Good morning');
  const owners = city.start('whatsapp');
  const clients = city.start('whatsapp-clients');
  assert.equal((await clients.up()).waiting, undefined, 'no line waits for the other one');
  await waitFor(() => !city.dynasty.held(heard), { what: 'the owner\'s message to be acknowledged' });
  assert.equal(city.gc.count('wamid.owner-1'), 1);
  await waitFor(() => city.gc.registrations.length, { what: 'the registration' });
  assert.deepEqual([...new Set(city.gc.registrations.map((r) => r.account_id))], ['dynasty']);

  // The owners' line is stopped: from here on every trace is the other line's.
  await owners.stop();
  const folder = filesUnder(path.join(city.dir, '.gc', 'whatsapp'));
  assert.ok(Object.keys(folder).length, 'the owners\' line keeps files');
  const asked = [city.dynasty.requests.length, city.gc.requests.length];
  await waitFor(() => !city.clients.held(waiting), { what: 'the client\'s message to be confirmed' });
  assert.match(Object.values(filesUnder(path.join(city.root('whatsapp-clients'), 'data', 'talk'))).join(), /What does it cost\?/);
  await stays(() => city.dynasty.requests.length === asked[0] && city.gc.requests.length === asked[1], { what: 'silence at the Dynasty gateway and, for a minute, at gc' });
  city.clock.advance(60 * 1000);
  await waitFor(() => city.gc.posts.length === 2, { what: 'the wake' });
  assert.deepEqual(city.gc.posts[1].message.conversation, conversationRef(CITY, 'people-wait', 'clients'));
  assert.equal(city.dynasty.requests.length, asked[0]);
  assert.deepEqual(filesUnder(path.join(city.dir, '.gc', 'whatsapp')), folder);
  assert.deepEqual(city.gc.pastes.map((p) => p.session), ['s-mayor', 's-clients'], 'the owner\'s message to the owner\'s session, the wake to the clients\' own');
  // The stand-in for gc keeps each message with its text, as the owner's shows.
  const told = JSON.stringify([city.gc.posts, city.gc.outbound, city.gc.requests, city.gc.binds]);
  assert.ok(told.includes('Good morning'), told);
  for (const theirs of ['What does it cost?', 'wamid.client-1', CLIENT]) assert.ok(!told.includes(theirs) && !clients.log().includes(theirs), theirs);
  assert.equal(owners.log().includes(CLIENTS_CREDENTIAL) || clients.log().includes(CREDENTIAL), false);
});

test('a box with one line gets no file and no folder of a clients\' line', async (t) => {
  const city = await twoLines(t);
  fs.rmSync(city.root('whatsapp-clients'), { recursive: true });
  const owners = city.start('whatsapp');
  await owners.up();
  await waitFor(() => city.gc.registrations.length, { what: 'the registration' });
  assert.deepEqual(fs.readdirSync(city.dir, { recursive: true }).filter((f) => f.includes('clients')), []);
});

test('no owners\' keeper and no never-silent on a clients\' line, whatever its settings and files say', async (t) => {
  const city = await twoLines(t, {
    clientsSettings: { NEVER_SILENT: 'on', WHATSAPP_KEEPER_UPDATE_HOUR: '10', WHATSAPP_ROUTE_AGENT: 'mayor', WHATSAPP_TICK_MS: '10', WHATSAPP_POLL_MS: '20' },
  });
  // An owner who asked for the daily update, in both folders, and a mayor who is down.
  const row = { consent: true, consent_at: '2026-11-01T00:00:00.000Z', last_inbound_at: '2026-11-04T14:00:00.000Z', window_closes_at: '2026-11-05T13:58:00.000Z' };
  for (const folder of [path.join(city.dir, '.gc', 'whatsapp'), path.join(city.root('whatsapp-clients'), 'data')]) {
    fs.mkdirSync(folder, { recursive: true });
    fs.writeFileSync(path.join(folder, 'keeper.json'), JSON.stringify({ version: 1, conversations: { [CLIENT]: row }, invites: {} }));
  }
  fs.writeFileSync(path.join(city.dir, '.gc', 'mayor-health.json'), JSON.stringify({ state: 'session_down', since: '2026-11-04T14:00:00Z', checked_at: '2026-11-04T15:00:00Z' }));
  city.clients.addText(CLIENT, 'wamid.client-2', 'Hello?');
  const clients = city.start('whatsapp-clients');
  await clients.up();
  for (let hour = 0; hour < 26; hour += 1) { city.clock.advance(60 * 60 * 1000); await sleep(40); }
  // It takes what came in, looks how its door stands, and does nothing else at the
  // gateway. (This stand-in does not say that anybody may be answered, so nobody waits.)
  const TAKES = new Set(['GET /v1/inbox', 'POST /v1/inbox/ack', 'GET /v1/window', 'GET /v1/door']);
  const more = () => city.clients.requests.filter((r) => !TAKES.has(r.route));
  assert.ok(city.clients.requests.length > 20);
  assert.deepEqual(city.gc.requests, []);
  assert.deepEqual(more(), []);
  assert.equal(city.gcCalls(), '');
  // Nor can anybody ask for it, or send by the owners' roads.
  for (const [route, body] of [
    ['/consent', { conversation_id: CLIENT, on: true }], ['/hours', { conversation_id: CLIENT, hours: 'Mon-Fri 09:00-18:00', tz: 'UTC' }],
    ['/invite', { proactive_consent: true }], ['/publish-update', { to: CLIENT, text: 'News' }],
    ['/publish', { session_id: 's-1', conversation: { conversation_id: CLIENT }, text: 'Hi' }],
    ['/react', { session_id: 's-1', conversation: { conversation_id: CLIENT }, message_id: 'wamid.client-2', emoji: '👍' }],
    ['/inbound/resolve', { rid: 'wamid.client-2', as: 'dead' }], ['/inbound/clear-gap', { conversation_id: CLIENT }],
  ]) assert.equal((await clients.ask('POST', route, body)).status, 404, route);
  assert.deepEqual(more(), []);
});

test('the clients\' line says who it is, that its gateway knows it, and since when it takes messages', async (t) => {
  const city = await twoLines(t);
  const clients = city.start('whatsapp-clients');
  const { gateway_auth: auth, ...who } = await clients.up();
  assert.deepEqual([who, ['not tried', 'ok'].includes(auth)], [{ ok: true, line: 'clients', city: CITY }, true]);
  const status = async () => (await clients.ask('GET', '/status')).json;
  await waitFor(async () => (await status()).took, { what: 'the first look at the gateway' });
  assert.deepEqual(await status(), {
    line: 'clients', health: { ok: true, line: 'clients', city: CITY, gateway_auth: 'ok' }, taking: true, took: Math.floor(city.clock.now() / 1000),
    stuck: 0, people: 0, unread: 0, since: null, wake: { form: 1, last: 0, count: 0, tried: 0 },
    door: null, door_error: 'not_ours', waiting: { count: 0, since: null, spent: 0, missed: 0, unwoken: 0 }, // the stand-in gateway has no door
    owed: { count: 0, since: null }, owner: null,
  });
  const { code } = await clients.stop();
  assert.equal(code, 0);
});

test('a second stop signal changes nothing: the request that is being answered still gets its answer', async (t) => {
  const city = await twoLines(t);
  const clients = city.start('whatsapp-clients');
  await clients.up();
  const request = net.connect(path.join(city.dir, 'whatsapp-clients.sock'));
  let answer = '';
  request.on('data', (d) => { answer += d; }).on('error', () => {});
  request.write('GET /healthz HTTP/1.1\r\nHost: adapter\r\n');
  await sleep(50);
  const stopped = clients.stop();
  await waitFor(() => clients.log().includes('SIGTERM: stopping'), { what: 'the first signal to be taken' });
  void clients.stop();
  await sleep(150);
  request.write('\r\n');
  assert.equal((await stopped).code, 0);
  assert.match(answer, /^HTTP\/1\.1 200 /);
  assert.equal(clients.log().split('SIGTERM: stopping').length, 2, clients.log());
});

test('what a command has just learned of a chat outlives a stop before the next turn: the office\'s stays shut after a day, one given back stays open', async (t) => {
  for (const words of [['office_chat'], ['office_chat', null]]) {
    const city = await twoLines(t, { clientsSettings: { WHATSAPP_POLL_MS: '600000' } }); // one turn at the start, and no other
    const plain = city.clients.windowFor;
    let refused;
    city.clients.windowFor = (id) => ({ ...plain(id), refused });
    const message = city.clients.addText(CLIENT, 'wamid.client-1', 'What does it cost?');
    const talk = async (line) => { const { json } = await line.ask('POST', '/talk', { chat: 'p-0002' }); return [json.refused, json.lines.length]; };
    for (const word of words) {
      refused = word;
      const clients = city.start('whatsapp-clients');
      await clients.up();
      await waitFor(() => !city.clients.held(message), { what: 'the client\'s message to be confirmed' });
      assert.deepEqual(await talk(clients), [word, word ? 0 : 1]);
      assert.equal((await clients.stop()).code, 0);
    }
    city.clock.advance(24 * 60 * 60 * 1000);
    city.clients.bound.delete(CLIENT); // the gateway lists nobody after a day
    const later = city.start('whatsapp-clients');
    await later.up();
    assert.deepEqual(await talk(later), words.at(-1) ? ['office_chat', 0] : ['window_closed', 1]);
  }
});

// The pack moves to another commit: gc starts the new process while the old one still
// runs, each on a socket of its own. The new one has its own way to the same gateway,
// which counts what it asks and lets nothing through before it is opened.
async function moving(t) {
  const city = await twoLines(t, { clientsSettings: { WHATSAPP_POLL_MS: '20' } });
  const plain = city.clients.windowFor;
  city.clients.windowFor = (id) => ({ ...plain(id), whose: 'assistant', refused: null });
  const way = { asked: [], open: false };
  const server = http.createServer((req, res) => {
    way.asked.push(`${req.method} ${new URL(req.url, 'http://way').pathname}`);
    if (!way.open) { res.writeHead(503).end('{}'); return; }
    req.pipe(http.request(city.clients.url + req.url, { method: req.method, headers: req.headers }, (r) => { r.pipe(res.writeHead(r.statusCode, r.headers)); }).on('error', () => res.destroy()));
  });
  await new Promise((resolve) => { server.listen(0, '127.0.0.1', resolve); });
  t.after(() => { server.closeAllConnections(); server.close(); });
  const takes = async (...them) => {
    const ids = them.map((id) => city.clients.addText(id, `wamid.${id}`, 'What does it cost?'));
    await waitFor(() => ids.every((id) => !city.clients.held(id)), { what: 'the messages to be confirmed' });
  };
  const old = city.start('whatsapp-clients');
  await old.up();
  await takes(CLIENT, GONE);
  city.settle({ WHATSAPP_GATEWAY_URL: `http://127.0.0.1:${server.address().port}` });
  const next = city.start('whatsapp-clients', {}, '-next');
  await next.up();
  return { city, way, takes, old, next };
}

test('when the pack moves, no client who writes in those seconds is lost, and nobody comes back whom the owner had forgotten', async (t) => {
  const { city, way, takes, old, next } = await moving(t);
  await takes(LATE);
  assert.equal((await old.ask('POST', '/forget', { chat: 'p-0003' })).json.forgotten, 1);
  assert.equal((await old.stop()).code, 0);
  way.open = true;
  const turns = () => way.asked.filter((r) => r === 'GET /v1/inbox').length;
  const two = async () => { const before = turns(); await waitFor(() => turns() > before + 2, { what: 'two more turns of the new process' }); };
  await two();
  city.clock.advance(61 * 1000);
  await waitFor(() => city.gc.posts.length, { what: 'the wake' });
  await two();
  const { json } = await next.ask('GET', '/people');
  assert.deepEqual(json.people.map((p) => p.chat).sort(), ['p-0002', 'p-0004']);
  assert.deepEqual(city.gc.posts.map((p) => p.text.split(' wait ')[0]), ['2 people']);
  const kept = JSON.parse(fs.readFileSync(path.join(city.root('whatsapp-clients'), 'data', 'people.json'), 'utf8')).people;
  assert.deepEqual(Object.values(kept).map((p) => [p.number, p.told?.times]).sort(), [[CLIENT, 1], [LATE, 1]]);
});

test('while the process before it runs, a new one says that it waits, asks the gateway for nothing, and keeps a command until its turn', async (t) => {
  const { way, old, next } = await moving(t);
  way.open = true;
  const health = () => next.ask('GET', '/healthz');
  const { status, headers, json } = await health();
  assert.deepEqual([status, headers['x-gc-health'], headers['x-gc-health-reason'], json], [200, 'degraded', WAITING, { ok: true, line: 'clients', city: CITY, waiting: WAITING }]);
  let answer;
  const asked = next.ask('GET', '/people').then((a) => { answer = a; });
  // Past two of its tries for the lock.
  await stays(async () => !answer && !way.asked.length && (await health()).headers['x-gc-health'] === 'degraded', { forMs: 2500, what: 'the new process waiting' });
  assert.equal((await old.ask('GET', '/healthz')).json.gateway_auth, 'ok', 'the old one is not disturbed');
  await old.stop('SIGKILL'); // however it ends
  await asked;
  assert.deepEqual([answer.status, answer.json.people.length], [200, 2]);
  assert.equal((await health()).headers['x-gc-health'], undefined);
  assert.equal((await next.stop()).code, 0);
});

test('a lock that cannot be had keeps no line down: it starts, and says so in its log', async (t) => {
  const city = await twoLines(t);
  fs.mkdirSync(path.join(city.root('whatsapp-clients'), 'data', 'adapter.lock'), { recursive: true });
  const message = city.clients.addText(CLIENT, 'wamid.client-1', 'What does it cost?');
  const clients = city.start('whatsapp-clients');
  assert.equal((await clients.up()).waiting, undefined);
  await waitFor(() => !city.clients.held(message), { what: 'the client\'s message to be confirmed' });
  assert.match(clients.log(), /starting without the lock/);
});

test('a command that came while the line waited is answered in its turn, refused after its time, and dropped when its caller has gone', { timeout: 30000 }, async (t) => {
  const dir = tempDir();
  const socket = path.join(dir, 's.sock');
  let run;
  const running = new Promise((resolve) => { run = resolve; });
  const did = [];
  const waiting = { long: createWaitingListener({ running, holdMs: 20000, city: CITY }), short: createWaitingListener({ running, holdMs: 100, city: CITY }) };
  let hold = 'short';
  const server = http.createServer((req, res) => waiting[hold](req, res));
  await new Promise((resolve) => { server.listen(socket, resolve); });
  t.after(() => { server.closeAllConnections(); server.close(); fs.rmSync(dir, { recursive: true, force: true }); });
  assert.deepEqual(await adapterRequest(socket, 'POST', '/did', { n: 1 }).then(({ status, json }) => [status, json]), [503, { error: `service unavailable: ${WAITING}` }]);
  hold = 'long';
  const kept = adapterRequest(socket, 'POST', '/did', { n: 2 });
  const gone = ['POST', 'GET'].map((method) => http.request({ socketPath: socket, method, path: '/did', headers: { 'Content-Type': 'application/json' } }).on('error', () => {}));
  gone[0].end(JSON.stringify({ n: 3 }));
  gone[1].end();
  await sleep(200);
  for (const request of gone) request.destroy();
  await sleep(100);
  const doIt = async ({ n } = {}) => { did.push(n); return { status: 200, json: { n } }; };
  run(createListener({ 'POST /did': doIt, 'GET /did': doIt }));
  assert.deepEqual((await kept).json, { n: 2 });
  await sleep(100);
  assert.deepEqual(did, [2]);
});

test('a clients\' line without a credential of its own is not enrolled, though the environment holds the Dynasty number\'s', async (t) => {
  const city = await twoLines(t, { settings: ({ WHATSAPP_GATEWAY_CREDENTIAL, ...rest }) => rest });
  const clients = city.start('whatsapp-clients');
  assert.equal((await clients.up()).gateway_auth, 'not enrolled');
});

test('a clients\' line does not start without its settings, nor at the Dynasty number\'s gateway', async (t) => {
  for (const [wrong, words] of [
    [{ GC_CITY_PATH: '' }, 'GC_CITY_PATH'],
    [{ WHATSAPP_GATEWAY_URL: '' }, 'WHATSAPP_GATEWAY_URL'],
    [{ GC_CITY_NAME: '' }, 'GC_CITY_NAME'],
    [{ GC_API_BASE_URL: '' }, 'GC_API_BASE_URL'],
    [{ WHATSAPP_GATEWAY_URL: 'not an address' }, 'WHATSAPP_GATEWAY_URL is not an address'],
    [{ WHATSAPP_GATEWAY_URL: 'https://whatsapp.dynasty.computer' }, 'the Dynasty number\'s gateway'],
    [{ WHATSAPP_GATEWAY_URL: 'https://WhatsApp.Dynasty.Computer.:443/' }, 'the Dynasty number\'s gateway'],
  ]) {
    const city = await twoLines(t, { clientsSettings: wrong });
    const clients = city.start('whatsapp-clients');
    assert.equal((await clients.gone()).code, 1, JSON.stringify(wrong));
    assert.ok(clients.log().includes(words), clients.log());
  }
});

test('a clients\' line without its settings file names that file and the command that writes it, and reads no other', async (t) => {
  const city = await twoLines(t);
  const file = path.join(city.root('whatsapp-clients'), 'secrets', 'env');
  fs.rmSync(file);
  const clients = city.start('whatsapp-clients');
  assert.equal((await clients.gone()).code, 1);
  assert.ok(clients.log().includes(file), clients.log());
  assert.ok(clients.log().includes('gc whatsapp enroll --line clients'), clients.log());
  assert.ok(!clients.log().includes('dynasty'), clients.log());
});

test('a route of the clients\' line gets the request\'s JSON and answers its own; what it cannot read or do is an error, not a stop', async (t) => {
  const server = http.createServer(createListener({
    'POST /echo': async (body) => ({ status: 200, json: { got: body } }),
    'POST /refuse': async () => { throw Object.assign(new Error('the door is closed'), { status: 403 }); },
    'POST /break': async () => { throw new Error('a fault'); },
  }));
  const dir = tempDir();
  const socket = path.join(dir, 's.sock');
  await new Promise((resolve) => server.listen(socket, resolve));
  t.after(() => { server.close(); fs.rmSync(dir, { recursive: true, force: true }); });
  const ask = async (route, body) => { const { status, json } = await adapterRequest(socket, 'POST', route, body); return { status, json }; };
  assert.deepEqual(await ask('/echo', { a: 1 }), { status: 200, json: { got: { a: 1 } } });
  assert.deepEqual(await ask('/refuse', {}), { status: 403, json: { error: 'the door is closed' } });
  assert.deepEqual(await ask('/break', {}), { status: 500, json: { error: 'a fault' } });
  assert.equal((await ask('/nothing', {})).status, 404);
  const raw = await new Promise((resolve) => {
    http.request({ socketPath: socket, method: 'POST', path: '/echo' }, (res) => { res.resume(); resolve(res.statusCode); }).end('{"a":');
  });
  assert.equal(raw, 400);
  assert.equal(await new Promise((resolve) => {
    const req = http.request({ socketPath: socket, method: 'POST', path: '/echo' }, (res) => { res.resume(); resolve(res.statusCode); });
    req.on('error', () => resolve('cut'));
    req.end(JSON.stringify({ a: 'x'.repeat(1024 * 1024) }));
  }), 413);
  assert.deepEqual(await ask('/echo', { still: 'here' }), { status: 200, json: { got: { still: 'here' } } });
});

test('gc is asked about the account a client is made for; without one it is the Dynasty number\'s, as before', async () => {
  const asked = [];
  const fetchImpl = async (url) => { asked.push(new URL(url).searchParams.get('account_id')); return new Response('{}', { status: 200 }); };
  const client = (account) => createGcClient({ base: 'http://gc.invalid', city: CITY, fetchImpl, ...account });
  for (const account of [{}, { account: 'clients' }]) {
    await client(account).transcript({ scopeId: CITY, conversationId: 'c-1' });
    await client(account).messageReceipt('c-1', 'pm-1');
  }
  assert.deepEqual(asked, ['dynasty', 'dynasty', 'clients', 'clients']);
  assert.equal(conversationRef(CITY, 'c-1').account_id, 'dynasty');
  assert.deepEqual(conversationRef(CITY, 'c-1', 'clients'), { scope_id: CITY, provider: 'whatsapp', account_id: 'clients', conversation_id: 'c-1', kind: 'dm' });
});
