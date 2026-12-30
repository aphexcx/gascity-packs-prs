// wake.test.js — a clients' line: the one wake for all who wait.

import assert from 'node:assert/strict';
import { test } from 'node:test';

import { CITY, waitFor } from './fakes.js';
import { ANA, BEN, HOUR, MINUTE, NIL, clientsLine } from './clients-rig.js';

test('a minute after the first, one wake for all who wait, into the line\'s one conversation, which is the session clients\'', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.runs(MINUTE / 2);
  r.says(BEN);
  assert.deepEqual(r.wakes(), []);
  await r.runs(MINUTE / 2);
  assert.deepEqual(r.wakes(), [[1, '2']]);
  const conversation = { scope_id: CITY, provider: 'whatsapp', account_id: 'clients', conversation_id: 'people-wait', kind: 'dm' };
  assert.deepEqual(r.gc.binds, [{ conversation, agent_name: 'clients' }]);
  const { message } = r.gc.posts[0];
  assert.deepEqual(message.conversation, conversation);
  assert.match(message.text, /do not run the reply command that stands below it\.$/); // gc adds one, and here it leads nowhere
  assert.match(message.text, /^2 people wait for an answer on the business's own number, the longest for 1 minute\. Who: gc whatsapp people\./);
  assert.match(message.text, /your answer with gc whatsapp send - --chat p-KEY <<'END_OF_WORDS'\. /, 'the one form that the command takes');
  assert.deepEqual(r.gc.requests.map((q) => q.route), ['POST /extmsg/bind', 'POST /extmsg/inbound']);
  assert.deepEqual(r.told(), ['s-clients'], 'never the owner\'s session');
});

test('never two wakes in five minutes, and more lines of somebody who was told of bring none', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.runs(MINUTE);
  for (let i = 0; i < 6; i += 1) { r.says(ANA, `more ${i}`); await r.runs(MINUTE); }
  assert.deepEqual(r.wakes(), [[1, '1']]);
  r.says(BEN);
  await r.runs(MINUTE);
  assert.deepEqual(r.wakes(), [[1, '1'], [8, '2']]);
  await r.read('p-1234'); await r.read('p-5678');
  r.says(NIL);
  await r.runs(4.5 * MINUTE);
  assert.equal(r.wakes().length, 2);
  await r.runs(MINUTE / 2);
  assert.deepEqual(r.wakes().at(-1), [13, '1']);
});

test('who was told of and not read is told of again, at growing pauses; a read ends it, also after a restart', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.runs(20 * MINUTE, MINUTE);
  r.restart();
  await r.runs(3 * HOUR, 5 * MINUTE);
  assert.deepEqual(r.wakes().map(([at]) => at), [1, 11, 35, 75, 135, 195]);
  assert.match(r.gc.posts.at(-1).text, /the longest for 3 hours/);
  assert.deepEqual(r.told(), Array(6).fill('s-clients'));
  await r.read('p-1234');
  await r.runs(3 * HOUR, 10 * MINUTE);
  assert.equal(r.wakes().length, 6);
});

test('who was told of and read, and writes again, is somebody new: the wake goes after a minute, not after the longer pause', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  await r.runs(MINUTE);
  await r.read('p-1234');
  r.clock.advance(5 * MINUTE);
  r.says(ANA);
  await r.runs(MINUTE);
  assert.deepEqual(r.wakes(), [[1, '1'], [7, '1']]);
});

test('nobody waits whose chat is the office\'s or whom the gateway would refuse; from the moment it would not, they do', async (t) => {
  const r = await clientsLine(t);
  for (const code of ['office_chat', 'stopped', 'door_closed', 'day_spent', 'lines_spent']) {
    r.says(ANA);
    r.refused.set(ANA.id, code);
    await r.runs(12 * MINUTE, 2 * MINUTE);
    assert.deepEqual(r.gc.requests, [], code);
  }
  r.says(BEN);
  await r.runs(2 * MINUTE);
  assert.deepEqual(r.wakes().map(([, n]) => n), ['1'], 'only who may be answered is counted');
  r.refused.delete(ANA.id);
  await r.runs(6 * MINUTE);
  assert.deepEqual(r.wakes().map(([, n]) => n), ['1', '2']);
});

test('about somebody whom the gateway refuses it is asked once a minute, and not at all after a day', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.refused.set(ANA.id, 'office_chat');
  await r.runs(10 * MINUTE, MINUTE / 4);
  assert.ok(r.gw.windowCalls >= 9 && r.gw.windowCalls <= 11, String(r.gw.windowCalls));
  r.says(BEN);
  await r.runs(MINUTE, MINUTE / 4);
  assert.deepEqual(r.wakes(), [[11, '1']], 'somebody new does not wait for that minute');
  await r.read('p-5678');
  r.clock.advance(24 * HOUR);
  const { windowCalls } = r.gw;
  await r.runs(5 * MINUTE);
  assert.equal(r.gw.windowCalls, windowCalls);
});

test('gc gives the line\'s conversation to nobody else: without the session clients, or when another has it, nothing is posted', async (t) => {
  for (const [none, some] of [
    [(gc) => { gc.bindStatus = 400; }, (gc) => { gc.bindStatus = 200; }],
    [(gc) => gc.bindings.set('people-wait', 'mayor'), (gc) => gc.bindings.clear()],
  ]) {
    const r = await clientsLine(t);
    none(r.gc);
    r.says(ANA);
    await r.runs(11 * MINUTE);
    assert.equal(r.gc.posts.length, 0);
    assert.equal(r.gc.binds.length, 3, 'asked again every five minutes');
    assert.match(r.logs.at(-1), /the reason gc gives/);
    some(r.gc);
    await r.runs(5 * MINUTE);
    assert.equal(r.gc.posts.length, 1);
    assert.deepEqual(r.told(), ['s-clients']);
  }
});

test('a wake that did not land is no wake: at once again when gc was down, after five minutes when its receipt says so', async (t) => {
  const r = await clientsLine(t);
  await r.gc.down();
  r.says(ANA);
  await r.runs(3 * MINUTE);
  await r.gc.up();
  await r.runs(MINUTE / 2);
  assert.deepEqual(r.wakes(), [[3.5, '1']]);
  await r.read('p-1234');

  const plans = [{ noMembers: true }, { verdict: 'failed' }, { verdict: 'pending' }];
  r.gc.policy = () => plans.shift() ?? {};
  await r.runs(10 * MINUTE);
  r.says(BEN);
  await r.runs(20 * MINUTE);
  assert.deepEqual(r.wakes().slice(1).map(([at]) => at), [14.5, 19.5, 24.5], 'pending: gc took it and starts the session');
});

test('a wake whose answer never came is not sent twice within five minutes, not even by a new process', async (t) => {
  const r = await clientsLine(t);
  r.gc.policy = () => ({ emptyBody: true });
  r.says(ANA);
  await r.runs(MINUTE);
  r.restart();
  await r.runs(4.5 * MINUTE);
  assert.equal(r.gc.posts.length, 1);
  await r.runs(MINUTE / 2);
  assert.equal(r.gc.posts.length, 2);
});

test('who is read or forgotten while the wake is still on its way was not told of: their next line has a wake of its own', async (t) => {
  const r = await clientsLine(t);
  let arrives;
  r.gc.policy = () => ({ replyAfter: new Promise((resolve) => { arrives = resolve; }) });
  r.says(ANA); r.says(BEN); r.says(NIL);
  const sent = r.runs(MINUTE, MINUTE);
  await waitFor(() => arrives, { what: 'the wake' });
  await r.read('p-1234');
  await r.ask('POST /forget', { chat: 'p-5678' });
  arrives();
  await sent;
  r.gc.policy = () => ({});
  await r.read('p-aB9z');
  r.clock.advance(4 * MINUTE);
  r.says(ANA);
  await r.runs(MINUTE);
  assert.deepEqual(r.wakes(), [[1, '3'], [6, '1']]);
});

test('a box that was off tells of people at once when it is back', async (t) => {
  const r = await clientsLine(t);
  r.says(ANA);
  r.clock.advance(2 * HOUR);
  await r.line.pass();
  assert.match(r.gc.posts[0].text, /^1 person waits .* the longest for 2 hours/);
});
