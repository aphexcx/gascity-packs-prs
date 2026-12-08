// inbound.js — from LINE's webhook to the mayor.
//
// THE ORDER, for every webhook:
//   1. The signature is checked over the raw bytes (signature.js). A wrong
//      or missing one is answered 401 and nothing further is read.
//   2. Each event is written to the journal and fsynced (journal.js). Only
//      then is LINE answered 200. LINE counts a webhook failed when no answer
//      comes within 2 seconds, so nothing slow happens before the 200: no
//      call to LINE, none to gc.
//   3. After the 200, each event is worked through from the journal: who may
//      reach the mayor (access.js), the arrival signals, the sender's name,
//      a file if it brought one, and the post to gc.
//
// A second copy of an event (LINE's redelivery, or the same event in two
// webhooks) has the same webhookEventId and is dropped at step 2.
//
// THE ARRIVAL SIGNALS replace the 👀 reaction, which LINE has no way to
// place: the message is marked read, and in a one-to-one chat the loading
// animation is shown for a minute. Both are started at most once per message
// (a journal line is written first), cost nothing and add nothing to the
// chat. The read mark says "the box has your message" only when the
// account's Chat setting is on: with it off LINE marks everything read by
// itself.
//
// WHAT gc ANSWERS decides the rest (gc.js verdictOf): delivered ends the
// event; a failure or no answer is tried again, on the ladder and then every
// minute, for a day; no route, a refusal, or a day of failures ends it in
// the inbound dead letter, with the envelope, so no message is dropped
// without a record. LINE keeps no copy a bot can fetch again, so the journal
// is the only one: a gc that is down for an hour must not cost a message.
// Repeating a post is safe: gc keeps one transcript record per dedup_key.

import { conversationOf, eventIdOf, parseWebhook, senderOf } from './events.js';
import { verdictOf } from './gc.js';
import { renderMessage } from './render.js';
import { verifySignature } from './signature.js';
import { lastFour } from './state.js';

export const DEFAULT_LADDER_MS = [1000, 5000, 15000, 60000];
export const INBOUND_MAX_AGE_MS = 24 * 60 * 60 * 1000;
export const LOADING_SECONDS = 60;
export const LOADING_MAX_AGE_MS = 60000;
const NAME_TTL_MS = 60 * 60 * 1000;

// What a stranger is told, once a day at most, by the free reply.
export const STRANGER_LINES = Object.freeze({
  ja: 'このアカウントは登録された方専用です。ご利用には、担当者から受け取った6けたの番号をこのトークに送ってください。',
  en: 'This account is for its registered owners only. To use it, send the 6-digit code you were given in this chat.',
});

// What a person is told when their code is accepted.
export const WELCOME_LINES = Object.freeze({
  ja: '登録できました。これからは、このトークにご用件をそのまま送ってください。',
  en: 'You are registered. From now on, just write here.',
});

// Events that never reach the mayor and need no act.
const QUIET_EVENTS = new Set(['join', 'memberJoined', 'memberLeft', 'unfollow', 'postback', 'videoPlayComplete', 'beacon', 'accountLink', 'membership']);

export function createInbound({
  secret, journal, access, tokens, line, gc, city, accountId, deadLetters, media, notices, publisher,
  language = 'ja', clock = () => Date.now(), log = () => {}, retryLadderMs = DEFAULT_LADDER_MS, maxAgeMs = INBOUND_MAX_AGE_MS,
} = {}) {
  const names = new Map(); // key -> {name, at}
  const saved = new Map(); // event id -> the media store's answer, kept across tries
  const background = new Set();
  const counts = { webhooks: 0, refused: 0, events: 0, duplicates: 0 };
  let lastWebhookAt = null;
  let running = null;
  let closed = false;

  const lineOf = (table) => table[language] ?? table.en;
  const later = (promise) => { background.add(promise); promise.finally(() => background.delete(promise)); };

  // --- step 1 and 2: the gate and the journal --------------------------------

  async function intake(rawBody, signature) {
    if (!verifySignature(rawBody, signature, secret)) {
      counts.refused += 1;
      return { status: 401 };
    }
    let parsed;
    try { parsed = parseWebhook(rawBody); } catch { return { status: 400 }; }
    counts.webhooks += 1;
    lastWebhookAt = clock();
    let accepted = 0;
    for (const event of parsed.events) {
      const id = eventIdOf(event);
      if (!id) { log('an event without a webhookEventId was dropped'); continue; }
      if (journal.has(id)) { counts.duplicates += 1; continue; }
      journal.received(id, event, clock());
      noteTokens(event);
      accepted += 1;
    }
    counts.events += accepted;
    if (accepted) void kick();
    return { status: 200, accepted };
  }

  // The reply token's window runs from the moment the webhook was taken.
  function noteTokens(event) {
    const conversation = conversationOf(event);
    if (!conversation) return;
    const message = event.type === 'message' ? event.message : null;
    tokens.noteInbound({
      conversationId: conversation.id,
      messageId: message?.id,
      replyToken: event.mode === 'standby' ? '' : event.replyToken,
      quoteToken: message?.quoteToken,
      eventAt: event.timestamp,
    });
  }

  // --- step 3: the work ------------------------------------------------------

  function kick() {
    running ??= work().catch((err) => log(`inbound work failed: ${err.message}`)).finally(() => { running = null; });
    return running;
  }

  const dueNow = () => journal.pending().filter((entry) => entry.due <= clock());

  async function work() {
    for (;;) {
      const due = closed ? [] : dueNow();
      if (!due.length) return;
      for (const entry of due) {
        if (closed) return;
        await handle(entry);
      }
    }
  }

  async function drain() {
    do { await kick(); } while (!closed && dueNow().length);
    await Promise.allSettled([...background]);
  }

  function finish(entry, as) {
    saved.delete(entry.id);
    if (!closed) journal.conclude(entry.id, as);
  }

  async function replyLine(conversationId, text) {
    const replyToken = tokens.takeReplyToken(conversationId);
    if (!replyToken) return false;
    try { await line.reply({ replyToken, messages: [{ type: 'text', text }] }); return true; } catch (err) {
      log(`a fixed line was not sent (${err.status ?? 'no answer'})`);
      return false;
    }
  }

  async function nameOf(key, read) {
    const known = names.get(key);
    if (known && clock() - known.at < NAME_TTL_MS) return known.name;
    let name = '';
    try {
      const answer = await read();
      name = String(answer?.displayName ?? answer?.groupName ?? '');
    } catch { /* shown by the id's last four */ }
    names.set(key, { name, at: clock() });
    if (names.size > 2000) names.delete(names.keys().next().value);
    return name;
  }

  function arrival(entry, event, conversation) {
    if (entry.arrival || event.type !== 'message') return;
    journal.arrival(entry.id); // before the network: at most once, across a crash
    const warn = (what) => (err) => log(`arrival: ${what} not placed (${err.status ?? 'no answer'})`);
    const readToken = event.message?.markAsReadToken;
    if (readToken) later(line.markAsRead(readToken).catch(warn('read mark')));
    if (conversation.source === 'user' && clock() - Number(event.timestamp) < LOADING_MAX_AGE_MS) {
      later(line.loading(conversation.id, LOADING_SECONDS).catch(warn('loading animation')));
    }
  }

  // Who may reach the mayor. Returns {pass, notice?}; pass false means the
  // event ends here.
  async function admit(entry, event, conversation, sender) {
    if (conversation.source === 'user') {
      if (access.isOwner(sender)) return { pass: true };
      if (event.type === 'message' && event.message?.type === 'text' && access.redeem(sender, event.message.text)) {
        await replyLine(conversation.id, lineOf(WELCOME_LINES));
        return { pass: true, notice: '[joined as an owner on LINE with an invite code; this chat is now theirs]' };
      }
      if (['message', 'follow'].includes(event.type) && access.strangerNoticeDue(sender)) await replyLine(conversation.id, lineOf(STRANGER_LINES));
      finish(entry, 'dropped:stranger');
      return { pass: false };
    }
    if (access.isGroup(conversation.id)) return { pass: true };
    if (sender && access.isOwner(sender) && event.type === 'message') {
      access.addGroup(conversation.id, sender);
      return { pass: true };
    }
    finish(entry, 'dropped:silent_group');
    return { pass: false };
  }

  async function handle(entry) {
    const event = entry.event;
    const conversation = conversationOf(event);
    const sender = senderOf(event);
    if (event.mode === 'standby') return finish(entry, 'dropped:standby');
    if (!conversation) return finish(entry, 'dropped:no_source');
    if (event.type === 'leave') { access.removeGroup(conversation.id); return finish(entry, 'dropped:left'); }
    if (QUIET_EVENTS.has(event.type)) return finish(entry, `dropped:${event.type}`);
    if (!['message', 'edit', 'unsend', 'follow'].includes(event.type)) return finish(entry, 'dropped:unsupported_event');

    const admitted = await admit(entry, event, conversation, sender);
    if (!admitted.pass) return undefined;
    if (event.type === 'follow') return finish(entry, 'dropped:follow');

    if (event.type === 'message') {
      // Answers held for this conversation go out on a reply token of this
      // message or the one before it (outbound.js onInbound).
      await publisher?.onInbound(conversation.id).catch((err) => log(`held answers not flushed: ${err.message}`));
      arrival(entry, event, conversation);
    }
    if (event.type === 'unsend') {
      const messageId = String(event.unsend?.messageId ?? '');
      media?.remove({ conversationId: conversation.id, messageId });
      tokens.forget(messageId);
    }

    const displayName = !sender ? '' : conversation.source === 'user'
      ? await nameOf(`u:${sender}`, () => line.profile(sender))
      : await nameOf(`m:${conversation.id}:${sender}`, () => line.memberProfile(conversation.source, conversation.id, sender));
    const groupName = conversation.source === 'group' ? await nameOf(`g:${conversation.id}`, () => line.groupSummary(conversation.id)) : '';
    if (event.type === 'message' && media && !saved.has(entry.id)) {
      saved.set(entry.id, await media.save({ conversationId: conversation.id, message: event.message }));
    }
    const message = renderMessage(event, { city, accountId, displayName, groupName, saved: saved.get(entry.id), notice: admitted.notice });

    if (event.type === 'message') notices?.track({ id: entry.id, conversation: conversation.id, created: entry.at });
    let verdict;
    let failure;
    try { verdict = verdictOf(await gc.postInbound(message)); } catch (err) { failure = err; }
    if (closed) return undefined;
    if (verdict === 'delivered') {
      notices?.result(entry.id, 'delivered');
      return finish(entry, 'delivered');
    }

    const attempts = entry.attempts + 1;
    const refused = Number.isInteger(failure?.status) && failure.status >= 400 && failure.status < 500 && ![404, 408, 429].includes(failure.status);
    const tooOld = clock() - entry.at > maxAgeMs;
    const reason = verdict === 'no_route' ? 'no_route' : refused ? 'rejected' : tooOld ? 'undelivered' : '';
    if (!reason) {
      notices?.result(entry.id, failure?.noAnswer ? 'unreachable' : 'failed');
      // The ladder's last step repeats until the message is a day old.
      journal.tried(entry.id, attempts, clock() + retryLadderMs[Math.min(attempts, retryLadderMs.length) - 1]);
      return undefined;
    }
    deadLetters.write(conversation.id, {
      id: entry.id,
      reason,
      attempts,
      at: new Date(clock()).toISOString(),
      conversation_id: conversation.id,
      detail: failure ? `gc: ${failure.status ?? 'no answer'}` : `gc answered ${verdict}`,
      envelope: message,
    });
    log(`inbound dead letter (${reason}) for …${lastFour(conversation.id)}`);
    notices?.stop(entry.id, true);
    return finish(entry, `dead:${reason}`);
  }

  return {
    intake,
    drain,
    tick: kick,
    setPublisher(next) { publisher = next; },
    status: () => ({
      pending: journal.pending().length,
      dead_letters: deadLetters.count(),
      last_webhook_at: lastWebhookAt === null ? null : new Date(lastWebhookAt).toISOString(),
      webhooks: counts.webhooks,
      signatures_refused: counts.refused,
      events: counts.events,
      duplicates: counts.duplicates,
    }),
    stop() { closed = true; },
  };
}
