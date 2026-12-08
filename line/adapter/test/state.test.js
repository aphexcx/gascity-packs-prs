// The files the adapter keeps: the journal that makes a webhook safe before
// its 200, the reply-token window, and the owners' list.

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

import { createAccess } from '../src/access.js';
import { openJournal } from '../src/journal.js';
import { lastFour } from '../src/state.js';
import { createTokens } from '../src/tokens.js';
import { GROUP, OWNER, createClock, tempDir } from './fakes.js';

test('the journal keeps what is not finished, forgets a torn last line, and knows an id it has seen', () => {
  const dir = tempDir();
  const journal = openJournal({ stateDir: dir });
  journal.received('e1', { type: 'message' }, Date.now() - 2000);
  journal.received('e2', { type: 'message' }, Date.now() - 1000);
  journal.conclude('e1', 'delivered');
  journal.close();
  fs.appendFileSync(path.join(dir, 'inbound_journal.jsonl'), '{"t":"received","id":"e3","ev');
  const again = openJournal({ stateDir: dir });
  assert.deepEqual(again.pending().map((e) => e.id), ['e2']);
  assert.equal(again.has('e1'), true);
  assert.equal(again.has('e3'), false);
  assert.equal(again.count(), 2);
  again.close();
  const mode = fs.statSync(path.join(dir, 'inbound_journal.jsonl')).mode & 0o777;
  assert.equal(mode, 0o600);
});

test('a finished event\'s body is dropped from the journal at the next start; its id stays', () => {
  const dir = tempDir();
  const journal = openJournal({ stateDir: dir });
  journal.received('e1', { type: 'message', message: { text: 'private words' } }, Date.now());
  journal.conclude('e1', 'delivered');
  journal.close();
  openJournal({ stateDir: dir }).close();
  const text = fs.readFileSync(path.join(dir, 'inbound_journal.jsonl'), 'utf8');
  assert.doesNotMatch(text, /private words/);
  assert.match(text, /"e1"/);
});

test('a reply token lives fifty seconds, is given once, newest first, and never for an old event', () => {
  const clock = createClock(1_000_000);
  const tokens = createTokens({ stateDir: tempDir(), clock, replyWindowMs: 50000 });
  tokens.noteInbound({ conversationId: OWNER, messageId: 'm1', replyToken: 't1', quoteToken: 'q1', eventAt: clock() });
  clock.advance(10000);
  tokens.noteInbound({ conversationId: OWNER, messageId: 'm2', replyToken: 't2', eventAt: clock() });
  assert.equal(tokens.takeReplyToken(OWNER), 't2');
  assert.equal(tokens.takeReplyToken(GROUP), null);
  clock.advance(39999);
  assert.equal(tokens.takeReplyToken(OWNER), 't1');
  assert.equal(tokens.takeReplyToken(OWNER), null);
  tokens.noteInbound({ conversationId: OWNER, messageId: 'm3', replyToken: 't3', eventAt: clock() });
  clock.advance(50000);
  assert.equal(tokens.takeReplyToken(OWNER), null, 'at fifty seconds it is gone');
  // LINE: a redelivered event's token is dead twenty minutes after the event.
  tokens.noteInbound({ conversationId: OWNER, messageId: 'm4', replyToken: 't4', eventAt: clock() - 20 * 60 * 1000 });
  assert.equal(tokens.takeReplyToken(OWNER), null);
});

test('the oldest live token can be taken, leaving the newer one', () => {
  const clock = createClock(1_000_000);
  const tokens = createTokens({ stateDir: tempDir(), clock, replyWindowMs: 50000 });
  assert.deepEqual(tokens.replyTokenState(OWNER), { count: 0, oldestAgeMs: null });
  tokens.noteInbound({ conversationId: OWNER, messageId: 'm1', replyToken: 't1', eventAt: clock() });
  clock.advance(10000);
  tokens.noteInbound({ conversationId: OWNER, messageId: 'm2', replyToken: 't2', eventAt: clock() });
  assert.deepEqual(tokens.replyTokenState(OWNER), { count: 2, oldestAgeMs: 10000 });
  assert.equal(tokens.takeOldestReplyToken(OWNER), 't1');
  assert.equal(tokens.takeReplyToken(OWNER), 't2');
  assert.equal(tokens.takeOldestReplyToken(OWNER), null);
});

test('quote tokens outlive a restart; reply tokens do not', () => {
  const dir = tempDir();
  const clock = createClock(1_000_000);
  const tokens = createTokens({ stateDir: dir, clock });
  tokens.noteInbound({ conversationId: OWNER, messageId: 'm1', replyToken: 't1', quoteToken: 'q1', eventAt: clock() });
  const again = createTokens({ stateDir: dir, clock });
  assert.deepEqual(again.messageOf('m1'), { conversationId: OWNER, quoteToken: 'q1' });
  assert.equal(again.takeReplyToken(OWNER), null);
  assert.equal(again.messageOf('unknown'), null);
});

test('owners and groups are kept across a restart, in a file only the adapter\'s user can read', () => {
  const dir = tempDir();
  const clock = createClock();
  const access = createAccess({ stateDir: dir, clock });
  access.addOwner(OWNER);
  access.addGroup(GROUP);
  const again = createAccess({ stateDir: dir, clock });
  assert.equal(again.isOwner(OWNER), true);
  assert.equal(again.isGroup(GROUP), true);
  assert.equal(fs.statSync(path.join(dir, 'access.json')).mode & 0o777, 0o600);
});

test('a stranger is told once a day at most', () => {
  const clock = createClock();
  const access = createAccess({ stateDir: tempDir(), clock });
  assert.equal(access.strangerNoticeDue('U1'), true);
  assert.equal(access.strangerNoticeDue('U1'), false);
  clock.advance(24 * 60 * 60 * 1000 + 1);
  assert.equal(access.strangerNoticeDue('U1'), true);
});

test('logs show the last four of an id, never the id', () => {
  assert.equal(lastFour(OWNER), '00a1');
  assert.equal(lastFour(''), '????');
});
