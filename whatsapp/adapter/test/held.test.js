// gc answers "held" when the session's input line already holds text: it typed
// nothing, and asks for the message to be kept and tried again. The adapter
// keeps the same copy and tries until it lands, for at most the 24 hours of
// the pending deadline. A second, marked copy gc could not type is tried
// again the same way.
//
// The engine runs in process on the fakes, on a clock the test steps.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';

import { createDeadLetters } from '../src/deadletter.js';
import { createGatewayClient } from '../src/gateway.js';
import { createGcClient } from '../src/gc.js';
import { createInbound, verdictOf } from '../src/inbound.js';
import { openJournal } from '../src/journal.js';
import { CITY, createTestClock, CREDENTIAL, rid, sleep, startFakeGateway, startFakeGc, tempDir } from './fakes.js';

const OWNER = 'example-owner';
const ONE = 'example-one';
const MINUTE = 60 * 1000;
const HOUR = 60 * MINUTE;
const marked = (post) => post.text.startsWith('[redelivery ');

// Nothing typed: held, and failed with no byte in the session.
const HELD = { verdict: 'held', paste: false, deliveredBytes: 0 };
const FAILED = { verdict: 'failed', paste: false, deliveredBytes: 0 };
// Concluded, still pending, and nobody saw a turn begin.
const PENDING = { verdict: 'pending', concludedPending: true, paste: false, deliveredBytes: 0 };
const TAKEN = { logPaste: true };

async function setup(t, policy) {
  const dir = tempDir('wa-held-');
  const clock = createTestClock(dir);
  const gw = await startFakeGateway({ clock });
  const gc = await startFakeGc({ clock });
  gc.messageReceipts = true;
  gc.dedupFanout = true;
  const t0 = clock.now();
  const elapsed = () => clock.now() - t0;
  gc.policy = (pmid, message, index) => policy({ pmid, index, ms: elapsed() });
  const stateDir = path.join(dir, '.gc', 'whatsapp');
  const w = { gw, gc, elapsed, logs: [], notices: [] };
  let open = 0; // the engine's requests to gc without an answer yet
  const fetchImpl = async (...args) => { open += 1; try { return await fetch(...args); } finally { open -= 1; } };
  w.start = () => {
    w.journal = openJournal({ stateDir, clock: clock.now });
    w.deadLetters = createDeadLetters({ stateDir });
    w.engine = createInbound({
      journal: w.journal, deadLetters: w.deadLetters, city: CITY, clock: clock.now,
      gateway: createGatewayClient({ url: gw.url, credential: CREDENTIAL }),
      gc: createGcClient({ base: gc.url, city: CITY, fetchImpl }),
      log: (line) => w.logs.push(line),
      notices: { track() {}, forget() {}, act() {}, stop: (id, definite) => w.notices.push(['stop', definite]), result: (id, kind) => w.notices.push(kind) },
    });
  };
  w.stop = () => { w.engine.stop(); w.journal.close(); };
  w.start();
  t.after(async () => {
    w.stop();
    await gw.close();
    await gc.close();
    fs.rmSync(dir, { recursive: true, force: true });
  });
  // Ticks until the engine has nothing more to do at this instant: no request
  // open and no new one for a few rounds.
  async function quiet() {
    let seen = -1;
    for (let calm = 0; calm < 4;) {
      await w.engine.tick();
      await sleep(3);
      const now = gc.requests.length + gw.acked.size;
      calm = now === seen && !open ? calm + 1 : 0;
      seen = now;
    }
  }
  w.run = async (ms, stepMs = 5000) => {
    await quiet();
    for (const end = elapsed() + ms; elapsed() < end;) {
      clock.advance(Math.min(stepMs, end - elapsed()));
      await quiet();
    }
  };
  w.entry = (pmid = ONE) => w.journal.entries.get(rid(pmid));
  w.times = (pmid = ONE) => gc.postsFor(pmid).map((p) => p.at - t0);
  return w;
}

test('held for ten minutes, then taken: the same copy is tried until it lands, once, with no mark', async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 10 * MINUTE ? HELD : TAKEN));
  const id = w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(12 * MINUTE);
  assert.equal(w.gc.pastes.length, 1, 'it reached the session, once');
  assert.equal(w.gc.posts.some(marked), false, 'nothing was typed before, so no copy carries the redelivery mark');
  assert.equal(w.deadLetters.count(), 0);
  assert.equal(w.gw.acked.has(id), true);
  const gaps = w.times().slice(1).map((at, i) => at - w.times()[i]);
  assert.ok(Math.max(...gaps) <= 65000, `never more than a minute apart, on 5 s steps: ${gaps}`);
  assert.ok(gaps.length < 20, `and no storm: ${gaps.length} repeats`);
});

test('gc says held only when its receipt is read back: kept and tried again the same way', async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 5 * MINUTE ? { ...HELD, verdict: 'pending' } : TAKEN));
  const id = w.gw.addText(OWNER, ONE, 'fixture');
  for (let i = 0; i < 80; i++) {
    for (const r of w.gc.receipts.values()) {
      if (r.state === 'pending') w.gc.conclude(r.receipt_id, { status: 'held', delivered_bytes: 0, expected_bytes: 7, members: [{ session_id: 's-mayor', status: 'held', delivered_bytes: 0, expected_bytes: 7 }] });
    }
    await w.run(5000);
  }
  assert.equal(w.gc.pastes.length, 1);
  assert.equal(w.gc.posts.some(marked), false);
  assert.equal(w.deadLetters.count(), 0);
  assert.equal(w.gw.acked.has(id), true);
});

test('messages behind a held one wait their turn and arrive in order', async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 3 * MINUTE ? HELD : TAKEN));
  for (const pmid of [ONE, 'example-two', 'example-three']) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(2 * MINUTE);
  assert.deepEqual([...new Set(w.gc.posts.map((p) => p.pmid))], [ONE], 'only the first is tried while it is held');
  await w.run(3 * MINUTE);
  assert.deepEqual(w.gc.pastes.map((p) => p.pmid), [ONE, 'example-two', 'example-three']);
});

test('a restart in the middle of a hold goes on with the same copy', async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 5 * MINUTE ? HELD : TAKEN));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(2 * MINUTE);
  w.stop();
  w.start();
  await w.run(5 * MINUTE);
  assert.equal(w.gc.pastes.length, 1);
  assert.equal(w.gc.posts.some(marked), false);
  assert.equal(w.deadLetters.count(), 0);
});

test('held for 24 hours: given up, and the file says nothing was typed', async (t) => {
  const w = await setup(t, () => HELD);
  const id = w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(23 * HOUR, 10 * MINUTE);
  assert.equal(w.deadLetters.count(), 0, 'not before the 24 hours');
  await w.run(90 * MINUTE, 10 * MINUTE);
  const [line] = w.deadLetters.entries();
  assert.equal(line?.reason, 'held_deadline');
  assert.deepEqual([line.last_step, line.reached], ['held', 'no']);
  assert.equal(w.gc.pastes.length, 0);
  assert.equal(w.gw.acked.has(id), true, 'and the gateway is told');
});

for (const [name, answer] of [['held', HELD], ['failed with nothing typed', FAILED]]) {
  test(`the marked copy is ${name}: it is tried again until it lands`, async (t) => {
    // The first copy: pending, seen by nobody; gc forgets it after an hour.
    const w = await setup(t, ({ index, ms }) => (index === 0 ? PENDING : ms < 70 * MINUTE ? answer : TAKEN));
    const id = w.gw.addText(OWNER, ONE, 'fixture');
    await w.run(60 * MINUTE, MINUTE);
    w.gc.restart();
    await w.run(20 * MINUTE, 15000);
    assert.deepEqual(w.gc.postsFor(ONE).map(marked).slice(0, 2), [false, true]);
    assert.equal(w.gc.postsFor(ONE).slice(1).every(marked), true, 'every repeat keeps the mark');
    assert.equal(w.gc.pastes.length, 1);
    assert.equal(w.deadLetters.count(), 0);
    assert.equal(w.gw.acked.has(id), true);
  });
}

// A try reaches the session but its answer is lost, and gc, asked for the
// message, still names the held try before it. The next try is suppressed.
for (const [name, plan, settled] of [
  ['the log shows the turn: settled', TAKEN, true],
  ['the log does not: given up as perhaps delivered, never as unrouted', {}, false],
]) {
  test(`gc suppresses a repeat because an earlier copy landed; ${name}`, async (t) => {
    const w = await setup(t, ({ index }) => (index === 0 ? HELD : { ...plan, emptyBody: true }));
    const id = w.gw.addText(OWNER, ONE, 'fixture');
    await w.run(5000, 1000);
    assert.equal(w.gc.count(ONE), 2);
    [...w.gc.receipts.values()].at(-1).pmid = 'lost';
    await w.run(2 * MINUTE);
    assert.equal(w.gc.count(ONE), 3, 'the suppressed repeat');
    assert.equal(w.gc.pastes.length, 1);
    assert.deepEqual(w.deadLetters.entries().map((l) => [l.reason, l.reached]), settled ? [] : [['redelivery_no_route', 'perhaps']]);
    assert.equal(w.gw.acked.has(id), true);
  });
}

test('the owner sees the message as read only once it is in the session', async (t) => {
  const w = await setup(t, ({ ms }) => (ms < MINUTE ? HELD : TAKEN));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(45000);
  assert.deepEqual(w.gw.reads, [], 'no blue ticks while gc holds it');
  await w.run(2 * MINUTE);
  assert.deepEqual(w.gw.reads, [ONE]);
});

test('a hold starts no never-silent failure clock: a line to the owner is for a message that failed', async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 5 * MINUTE ? HELD : TAKEN));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(4 * MINUTE);
  assert.deepEqual([...new Set(w.notices)], ['pending']);
  await w.run(3 * MINUTE);
  assert.equal(w.notices.at(-1), 'delivered');
});

test('the journal keeps a held answer as a failure, which an adapter without this rule can still act on', async (t) => {
  const w = await setup(t, () => HELD);
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(2000, 1000);
  const { verdict, held } = w.entry().accepted;
  assert.deepEqual({ verdict, held }, { verdict: 'failed', held: true });
});

// What the dead-letter file says of each way to give up: gc's last word, and
// whether a copy may have reached the session.
for (const [name, policy, reason, step, reached] of [
  ['failed four times', () => FAILED, 'repost_bound', 'failed', 'no'],
  ['a fragment, then failures', ({ index }) => (index === 0 ? { verdict: 'partial', deliveredBytes: 3 } : FAILED), 'repost_bound', 'failed', 'perhaps'],
  ['refused by gc', () => ({ status: 422 }), 'rejected', 'rejected', 'no'],
  ['nobody routed', () => ({ noMembers: true }), 'no_route', 'no_route', 'no'],
  ['pending, forgotten, pending again', () => PENDING, 'in_doubt', 'pending', 'perhaps'],
  ['no usable answer, then refused', ({ index }) => (index === 0 ? { emptyBody: true, paste: false } : { status: 422 }), 'rejected', 'rejected', 'perhaps'],
  ['no usable answer twice', () => ({ emptyBody: true, paste: false }), 'in_doubt', 'no_answer', 'perhaps'],
]) {
  test(`the file keeps the last step: ${name}`, async (t) => {
    const w = await setup(t, policy);
    w.gc.messageReceipts = !policy({ index: 0 }).emptyBody; // else gc would name the copy whose answer was lost
    w.gw.addText(OWNER, ONE, 'fixture');
    for (let i = 0; i < 3 && !w.deadLetters.count(); i++) {
      await w.run(MINUTE, 10000);
      if (step === 'pending') w.gc.restart();
    }
    const [line] = w.deadLetters.entries();
    assert.deepEqual([line?.reason, line?.last_step, line?.reached], [reason, step, reached]);
  });
}

test('the verdict table: held is a failure with nothing typed, and a fragment still counts as partial', () => {
  const member = (status, bytes = 0) => ({ session_id: 's', status, delivered_bytes: bytes, expected_bytes: 9 });
  const of = (status, ...members) => verdictOf({ status, delivered_bytes: 0, expected_bytes: 9, members });
  assert.deepEqual(of('held', member('held')), { verdict: 'failed', terminal: false, held: true });
  assert.deepEqual(of('held', member('held'), member('failed')), { verdict: 'failed', terminal: false, held: true });
  assert.deepEqual(of('held', member('held'), member('partial', 4)), { verdict: 'partial', terminal: false });
  assert.deepEqual(of('failed', member('failed')), { verdict: 'failed', terminal: false });
});
