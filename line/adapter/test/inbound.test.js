// From LINE's webhook to gc: the signature is the gate, each event is
// journaled before the 200, a known owner's message reaches the mayor with
// the arrival signals, and nobody else's does.

import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';

import { GROUP, HELPER, OWNER, STRANGER, signed, waitFor } from './fakes.js';
import { WEBHOOK_PATH, setup } from './harness.js';

async function post(url, raw, headers = {}) {
  const response = await fetch(url, { method: 'POST', body: raw, headers });
  return response.status;
}

async function served(t, app) {
  const server = http.createServer(app.webhook);
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  t.after(() => { server.closeAllConnections?.(); server.close(); });
  return `http://127.0.0.1:${server.address().port}`;
}

test('a bad signature is refused: 401, nothing journaled, nothing sent to gc or LINE', async (t) => {
  const h = await setup(); t.after(h.close);
  const base = await served(t, h.app);
  const { raw, signature } = signed('text-user.json');
  const wrong = signed('text-user.json', undefined, 'not-the-secret').signature;
  assert.equal(await post(base + WEBHOOK_PATH, raw, { 'x-line-signature': wrong }), 401);
  assert.equal(await post(base + WEBHOOK_PATH, raw), 401);
  assert.equal(await post(base + WEBHOOK_PATH, Buffer.concat([raw, Buffer.from(' ')]), { 'x-line-signature': signature }), 401);
  await h.app.inbound.drain();
  assert.equal(h.app.journal.count(), 0);
  assert.equal(h.gc.inbound.length, 0);
  assert.equal(h.line.calls.length, 0);
});

test('the public listener serves one route and nothing else', async (t) => {
  const h = await setup(); t.after(h.close);
  const base = await served(t, h.app);
  const { raw, signature } = signed('empty.json');
  assert.equal(await post(`${base}/line/webhook/another-path`, raw, { 'x-line-signature': signature }), 404);
  assert.equal(await post(`${base}/publish`, raw, { 'x-line-signature': signature }), 404);
  assert.equal((await fetch(base + WEBHOOK_PATH)).status, 404);
  assert.equal((await fetch(`${base}/healthz`)).status, 404);
  // LINE's connection check: signed, no event, 200.
  assert.equal(await post(base + WEBHOOK_PATH, raw, { 'x-line-signature': signature }), 200);
  // The header's name in any case.
  assert.equal(await post(base + WEBHOOK_PATH, raw, { 'X-Line-Signature': signature }), 200);
});

test('a request target that cannot be parsed, a query string and a longer path are all 404, and the listener stays up', async (t) => {
  const h = await setup(); t.after(h.close);
  const base = await served(t, h.app);
  const { raw, signature } = signed('empty.json');
  const { port } = new URL(base);
  const odd = (target) => new Promise((resolve, reject) => {
    const req = http.request({ host: '127.0.0.1', port, method: 'POST', path: target, headers: { 'x-line-signature': signature, 'content-length': raw.length } }, (res) => { res.resume(); res.on('end', () => resolve(res.statusCode)); });
    req.on('error', reject);
    req.end(raw);
  });
  for (const target of ['http://', '//', `${WEBHOOK_PATH}?x=1`, `${WEBHOOK_PATH}/more`, `http://elsewhere.invalid${WEBHOOK_PATH}`, '*']) {
    assert.equal(await odd(target), 404, target);
  }
  assert.equal(await odd(WEBHOOK_PATH), 200, 'the listener still serves its one route');
  assert.equal(h.app.inbound.status().webhooks, 1);
});

test('the private listener answers 404 to a request target that cannot be parsed', async (t) => {
  const h = await setup(); t.after(h.close);
  const server = http.createServer(h.app.internal);
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  t.after(() => { server.closeAllConnections?.(); server.close(); });
  const status = (target) => new Promise((resolve, reject) => {
    const req = http.request({ host: '127.0.0.1', port: server.address().port, method: 'GET', path: target }, (res) => { res.resume(); res.on('end', () => resolve(res.statusCode)); });
    req.on('error', reject);
    req.end();
  });
  assert.equal(await status('http://'), 404);
  assert.equal(await status('/healthz'), 200);
});

test('a body over the size cap is refused before it is read whole', async (t) => {
  const h = await setup({ config: { webhookMaxBytes: 2048 } }); t.after(h.close);
  const base = await served(t, h.app);
  const big = signed('text-user.json', (body) => { body.events[0].message.text = 'あ'.repeat(4000); });
  assert.equal(await post(base + WEBHOOK_PATH, big.raw, { 'x-line-signature': big.signature }), 413);
  assert.equal(h.app.journal.count(), 0);
});

test('a one-to-one message from an owner reaches gc, is marked read, and starts the loading animation', async (t) => {
  const h = await setup({ names: { [OWNER]: 'An Owner' } }); t.after(h.close);
  const result = await h.deliver('text-user.json');
  assert.equal(result.status, 200);
  assert.equal(h.gc.inbound.length, 1);
  const message = h.gc.inbound[0];
  assert.equal(message.conversation.conversation_id, OWNER);
  assert.equal(message.conversation.kind, 'dm');
  assert.equal(message.actor.display_name, 'An Owner');
  assert.equal(message.text, 'こんにちは。今日の予定を教えてください。');
  assert.deepEqual(h.line.of('POST /v2/bot/chat/markAsRead').map((c) => c.body), [{ markAsReadToken: 'read-token-01' }]);
  assert.deepEqual(h.line.of('POST /v2/bot/chat/loading/start').map((c) => c.body), [{ chatId: OWNER, loadingSeconds: 60 }]);
  // The arrival signals add no message to the chat and spend no reply token.
  assert.equal(h.line.of('POST /v2/bot/message/reply').length, 0);
  assert.equal(h.line.of('POST /v2/bot/message/push').length, 0);
});

test('a group message reaches gc as the group\'s conversation, is marked read, and gets no loading animation', async (t) => {
  const h = await setup({ names: { [HELPER]: 'A Helper', [GROUP]: 'Shop team' }, owners: [OWNER, HELPER] }); t.after(h.close);
  await h.deliver('text-group.json');
  assert.equal(h.gc.inbound.length, 1);
  const message = h.gc.inbound[0];
  assert.equal(message.conversation.conversation_id, GROUP);
  assert.equal(message.conversation.kind, 'room');
  assert.equal(message.actor.id, HELPER);
  assert.equal(message.actor.display_name, 'A Helper');
  assert.match(message.text, /^\[group "Shop team"; this message names you\]\n@box /);
  assert.equal(h.line.of('POST /v2/bot/chat/markAsRead').length, 1);
  assert.equal(h.line.of('POST /v2/bot/chat/loading/start').length, 0);
});

test('the same event delivered twice reaches gc once', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  await h.deliver('text-user.json', (body) => { body.events[0].deliveryContext.isRedelivery = true; });
  assert.equal(h.gc.inbound.length, 1);
  assert.equal(h.line.of('POST /v2/bot/chat/markAsRead').length, 1);
});

test('one webhook can carry events from different people; each is handled on its own', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json', (body) => {
    const second = structuredClone(body.events[0]);
    second.webhookEventId = '01TESTEVENT000000000000099';
    second.source.userId = STRANGER;
    second.message.id = '900000000000000099';
    body.events.push(second);
  });
  assert.deepEqual(h.gc.inbound.map((m) => m.actor.id), [OWNER]);
});

test('a stranger reaches nobody: no gc post, no read mark, one fixed line and then silence', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-stranger.json');
  await h.deliver('text-stranger.json', (body) => { body.events[0].webhookEventId = '01TESTEVENT000000000000098'; body.events[0].message.id = '900000000000000098'; });
  assert.equal(h.gc.inbound.length, 0);
  assert.equal(h.line.of('POST /v2/bot/chat/markAsRead').length, 0);
  const replies = h.line.of('POST /v2/bot/message/reply');
  assert.equal(replies.length, 1, 'one fixed line, by the free reply, and no second one');
  assert.equal(replies[0].body.messages.length, 1);
  assert.match(replies[0].body.messages[0].text, /6けたの番号/);
  assert.equal(h.line.of('POST /v2/bot/message/push').length, 0);
});

test('an invite code binds the sender as an owner, once, and full-width digits count', async (t) => {
  const h = await setup(); t.after(h.close);
  const { code } = h.app.access.createInvite();
  assert.match(code, /^\d{6}$/);
  const wide = code.replace(/\d/g, (d) => String.fromCharCode(0xff10 + Number(d)));
  await h.deliver('text-stranger.json', (body) => { body.events[0].message.text = ` ${wide} `; });
  assert.equal(h.app.access.isOwner(STRANGER), true);
  assert.equal(h.gc.inbound.length, 1, 'the mayor learns that an owner joined');
  assert.match(h.gc.inbound[0].text, /joined as an owner/);
  assert.doesNotMatch(h.gc.inbound[0].text, new RegExp(code), 'the code itself is not passed on');
  // The code is spent: a second person cannot use it.
  await h.deliver('text-user.json', (body) => { body.events[0].webhookEventId = '01TESTEVENT000000000000097'; body.events[0].source.userId = HELPER; body.events[0].message.text = code; });
  assert.equal(h.app.access.isOwner(HELPER), false);
});

test('an expired invite code binds nobody', async (t) => {
  const h = await setup(); t.after(h.close);
  const { code } = h.app.access.createInvite();
  h.clock.advance(24 * 60 * 60 * 1000 + 1);
  await h.deliver('text-stranger.json', (body) => { body.events[0].message.text = code; body.events[0].timestamp = h.clock(); });
  assert.equal(h.app.access.isOwner(STRANGER), false);
});

test('a group nobody known has spoken in stays silent; an owner\'s message admits it', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('join.json');
  await h.deliver('text-group.json'); // from the helper, who is not an owner yet
  assert.equal(h.gc.inbound.length, 0);
  assert.equal(h.line.calls.filter((c) => c.route.startsWith('POST /v2/bot/')).length, 0);
  await h.deliver('text-group.json', (body) => { body.events[0].webhookEventId = '01TESTEVENT000000000000096'; body.events[0].source.userId = OWNER; body.events[0].message.id = '900000000000000096'; });
  assert.equal(h.gc.inbound.length, 1);
  assert.equal(h.app.access.isGroup(GROUP), true);
  // From now on every member's message in that group reaches the mayor.
  await h.deliver('text-group.json', (body) => { body.events[0].webhookEventId = '01TESTEVENT000000000000095'; body.events[0].message.id = '900000000000000095'; });
  assert.deepEqual(h.gc.inbound.map((m) => m.actor.id), [OWNER, HELPER]);
});

test('leaving a group forgets it', async (t) => {
  const h = await setup(); t.after(h.close);
  h.app.access.addGroup(GROUP);
  await h.deliver('leave.json');
  assert.equal(h.app.access.isGroup(GROUP), false);
});

test('an event in standby mode is not answered and not passed on', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('standby.json');
  assert.equal(h.gc.inbound.length, 0);
  assert.equal(h.line.calls.length, 0);
});

test('an unsend reaches the mayor and removes the file saved for that message', async (t) => {
  const h = await setup({ content: { '900000000000000005': { type: 'text/csv', bytes: Buffer.from('a,b\n1,2\n') } } }); t.after(h.close);
  await h.deliver('file-user.json');
  const saved = /saved at (\S+)\]/.exec(h.gc.inbound[0].text)?.[1];
  assert.ok(saved, h.gc.inbound[0].text);
  const fs = await import('node:fs');
  assert.equal(fs.readFileSync(saved, 'utf8'), 'a,b\n1,2\n');
  await h.deliver('unsend-user.json', (body) => { body.events[0].unsend.messageId = '900000000000000005'; });
  assert.equal(fs.existsSync(saved), false);
  assert.match(h.gc.inbound[1].text, /^\[unsent 900000000000000005:/);
});

test('gc says nobody is routed: the message goes to the dead letter, with its reason', async (t) => {
  const h = await setup(); t.after(h.close);
  h.gc.script({ status: 200, json: { delivery: { status: 'no_route' } } });
  await h.deliver('text-user.json');
  const dead = h.app.deadLetters.entries();
  assert.equal(dead.length, 1);
  assert.equal(dead[0].reason, 'no_route');
  assert.equal(h.app.inbound.status().pending, 0);
});

test('gc is down for an hour: the message is kept and tried again, and delivered when gc is back', async (t) => {
  const h = await setup({ config: { retryLadderMs: [1000, 5000, 15000, 60000] } }); t.after(h.close);
  h.gc.script(...Array.from({ length: 70 }, () => ({ status: 503 })));
  await h.deliver('text-user.json');
  for (let minute = 0; minute < 60; minute++) { h.clock.advance(60000); await h.app.inbound.drain(); }
  assert.equal(h.gc.inbound.length, 0);
  assert.equal(h.app.deadLetters.count(), 0, 'an hour of failures is no reason to give up');
  assert.equal(h.app.inbound.status().pending, 1);
  // gc is back: the fake's script runs out and it answers again.
  for (let minute = 0; minute < 12 && h.gc.inbound.length === 0; minute++) { h.clock.advance(60000); await h.app.inbound.drain(); }
  assert.equal(h.gc.inbound.length, 1);
  assert.equal(h.app.inbound.status().pending, 0);
});

test('gc is down for a day: the message goes to the dead letter whole, never dropped silently', async (t) => {
  const h = await setup({ config: { retryLadderMs: [60000] } }); t.after(h.close);
  h.gc.script({ status: 503 }, { status: 503 });
  await h.deliver('text-user.json');
  assert.equal(h.app.deadLetters.count(), 0);
  h.clock.advance(24 * 60 * 60 * 1000 + 1);
  await h.app.inbound.drain();
  assert.equal(h.gc.inbound.length, 0);
  const [dead] = h.app.deadLetters.entries();
  assert.equal(dead.reason, 'undelivered');
  assert.equal(dead.attempts, 2);
  assert.equal(dead.envelope.text, 'こんにちは。今日の予定を教えてください。');
  assert.equal(h.app.inbound.status().pending, 0);
});

test('gc refuses the message outright: it is dead-lettered at once, with gc\'s status', async (t) => {
  const h = await setup(); t.after(h.close);
  h.gc.script({ status: 400 });
  await h.deliver('text-user.json');
  const [dead] = h.app.deadLetters.entries();
  assert.equal(dead.reason, 'rejected');
  assert.equal(dead.detail, 'gc: 400');
});

test('gc answers on a later try: the message is delivered once', async (t) => {
  const h = await setup(); t.after(h.close);
  h.gc.script({ status: 503 }, { status: 503 });
  await h.deliver('text-user.json');
  assert.equal(h.gc.inbound.length, 1);
  assert.equal(h.app.deadLetters.count(), 0);
});

test('a restart finds what was journaled and not finished, and finishes it', async (t) => {
  const first = await setup(); t.after(first.close);
  first.gc.script({ hang: true });
  const post = signed('text-user.json');
  await first.app.inbound.intake(post.raw, post.signature); // journaled before the 200
  await waitFor(() => first.gc.hung() === 1, 'the gc post that never answers');
  first.app.close();
  const { createApp } = await import('../src/app.js');
  const again = createApp({ config: first.app.config, clock: first.clock, log: () => {}, tellMayor: async () => {} });
  t.after(() => again.close());
  assert.equal(again.inbound.status().pending, 1);
  await again.inbound.drain();
  assert.equal(first.gc.inbound.length, 1);
  assert.equal(again.inbound.status().pending, 0);
});
