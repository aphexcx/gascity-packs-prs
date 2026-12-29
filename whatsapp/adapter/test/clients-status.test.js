// clients-status.test.js — what a clients' line answers to GET /status for the
// doctor and `gc whatsapp status --line clients`: the door as its gateway tells
// it, and how many wait. The gateway is a stand-in on a real port, asked by the
// adapter's own client; the line's other routes are stand-ins too.

import assert from 'node:assert/strict';
import http from 'node:http';
import { test } from 'node:test';

import { statusRoutes } from '../src/clients-status.js';
import { createGatewayClient } from '../src/gateway.js';
import { ANA, BEN, MINUTE, clientsLine } from './clients-rig.js';

const DOOR = {
  state: 'held', opened_at: 100, changed_at: 200, why: 'mark_low', words: 'a sentence', dropped: 2, answers_last_day: 7,
  figures: { lines: 3, day: 500 }, health: { checked_at: 190, fault: 'mark_low', mark: 'RED', card_missing: false }, no_training: '2026-12-29',
};
const person = (chat, state, since) => ({ chat, state, refused: null, since, unread: since ? 1 : 0, first: 1, last: 2 });

// One line at one gateway; door: [status, body], or null for a gateway that never answers.
async function lineAt(t, { door = [200, DOOR], people = async () => ({ status: 200, json: { waiting: 0, people: [] } }), credential = 'cred' } = {}) {
  const asked = [];
  const server = http.createServer((req, res) => {
    asked.push(`${req.method} ${req.url} ${req.headers.authorization}`);
    if (!door) return;
    res.writeHead(door[0], { 'Content-Type': 'application/json' }).end(JSON.stringify(door[1]));
  });
  await new Promise((resolve) => { server.listen(0, '127.0.0.1', resolve); });
  t.after(() => { server.closeAllConnections(); server.close(); });
  const gateway = createGatewayClient({ url: `http://127.0.0.1:${server.address().port}`, credential, timeoutMs: 300 });
  const files = { line: 'clients', taking: true, health: { gateway_auth: 'ok' }, people: 3 };
  const routes = { 'GET /status': async () => ({ status: 200, json: files }), 'GET /people': people };
  Object.assign(routes, statusRoutes({ gateway }, routes));
  return { asked, files, status: () => routes['GET /status']() };
}

test('the answer of the files stands, and the door and who waits come beside it', async (t) => {
  const people = async () => ({ status: 200, json: { waiting: 2, people: [person('p-0001', 'waits', 50), person('p-0002', 'office', 10), person('p-0003', 'waits', 40), person('p-0004', 'read', null)] } });
  const { status, files, asked } = await lineAt(t, { people });
  assert.deepEqual(await status(), { status: 200, json: { ...files, door: DOOR, door_error: null, waiting: { count: 2, since: 40 } } });
  assert.deepEqual(asked, ['GET /v1/door Bearer cred']);
});

test('nobody waits', async (t) => {
  const { status } = await lineAt(t);
  assert.deepEqual((await status()).json.waiting, { count: 0, since: null });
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

test('on the whole line: who waits is counted and never named, and the office\'s chat is not counted', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.clock.advance(MINUTE);
  r.says(BEN);
  const said = async () => (await r.ask('GET /status')).json;
  const since = Math.floor(r.clock.now() / 1000);
  const first = await said();
  assert.deepEqual([first.waiting, first.health.gateway_auth, first.door_error], [{ count: 2, since: since - 60 }, 'ok', 'not_ours']);
  assert.ok(!/zebra|1555|US\.|p-/i.test(JSON.stringify(first)), JSON.stringify(first));
  r.refused.set(ANA.id, 'office_chat');
  assert.deepEqual((await said()).waiting, { count: 1, since });
  r.gw.inboxFailures = 1;
  const without = await said();
  assert.deepEqual([without.waiting, without.people], [null, 2]);
});
