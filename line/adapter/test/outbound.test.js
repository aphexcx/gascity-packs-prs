// The mayor's answer out to LINE: free by the reply token inside its window,
// a counted push after it, held when a push is refused or switched off, and
// the dead letter when a held answer grows old.

import test from 'node:test';
import assert from 'node:assert/strict';

import { units } from '../src/count.js';
import { GROUP, OWNER, STRANGER } from './fakes.js';
import { setup } from './harness.js';

const REPLY = 'POST /v2/bot/message/reply';
const PUSH = 'POST /v2/bot/message/push';
const texts = (call) => call.body.messages.map((m) => m.text);

test('inside the reply window the answer goes by the reply token, free, quoting the message', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  h.clock.advance(20000);
  const { status, json } = await h.publish({ to: OWNER, text: '3件あります。', replyTo: '900000000000000001' });
  assert.equal(status, 200);
  assert.equal(json.delivered, true);
  assert.equal(json.metadata.route, 'reply');
  assert.equal(json.metadata.quoted, 'true');
  const [reply] = h.line.of(REPLY);
  assert.equal(reply.body.replyToken, 'replytoken01000000000000000000000');
  assert.deepEqual(reply.body.messages, [{ type: 'text', text: '3件あります。', quoteToken: 'quote-token-01' }]);
  assert.equal(h.line.of(PUSH).length, 0);
});

test('a reply past its window falls to push, with a retry key', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  h.clock.advance(50001);
  const { json } = await h.publish({ to: OWNER, text: 'お待たせしました。' });
  assert.equal(json.delivered, true);
  assert.equal(json.metadata.route, 'push');
  assert.equal(h.line.of(REPLY).length, 0, 'the old token is not tried');
  const [push] = h.line.of(PUSH);
  assert.equal(push.body.to, OWNER);
  assert.deepEqual(texts(push), ['お待たせしました。']);
  assert.match(push.headers['x-line-retry-key'], /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
});

test('LINE refuses the token although the window looked open: the same answer goes by push, once', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  h.line.expireReplyTokens();
  const { json } = await h.publish({ to: OWNER, text: 'はい。' });
  assert.equal(json.delivered, true);
  assert.equal(json.metadata.route, 'push');
  assert.equal(h.line.of(REPLY).length, 1);
  assert.equal(h.line.of(PUSH).length, 1);
});

test('a reply token is used once: the second answer in the window is a push', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  await h.publish({ to: OWNER, text: '一つ目' });
  await h.publish({ to: OWNER, text: '二つ目' });
  assert.equal(h.line.of(REPLY).length, 1);
  assert.equal(h.line.of(PUSH).length, 1);
});

test('the month\'s pushes are spent: the answer is held, and rides free with the mayor\'s answer to the person\'s next message', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  h.clock.advance(60000);
  h.line.script(PUSH, { status: 429, json: { message: 'You have reached your monthly limit.' } });
  const { json } = await h.publish({ to: OWNER, text: '手配しました。', key: 'k-held' });
  assert.equal(json.delivered, false);
  assert.equal(json.metadata.reason, 'held_monthly_limit');
  assert.match(json.metadata.hint, /next message/);
  assert.equal(h.app.publisher.held().length, 1);
  // Asking again under the same key sends nothing and says the same.
  const again = await h.publish({ to: OWNER, text: '手配しました。', key: 'k-held' });
  assert.equal(again.json.metadata.reason, 'held_monthly_limit');
  assert.equal(h.line.of(PUSH).length, 1);
  // The person writes again. The one live token is left for the mayor's answer...
  await h.deliver('text-user.json', (body) => { body.events[0].webhookEventId = '01TESTEVENT000000000000090'; body.events[0].message.id = '900000000000000090'; body.events[0].replyToken = 'replytoken90000000000000000000000'; });
  await h.app.tick();
  assert.equal(h.line.of(REPLY).length, 0);
  // ...and the held answer rides with it, first, in the same free request.
  const next = await h.publish({ to: OWNER, text: '次の件も承知しました。' });
  assert.equal(next.json.delivered, true);
  assert.equal(next.json.metadata.route, 'reply');
  const [reply] = h.line.of(REPLY);
  assert.equal(reply.body.replyToken, 'replytoken90000000000000000000000');
  assert.deepEqual(texts(reply), ['手配しました。', '次の件も承知しました。']);
  assert.equal(h.app.publisher.held().length, 0);
  assert.equal(h.line.of(PUSH).length, 1, 'no second push');
  // The held answer's own key now says delivered.
  const settled = await h.publish({ to: OWNER, text: '手配しました。', key: 'k-held' });
  assert.equal(settled.json.delivered, true);
  assert.equal(settled.json.metadata.held, 'sent');
});

test('with push switched off a late answer waits for the next message and never spends; unanswered, it goes out ten seconds before the token lapses', async (t) => {
  const h = await setup({ config: { push: false } }); t.after(h.close);
  h.clock.advance(60000);
  const { json } = await h.publish({ to: OWNER, text: '確認しました。' });
  assert.equal(json.delivered, false);
  assert.equal(json.metadata.reason, 'held_push_off');
  assert.equal(h.line.of(PUSH).length, 0);
  await h.deliver('text-user.json');
  h.clock.advance(39999);
  await h.app.tick();
  assert.equal(h.line.of(REPLY).length, 0, 'the token is left for the mayor while there is time');
  h.clock.advance(1);
  await h.app.tick();
  assert.deepEqual(h.line.of(REPLY).map(texts), [['確認しました。']]);
  assert.equal(h.line.of(REPLY)[0].body.replyToken, 'replytoken01000000000000000000000');
  assert.equal(h.line.of(PUSH).length, 0);
  assert.equal(h.app.publisher.held().length, 0);
});

test('two messages in a row: the held answer goes at once on the older token, and the newer one is left for the mayor', async (t) => {
  const h = await setup({ config: { push: false } }); t.after(h.close);
  h.clock.advance(60000);
  await h.publish({ to: OWNER, text: '先ほどの返事です。' });
  await h.deliver('text-user.json');
  assert.equal(h.line.of(REPLY).length, 0);
  await h.deliver('text-user.json', (body) => { body.events[0].webhookEventId = '01TESTEVENT000000000000091'; body.events[0].message.id = '900000000000000091'; body.events[0].replyToken = 'replytoken91000000000000000000000'; });
  assert.deepEqual(h.line.of(REPLY).map((c) => [c.body.replyToken, texts(c)]), [['replytoken01000000000000000000000', ['先ほどの返事です。']]]);
  const { json } = await h.publish({ to: OWNER, text: '新しい返事です。' });
  assert.equal(json.metadata.route, 'reply');
  assert.equal(h.line.of(REPLY)[1].body.replyToken, 'replytoken91000000000000000000000');
});

test('LINE gives no answer to a reply that carried a held answer: it is never sent again, and the mayor is told', async (t) => {
  const h = await setup({ config: { push: false, lineTimeoutMs: 150 } }); t.after(h.close);
  h.clock.advance(60000);
  await h.publish({ to: OWNER, text: '届いたか分からない返事', key: 'k-doubt-held' });
  await h.deliver('text-user.json');
  h.clock.advance(40000);
  h.line.script(REPLY, { hang: true });
  await h.app.tick();
  assert.equal(h.app.publisher.held().length, 0);
  const [dead] = h.app.outboundDeadLetters.entries();
  assert.equal(dead.reason, 'outcome_unknown');
  assert.deepEqual(dead.messages.map((m) => m.text), ['届いたか分からない返事']);
  assert.equal(h.mail.length, 1);
  assert.doesNotMatch(h.mail[0].body, /届いたか分からない返事/);
  // The next message does not bring it out again.
  await h.deliver('text-user.json', (body) => { body.events[0].webhookEventId = '01TESTEVENT000000000000092'; body.events[0].message.id = '900000000000000092'; body.events[0].replyToken = 'replytoken92000000000000000000000'; });
  h.clock.advance(40000);
  await h.app.tick();
  assert.equal(h.line.of(REPLY).length, 1);
  const again = await h.publish({ to: OWNER, text: '届いたか分からない返事', key: 'k-doubt-held' });
  assert.equal(again.json.metadata.reason, 'outcome_unknown');
});

test('a held answer older than a day goes to the dead letter and the mayor is told', async (t) => {
  const h = await setup({ config: { push: false } }); t.after(h.close);
  await h.publish({ to: OWNER, text: '古い返事', key: 'k-old' });
  h.clock.advance(24 * 60 * 60 * 1000 + 1);
  await h.app.tick();
  assert.equal(h.app.publisher.held().length, 0);
  const [dead] = h.app.outboundDeadLetters.entries();
  assert.equal(dead.reason, 'held_too_long');
  assert.equal(dead.conversation_id, OWNER);
  assert.deepEqual(dead.messages.map((m) => m.text), ['古い返事']);
  assert.equal(h.mail.length, 1);
  assert.match(h.mail[0].body, /was not sent/);
  assert.doesNotMatch(h.mail[0].body, /古い返事/, 'the mail names the dead letter, not the text');
  // It never goes out late by itself.
  await h.deliver('text-user.json');
  assert.equal(h.line.of(REPLY).length, 0);
});

test('Japanese text of the maximum length goes out whole, as one message', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  const text = `${'あいうえお'.repeat(999)}かきく𠮷`;
  assert.equal(units(text), 5000);
  const { json } = await h.publish({ to: OWNER, text });
  assert.equal(json.delivered, true);
  const [reply] = h.line.of(REPLY);
  assert.equal(reply.body.messages.length, 1);
  assert.equal(reply.body.messages[0].text, text);
  assert.match(reply.headers['content-type'], /^application\/json/);
});

test('a longer answer is cut into messages of at most 5,000 units, five to a request, in order', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  const text = Array.from({ length: 6 }, (_, i) => String(i).repeat(5000)).join('');
  const { json } = await h.publish({ to: OWNER, text, replyTo: '900000000000000001' });
  assert.equal(json.delivered, true);
  assert.equal(json.metadata.chunks, '6');
  const [reply] = h.line.of(REPLY);
  const [push] = h.line.of(PUSH);
  assert.equal(reply.body.messages.length, 5);
  assert.equal(push.body.messages.length, 1);
  assert.equal([...texts(reply), ...texts(push)].join(''), text);
  assert.equal(reply.body.messages[0].quoteToken, 'quote-token-01', 'only the first message quotes');
  assert.ok(reply.body.messages.slice(1).every((m) => !('quoteToken' in m)));
  assert.ok(!('quoteToken' in push.body.messages[0]));
});

test('a group answer goes to the group\'s id', async (t) => {
  const h = await setup(); t.after(h.close);
  h.app.access.addGroup(GROUP);
  h.clock.advance(60000);
  const { json } = await h.publish({ to: GROUP, text: '了解です。' });
  assert.equal(json.delivered, true);
  assert.equal(h.line.of(PUSH)[0].body.to, GROUP);
});

test('nobody is written to who is not an owner or an admitted group', async (t) => {
  const h = await setup(); t.after(h.close);
  const { json } = await h.publish({ to: STRANGER, text: 'hello' });
  assert.equal(json.delivered, false);
  assert.equal(json.failure_kind, 'permanent');
  assert.equal(json.metadata.reason, 'unknown_conversation');
  assert.equal(h.line.calls.length, 0);
});

test('the same key again returns the first answer and sends nothing twice; other text under it is a conflict', async (t) => {
  const h = await setup(); t.after(h.close);
  h.clock.advance(60000);
  const first = await h.publish({ to: OWNER, text: '一度だけ', key: 'k-1' });
  const second = await h.publish({ to: OWNER, text: '一度だけ', key: 'k-1' });
  assert.deepEqual(second.json, first.json);
  assert.equal(h.line.of(PUSH).length, 1);
  const conflict = await h.publish({ to: OWNER, text: '別の文', key: 'k-1' });
  assert.equal(conflict.status, 409);
});

test('LINE gives no answer to a push: the same key tries again under the same retry key, and LINE\'s 409 counts as sent', async (t) => {
  const h = await setup({ config: { lineTimeoutMs: 150 } }); t.after(h.close);
  h.clock.advance(60000);
  h.line.script(PUSH, { hang: true });
  const first = await h.publish({ to: OWNER, text: '届きましたか', key: 'k-retry' });
  assert.equal(first.json.delivered, false);
  assert.equal(first.json.failure_kind, 'transient');
  h.line.script(PUSH, { status: 409, json: { message: 'The retry key is already accepted' } });
  const second = await h.publish({ to: OWNER, text: '届きましたか', key: 'k-retry' });
  assert.equal(second.json.delivered, true);
  const keys = h.line.of(PUSH).map((c) => c.headers['x-line-retry-key']);
  assert.equal(keys.length, 2);
  assert.equal(keys[0], keys[1]);
});

test('LINE gives no answer to a reply: nothing is sent a second time by itself', async (t) => {
  const h = await setup({ config: { lineTimeoutMs: 150 } }); t.after(h.close);
  await h.deliver('text-user.json');
  h.line.script(REPLY, { hang: true });
  const first = await h.publish({ to: OWNER, text: '一回だけ', key: 'k-doubt' });
  assert.equal(first.json.delivered, false);
  assert.equal(first.json.metadata.reason, 'outcome_unknown');
  const second = await h.publish({ to: OWNER, text: '一回だけ', key: 'k-doubt' });
  assert.equal(second.json.metadata.reason, 'outcome_unknown');
  assert.equal(h.line.of(REPLY).length, 1);
  assert.equal(h.line.of(PUSH).length, 0);
});

test('a permanent refusal by LINE is said as it is and dead-lettered', async (t) => {
  const h = await setup(); t.after(h.close);
  h.clock.advance(60000);
  h.line.script(PUSH, { status: 400, json: { message: 'Failed to send messages' } });
  const { json } = await h.publish({ to: OWNER, text: 'だめでした' });
  assert.equal(json.delivered, false);
  assert.equal(json.failure_kind, 'permanent');
  assert.equal(json.metadata.reason, 'line_refused');
  assert.equal(h.app.outboundDeadLetters.count(), 1);
});

test('a publish from the command line is recorded in gc\'s transcript', async (t) => {
  const h = await setup(); t.after(h.close);
  await h.deliver('text-user.json');
  const { json } = await h.publish({ to: OWNER, text: '記録します', session: 's-mayor' });
  assert.equal(json.transcript_recorded, true);
  assert.equal(h.gc.outbound.length, 1);
  assert.equal(h.gc.outbound[0].text, '記録します');
  assert.equal(h.gc.outbound[0].session_id, 's-mayor');
});

test('the access token is minted from the channel id and secret, and reused', async (t) => {
  const h = await setup(); t.after(h.close);
  h.clock.advance(60000);
  await h.publish({ to: OWNER, text: '1' });
  await h.publish({ to: OWNER, text: '2' });
  assert.equal(h.line.of('POST /oauth2/v3/token').length, 1);
  h.clock.advance(15 * 60 * 1000);
  await h.publish({ to: OWNER, text: '3' });
  assert.equal(h.line.of('POST /oauth2/v3/token').length, 2, 'a new one after fifteen minutes');
});
