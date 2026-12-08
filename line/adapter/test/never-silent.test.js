// Never silent (opt-in): a message that cannot be given to the mayor for
// three minutes gets one fixed line to its sender, at most once in six hours
// per conversation, and nothing when the mayor has it.

import test from 'node:test';
import assert from 'node:assert/strict';

import { FAILURE_WAIT_MS, OWNER_COOLDOWN_MS, ownerLine } from '../src/never-silent.js';
import { OWNER } from './fakes.js';
import { setup } from './harness.js';

const sentTexts = (h) => [...h.line.of('POST /v2/bot/message/reply'), ...h.line.of('POST /v2/bot/message/push')].flatMap((c) => c.body.messages.map((m) => m.text));

test('the fixed lines exist in Japanese and English', () => {
  for (const cause of ['not_delivered', 'session_down', 'no_seat', 'seat_at_cap']) {
    assert.ok(ownerLine(cause, 'ja'));
    assert.ok(ownerLine(cause, 'en'));
    assert.notEqual(ownerLine(cause, 'ja'), ownerLine(cause, 'en'));
  }
  assert.equal(ownerLine('not_delivered', 'xx'), ownerLine('not_delivered', 'en'));
});

test('off by default: an undelivered message sends the owner nothing', async (t) => {
  const h = await setup({ config: { retryLadderMs: [60000] } }); t.after(h.close);
  h.gc.script({ status: 503 }, { status: 503 }, { status: 503 }, { status: 503 });
  await h.deliver('text-user.json');
  h.clock.advance(FAILURE_WAIT_MS + 1);
  await h.app.tick();
  assert.deepEqual(sentTexts(h), []);
});

test('on: an undelivered message tells its sender once, in Japanese, and not again inside six hours', async (t) => {
  const h = await setup({ config: { neverSilent: true, retryLadderMs: [60000] } }); t.after(h.close);
  h.gc.script(...Array.from({ length: 8 }, () => ({ status: 503 })));
  await h.deliver('text-user.json');
  assert.deepEqual(sentTexts(h), [], 'nothing before the wait is over');
  h.clock.advance(FAILURE_WAIT_MS + 1);
  await h.app.tick();
  assert.deepEqual(sentTexts(h), [ownerLine('not_delivered', 'ja')]);
  await h.deliver('text-user.json', (body) => { body.events[0].webhookEventId = '01TESTEVENT000000000000080'; body.events[0].message.id = '900000000000000080'; });
  h.clock.advance(FAILURE_WAIT_MS + 1);
  await h.app.tick();
  assert.equal(sentTexts(h).length, 1, 'one line per conversation in six hours');
  assert.ok(OWNER_COOLDOWN_MS >= 6 * 60 * 60 * 1000);
});

test('on: a delivered message sends the owner nothing', async (t) => {
  const h = await setup({ config: { neverSilent: true } }); t.after(h.close);
  await h.deliver('text-user.json');
  h.clock.advance(FAILURE_WAIT_MS + 1);
  await h.app.tick();
  assert.deepEqual(sentTexts(h), []);
  assert.equal(h.app.notices.status().enabled, true);
  assert.equal(h.gc.inbound[0].actor.id, OWNER);
});
