import test from 'node:test';
import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { once } from 'node:events';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { fixture } from './fake.mjs';

// The service and the doctor are started as gc starts them, with the names that gc gives and no
// others. Nothing here can read or send: the city and the home are made up and hold no imsg-line,
// the API is a stand-in on the loopback, and the gc on PATH only writes to a file.
const pack = fileURLToPath(new URL('../../', import.meta.url));
const mount = '/v0/city/fixture/svc/imessage';
const rows = { platform: 'green', store: 'red', scripting: 'green', account: 'green', wire: 'green',
  activity: 'yellow', backlog: 'green', caps: 'green', storeCause: 'program-missing' };

async function city(t, { canned } = {}) {
  const f = fixture(t);
  const at = (...names) => path.join(f.dir, ...names);
  const home = at('.gc', 'imessage');
  fs.mkdirSync(home, { recursive: true, mode: 0o700 });
  for (const name of ['pin', 'policy']) f.write('.gc/imessage/' + name, f[name]);
  fs.mkdirSync(at('bin'));
  fs.symlinkSync(process.execPath, at('bin', 'node'));
  fs.writeFileSync(at('bin', 'gc'), '#!/bin/sh\necho "$@" >> "' + at('gc-calls') + '"\n', { mode: 0o700 });

  const socket = at('s.sock');
  const asked = [];
  const server = http.createServer(async (req, res) => {
    let body = '';
    for await (const part of req) body += part;
    asked.push({ call: req.method + ' ' + req.url, body });
    if (!req.url.startsWith(mount)) return res.end('{}');
    if (canned) return res.end(JSON.stringify(canned));
    // gc hands a call for the service on to its socket.
    const call = http.request({ socketPath: socket, path: req.url.slice(mount.length), method: req.method },
      answer => { res.writeHead(answer.statusCode); answer.pipe(res); });
    call.on('error', () => { res.writeHead(502); res.end('{}'); });
    call.end(body);
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => server.close());
  const api = 'http://127.0.0.1:' + server.address().port;
  f.write('.gc/imessage/gc', { city: 'fixture', api });

  const given = { PATH: at('bin') + ':/usr/bin:/bin', HOME: at('home'), GC_CITY: f.dir, GC_CITY_PATH: f.dir,
    GC_CITY_RUNTIME_DIR: at('.gc', 'runtime'), GC_CONTROL_DISPATCHER_TRACE_DEFAULT: at('.gc', 'runtime', 'trace') };
  const state = at('.gc', 'services', 'imessage');
  const service = { ...given, GC_SERVICE_NAME: 'imessage', GC_SERVICE_STATE_ROOT: state,
    GC_SERVICE_SECRETS_DIR: path.join(state, 'secrets'), GC_SERVICE_RUN_ROOT: path.join(state, 'run'),
    GC_SERVICE_SOCKET: socket, GC_SERVICE_URL_PREFIX: mount, GC_SERVICE_PUBLIC_URL: '',
    GC_SERVICE_VISIBILITY: 'private', GC_PUBLISHED_SERVICES_DIR: at('.gc', 'services', '.published') };
  const doctor = { ...given, GC_PACK_STATE_DIR: at('.gc', 'runtime', 'packs', 'imessage'), GC_PACK_DIR: pack };
  return { f, at, api, asked, socket, service, doctor,
    settings: value => f.write('.gc/imessage/gc', value) };
}

function start(env) {
  const child = spawn('./adapter/run.sh', { cwd: pack, env, stdio: ['ignore', 'pipe', 'pipe'] });
  const service = { said: '', over: false };
  for (const stream of [child.stdout, child.stderr]) stream.on('data', part => { service.said += part; });
  service.end = once(child, 'close').then(([code]) => { service.over = true; return code; });
  service.stop = () => { child.kill('SIGKILL'); return service.end; };
  return service;
}

// How a refused start ends. A service that goes on instead is stopped and has no code.
async function refusal(env) {
  const service = start(env);
  const late = setTimeout(service.stop, 30000);
  const code = await service.end;
  clearTimeout(late);
  return [code, service.said];
}

// Tries again until it works. A service that has ended says at once why.
async function until(service, work) {
  for (let i = 0; ; i++) {
    if (service.over) assert.fail('the service ended: ' + service.said);
    try { return await work(); } catch (e) { if (i === 300) throw e; }
    await delay(100);
  }
}

async function health(socket) {
  const call = http.get({ socketPath: socket, path: '/healthz' });
  const [answer] = await once(call, 'response');
  let body = '';
  for await (const part of answer) body += part;
  return [answer.statusCode, Object.keys(JSON.parse(body))];
}

// A doctor script asks for a Mac before it asks for anything else. On another machine that answer
// is checked, and the same row is read one level lower.
async function row(c, name, env = c.doctor) {
  const { code, stdout } = await promisify(execFile)(path.join(pack, 'doctor', 'check-' + name + '.sh'), [],
    { cwd: pack, env }).then(done => ({ ...done, code: 0 }), failed => failed);
  if (process.platform === 'darwin') return [code, stdout];
  assert.deepEqual([code, stdout], [2, 'Red. This service requires a Mac.\n']);
  const { doctorRows } = await import('../service.mjs');
  let found;
  try { found = await doctorRows(env.GC_CITY_PATH); } catch (e) { return [2, 'Refused. ' + e.message + '\n']; }
  const cause = name === 'store' && found.storeCause;
  return [{ green: 0, yellow: 1, red: 2 }[found[name]], [name, found[name], ...(cause ? [cause] : [])].join(' ') + '\n'];
}

test('the service starts on what gc gives it and on gc.json, and a doctor row reaches it', async t => {
  const c = await city(t);
  const service = start(c.service);
  try {
    assert.deepEqual(await until(service, () => health(c.socket)), [200, ['state', 'owed', 'owedSince']]);
    const { body } = await until(service, () => {
      const [first] = c.asked;
      assert.equal(first?.call, 'POST /v0/city/fixture/extmsg/adapters');
      return first;
    });
    assert.equal(JSON.parse(body).callback_url, c.api + mount);
    assert.deepEqual(await row(c, 'wire'), [0, 'wire green\n']);
    assert.equal(service.over, false);
    assert.equal(service.said, '');
    assert.equal(fs.existsSync(c.at('gc-calls')), false);
  } finally { await service.stop(); }
});

// gc's registry takes no such name today, and gc would not escape it. The start depends on neither.
for (const [form, prefix] of [
  ['escaped', '/v0/city/fixture%20place/svc/imessage'],
  ['as it is', '/v0/city/fixture place/svc/imessage'],
  ['escaped, with a final slash', '/v0/city/fixture%20place/svc/imessage/'],
]) {
  test('a city name with a space starts the service, the prefix holds it ' + form, async t => {
    const c = await city(t);
    c.settings({ city: 'fixture place', api: c.api });
    const service = start({ ...c.service, GC_SERVICE_URL_PREFIX: prefix });
    try {
      const { call, body } = await until(service, () => {
        assert.ok(c.asked.length);
        return c.asked[0];
      });
      assert.equal(call, 'POST /v0/city/fixture%20place/extmsg/adapters');
      // gc adds /publish to this address.
      assert.equal(JSON.parse(body).callback_url, c.api + '/v0/city/fixture%20place/svc/imessage');
    } finally { await service.stop(); }
  });
}

test('each doctor row prints its colour on what gc gives a doctor script and on gc.json', async t => {
  const c = await city(t, { canned: rows });
  for (const name of ['platform', 'store', 'scripting', 'account', 'wire', 'activity', 'backlog', 'caps']) {
    const color = rows[name];
    assert.deepEqual(await row(c, name), [{ green: 0, yellow: 1, red: 2 }[color],
      name + ' ' + color + (name === 'store' ? ' program-missing' : '') + '\n']);
  }
  // A session of another city can start the doctor. Its names do not count.
  const env = { ...c.doctor, GC_CITY_NAME: 'other', GC_API_BASE_URL: 'http://127.0.0.1:1' };
  assert.deepEqual(await row(c, 'wire', env), [0, 'wire green\n']);
  assert.deepEqual([...new Set(c.asked.map(x => x.call))], ['GET ' + mount + '/doctor']);
});

const without = name => c => { delete c.service[name]; };
for (const [missing, spoil] of Object.entries({
  'city in gc.json': c => c.settings({ api: c.api }),
  'api in gc.json': c => c.settings({ city: 'fixture', api: ' ' }),
  GC_CITY_PATH: without('GC_CITY_PATH'),
  GC_SERVICE_SOCKET: without('GC_SERVICE_SOCKET'),
  GC_SERVICE_URL_PREFIX: without('GC_SERVICE_URL_PREFIX'),
})) {
  test('a start without a value names it and binds no socket: ' + missing, async t => {
    const c = await city(t);
    spoil(c);
    assert.deepEqual(await refusal(c.service), [1, 'iMessage service refused startup. Missing ' + missing + '.\n']);
    assert.deepEqual(fs.readdirSync(c.at('.gc', 'imessage')).sort(), ['gc.json', 'pin.json', 'policy.json']);
    assert.deepEqual([fs.existsSync(c.socket), c.asked.length], [false, 0]);
  });
}

test('without gc.json neither the service nor a doctor row guesses an address', async t => {
  const c = await city(t);
  fs.unlinkSync(c.at('.gc', 'imessage', 'gc.json'));
  assert.deepEqual(await refusal({ ...c.service, GC_CITY_NAME: 'fixture', GC_API_BASE_URL: c.api }),
    [1, 'iMessage service refused startup. Missing city in gc.json.\n']);
  assert.deepEqual(await row(c, 'wire'), [2, 'Refused. Missing city in gc.json.\n']);
  c.settings({ city: 'fixture' });
  assert.deepEqual(await row(c, 'wire'), [2, 'Refused. Missing api in gc.json.\n']);
  assert.deepEqual([fs.existsSync(c.socket), c.asked.length], [false, 0]);
});

test('a gc.json of another city, or one that others can read, refuses the start', async t => {
  const c = await city(t);
  c.settings({ city: 'other', api: c.api });
  assert.deepEqual(await refusal(c.service), [1, 'iMessage service refused startup. gc.json names another city.\n']);
  c.settings({ city: 'fixture', api: c.api });
  fs.chmodSync(c.at('.gc', 'imessage', 'gc.json'), 0o644);
  assert.deepEqual(await refusal(c.service),
    [1, 'iMessage service refused startup. Check private settings, pin and socket.\n']);
  assert.deepEqual([fs.existsSync(c.socket), c.asked.length], [false, 0]);
});

for (const [name, prefix] of [
  ['fixture/svc', mount],
  ['fixture%20place', '/v0/city/fixture%20place/svc/imessage'],
]) {
  test('a gc.json that only looks like the city in the prefix refuses the start: ' + name, async t => {
    const c = await city(t);
    c.settings({ city: name, api: c.api });
    assert.deepEqual(await refusal({ ...c.service, GC_SERVICE_URL_PREFIX: prefix }),
      [1, 'iMessage service refused startup. gc.json names another city.\n']);
    assert.deepEqual([fs.existsSync(c.socket), c.asked.length], [false, 0]);
  });
}

for (const prefix of ['/v0/city/fixture/svc/other', mount + '/more', '/v0/city/fixture/', '/svc/imessage']) {
  test('a prefix that is not the path of this service refuses the start: ' + prefix, async t => {
    const c = await city(t);
    assert.deepEqual(await refusal({ ...c.service, GC_SERVICE_URL_PREFIX: prefix }),
      [1, 'iMessage service refused startup. GC_SERVICE_URL_PREFIX is not the path of this service.\n']);
    assert.deepEqual([fs.existsSync(c.socket), c.asked.length], [false, 0]);
  });
}
