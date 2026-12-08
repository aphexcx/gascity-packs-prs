// LINE gives a bot no reaction on a message. The reactions' fixed meanings
// are kept: the adapter's arrival signal is the read mark (inbound.test.js),
// and the mayor's finished facts go out as one fixed line that quotes the
// message it is about.

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

import { loadSignals, signalLine } from '../src/signals.js';
import { OWNER, TEST_DIR } from './fakes.js';
import { setup } from './harness.js';

const PACK = path.resolve(TEST_DIR, '..', '..');
const catalog = JSON.parse(fs.readFileSync(path.join(PACK, 'reactions.json'), 'utf8')).reactions;

test('every row of the reaction catalog has its fixed line in Japanese and in English', () => {
  const signals = loadSignals();
  assert.deepEqual(Object.keys(signals.lines), catalog.map((row) => row.emoji));
  for (const row of catalog) {
    assert.equal(signals.lines[row.emoji].en, row.meaning, `${row.emoji}: the English line is the catalog's meaning, word for word`);
    assert.ok(signals.lines[row.emoji].ja.trim().length > 0, `${row.emoji}: a Japanese line`);
    assert.doesNotMatch(signals.lines[row.emoji].ja, /[A-Za-z]{4,}/, `${row.emoji}: the Japanese line is Japanese`);
  }
});

test('a signal line is the mark and its fixed words', () => {
  assert.equal(signalLine('✅', 'en'), '✅ Done, and checked.');
  assert.match(signalLine('✅', 'ja'), /^✅ \S/);
  assert.equal(signalLine('🦄', 'ja'), null);
});

test('the mayor\'s done signal goes out as one line quoting the message', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  h.clock.advance(120000);
  const { status, json } = await h.app.publisher.handleSignal(JSON.stringify({ to: OWNER, message_id: '900000000000000001', emoji: '✅', idempotency_key: 'sig-1' }));
  assert.equal(status, 200);
  assert.equal(json.delivered, true);
  const [push] = h.line.of('POST /v2/bot/message/push');
  assert.deepEqual(push.body.messages, [{ type: 'text', text: signalLine('✅', 'ja'), quoteToken: 'quote-token-01' }]);
});

test('a signal needs a mark from the catalog and a message this adapter has seen', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  const unknownMark = await h.app.publisher.handleSignal(JSON.stringify({ to: OWNER, message_id: '900000000000000001', emoji: '🦄', idempotency_key: 'sig-2' }));
  assert.equal(unknownMark.status, 400);
  const unknownMessage = await h.app.publisher.handleSignal(JSON.stringify({ to: OWNER, message_id: '123', emoji: '✅', idempotency_key: 'sig-3' }));
  assert.equal(unknownMessage.status, 404);
  assert.equal(h.line.of('POST /v2/bot/message/push').length, 0);
  assert.equal(h.line.of('POST /v2/bot/message/reply').length, 0);
});
