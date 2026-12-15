import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';

import { createDeadLetters } from '../src/deadletter.js';
import { createGatewayClient } from '../src/gateway.js';
import { createGcClient } from '../src/gc.js';
import { createInbound } from '../src/inbound.js';
import { openJournal } from '../src/journal.js';
import { CITY, CREDENTIAL, createTestClock, rid, sleep, startFakeGateway, startFakeGc, tempDir } from './fakes.js';

const owner = 'example-owner';
const first = 'example-first';
const messages = [first, 'example-second', 'example-third', 'example-fourth'];

// Drive only the lost response and its deadline from the journal clock.
// Keep loopback I/O (including all the other requests) on real timers.
async function setup(t, firstPlan = { logPaste: true }) {
  const dir = tempDir('wa-late-');
  const clock = createTestClock(dir);
  const gw = await startFakeGateway({ clock });
  const gc = await startFakeGc({ clock });
  gc.sessionListDelayMs = 16000;
  let sendReply;
  const replyAfter = new Promise((resolve) => { sendReply = resolve; });
  const deadline = new AbortController();
  gc.policy = (id, message, index) => id === first && !index ? { replyAfter, ...firstPlan } : {};
  const fetchImpl = (url, init) => {
    if (url.endsWith('/extmsg/inbound') && !gc.posts.length) {
      return fetch(url, { ...init, signal: AbortSignal.any([init.signal, deadline.signal]) });
    }
    return fetch(url, init);
  };
  const stateDir = path.join(dir, '.gc', 'whatsapp');
  const journal = openJournal({ stateDir, clock: clock.now });
  const deadLetters = createDeadLetters({ stateDir });
  const logs = [];
  const engine = createInbound({
    journal, deadLetters, city: CITY, clock: clock.now,
    gateway: createGatewayClient({ url: gw.url, credential: CREDENTIAL }),
    gc: createGcClient({ base: gc.url, city: CITY, fetchImpl }),
    log: (line) => logs.push(line),
  });
  t.after(async () => {
    engine.stop();
    sendReply();
    await gw.close();
    await gc.close();
    journal.close();
    fs.rmSync(dir, { recursive: true, force: true });
  });
  const advance = clock.advance;
  async function until(predicate, what) {
    const end = Date.now() + 3000;
    while (!predicate()) {
      assert.ok(Date.now() < end, `waiting for ${what}: ${logs.slice(-4).join(', ')}`);
      await engine.tick();
      await sleep(5);
    }
  }
  async function expirePost() {
    advance(gc.posts[0].at + 30000 - clock.now());
    deadline.abort(new Error('deadline 30000ms'));
    await until(() => logs.some((line) => line.includes('deadline 30000ms')), 'POST timeout');
    assert.equal(gc.posts[0].answered, false);
    advance(1000);
    sendReply();
    await until(() => gc.posts[0].answered, 'late reply');
    advance(9000);
  }
  const requests = (route) => gc.requests.filter((q) => q.route === route);
  const enqueue = (ids) => ids.map((id) => gw.addText(owner, id, 'fixture'));
  function check(ids) {
    assert.equal(requests('GET /sessions').length, 0);
    assert.deepEqual(gc.posts.map((p) => p.pmid), ids);
    assert.deepEqual(gc.pastes.map((p) => p.pmid), ids);
    assert.equal(deadLetters.count(), 0);
  }
  return { gc, gw, clock, journal, logs, until, advance, expirePost, requests, enqueue, check };
}

test('late inbound on old gc probes only the route agent after a lost POST response', async (t) => {
  const w = await setup(t);
  const [id] = w.enqueue([first]);
  await w.until(() => w.gc.pastes.length, 'first paste');
  await w.expirePost();
  await w.until(() => w.gw.acked.has(id), 'routed paste evidence');
  assert.equal(w.requests('GET /extmsg/inbound/receipts').length, 1);
  assert.equal(w.requests('GET /session/mayor').length, 1);
  assert.equal(w.requests('GET /session/{id}/transcript').length, 1);
  w.check([first]);
});

test('late inbound on old gc lets four ordered posts through after a failed route lookup', async (t) => {
  const w = await setup(t);
  w.gc.sessionErrors.push(503);
  const start = w.clock.now();
  const ids = w.enqueue(messages);
  await w.until(() => w.gc.pastes.length && w.journal.entries.has(rid(messages[3])), 'journaled batch');
  w.advance(2000);
  await w.until(() => w.logs.some((line) => line.includes('HTTP 503')), 'first route lookup');
  w.advance(2000);
  await w.until(() => w.gw.acked.has(ids[3]), 'fourth ack while first POST still in flight');
  assert.ok(w.gc.posts[3].at - start <= 4000);
  assert.equal(w.gc.posts[0].answered, false);
  await w.expirePost();
  await w.until(() => ids.every((id) => w.gw.acked.has(id)), 'all acks');
  w.check(messages);
});

test('late inbound with a message receipt releases four ordered posts without a session lookup', async (t) => {
  const w = await setup(t, { logPaste: false });
  w.gc.messageReceipts = true;
  const start = w.clock.now();
  const ids = w.enqueue(messages);
  await w.until(() => w.gc.pastes.length && w.journal.entries.has(rid(messages[3])), 'journaled batch');
  w.advance(2000);
  await w.until(() => w.gw.acked.has(ids[3]), 'fourth ack before the deadline');
  assert.ok(w.gc.posts[3].at - start <= 2000);
  await w.expirePost();
  await w.until(() => ids.every((id) => w.gw.acked.has(id)), 'all acks');
  // Later posts independently raise a watermark, checked one row at a time.
  const reads = w.gc.requests.filter((q) => q.route.startsWith('GET ')
    && !(q.route === 'GET /extmsg/transcript' && q.query.limit === '1'));
  assert.deepEqual(reads.map((q) => q.route), ['GET /extmsg/inbound/receipts']);
  assert.deepEqual(reads[0].query, {
    provider: 'whatsapp', account_id: 'dynasty', kind: 'dm', scope_id: CITY,
    conversation_id: owner, provider_message_id: first,
  });
  w.check(messages);
});

test('late inbound recovers a pending receipt and waits for late submit without a marked copy', async (t) => {
  const w = await setup(t, { verdict: 'pending' });
  w.gc.messageReceipts = true;
  const [id] = w.enqueue([first]);
  await w.until(() => w.gc.pastes.length, 'pending paste');
  await w.expirePost();
  const entry = w.journal.entries.get(rid(first));
  await w.until(() => entry.accepted?.verdict === 'pending', 'recovered receipt');
  assert.deepEqual(entry.members, ['s-mayor']);
  assert.ok(w.gw.held(id));
  w.gc.conclude(entry.accepted.receipt_id, { status: 'delivered' });
  w.advance(5000);
  await w.until(() => w.gw.acked.has(id), 'confirmed submit');
  assert.deepEqual(w.gc.requests.filter((q) => q.route.startsWith('GET ')).map((q) => q.route),
    ['GET /extmsg/inbound/receipts', 'GET /extmsg/inbound/receipts/{id}']);
  w.check([first]);
});

test('late inbound keeps the queue ordered when old gc has a transcript row but no turn yet', async (t) => {
  const w = await setup(t, { logPaste: false });
  const ids = w.enqueue(messages);
  await w.until(() => w.gc.pastes.length && w.journal.entries.has(rid(messages[3])), 'journaled batch');
  w.advance(2000);
  await w.until(() => w.journal.fold.probes.length, 'negative probe');
  assert.equal(w.gc.posts.length, 1);
  w.gc.logPaste('s-mayor', { conversationId: owner, pmid: first, text: 'fixture' });
  w.advance(2000);
  await w.until(() => w.gw.acked.has(ids[3]), 'release after the turn');
  await w.expirePost();
  await w.until(() => w.gw.acked.has(ids[0]), 'first ack');
  w.check(messages);
});

test('late inbound admits new arrivals while a timed-out message is on the evidence retry ladder', async (t) => {
  const w = await setup(t);
  const [id] = w.enqueue([first]);
  await w.until(() => w.gc.pastes.length, 'first paste');
  await w.expirePost();
  w.gc.transcriptErrors.push(503, 503);
  const failures = () => w.logs.filter((line) => line.includes('step failed')).length;
  await w.until(() => failures() === 1, 'first failed transcript scan');
  w.advance(1000);
  await w.until(() => failures() === 2, 'five-second retry scheduled');
  const start = w.clock.now();
  const rest = w.enqueue(messages.slice(1));
  w.advance(2000);
  await w.until(() => [id, ...rest].every((delivery) => w.gw.acked.has(delivery)), 'all acks before retry');
  assert.ok(w.gc.posts[3].at - start <= 2000);
  w.check(messages);
});

test('late inbound probes the receipt target when a conclusion lacks a delivery verdict', async (t) => {
  const w = await setup(t);
  w.gc.messageReceipts = true;
  const [id] = w.enqueue([first]);
  await w.until(() => w.gc.pastes.length, 'original paste');
  const [receipt] = w.gc.receipts.values();
  receipt.session_ids = ['s-mayor'];
  receipt.delivery = {};
  w.gc.sessions = [{ template: 'mayor', id: 'different-session' }];
  await w.expirePost();
  await w.until(() => w.gw.acked.has(id), 'original target confirmed');
  assert.equal(w.requests('GET /session/mayor').length, 0);
  assert.equal(w.requests('GET /session/{id}/transcript').length, 1);
  w.check([first]);
});

test('late inbound respects a recovered terminal hold without polling or reposting', async (t) => {
  const w = await setup(t, { verdict: 'pending', terminal: true, concludedPending: true });
  w.gc.messageReceipts = true;
  const [id] = w.enqueue([first]);
  await w.until(() => w.gc.pastes.length, 'first paste');
  await w.expirePost();
  await w.until(() => w.journal.entries.get(rid(first)).held, 'terminal hold');
  w.advance(60000);
  const [later] = w.enqueue(['example-next']);
  await w.until(() => w.gw.acked.has(later), 'next message');
  assert.ok(w.gw.held(id));
  assert.equal(w.requests('GET /extmsg/inbound/receipts/{id}').length, 0);
  w.check([first, 'example-next']);
});
