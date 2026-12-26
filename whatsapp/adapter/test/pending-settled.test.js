// A message gc still calls pending is settled while its proof can be read: by
// a look at the session's log, or by the mayor's own answer to it. After a
// handoff gc answers with the new log alone, and an hour after the fan-out it
// forgets the receipt; an unsettled message then comes a second time, marked.
//
// The first group runs the real adapter on the fakes. The second drives the
// engine in process, where a step can be held open while an answer arrives.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';

import { createDeadLetters } from '../src/deadletter.js';
import { createGatewayClient } from '../src/gateway.js';
import { createGcClient } from '../src/gc.js';
import { createInbound } from '../src/inbound.js';
import { openJournal } from '../src/journal.js';
import {
  adapterRequest, CITY, createTestClock, CREDENTIAL, rid, rig, sleep, startFakeGateway, startFakeGc, stays, tempDir, waitFor,
} from './fakes.js';

const OWNER = '5511900000001';
const OTHER = '5511900000002';
const MARKER = (pmid) => `[redelivery ${pmid}: `;

// gc took the message, pasted it and could not see the turn begin: the
// receipt is concluded and still says pending.
const PENDING = { verdict: 'pending', concludedPending: true };
const onlyFirst = (plan) => (pmid, message, index) => (index === 0 ? { ...PENDING, ...plan } : {});

async function setup(t, plan = {}) {
  const r = await rig();
  t.after(() => r.close());
  r.gc.policy = onlyFirst(plan);
  // The session keeps its id over a handoff; its log is a new file.
  r.handoff = () => { r.gc.logs.set('s-mayor', []); r.gc.panes.delete('s-mayor'); };
  // The hour: gc no longer knows the receipt, and the in-doubt rule runs.
  r.gcForgets = async () => { r.gc.restart(); await r.pump(75000, { stepMs: 5000 }); };
  r.lines = (pmid, type) => r.journal().filter((l) => l.rid === rid(pmid) && (!type || l.t === type));
  r.looks = () => r.gc.requests.filter((q) => q.route === 'GET /session/{id}/transcript').length;
  r.pendingAt = (pmid) => waitFor(() => r.lines(pmid, 'accepted').length === 1, { what: `gc's pending answer for ${pmid}` });
  r.reply = (extra = {}) => adapterRequest(r.socket, 'POST', '/publish', {
    session_id: 's-mayor', conversation: { conversation_id: OWNER }, text: 'an answer', ...extra,
  });
  r.react = (extra = {}) => adapterRequest(r.socket, 'POST', '/react', {
    session_id: 's-mayor', conversation: { conversation_id: OWNER }, emoji: '👍', ...extra,
  });
  return r;
}

function noSecondCopy(r, id, pmid) {
  assert.equal(r.gc.count(pmid), 1, 'one POST in all');
  assert.equal(r.lines(pmid, 'redelivered').length, 0, 'never marked for a second copy');
  assert.equal(r.gw.acked.has(id), true, 'acknowledged to the gateway');
  assert.equal(r.deadLetters().length, 0);
}

function oneMarkedCopy(r, pmid) {
  const posts = r.gc.postsFor(pmid);
  assert.equal(posts.length, 2, 'the first copy and exactly one more');
  assert.ok(posts[1].text.startsWith(MARKER(pmid)), posts[1].text);
}

test('read, then a handoff: the log settled it while the old log was there; no second copy', async (t) => {
  const r = await setup(t, { logPaste: true });
  const id = r.gw.addText(OWNER, 'wamid.READ', 'read before the handoff');
  r.start();
  await r.pendingAt('wamid.READ');
  await r.pump(75000, { stepMs: 5000 });
  r.handoff();
  await r.gcForgets();
  noSecondCopy(r, id, 'wamid.READ');
  assert.equal(r.lines('wamid.READ', 'accepted').at(-1).via, 'log');
  assert.deepEqual(r.lines('wamid.READ', 'probe').map((l) => [l.shape, l.found]), [['log', true]]);
});

test('the turn reaches the log only later: a look that finds nothing changes and writes nothing, the next one settles it', async (t) => {
  const r = await setup(t);
  const id = r.gw.addText(OWNER, 'wamid.LATER', 'typed while busy');
  r.start();
  await r.pendingAt('wamid.LATER');
  await r.pumpUntil(() => r.looks() >= 1, { stepMs: 5000, what: 'the first look' });
  await stays(() => r.gw.held(id) && r.lines('wamid.LATER', 'probe').length === 0, { what: 'nothing settled, nothing written' });
  r.gc.logPaste('s-mayor', { conversationId: OWNER, pmid: 'wamid.LATER', text: 'typed while busy' });
  await r.pumpUntil(() => r.gw.acked.has(id), { stepMs: 5000, what: 'the later look' });
  r.handoff();
  await r.gcForgets();
  noSecondCopy(r, id, 'wamid.LATER');
});

for (const [name, send] of [
  ['a reply', (r, message) => r.reply({ reply_to_message_id: message })],
  ['a reaction', (r, message) => r.react({ message_id: message })],
]) {
  test(`answered with ${name}, then a handoff: no second copy, though the log never showed a turn`, async (t) => {
    const r = await setup(t);
    const id = r.gw.addText(OWNER, 'wamid.ANSWERED', 'please confirm');
    r.start();
    await r.pendingAt('wamid.ANSWERED');
    const answer = await send(r, 'wamid.ANSWERED');
    assert.equal(answer.json.delivered, true);
    await waitFor(() => r.gw.acked.has(id), { what: 'the ack on the answer' });
    r.handoff();
    await r.gcForgets();
    noSecondCopy(r, id, 'wamid.ANSWERED');
    assert.equal(r.lines('wamid.ANSWERED', 'accepted').at(-1).via, name.split(' ')[1]);
  });
}

test('answered, and killed before the gateway heard of it: the restart acks from the journal; no second copy', async (t) => {
  const r = await setup(t);
  const id = r.gw.addText(OWNER, 'wamid.KILLED', 'please confirm');
  const first = r.start({ WHATSAPP_TEST_KILL_AT: 'before-ack' });
  await r.pendingAt('wamid.KILLED');
  await r.reply({ reply_to_message_id: 'wamid.KILLED' }).catch(() => {}); // the kill may cut the answer off
  assert.equal((await first.exited).signal, 'SIGKILL');
  assert.equal(r.gw.held(id), true);
  r.handoff();
  r.start();
  await waitFor(() => r.gw.acked.has(id), { what: 'the ack from the journal' });
  await r.gcForgets();
  noSecondCopy(r, id, 'wamid.KILLED');
});

test('never pasted, then a handoff: exactly one marked copy', async (t) => {
  const r = await setup(t, { paste: false });
  const id = r.gw.addText(OWNER, 'wamid.LOST', 'nobody saw this');
  r.start();
  await r.pendingAt('wamid.LOST');
  await r.pump(75000, { stepMs: 5000 });
  assert.ok(r.looks() >= 1, 'the log was looked at');
  assert.equal(r.gw.held(id), true, 'and settled nothing');
  r.handoff();
  await r.gcForgets();
  await waitFor(() => r.gw.acked.has(id), { what: 'the ack of the marked copy' });
  oneMarkedCopy(r, 'wamid.LOST');
  await r.pump(120000, { stepMs: 10000 });
  assert.equal(r.gc.count('wamid.LOST'), 2, 'no third');
});

test('a draft in the terminal pane is no evidence: never settled, one marked copy', async (t) => {
  const r = await setup(t, { panePaste: true });
  r.gc.sessionMode.set('s-mayor', 'pane');
  const id = r.gw.addText(OWNER, 'wamid.DRAFT', 'still in the input line');
  r.start();
  await r.pendingAt('wamid.DRAFT');
  await r.pump(75000, { stepMs: 5000 });
  assert.ok(r.looks() >= 1, 'the pane was read');
  assert.equal(r.gw.held(id), true, 'and settled nothing');
  await r.gcForgets();
  await waitFor(() => r.gw.acked.has(id), { what: 'the ack of the marked copy' });
  oneMarkedCopy(r, 'wamid.DRAFT');
});

test('what is no answer to this message settles nothing: exactly one marked copy', async (t) => {
  const r = await setup(t);
  const id = r.gw.addText(OWNER, 'wamid.OPEN', 'please confirm');
  r.gw.bound.add(OTHER);
  r.gw.lastInbound.set(OTHER, r.clock.now());
  r.start();
  await r.pendingAt('wamid.OPEN');
  const delivered = async (answer) => assert.equal((await answer).json.delivered, true);
  await delivered(r.reply()); // words that name no message
  await delivered(r.reply({ reply_to_message_id: 'wamid.ELSE' }));
  await delivered(r.reply({ reply_to_message_id: 'wamid.OPEN', session_id: 's-helper' })); // not a session it went to
  await delivered(r.reply({ reply_to_message_id: 'wamid.OPEN', conversation: { conversation_id: OTHER } }));
  await delivered(r.react({ message_id: 'wamid.OPEN', emoji: '' })); // a reaction taken away
  r.gw.lastInbound.set(OWNER, r.clock.now() - 25 * 60 * 60 * 1000);
  const refused = await r.reply({ reply_to_message_id: 'wamid.OPEN' });
  assert.equal(refused.json.metadata.reason, 'window_closed'); // the owner got no answer
  await stays(() => r.gw.held(id) && r.lines('wamid.OPEN', 'accepted').length === 1, { what: 'still pending' });
  r.handoff();
  await r.gcForgets();
  await waitFor(() => r.gw.acked.has(id), { what: 'the ack of the marked copy' });
  oneMarkedCopy(r, 'wamid.OPEN');
});

test('a look that fails changes nothing: the receipt is still read back, and a later look still settles', async (t) => {
  const r = await setup(t, { logPaste: true });
  r.gc.sessionMode.set('s-mayor', 500);
  const one = r.gw.addText(OWNER, 'wamid.F1', 'one');
  const two = r.gw.addText(OWNER, 'wamid.F2', 'two');
  r.start();
  await r.pendingAt('wamid.F1');
  await r.pendingAt('wamid.F2');
  await r.pumpUntil(() => r.looks() >= 1, { stepMs: 5000, what: 'the failed look' });
  const receipt = r.gc.receipts.get(r.lines('wamid.F1', 'accepted')[0].receipt_id);
  receipt.delivery = { receipt_id: receipt.receipt_id, status: 'delivered' };
  await r.pumpUntil(() => r.gw.acked.has(one), { stepMs: 5000, what: 'the read-back' });
  assert.equal(r.gw.held(two), true);
  r.gc.sessionMode.set('s-mayor', 'log');
  await r.pumpUntil(() => r.gw.acked.has(two), { stepMs: 5000, what: 'the look after it' });
  noSecondCopy(r, one, 'wamid.F1');
  noSecondCopy(r, two, 'wamid.F2');
});

test('one read a minute serves every pending message of a session', async (t) => {
  const r = await setup(t);
  const pmids = ['wamid.M1', 'wamid.M2', 'wamid.M3', 'wamid.M4'];
  const ids = pmids.map((pmid) => r.gw.addText(OWNER, pmid, 'waiting'));
  r.start();
  for (const pmid of pmids) await r.pendingAt(pmid);
  await r.pump(300000, { stepMs: 5000, realMs: 40 });
  const looks = r.looks();
  assert.ok(looks >= 3 && looks <= 6, `${looks} reads in five minutes`);
  for (const pmid of pmids) r.gc.logPaste('s-mayor', { conversationId: OWNER, pmid, text: 'waiting' });
  await r.pumpUntil(() => ids.every((id) => r.gw.acked.has(id)), { stepMs: 5000, what: 'every ack' });
  assert.equal(r.looks(), looks + 1, 'one read settled all four');
});

// --- a step held open while the answer arrives ---------------------------------

async function engine(t, { policy, hold, media }) {
  const dir = tempDir('wa-settle-');
  const clock = createTestClock(dir);
  const gw = await startFakeGateway({ clock });
  const gc = await startFakeGc({ clock });
  gc.policy = policy;
  const stateDir = path.join(dir, '.gc', 'whatsapp');
  const journal = openJournal({ stateDir, clock: clock.now });
  const deadLetters = createDeadLetters({ stateDir });
  const logs = [];
  const client = createGcClient({ base: gc.url, city: CITY });
  const inbound = createInbound({
    journal,
    deadLetters,
    media,
    city: CITY,
    clock: clock.now,
    gateway: createGatewayClient({ url: gw.url, credential: CREDENTIAL }),
    gc: hold ? { ...client, ...hold(client) } : client,
    log: (line) => logs.push(line),
  });
  t.after(async () => {
    inbound.stop();
    await gw.close();
    await gc.close();
    journal.close();
    fs.rmSync(dir, { recursive: true, force: true });
  });
  async function until(predicate, what) {
    const end = Date.now() + 5000;
    while (!predicate()) {
      assert.ok(Date.now() < end, `waiting for ${what}: ${logs.slice(-4).join(', ')}`);
      await inbound.tick();
      await sleep(5);
    }
  }
  async function pump(ms, stepMs = 5000) {
    for (let left = ms; left > 0; left -= stepMs) {
      clock.advance(stepMs);
      for (let i = 0; i < 4; i++) { await inbound.tick(); await sleep(5); }
    }
  }
  const answer = (pmid) => inbound.answered({ conversationId: OWNER, messageId: pmid, sessionId: 's-mayor', by: 'reply' });
  const lines = (pmid) => fs.readFileSync(journal.file, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line)).filter((line) => line.rid === rid(pmid));
  return { clock, gw, gc, journal, deadLetters, logs, lines, inbound, until, pump, answer };
}

test('answered while gc still holds the POST open: the pending answer that comes after it does not reopen the message', async (t) => {
  let release;
  const replyAfter = new Promise((resolve) => { release = resolve; });
  const w = await engine(t, { policy: (pmid, message, index) => (index === 0 ? { ...PENDING, replyAfter } : {}) });
  w.gw.ackBehaviour.push(500); // the ack is still owed when gc's answer arrives
  const id = w.gw.addText(OWNER, 'wamid.OPENPOST', 'please confirm');
  await w.until(() => w.gc.pastes.length === 1, 'the paste');
  await w.answer('wamid.OPENPOST'); // gc named no session yet: the routed agent's is asked for
  release();
  await w.until(() => w.gc.posts[0].answered, 'gc\'s answer');
  await w.pump(10000);
  w.gc.restart();
  await w.pump(75000);
  w.gw.ackBehaviour.splice(0, Infinity, 'ok');
  await w.pump(75000);
  assert.equal(w.gc.count('wamid.OPENPOST'), 1);
  assert.equal(w.gw.acked.has(id), true);
});

// Holds one of the engine's own steps open: pass() waits, once on, until release().
function latch() {
  const l = { on: false, hit: false };
  const open = new Promise((resolve) => { l.release = resolve; });
  l.pass = async () => { if (l.on) { l.hit = true; await open; } };
  return l;
}

const image = (id) => ({ from: OWNER, id, timestamp: '1', type: 'image', image: { id: 'media-1', mime_type: 'image/jpeg' } });

for (const race of [
  {
    name: 'the in-doubt look, which found nothing',
    hold: (client, l) => ({ sessionTranscript: async (...args) => { const answer = await client.sessionTranscript(...args); await l.pass(); return answer; } }),
  },
  {
    name: 'the in-doubt look, which found it too',
    plan: { logPaste: true },
    hold: (client, l) => ({ sessionTranscript: async (...args) => { const answer = await client.sessionTranscript(...args); await l.pass(); return answer; } }),
  },
  {
    name: 'the download of the picture for the second copy',
    message: image,
    media: (l) => ({ hydrate: async () => { await l.pass(); return { ok: true }; }, describe: () => '[a picture]' }),
  },
  {
    name: 'a read-back that then says failed',
    hold: (client, l) => ({ receipt: async (id) => { await l.pass(); return client.receipt(id); } }),
    then: (w) => w.gc.conclude([...w.gc.receipts.keys()][0], { status: 'failed', delivered_bytes: 0 }),
  },
  {
    name: 'a POST that gc then refuses',
    fromTheStart: true,
    hold: (client, l) => ({ postInbound: async (m) => { await client.postInbound(m); await l.pass(); throw Object.assign(new Error('HTTP 400'), { status: 400 }); } }),
    then: () => {},
  },
]) {
  test(`answered during ${race.name}: no second copy, no dead letter, settled once`, async (t) => {
    const l = latch();
    l.on = Boolean(race.fromTheStart);
    const w = await engine(t, { policy: onlyFirst(race.plan), hold: race.hold && ((client) => race.hold(client, l)), media: race.media?.(l) });
    w.gw.ackBehaviour.push(500); // while the ack is owed, only the journal says it is settled
    const id = w.gw.addDelivery({ wa_id: OWNER, message: race.message?.('wamid.RACE') ?? { from: OWNER, id: 'wamid.RACE', timestamp: '1', type: 'text', text: { body: 'please confirm' } } });
    const entry = () => w.journal.entries.get(rid('wamid.RACE'));
    if (!race.fromTheStart) {
      await w.until(() => entry()?.accepted, 'gc\'s pending answer');
      l.on = true;
      (race.then ?? (() => w.gc.restart()))(w);
      w.clock.advance(5000);
    }
    await w.until(() => l.hit, 'the held step');
    await w.answer('wamid.RACE');
    l.release();
    await w.pump(75000);
    assert.equal(w.gc.count('wamid.RACE'), 1, 'one POST in all');
    assert.equal(w.deadLetters.count(), 0);
    assert.equal(w.lines('wamid.RACE').filter((line) => line.verdict === 'delivered').length, 1);
    w.gw.ackBehaviour.splice(0, Infinity, 'ok');
    await w.pump(75000);
    assert.equal(w.gw.acked.has(id), true);
  });
}

test('a session whose log cannot be read does not keep the look from another', async (t) => {
  const w = await engine(t, { policy: (pmid) => ({ ...PENDING, logPaste: true, sessionId: pmid === 'wamid.S1' ? 's-broken' : 's-mayor' }) });
  w.gc.logs.set('s-broken', []);
  w.gc.sessionMode.set('s-broken', 500);
  const broken = w.gw.addText(OWNER, 'wamid.S1', 'one');
  const good = w.gw.addText(OWNER, 'wamid.S2', 'two');
  await w.until(() => ['wamid.S1', 'wamid.S2'].every((pmid) => w.journal.entries.get(rid(pmid))?.accepted), 'both pending answers');
  await w.pump(15000);
  await w.until(() => w.gw.acked.has(good), 'the look at the other session');
  assert.equal(w.gw.held(broken), true);
});

// An older gc answers a slow fan-out with a bare pending receipt and names
// the sessions only once the receipt is read back.
const bare = (client) => ({
  postInbound: async (message) => {
    const answer = await client.postInbound(message);
    delete answer.delivery.members;
    return answer;
  },
});

test('gc names the sessions only in the read-back: the answer settles by those, with no route lookup to depend on', async (t) => {
  const w = await engine(t, { policy: () => PENDING, hold: bare });
  w.gc.sessionErrors.push(...Array(50).fill(503));
  const id = w.gw.addText(OWNER, 'wamid.BARE', 'please confirm');
  await w.until(() => w.journal.entries.get(rid('wamid.BARE'))?.accepted, 'gc\'s pending answer');
  assert.deepEqual(w.journal.entries.get(rid('wamid.BARE')).members, []);
  await w.pump(5000);
  await w.inbound.answered({ conversationId: OWNER, messageId: 'wamid.BARE', sessionId: 's-helper', by: 'reply' });
  assert.equal(w.gw.held(id), true, 'another session\'s answer settles nothing');
  await w.answer('wamid.BARE');
  await w.until(() => w.gw.acked.has(id), 'the ack on the answer');
});

test('a failed route lookup for one message does not keep the look from another; a look has a minute to answer', async (t) => {
  const limits = [];
  let first = true;
  const w = await engine(t, {
    policy: (pmid) => ({ verdict: 'pending', logPaste: pmid === 'wamid.NAMED' }),
    hold: (client) => ({
      postInbound: async (message) => {
        const answer = await client.postInbound(message);
        if (first) delete answer.delivery.members;
        first = false;
        return answer;
      },
      sessionTranscript: (id, timeoutMs) => { limits.push(timeoutMs); return client.sessionTranscript(id, timeoutMs); },
    }),
  });
  w.gc.sessionErrors.push(...Array(50).fill({ status: 409 })); // the route is ambiguous
  const unnamed = w.gw.addText(OWNER, 'wamid.UNNAMED', 'one');
  const named = w.gw.addText(OTHER, 'wamid.NAMED', 'two'); // in the same chat it would wait for the first
  await w.until(() => ['wamid.UNNAMED', 'wamid.NAMED'].every((pmid) => w.journal.entries.get(rid(pmid))?.accepted), 'both pending answers');
  await w.pump(15000);
  await w.until(() => w.gw.acked.has(named), 'the look at the named session');
  assert.equal(w.gw.held(unnamed), true);
  assert.deepEqual(limits, [60000]);
});

test('sent to a session that is gone since: the mayor answers from its new one, and that settles it', async (t) => {
  const w = await engine(t, { policy: () => ({ ...PENDING, sessionId: 's-before' }) });
  const id = w.gw.addText(OWNER, 'wamid.MOVED', 'please confirm');
  await w.until(() => w.journal.entries.get(rid('wamid.MOVED'))?.accepted, 'gc\'s pending answer');
  assert.deepEqual(w.journal.entries.get(rid('wamid.MOVED')).members, ['s-before']);
  await w.answer('wamid.MOVED');
  await w.until(() => w.gw.acked.has(id), 'the ack on the answer');
});

test('a terminal hold is the operator\'s: an answer does not resolve it', async (t) => {
  const w = await engine(t, { policy: () => ({ ...PENDING, terminal: true }) });
  const id = w.gw.addText(OWNER, 'wamid.HELD', 'held');
  await w.until(() => w.journal.entries.get(rid('wamid.HELD'))?.held, 'the hold');
  await w.answer('wamid.HELD');
  await w.pump(75000);
  assert.equal(w.gw.held(id), true);
  assert.equal(w.gc.count('wamid.HELD'), 1);
});
