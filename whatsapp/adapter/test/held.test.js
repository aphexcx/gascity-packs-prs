// gc answers "held" when the session's input line already holds text, and
// "failed" with no byte delivered when it could not reach the session, for
// example while that restarts. Either way it typed nothing. The adapter keeps
// the same copy and tries until it lands, for at most 24 hours from gc's first
// answer. A second, marked copy gc could not type is tried again the same way.
// A copy that landed in part keeps the bound of three repeats.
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
import { createNeverSilent } from '../src/never-silent.js';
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
const FRAGMENT = { verdict: 'partial', deliveredBytes: 3 };
const NOTHING_TYPED = [['held', HELD], ['failed', FAILED]];

async function setup(t, policy, { alarm = false, slowPosts = false } = {}) {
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
  const w = { gw, gc, elapsed, logs: [], notices: [], ownerLines: [] };
  let open = 0; // the engine's requests to gc without an answer yet
  const fetchImpl = async (...args) => {
    if (slowPosts && String(args[0]).endsWith('/extmsg/inbound')) return fetch(...args);
    open += 1;
    try { return await fetch(...args); } finally { open -= 1; }
  };
  // never-silent as a box that switched it on runs it; else what it is told.
  const neverSilent = alarm && createNeverSilent({
    enabled: true, stateDir, clock: clock.now, sendLocal: async () => {}, post: async () => { w.ownerLines.push(elapsed()); },
  });
  const heard = { track() {}, forget() {}, act() {}, stop: (id, definite) => w.notices.push(['stop', definite]), result: (id, kind) => w.notices.push(kind) };
  w.start = () => {
    w.journal = openJournal({ stateDir, clock: clock.now });
    w.deadLetters = createDeadLetters({ stateDir });
    w.engine = createInbound({
      journal: w.journal, deadLetters: w.deadLetters, city: CITY, clock: clock.now,
      gateway: createGatewayClient({ url: gw.url, credential: CREDENTIAL, fetchImpl }),
      gc: createGcClient({ base: gc.url, city: CITY, fetchImpl }),
      log: (line) => w.logs.push(line),
      notices: neverSilent || heard,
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
      if (neverSilent) await neverSilent.poll();
    }
  };
  w.entry = (pmid = ONE) => w.journal.entries.get(rid(pmid));
  w.times = (pmid = ONE) => gc.postsFor(pmid).map((p) => p.at - t0);
  return w;
}

for (const [name, answer] of NOTHING_TYPED) test(`${name} for ten minutes, then taken: the same copy is tried until it lands, once, with no mark`, async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 10 * MINUTE ? answer : TAKEN));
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

// A gc that answers each try with pending, and the outcome only when its
// receipt is read back: neither the owner's phone nor the alarm may take a
// repeat for news.
for (const [name, answer] of NOTHING_TYPED) test(`gc says ${name} only when its receipt is read back: kept and tried again the same way`, async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 5 * MINUTE ? { ...answer, verdict: 'pending' } : TAKEN), { alarm: true });
  const id = w.gw.addText(OWNER, ONE, 'fixture');
  for (let i = 0; i < 80; i++) {
    for (const r of w.gc.receipts.values()) {
      if (r.state === 'pending') w.gc.conclude(r.receipt_id, { status: name, delivered_bytes: 0, expected_bytes: 7, members: [{ session_id: 's-mayor', status: name, delivered_bytes: 0, expected_bytes: 7 }] });
    }
    await w.run(5000);
  }
  assert.equal(w.gc.pastes.length, 1);
  assert.equal(w.gc.posts.some(marked), false);
  assert.equal(w.deadLetters.count(), 0);
  assert.equal(w.gw.acked.has(id), true);
  assert.deepEqual(w.gw.reads, [ONE], 'one read receipt, not one a try');
  assert.equal(w.ownerLines.length, name === 'failed' ? 1 : 0, 'a line to the owner is for a message that failed');
  if (name === 'failed') assert.ok(w.ownerLines[0] >= 3 * MINUTE && w.ownerLines[0] < 4 * MINUTE, `at ${w.ownerLines[0]} ms`);
});

for (const [name, answer] of NOTHING_TYPED) test(`messages behind a ${name} one wait their turn and arrive in order`, async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 3 * MINUTE ? answer : TAKEN));
  for (const pmid of [ONE, 'example-two', 'example-three']) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(2 * MINUTE);
  assert.deepEqual([...new Set(w.gc.posts.map((p) => p.pmid))], [ONE], 'only the first is tried until it lands');
  await w.run(3 * MINUTE);
  assert.deepEqual(w.gc.pastes.map((p) => p.pmid), [ONE, 'example-two', 'example-three']);
});

// gc answers most posts with pending and has the outcome a moment later, on
// the receipt. Until that is read nobody knows whether the message is in the
// session, so the next one of the chat waits.
const TWO = 'example-two';
const THREE = 'example-three';
const order = (w) => w.gc.pastes.map((p) => p.pmid);

for (const [name, answer] of NOTHING_TYPED) test(`pending, and then ${name} on the receipt: the next message waits, also when the session is free again in between`, async (t) => {
  // The first two tries of ONE put nothing there; whatever is posted after them lands.
  const w = await setup(t, ({ pmid, index }) => ({ ...(pmid === ONE && index < 2 ? answer : TAKEN), answersFirst: true }));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(5500, 500);
  w.gw.addText(OWNER, TWO, 'fixture');
  await w.run(30000, 250);
  assert.deepEqual(order(w), [ONE, TWO]);
  assert.equal(w.gc.posts.some(marked), false);
});

for (const [name, answer] of NOTHING_TYPED) test(`pending, and then ${name} on the receipt, for a day: the 24 hours of the next message begin when the first is given up`, async (t) => {
  let free = Infinity;
  const w = await setup(t, ({ ms }) => ({ ...(ms < free ? answer : TAKEN), answersFirst: true }));
  for (const pmid of [ONE, TWO, THREE]) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(MINUTE);
  assert.deepEqual([TWO, THREE].map((pmid) => w.gc.count(pmid)), [0, 0]);
  await w.run(24 * HOUR, HOUR);
  await w.run(10 * MINUTE);
  const givenUp = () => w.deadLetters.entries().map((l) => l.rid);
  assert.deepEqual(givenUp(), [rid(ONE)]);
  await w.run(23 * HOUR, HOUR);
  assert.deepEqual(givenUp(), [rid(ONE)], 'the second has a day of its own');
  free = w.elapsed();
  await w.run(5 * MINUTE);
  assert.deepEqual(order(w), [TWO, THREE]);
  assert.equal(w.deadLetters.count(), 1);
});

for (const [name] of NOTHING_TYPED) test(`the answer to a post takes seconds, and the receipt reads pending and then ${name}: the next message waits`, async (t) => {
  let answerNow;
  const replyAfter = new Promise((resolve) => { answerNow = resolve; });
  const w = await setup(t, ({ pmid, index }) => (pmid === ONE && index === 0 ? { verdict: 'pending', paste: false, replyAfter } : TAKEN), { slowPosts: true });
  for (const pmid of [ONE, TWO]) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(10000, 1000);
  assert.equal(w.gc.requests.some((r) => r.route === 'GET /extmsg/inbound/receipts'), true, 'the receipt was asked for');
  assert.deepEqual(w.gc.posts.map((p) => p.pmid), [ONE]);
  const [receipt] = w.gc.receipts.values();
  w.gc.conclude(receipt.receipt_id, { status: name, delivered_bytes: 0, expected_bytes: 7, members: [{ session_id: 's-mayor', status: name, delivered_bytes: 0, expected_bytes: 7 }] });
  answerNow();
  await w.run(30000, 1000);
  assert.deepEqual(order(w), [ONE, TWO]);
});

// A concluded receipt that still says pending: the whole copy is in the
// session, and only the turn was not seen. Nothing can get ahead of that one.
const WHOLE = { verdict: 'pending', concludedPending: true };
for (const [name, plan, within] of [['at once', WHOLE, 0], ['on the receipt', { ...WHOLE, answersFirst: true }, 2000]]) {
  test(`gc says ${name} that the whole copy is in the session, the turn not seen: the next message does not wait for that`, async (t) => {
    const w = await setup(t, ({ pmid }) => (pmid === ONE ? plan : TAKEN));
    for (const pmid of [ONE, TWO]) w.gw.addText(OWNER, pmid, 'fixture');
    await w.run(within, 250);
    assert.deepEqual(order(w), [ONE, TWO]);
    assert.equal(w.entry().accepted.verdict, 'pending', 'the first is not settled by it');
  });
}

test('a burst of four, each answered pending first: they follow one another within two seconds', async (t) => {
  const w = await setup(t, () => ({ ...TAKEN, answersFirst: true }));
  const four = [ONE, TWO, THREE, 'example-four'];
  for (const pmid of four) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(20000, 250);
  assert.deepEqual(order(w), four);
  const at = w.gc.posts.map((p) => p.at);
  const gaps = at.slice(1).map((ms, i) => ms - at[i]);
  assert.ok(Math.max(...gaps) <= 2000, `${gaps}`);
  assert.equal(w.gc.posts.length, 4);
});

test('gc is down while the next message waits for a receipt: the read is tried on the ladder, not at every tick', async (t) => {
  const w = await setup(t, () => ({ verdict: 'pending' }));
  for (const pmid of [ONE, TWO]) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(1000, 250);
  await w.gc.down();
  await w.run(30000, 250);
  await w.gc.up();
  assert.ok(w.logs.filter((l) => l.includes('step failed')).length <= 5, w.logs.join('; '));
  assert.equal(w.gc.count(TWO), 0);
});

// The first message is in the session, its turn never seen; the second is held
// behind it. An hour later gc forgets the first, its marked copy goes to the
// front, and is held for the rest of the day.
for (const [name, answer] of NOTHING_TYPED) test(`${name} behind a message that comes to the front again: its own 24 hours begin anew when that one is gone`, async (t) => {
  let free = Infinity;
  const w = await setup(t, ({ pmid, index, ms }) => (pmid === ONE && index === 0 ? WHOLE : { ...(ms < free ? answer : TAKEN), answersFirst: name === 'held' }));
  for (const pmid of [ONE, TWO]) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(HOUR, 5 * MINUTE);
  assert.ok(w.gc.count(TWO) > 5, 'the second is tried');
  w.gc.restart();
  await w.run(24 * HOUR, HOUR);
  await w.run(5 * MINUTE);
  const givenUp = () => w.deadLetters.entries().map((l) => l.rid);
  assert.deepEqual(givenUp(), [rid(ONE)]);
  w.stop();
  w.start();
  await w.run(22 * HOUR, HOUR);
  assert.deepEqual(givenUp(), [rid(ONE)], 'also over a restart');
  free = w.elapsed();
  await w.run(5 * MINUTE);
  assert.deepEqual(order(w), [ONE, TWO]);
  assert.equal(w.deadLetters.count(), 1);
});

test('a message that came to the front again runs in gc for the rest of its day: the next has its own day then, for a slow receipt too', async (t) => {
  // ONE: whole in the session, forgotten, and its marked copy never concludes.
  // TWO: held, and once ONE is gone its try takes gc twenty seconds.
  const w = await setup(t, ({ pmid, index, ms }) => (pmid === ONE ? (index === 0 ? WHOLE : { verdict: 'pending', paste: false }) : ms < 2 * HOUR ? HELD : { verdict: 'pending' }));
  for (const pmid of [ONE, TWO]) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(HOUR, 5 * MINUTE);
  w.gc.restart();
  await w.run(HOUR, 5 * MINUTE);
  assert.equal(w.gc.count(ONE), 2);
  w.stop();
  w.start();
  await w.run(23 * HOUR, HOUR);
  assert.deepEqual(w.deadLetters.entries().map((l) => [l.rid, l.reason]), [[rid(ONE), 'pending_deadline']]);
  await w.run(20000);
  const slow = [...w.gc.receipts.values()].at(-1);
  assert.deepEqual([slow.pmid, slow.state], [TWO, 'pending']);
  assert.equal(w.deadLetters.count(), 1);
  w.gc.conclude(slow.receipt_id, { status: 'held', delivered_bytes: 0, expected_bytes: 7, members: [{ session_id: 's-mayor', status: 'held', delivered_bytes: 0, expected_bytes: 7 }] });
  const posts = w.gc.count(TWO);
  await w.run(6 * MINUTE);
  assert.ok(w.gc.count(TWO) > posts, 'and it is tried again');
  assert.equal(w.deadLetters.count(), 1);
});

test('the first message is in the session, its turn not seen, and the adapter restarts: the 24 hours of a held one behind it go on', async (t) => {
  const w = await setup(t, ({ pmid }) => (pmid === ONE ? WHOLE : HELD));
  for (const pmid of [ONE, TWO]) w.gw.addText(OWNER, pmid, 'fixture');
  await w.run(5 * MINUTE);
  const [firstAnswer, posts] = [w.entry(TWO).firstAccepted.at, w.gc.count(TWO)];
  w.stop();
  w.start();
  await w.run(5 * MINUTE);
  assert.ok(w.gc.count(TWO) > posts);
  assert.equal(w.entry(TWO).firstAccepted.at, firstAnswer);
});

// The clock jumps, or the box was off for a day.
for (const [name, answer] of NOTHING_TYPED) test(`${name}, and then a day goes by without a try: tried once more before it is given up`, async (t) => {
  const w = await setup(t, ({ ms }) => (ms < HOUR ? answer : TAKEN));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(MINUTE);
  await w.run(25 * HOUR, 25 * HOUR);
  assert.equal(w.deadLetters.count(), 0);
  assert.equal(w.gc.pastes.length, 1);
});

for (const [name, answer] of NOTHING_TYPED) test(`${name} to the last minute of the 24 hours: given up when they are over, with no try after them`, async (t) => {
  const w = await setup(t, () => answer);
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(24 * HOUR - 5 * MINUTE, 30 * MINUTE);
  await w.run(10 * MINUTE);
  assert.equal(w.deadLetters.count(), 1);
  assert.ok(w.times().at(-1) < 24 * HOUR && w.times().at(-1) > 24 * HOUR - 2 * MINUTE, `${w.times().at(-1)}`);
});

for (const [name, answer] of NOTHING_TYPED) test(`${name}, and the adapter restarts in the middle: it goes on with the same copy`, async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 5 * MINUTE ? answer : TAKEN));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(2 * MINUTE);
  w.stop();
  w.start();
  await w.run(5 * MINUTE);
  assert.equal(w.gc.pastes.length, 1);
  assert.equal(w.gc.posts.some(marked), false);
  assert.equal(w.deadLetters.count(), 0);
});

for (const [name, answer] of NOTHING_TYPED) test(`${name} for 24 hours: given up once, and the file says nothing was typed`, async (t) => {
  const w = await setup(t, () => answer);
  const id = w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(23 * HOUR, HOUR);
  assert.equal(w.deadLetters.count(), 0, 'not before the 24 hours');
  await w.run(2 * HOUR, 30 * MINUTE);
  assert.equal(w.deadLetters.count(), 1);
  const [line] = w.deadLetters.entries();
  assert.equal(line.reason, 'held_deadline');
  assert.deepEqual([line.last_step, line.reached], [name, 'no']);
  assert.match(line.detail, new RegExp(`24 hours after gc's first answer.*${name}`), 'the words fit both answers');
  assert.equal(w.gc.pastes.length, 0);
  assert.equal(w.gw.acked.has(id), true, 'and the gateway is told');
  assert.deepEqual(w.notices.filter(Array.isArray), [['stop', true]], 'an alarm hears that it did not arrive, not that it may have');
});

for (const [name, answer] of NOTHING_TYPED) test(`${name} is gc's first answer after a day away: the 24 hours start there, not at the first post`, async (t) => {
  let back = Infinity;
  const w = await setup(t, ({ ms }) => (ms < back ? answer : TAKEN));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.gc.down();
  await w.run(25 * HOUR, HOUR);
  assert.equal(w.entry().posts > 0 && w.gc.count(ONE) === 0, true, 'posted, and refused at the door');
  await w.gc.up();
  back = w.elapsed() + 10 * MINUTE;
  await w.run(12 * MINUTE);
  assert.equal(w.deadLetters.count(), 0);
  assert.equal(w.gc.pastes.length, 1);
});

for (const [name, answer] of NOTHING_TYPED) {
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
// message, still names the try before it, which typed nothing. That receipt
// says nothing of the lost one: the session's log does, and without it the
// in-doubt rule sends its one marked copy.
const LOST = 1;
async function lostTry(t, first, lost, { dedup = true, times = true } = {}) {
  const w = await setup(t, ({ index }) => (index < LOST ? first : index === LOST ? { ...lost, emptyBody: true } : TAKEN));
  w.gc.dedupFanout = dedup;
  w.id = w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(5000, 1000);
  assert.equal(w.gc.count(ONE), 2);
  const [old, hidden] = w.gc.receipts.values();
  hidden.pmid = 'lost';
  if (!times) delete old.begun_at;
  await w.run(2 * MINUTE);
  return w;
}

for (const [name, answer] of NOTHING_TYPED) {
  for (const dedup of [true, false]) {
    const kind = dedup ? 'a gc that drops repeats' : 'a gc that types every copy';
    test(`${name}, then a try that lands with its answer lost, on ${kind}: the log shows the turn, and no third copy goes out`, async (t) => {
      const w = await lostTry(t, answer, TAKEN, { dedup });
      assert.equal(w.gc.count(ONE), 2);
      assert.equal(w.gc.pastes.length, 1);
      assert.equal(w.deadLetters.count(), 0);
      assert.equal(w.gw.acked.has(w.id), true);
    });

    test(`${name}, then a try that lands with its answer lost, on ${kind}: the log does not show it, and one marked copy goes out`, async (t) => {
      const w = await lostTry(t, answer, {}, { dedup });
      assert.deepEqual(w.gc.postsFor(ONE).map(marked), [false, false, true]);
      assert.deepEqual(w.gc.pastes.map(marked), dedup ? [false] : [false, true]);
      // Given up as perhaps delivered, never as unrouted.
      assert.deepEqual(w.deadLetters.entries().map((l) => [l.reason, l.reached]), dedup ? [['redelivery_no_route', 'perhaps']] : []);
      assert.equal(w.gw.acked.has(w.id), true);
    });
  }
}

test('a gc that gives its receipts no time: an old one is known by its id', async (t) => {
  const w = await lostTry(t, FAILED, TAKEN, { times: false });
  assert.equal(w.gc.count(ONE), 2);
  assert.equal(w.deadLetters.count(), 0);
  assert.equal(w.gw.acked.has(w.id), true);
});

test('a fragment, then a try that lands with its answer lost: the old receipt sends no third copy either', async (t) => {
  const w = await lostTry(t, FRAGMENT, TAKEN, { dedup: false });
  assert.equal(w.gc.count(ONE), 2);
  assert.equal(w.gw.acked.has(w.id), true);
});

// A chat can go to another session than the routed agent's, and a try to
// another than the one before it.
for (const [name, before, now] of [['the one before a restart', 's-before', 's-mayor'], ["one that is not the routed agent's", 's-helper', 's-helper']]) test(`the old receipt names a session, ${name}: that log is read, and the routed one`, async (t) => {
  const w = await setup(t, ({ index }) => (index === 0 ? { ...FAILED, sessionId: before } : { ...TAKEN, sessionId: now, emptyBody: true }));
  w.gc.dedupFanout = false;
  w.gc.logs.set(before, []);
  w.gc.sessionMode.set(before, 'log');
  const id = w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(5000, 1000);
  [...w.gc.receipts.values()].at(-1).pmid = 'lost';
  await w.run(2 * MINUTE);
  assert.equal(w.gc.count(ONE), 2);
  assert.equal(w.gw.acked.has(id), true);
});

for (const [name, answer] of NOTHING_TYPED) {
  test(`the marked copy is ${name}, and the answer to its next try is lost: the old receipt sends no other`, async (t) => {
    // Unmarked and forgotten; marked and nothing typed; marked and lost.
    const w = await setup(t, ({ index }) => (index === 0 ? PENDING : index === 1 ? answer : { emptyBody: true }));
    const id = w.gw.addText(OWNER, ONE, 'fixture');
    await w.run(60 * MINUTE, MINUTE);
    w.gc.restart();
    for (let i = 0; i < 200 && w.gc.count(ONE) < 3; i++) await w.run(5000);
    assert.deepEqual(w.gc.postsFor(ONE).map(marked), [false, true, true]);
    [...w.gc.receipts.values()].at(-1).pmid = 'lost';
    await w.run(10 * MINUTE);
    assert.equal(w.gc.count(ONE), 3);
    assert.deepEqual(w.deadLetters.entries().map((l) => [l.reason, l.reached]), [['in_doubt', 'perhaps']]);
    assert.equal(w.gw.acked.has(id), true);
  });

  // gc keeps one receipt id for a message and writes each new try over it.
  test(`one receipt id for every try: a lost answer whose own receipt says ${name} is no old one, and the copy stays unmarked`, async (t) => {
    const w = await setup(t, ({ index }) => (index === 1 ? { ...answer, emptyBody: true } : index < 3 ? answer : TAKEN));
    w.gc.oneReceiptId = true;
    w.gw.addText(OWNER, ONE, 'fixture');
    await w.run(3 * MINUTE);
    assert.equal(w.gc.receipts.size, 1);
    assert.deepEqual(w.gc.postsFor(ONE).map(marked), [false, false, false, false]);
    assert.equal(w.gc.pastes.length, 1);
  });

  test(`one receipt id for every try: a try that never reached gc leaves the old receipt that says ${name}, and the next copy is marked`, async (t) => {
    const w = await setup(t, ({ index }) => (index === 0 ? answer : index === 1 ? { emptyBody: true, paste: false } : TAKEN));
    w.gc.oneReceiptId = true;
    w.gw.addText(OWNER, ONE, 'fixture');
    await w.run(500, 250);
    const [receipt] = w.gc.receipts.values();
    const old = { ...receipt };
    await w.run(5000, 1000);
    Object.assign([...w.gc.receipts.values()][0], old);
    w.gc.fanout.clear();
    await w.run(MINUTE);
    assert.deepEqual(w.gc.postsFor(ONE).map(marked), [false, false, true]);
    assert.equal(w.gc.pastes.length, 1);
  });
}

test('an old receipt that says it landed settles the message, whichever try it was of', async (t) => {
  const w = await setup(t, () => ({ emptyBody: true }));
  const id = w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(5000, 1000);
  const [first] = w.gc.receipts.values();
  first.pmid = 'lost';
  for (let i = 0; i < 20 && w.gc.count(ONE) < 2; i++) await w.run(5000);
  assert.deepEqual(w.gc.postsFor(ONE).map(marked), [false, true]);
  [...w.gc.receipts.values()].at(-1).pmid = 'lost';
  first.pmid = ONE;
  await w.run(MINUTE);
  assert.equal(w.deadLetters.count(), 0);
  assert.equal(w.gw.acked.has(id), true);
});

test('a held try, then nobody routed: given up as never arrived, after a last look at the log', async (t) => {
  const w = await setup(t, ({ index }) => (index === 0 ? HELD : { noMembers: true }));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(MINUTE);
  assert.deepEqual(w.deadLetters.entries().map((l) => [l.reason, l.last_step, l.reached]), [['no_route', 'no_route', 'no']]);
  assert.equal(w.journal.fold.probes.length, 1);
});

for (const [name, answer] of NOTHING_TYPED) test(`${name}, then taken: the owner sees the message as read only once it is in the session`, async (t) => {
  const w = await setup(t, ({ ms }) => (ms < MINUTE ? answer : TAKEN));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(45000);
  assert.deepEqual(w.gw.reads, [], 'no blue ticks before that');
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

// Never-silent, off unless a box switches it on, tells the owner of a message
// that failed for three minutes without a break.
test('with the alarm on, a message that lands within three minutes of failing leaves the owner in peace', async (t) => {
  const w = await setup(t, ({ ms }) => (ms < 2 * MINUTE ? FAILED : TAKEN), { alarm: true });
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(10 * MINUTE);
  assert.equal(w.gc.pastes.length, 1);
  assert.deepEqual(w.ownerLines, []);
});

test('with the alarm on, a message that fails for a day is one line to the owner, after three minutes, and none at the end', async (t) => {
  const w = await setup(t, () => FAILED, { alarm: true });
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(10 * MINUTE);
  await w.run(25 * HOUR, HOUR);
  assert.equal(w.deadLetters.count(), 1);
  assert.equal(w.ownerLines.length, 1);
  assert.ok(w.ownerLines[0] >= 3 * MINUTE && w.ownerLines[0] < 4 * MINUTE, `at ${w.ownerLines[0]} ms`);
});

test('tries that typed nothing do not use up the three repeats of a copy that landed in part', async (t) => {
  const w = await setup(t, ({ index, ms }) => (index > 0 && ms < 5 * MINUTE ? FAILED : FRAGMENT));
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(10 * MINUTE);
  assert.equal(w.gc.pastes.length, 4, 'the fragment and three repeats');
  assert.deepEqual(w.deadLetters.entries().map((l) => [l.reason, l.last_step, l.reached]), [['repost_bound', 'partial', 'perhaps']]);
});

test('failed, then a try whose answer is lost: from there on every copy carries the mark', async (t) => {
  const w = await setup(t, ({ index, ms }) => (index === 1 ? { ...FAILED, emptyBody: true } : ms < 5 * MINUTE ? FAILED : TAKEN));
  w.gc.messageReceipts = false; // else gc would name the failed try
  w.gw.addText(OWNER, ONE, 'fixture');
  await w.run(8 * MINUTE);
  const posts = w.gc.postsFor(ONE).map(marked);
  assert.deepEqual(posts.slice(0, 3), [false, false, true]);
  assert.ok(posts.length > 4 && posts.slice(2).every(Boolean), `${posts}; ${w.logs.slice(-6).join('; ')}`);
  assert.equal(w.gc.pastes.length, 1);
  assert.equal(w.deadLetters.count(), 0);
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
for (const [name, policy, reason, step, reached, hours = 0] of [
  ['a fragment four times', () => FRAGMENT, 'repost_bound', 'partial', 'perhaps'],
  ['failed four times, with some bytes in the session', () => ({ ...FRAGMENT, verdict: 'failed' }), 'repost_bound', 'failed', 'perhaps'],
  ['a fragment, then failures for a day', ({ index }) => (index === 0 ? FRAGMENT : FAILED), 'held_deadline', 'failed', 'perhaps', 25],
  ['failed, then refused by gc', ({ index }) => (index === 0 ? FAILED : { status: 422 }), 'rejected', 'rejected', 'no'],
  ['failed, then nobody routed', ({ index }) => (index === 0 ? FAILED : { noMembers: true }), 'no_route', 'no_route', 'no'],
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
    if (hours) await w.run(hours * HOUR, HOUR);
    const [line] = w.deadLetters.entries();
    assert.deepEqual([line?.reason, line?.last_step, line?.reached], [reason, step, reached]);
    assert.deepEqual(w.notices.at(-1), ['stop', reached === 'no'], 'an alarm hears the same as the file says');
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
