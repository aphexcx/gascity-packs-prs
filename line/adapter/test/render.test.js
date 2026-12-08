// One LINE webhook event to the message gc pastes into the mayor's session:
// who sent it, which conversation, and the message, for a one-to-one chat, a
// group chat and a multi-person chat.

import test from 'node:test';
import assert from 'node:assert/strict';

import { conversationOf, parseWebhook, senderOf } from '../src/events.js';
import { renderMessage, ridFor } from '../src/render.js';
import { ACCOUNT, CITY, GROUP, HELPER, OWNER, ROOM, T0, fixture, fixtureBytes } from './fakes.js';

const first = (name) => fixture(name).events[0];
const render = (name, more = {}) => renderMessage(first(name), { city: CITY, accountId: ACCOUNT, ...more });

test('a webhook body parses to its events, and a body without events is the connection check', () => {
  assert.equal(parseWebhook(fixtureBytes('text-user.json')).events.length, 1);
  assert.deepEqual(parseWebhook(fixtureBytes('empty.json')).events, []);
  for (const bad of ['', 'not json', '[]', '{"events": 1}', '{"destination": "x"}']) {
    assert.throws(() => parseWebhook(Buffer.from(bad)), /webhook body/);
  }
});

test('the conversation is the user for a one-to-one chat, the group for a group, the room for a room', () => {
  assert.deepEqual(conversationOf(first('text-user.json')), { id: OWNER, kind: 'dm', source: 'user' });
  assert.deepEqual(conversationOf(first('text-group.json')), { id: GROUP, kind: 'room', source: 'group' });
  assert.deepEqual(conversationOf(first('text-room.json')), { id: ROOM, kind: 'room', source: 'room' });
  assert.equal(senderOf(first('text-group.json')), HELPER);
  assert.equal(conversationOf({ type: 'message', source: { type: 'user' } }), null);
});

test('a one-to-one message renders the right reminder', () => {
  const message = render('text-user.json', { displayName: 'An Owner' });
  assert.deepEqual(message, {
    provider_message_id: '900000000000000001',
    conversation: { scope_id: CITY, provider: 'line', account_id: ACCOUNT, conversation_id: OWNER, kind: 'dm' },
    actor: { id: OWNER, display_name: 'An Owner', is_bot: false },
    text: 'こんにちは。今日の予定を教えてください。',
    dedup_key: ridFor('900000000000000001'),
    received_at: new Date(T0 + 1000).toISOString(),
  });
});

test('a group message renders the right reminder: the group as the conversation, the member as the sender', () => {
  const message = render('text-group.json', { displayName: 'A Helper', groupName: 'Shop team' });
  assert.equal(message.conversation.conversation_id, GROUP);
  assert.equal(message.conversation.kind, 'room');
  assert.deepEqual(message.actor, { id: HELPER, display_name: 'A Helper', is_bot: false });
  assert.equal(message.text, '[group "Shop team"; this message names you]\n@box 会議のメモを作ってください');
});

test('a group message that does not name the account says so', () => {
  const event = first('text-group.json');
  delete event.message.mention;
  const message = renderMessage(event, { city: CITY, accountId: ACCOUNT, displayName: 'A Helper' });
  assert.equal(message.text, '[group; this message does not name you]\n@box 会議のメモを作ってください');
});

test('a sender with no name known is shown by the last four of the id, never the whole id', () => {
  const message = render('text-user.json');
  assert.equal(message.actor.display_name, 'LINE user …00a1');
});

test('a quoted message carries the id it quotes', () => {
  assert.equal(render('text-user-quote.json').reply_to_message_id, '800000000000000001');
});

test('messages that are not text render as one plain line', () => {
  assert.equal(render('sticker-user.json').text, '[sticker: ok, thanks]');
  assert.equal(render('location-user.json').text, '[location 35, 139, 事務所, invented address 1-2-3]');
  assert.equal(render('file-user.json').text, '[file 資料一覧.csv, 2138 bytes; not saved]');
  assert.equal(render('file-user.json', { saved: { path: '/x/資料一覧.csv', bytes: 2138 } }).text, '[file 資料一覧.csv, 2138 bytes; saved at /x/資料一覧.csv]');
  assert.equal(render('image-group.json').text, '[group; this message does not name you]\n[image; not saved]');
});

test('an unsend and an edit name the message they are about, under their own ids', () => {
  const unsent = render('unsend-user.json');
  assert.equal(unsent.text, '[unsent 900000000000000001: the sender took this message back; do not use it or quote it again]');
  assert.equal(unsent.provider_message_id, '900000000000000001:unsend');
  const edited = render('edit-group.json');
  assert.match(edited.text, /^\[group; this message does not name you\]\n\[edited 900000000000000002: the sender changed this message; the new text follows\]\n@box 会議のメモを2部作ってください$/);
  assert.equal(edited.provider_message_id, '900000000000000002:edit:01TESTEVENT000000000000013');
});

test('Japanese text passes through whole, byte for byte', () => {
  const event = first('text-user.json');
  const text = `${'あいうえお'.repeat(999)}かきく𠮷`;
  event.message.text = text;
  const message = renderMessage(event, { city: CITY, accountId: ACCOUNT });
  assert.equal(message.text, text);
  assert.deepEqual(Buffer.from(message.text, 'utf8'), Buffer.from(text, 'utf8'));
});
