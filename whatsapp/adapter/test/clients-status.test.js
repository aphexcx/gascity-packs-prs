// clients-status.test.js — what a clients' line answers to GET /status for the
// doctor and `gc whatsapp status --line clients`: the door as its gateway tells
// it, and how many wait. The gateway is a stand-in on a real port, asked by the
// adapter's own client; the line's other routes are stand-ins too.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { test } from 'node:test';

import { statusRoutes } from '../src/clients-status.js';
import { createGatewayClient } from '../src/gateway.js';
import { ANA, BEN, DAY, HOUR, MINUTE, NIL, clientsLine } from './clients-rig.js';
import { CITY } from './fakes.js';

const DOOR = {
  state: 'held', opened_at: 100, changed_at: 200, why: 'mark_low', words: 'a sentence', dropped: 2, answers_last_day: 7,
  figures: { lines: 3, day: 500 }, health: { checked_at: 190, fault: 'mark_low', mark: 'RED', card_missing: false }, no_training: '2026-12-29',
};
const person = (chat, state, since) => ({ chat, state, refused: null, since, unread: since ? 1 : 0, first: 1, last: 2 });

// One line at one gateway; door: [status, body], or null for a gateway that never answers.
async function lineAt(t, { door = [200, DOOR], people = async () => ({ status: 200, json: { waiting: 0, people: [] } }), credential = 'cred', cuts = 0, timeoutMs = 300, more = {}, wake } = {}) {
  const asked = [];
  const server = http.createServer((req, res) => {
    if (asked.push(`${req.method} ${req.url} ${req.headers.authorization}`) <= cuts) { req.socket.destroy(); return; }
    if (!door) return;
    res.writeHead(door[0], { 'Content-Type': 'application/json' }).end(JSON.stringify(door[1]));
  });
  await new Promise((resolve) => { server.listen(0, '127.0.0.1', resolve); });
  t.after(() => { server.closeAllConnections(); server.close(); });
  const gateway = createGatewayClient({ url: `http://127.0.0.1:${server.address().port}`, credential, timeoutMs });
  const files = { line: 'clients', taking: true, health: { gateway_auth: 'ok' }, people: 3, ...(wake && { wake }) };
  const routes = { 'GET /status': async () => ({ status: 200, json: files }), 'GET /people': people };
  Object.assign(routes, statusRoutes({ gateway, clock: Date.now, people: { all: () => [] }, ...more }, routes));
  return { asked, files, status: () => routes['GET /status']() };
}

test('the answer of the files stands, and the door and who waits come beside it', async (t) => {
  const people = async () => ({ status: 200, json: { waiting: 2, people: [person('p-0001', 'waits', 50), person('p-0002', 'office', 10), person('p-0003', 'waits', 40), person('p-0004', 'read', null)] } });
  const { status, files, asked } = await lineAt(t, { people });
  assert.deepEqual(await status(), { status: 200, json: { ...files, door: DOOR, door_error: null, waiting: { count: 2, since: 40, spent: 0, missed: 0, unwoken: 0 } } });
  assert.deepEqual(asked, ['GET /v1/door Bearer cred']);
});

test('who is held back and has a line unread waits too; the day\'s figure is told apart from the other reasons', async (t) => {
  const held = (chat, refused, since) => ({ ...person(chat, 'refused', since), refused });
  const people = async () => ({ status: 200, json: { waiting: 0, people: [
    held('p-0001', 'day_spent', 50), held('p-0002', 'lines_spent', 40), held('p-0003', 'day_spent', null), held('p-0004', 'stopped', 30), held('p-0005', 'door_closed', 20)] } });
  const { status } = await lineAt(t, { people });
  assert.deepEqual((await status()).json.waiting, { count: 2, since: 40, spent: 1, missed: 0, unwoken: 0 });
});

test('who is owed an answer stands beside it, once the line counts that', async (t) => {
  assert.equal((await (await lineAt(t)).status()).json.owed, undefined);
  const { status } = await lineAt(t, { more: { owed: () => ({ count: 2, since: 40 }) } });
  assert.deepEqual((await status()).json.owed, { count: 2, since: 40 });
});

test('a gateway that hangs is asked once in all, so that a row of the doctor does not take twice as long', async (t) => {
  let people = 0;
  const { status, asked } = await lineAt(t, { door: null, timeoutMs: 1200, people: async () => { people += 1; return { status: 200, json: { people: [] } }; } });
  const { json } = await status();
  assert.deepEqual([json.door_error, json.waiting, asked.length, people], ['no_answer', null, 1, 0]);
});

test('the session was not woken: no wake landed since they began to wait, and that is longer ago than a wake may take', async (t) => {
  const now = Math.floor(Date.now() / 1000);
  const unwoken = async (ago, last, state = 'waits') => {
    const one = { ...person('p-0001', state, now - ago), refused: state === 'waits' ? null : 'day_spent' };
    const { status } = await lineAt(t, { people: async () => ({ status: 200, json: { people: [one] } }), wake: { last, tried: now } });
    return (await status()).json.waiting.unwoken;
  };
  assert.equal(await unwoken(450, now - 9000), 1);
  assert.equal(await unwoken(450, 0), 1);
  assert.equal(await unwoken(400, 0), 0, 'a wake for somebody else may stand five minutes before it');
  assert.equal(await unwoken(9000, now - 8900), 0, 'it was woken, and did not answer');
  assert.equal(await unwoken(450, 0, 'refused'), 0, 'nobody is woken for whom the gateway refuses');
});

test('nobody waits', async (t) => {
  const { status } = await lineAt(t);
  assert.deepEqual((await status()).json.waiting, { count: 0, since: null, spent: 0, missed: 0, unwoken: 0 });
});

test('a connection that the gateway had closed is no gateway that does not answer: the door is asked for once more', async (t) => {
  const { status, asked } = await lineAt(t, { cuts: 1 });
  assert.deepEqual((await status()).json.door, DOOR);
  assert.equal(asked.length, 2);
  const twice = await lineAt(t, { cuts: 2 });
  assert.equal((await twice.status()).json.door_error, 'no_answer');
});

for (const [what, door, error] of [
  ['a gateway in the Dynasty number\'s mode has no door', [404, { error: 'not_found' }], 'not_ours'],
  ['a key the gateway does not know', [401, { error: 'unauthorized' }], 'not_enrolled'],
  ['a door that another box opened', [403, { error: 'other_box' }], 'other_box'],
  ['a gateway that is not set up', [503, { error: 'not_configured' }], 'http_503'],
  ['a gateway that never answers', null, 'no_answer'],
]) {
  test(`${what}: ${error}, and the rest is answered all the same`, async (t) => {
    const { status, files } = await lineAt(t, { door, people: async () => { throw Object.assign(new Error('no'), { status: 502 }); } });
    assert.deepEqual(await status(), { status: 200, json: { ...files, door: null, door_error: error, waiting: null } });
  });
}

test('a line without a key asks nobody', async (t) => {
  const { status, asked } = await lineAt(t, { credential: '' });
  assert.equal((await status()).json.door_error, 'not_enrolled');
  assert.deepEqual(asked, []);
});

test('whom gc gives the owner\'s own chat to: the agent of its binding, none, or that gc does not say', async (t) => {
  const r = await clientsLine(t);
  const owner = async () => (await r.ask('GET /status')).json.owner;
  const at = (chat) => { fs.writeFileSync(path.join(r.dir, 'door.json'), JSON.stringify({ owner: chat })); r.restart(); };
  assert.equal(await owner(), null, 'nobody has said where that chat is');
  at({ road: 'linked', tool: '/x/wa.py' });
  assert.deepEqual(await owner(), { road: 'linked' });
  assert.deepEqual(r.gc.requests, [], 'that chat is not in gc');
  at({ road: 'dynasty', conversation_id: 'US.1000000000000001' });
  assert.deepEqual(await owner(), { road: 'dynasty' }, 'a gc that does not answer it, or an older one');
  let items = [];
  r.gc.more = (route) => (route === 'GET /extmsg/bindings' ? [200, { items, total: items.length }] : null);
  assert.deepEqual(await owner(), { road: 'dynasty', agent: null }, 'then the city\'s routes decide');
  assert.deepEqual(r.gc.requests.at(-1).query, { scope_id: CITY, provider: 'whatsapp', account_id: 'dynasty', conversation_id: 'US.1000000000000001', kind: 'dm' });
  items = [{ AgentName: 'gastown.front', SessionID: '', Status: 'active' }];
  assert.deepEqual(await owner(), { road: 'dynasty', agent: 'gastown.front' });
  // A binding can be on one session: then its template is the agent.
  items = [{ AgentName: '', SessionID: 's-mayor', Status: 'active' }];
  assert.deepEqual(await owner(), { road: 'dynasty', agent: 'mayor' });
  items = [{ AgentName: '', SessionID: 's-gone', Status: 'active' }];
  assert.deepEqual(await owner(), { road: 'dynasty' });
  assert.ok(!JSON.stringify(await r.ask('GET /status')).includes('US.1000000000000001'), 'and never who the owner is');
});

test('on the whole line: who waits is counted and never named, and the office\'s chat is not counted', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.clock.advance(MINUTE);
  r.says(BEN);
  const said = async () => (await r.ask('GET /status')).json;
  const since = Math.floor(r.clock.now() / 1000);
  const first = await said();
  assert.deepEqual([first.waiting, first.health.gateway_auth, first.door_error], [{ count: 2, since: since - 60, spent: 0, missed: 0, unwoken: 0 }, 'ok', 'not_ours']);
  assert.ok(!/zebra|1555|US\.|p-/i.test(JSON.stringify(first)), JSON.stringify(first));
  r.refused.set(ANA.id, 'office_chat');
  assert.deepEqual((await said()).waiting, { count: 1, since, spent: 0, missed: 0, unwoken: 0 });
  // The day's figure holds an answer back: they wait all the same. Nobody waits who has nothing unread.
  r.refused.set(BEN.id, 'day_spent');
  assert.deepEqual((await said()).waiting, { count: 1, since, spent: 1, missed: 0, unwoken: 0 });
  r.gw.inboxFailures = 1;
  const without = await said();
  assert.deepEqual([without.waiting, without.people], [null, 2]);
});

// gc runs two processes for some seconds when the pack moves to another commit.
for (const [route, body] of [['GET /status'], ['GET /people'], ['POST /talk', { chat: 'p-1234' }]]) {
  test(`${route} writes nothing: whom another process has just written down stays`, async (t) => {
    const r = await clientsLine(t);
    r.says(ANA);
    await r.line.take();
    const successor = r.open();
    r.says(BEN);
    await r.line.take();
    assert.equal((await successor.routes[route](body)).status, 200);
    assert.deepEqual(Object.keys(JSON.parse(r.file('people.json')).people), [ANA.id, BEN.id]);
  });
}

test('what a question taught is written down later, beside what another process has written meanwhile, and brings back nobody whom it forgot', async (t) => {
  // The successor at its next turn, and the one before it when it stops.
  for (const writes of [(line) => line.pass(), async (line) => line.people.keep()]) {
    const r = await clientsLine(t);
    r.says(ANA);
    r.says(NIL);
    await r.line.pass();
    const other = r.open();
    for (const { id } of [ANA, NIL]) r.refused.set(id, 'office_chat');
    await r.ask('GET /status');
    r.says(BEN);
    await other.take();
    other.people.forget([NIL.id]);
    await writes(r.line);
    r.restart();
    assert.deepEqual(r.line.people.all().map(({ id, word }) => [id, word]), [[ANA.id, 'office_chat'], [BEN.id, undefined]]);
  }
});

test('what another process has written of the owner\'s word meanwhile stays, and what only this one learned goes in beside it', async (t) => {
  const r = await clientsLine(t);
  for (const who of [ANA, BEN]) { r.says(who); r.refused.set(who.id, 'stopped'); }
  await r.ask('GET /people');
  await r.line.pass();
  const other = r.open();
  // This one learns that both are allowed; the other one has it from the command, for Ana
  // alone, by the second of the owner's line, and gives both chats back too.
  for (const who of [ANA, BEN]) r.says(who, 'more');
  await r.line.take();
  const { people } = r.open();
  for (const who of [ANA, BEN]) r.refused.delete(who.id);
  await r.ask('GET /people');
  people.owed(ANA.id, 'allow', Math.floor(r.clock.now() / 1000));
  for (const who of [ANA, BEN]) people.owed(who.id, 'back', Math.floor(r.clock.now() / 1000));
  r.line.people.keep();
  const { people: kept } = JSON.parse(r.file('people.json'));
  assert.deepEqual([kept[ANA.id].given, kept[ANA.id].stopped], [{ allow: 2, back: 2 }, undefined]);
  assert.deepEqual([kept[BEN.id].given, kept[BEN.id].stopped], [{ allow: 1, back: 2 }, undefined]);
  // And a stop that the other one lifted does not come back.
  r.refused.set(ANA.id, 'stopped');
  await other.routes['GET /people']();
  people.owed(ANA.id, 'allow', Math.floor(r.clock.now() / 1000));
  other.people.keep();
  assert.equal(JSON.parse(r.file('people.json')).people[ANA.id].stopped, undefined);
});

test('who waited until the 24 hours were over is told of as missed, and a chat that the office took is not', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.says(BEN);
  r.says(NIL);
  const waiting = async () => (await r.ask('GET /status')).json.waiting;
  await r.runs(3 * HOUR, 20 * MINUTE);
  r.refused.set(BEN.id, 'office_chat'); // the office answered by hand
  await r.read('p-aB9z'); // and one was read
  await r.runs(20 * HOUR, 20 * MINUTE);
  assert.deepEqual([(await waiting()).count, (await waiting()).missed], [1, 0]);
  await r.runs(2 * HOUR, 20 * MINUTE);
  assert.deepEqual(await waiting(), { count: 0, since: null, spent: 0, missed: 1, unwoken: 0 });
  await r.runs(6 * DAY, HOUR);
  assert.equal((await waiting()).missed, 0, 'a week later nobody can do anything about it');
});

test('a read, late as it is, takes the missed one away', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.runs(25 * HOUR, 20 * MINUTE);
  const missed = async () => (await r.ask('GET /status')).json.waiting.missed;
  assert.equal(await missed(), 1);
  r.line.people.seen(ANA.id, 1);
  assert.equal(await missed(), 0);
});

for (const [what, live, missed] of [
  ['the box was off for longer than a day', async (r) => { r.clock.advance(30 * HOUR); }, 1],
  ['the day\'s figure was spent all the while', async (r) => { r.refused.set(ANA.id, 'day_spent'); await r.runs(25 * HOUR, 20 * MINUTE); }, 1],
  ['the session ignored every wake, and the line began anew', async (r) => { await r.runs(25 * HOUR, 20 * MINUTE); r.restart(); }, 1],
  ['the office answered an hour before the end', async (r) => { await r.runs(23 * HOUR, 20 * MINUTE); r.refused.set(ANA.id, 'office_chat'); await r.runs(2 * HOUR, 20 * MINUTE); }, 0],
  ['the office answered, and the line began anew', async (r) => { r.refused.set(ANA.id, 'office_chat'); await r.runs(HOUR, 20 * MINUTE); r.restart(); r.clock.advance(30 * HOUR); }, 0],
  ['they said stop', async (r) => { r.refused.set(ANA.id, 'stopped'); await r.runs(25 * HOUR, 20 * MINUTE); }, 0],
]) {
  test(`a day after somebody wrote whom no read has shown, missed is ${missed}: ${what}`, async (t) => {
    const r = await clientsLine(t);
    r.says(ANA);
    await live(r);
    await r.runs(5 * MINUTE);
    const { waiting } = (await r.ask('GET /status')).json;
    assert.deepEqual([waiting.count, waiting.missed], [0, missed]);
  });
}
