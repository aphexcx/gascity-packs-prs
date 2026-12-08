// outbound.js — the mayor's answers out to LINE: POST /publish (from gc, and
// from `gc line publish` through gc's /svc/line proxy) and POST /signal
// (from `gc line signal`).
//
// THE WIRE, as the WhatsApp pack's adapter answers it: gc POSTs {session_id?,
// conversation, text, reply_to_message_id?, idempotency_key?, metadata?} and
// reads a 2xx body as {message_id?, conversation, delivered, failure_kind?,
// metadata?} (metadata is a map of strings). Every outcome this adapter
// decides is answered 200 with that receipt; only a malformed request (400)
// and an idempotency conflict (409) are answered otherwise.
//
// REPLY, THEN PUSH, THEN HOLD. LINE has two ways to send (Messaging API
// reference, read 2026-12-08):
//   - a REPLY by the reply token of a message the person sent: not counted
//     against the account's monthly messages, usable once, for about a minute;
//   - a PUSH at any time: counted, once for each person it reaches.
// So each request (at most five messages) goes by a live reply token when
// the conversation has one, and by push when it has none or LINE refuses the
// token. When a push is refused for the monthly limit, or LINE_PUSH is off,
// the answer is HELD (held_outbound.json) and goes out, free, on a reply
// token of the person's next message, oldest first:
//   - together with the mayor's answer to that message, in the same request,
//     when the mayor answers while the token lives;
//   - else by itself, ten seconds before the token would lapse;
//   - at once, on the older token, when the person sent two messages.
// So a held answer does not take the token a quick answer needs. A held
// answer older than a day goes to the outbound dead letter and the mayor is
// told by mail; it is never sent late by itself.
//
// NEVER TWICE. A push carries X-Line-Retry-Key, a UUID made from the
// idempotency key, the conversation and the request's number, so the same
// publish tried again cannot arrive twice (LINE remembers a key for 24
// hours and answers 409). A reply has no such key: when LINE gives no answer
// to a reply, the outcome is unknown and the adapter never repeats it by
// itself; the receipt says to look at the chat. A held answer that rode such
// a reply leaves the held list for the outbound dead letter, marked
// outcome_unknown, and the mayor is told.
//
// LENGTH. Text is cut at 5,000 UTF-16 code units a message, never inside a
// character (count.js). The first message quotes reply_to_message_id when
// that message brought a quote token.

import { createHash, randomUUID } from 'node:crypto';
import path from 'node:path';

import { MAX_MESSAGES_PER_REQUEST, batches, chunkText } from './count.js';
import { conversationRef } from './gc.js';
import { isInvalidReplyToken, isMonthlyLimit } from './lineapi.js';
import { signalLine } from './signals.js';
import { lastFour, readJSON, writeFileAtomic } from './state.js';

export const HELD_MAX_AGE_MS = 24 * 60 * 60 * 1000;
// A held answer waits this long before a token's end for the mayor's own
// answer to ride with it.
export const FLUSH_BEFORE_LAPSE_MS = 10000;
const KEYS_KEPT = 500;

const HINTS = {
  held_monthly_limit: 'LINE refused the push for the monthly limit (the month\'s messages are spent, or another delivery has them reserved). The answer is held and goes out free with their next message. Do not send it again.',
  held_push_off: 'Push is switched off (LINE_PUSH=off) and no reply token is live. The answer is held and goes out free with their next message. Do not send it again.',
  outcome_unknown: 'LINE gave no answer to a free reply, so it may or may not have arrived. Look at the chat; send again under a new key only if it did not.',
  line_unavailable: 'LINE did not take the message just now. Send it again under the same key.',
  held_too_long: 'The held answer waited more than a day and was moved to the outbound dead letter. It was not sent.',
  unknown_conversation: 'Nobody is bound under this conversation id. Use the id from the inbound message; mint a code with gc line invite for a new person.',
};

const sha256 = (...parts) => createHash('sha256').update(JSON.stringify(parts)).digest('hex');

export function retryKeyFor(key, to, index) {
  const hex = sha256('retry', key, to, index);
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20, 32)}`;
}

export function createPublisher({
  line, tokens, access, gc, city, accountId, stateDir, deadLetters, notices,
  push = true, language = 'ja', heldMaxAgeMs = HELD_MAX_AGE_MS,
  clock = () => Date.now(), log = () => {}, tellMayor = async () => {},
} = {}) {
  const progressFile = path.join(stateDir, 'outbound_progress.json');
  const heldFile = path.join(stateDir, 'held_outbound.json');
  const progress = new Map(Object.entries(readJSON(progressFile, {})));
  let held = readJSON(heldFile, []);
  const chains = new Map();

  function saveProgress(key, entry) {
    progress.delete(key);
    progress.set(key, entry);
    while (progress.size > KEYS_KEPT) progress.delete(progress.keys().next().value);
    writeFileAtomic(progressFile, JSON.stringify(Object.fromEntries(progress)));
  }
  const saveHeld = () => writeFileAtomic(heldFile, JSON.stringify(held));

  // One send at a time per conversation, so messages keep their order.
  function serial(to, fn) {
    const next = (chains.get(to) ?? Promise.resolve()).catch(() => {}).then(fn);
    chains.set(to, next);
    void next.finally(() => { if (chains.get(to) === next) chains.delete(to); }).catch(() => {});
    return next;
  }

  const refOf = (to) => conversationRef(city, accountId, to, access.isGroup(to) ? 'room' : 'dm');
  const idsOf = (answer) => (Array.isArray(answer?.sentMessages) ? answer.sentMessages.map((m) => String(m.id)) : []);

  function failure({ to, key, kind, reason, extra = {} }) {
    const hint = HINTS[reason] ?? reason;
    return { status: 200, json: { conversation: refOf(to), delivered: false, failure_kind: kind, idempotency_key: key, error: hint, metadata: { reason, hint, ...extra } } };
  }

  // --- held answers -------------------------------------------------------------

  // Up to `room` held messages of one conversation, oldest first.
  function riders(to, room) {
    const taken = [];
    for (const item of held) {
      if (item.to !== to) continue;
      for (const message of item.messages) {
        if (taken.length >= room) return taken;
        taken.push({ item, message });
      }
    }
    return taken;
  }

  // The riders arrived: they leave the held list, and an answer whose last
  // message left with them is recorded as delivered.
  function settleSent(taken) {
    if (!taken.length) return;
    for (const { item, message } of taken) item.messages.splice(item.messages.indexOf(message), 1);
    for (const item of new Set(taken.map((t) => t.item))) {
      if (item.messages.length) continue;
      const entry = progress.get(item.key);
      if (!entry) continue;
      entry.state = 'sent';
      entry.receipt = { conversation: refOf(item.to), delivered: true, message_id: '', idempotency_key: item.key, metadata: { route: 'reply', held: 'sent' } };
      saveProgress(item.key, entry);
    }
    held = held.filter((item) => item.messages.length > 0);
    saveHeld();
  }

  // LINE gave no answer to the reply the riders were in. They may have
  // arrived, so they are never sent again by the adapter: each answer goes
  // whole to the dead letter, and the mayor is told.
  async function settleUnknown(taken) {
    const items = [...new Set(taken.map((t) => t.item))];
    if (!items.length) return;
    for (const item of items) {
      deadLetters.write(item.to, { id: item.key, reason: 'outcome_unknown', at: new Date(clock()).toISOString(), conversation_id: item.to, held_reason: item.reason, messages: item.messages });
      const entry = progress.get(item.key);
      if (entry) {
        entry.state = 'unknown';
        saveProgress(item.key, entry);
      }
    }
    held = held.filter((item) => !items.includes(item));
    saveHeld();
    for (const item of items) {
      try {
        await tellMayor('line: a held answer may not have arrived', `LINE gave no answer when a held answer was sent to the LINE conversation ending ${lastFour(item.to)}, so it may or may not have arrived.\nIt is in the outbound dead letter: ${deadLetters.dir}\nLook at the chat; send it again under a new key only if it did not arrive.\n`);
      } catch { log('the mayor was not told of a held answer in doubt; it is in the outbound dead letter'); }
    }
  }

  // One request of at most five messages: reply, else push, else hold. A
  // reply also carries this conversation's held answers, first, while the
  // request has room.
  async function sendBatch(to, messages, retryKey) {
    const replyToken = tokens.takeReplyToken(to);
    if (replyToken) {
      const taken = riders(to, MAX_MESSAGES_PER_REQUEST - messages.length);
      try {
        const answer = await line.reply({ replyToken, messages: [...taken.map((t) => t.message), ...messages] });
        settleSent(taken);
        return { kind: 'sent', route: 'reply', ids: idsOf(answer).slice(taken.length) };
      } catch (err) {
        // LINE answered that it sent nothing (a dead token, an error), or the
        // request never left: the push below is the first send. No answer
        // after the request left is the one case that cannot be repeated.
        if (err.noAnswer && !err.notSent) { await settleUnknown(taken); return { kind: 'unknown' }; }
        if (Number.isInteger(err.status) && err.status >= 400 && err.status < 500 && err.status !== 429 && !isInvalidReplyToken(err)) return { kind: 'permanent', err };
      }
    }
    if (!push) return { kind: 'hold', reason: 'push_off' };
    try {
      return { kind: 'sent', route: 'push', ids: idsOf(await line.push({ to, messages, retryKey })) };
    } catch (err) {
      if (err.status === 409) return { kind: 'sent', route: 'push', ids: [] }; // this retry key was already accepted
      if (isMonthlyLimit(err)) return { kind: 'hold', reason: 'monthly_limit' };
      if (err.noAnswer || err.status === 429 || err.status >= 500) return { kind: 'transient', err };
      return { kind: 'permanent', err };
    }
  }

  async function send({ key, to, text, replyTo = '', sessionId = '', origin = '' }) {
    const sha = sha256(text, replyTo);
    let entry = progress.get(key);
    if (entry) {
      if (entry.to !== to || entry.sha !== sha) {
        return { status: 409, json: { conversation: refOf(to), delivered: false, failure_kind: 'permanent', idempotency_key: key, error: 'this idempotency key was used for another message', metadata: { reason: 'idempotency_conflict' } } };
      }
      if (entry.receipt) return { status: 200, json: entry.receipt };
      if (entry.state === 'held') return failure({ to, key, kind: 'permanent', reason: `held_${entry.held_reason}`, extra: { held: 'true' } });
      if (entry.state === 'unknown') return failure({ to, key, kind: 'permanent', reason: 'outcome_unknown' });
    } else {
      entry = { to, sha, created: clock(), done: 0, ids: [], routes: [] };
    }

    const messages = chunkText(text).map((chunk) => ({ type: 'text', text: chunk }));
    const quote = { quoted: '' };
    if (replyTo) {
      const found = tokens.messageOf(replyTo);
      if (found?.conversationId === to && found.quoteToken) { messages[0].quoteToken = found.quoteToken; quote.quoted = 'true'; }
      else { quote.quoted = 'false'; quote.quote_reason = found ? 'that message cannot be quoted on LINE' : 'unknown message id'; }
    }
    const groups = batches(messages);
    for (let i = entry.done; i < groups.length; i++) {
      const outcome = await sendBatch(to, groups[i], retryKeyFor(key, to, i));
      if (outcome.kind === 'sent') {
        entry.done = i + 1;
        entry.ids.push(...outcome.ids);
        if (!entry.routes.includes(outcome.route)) entry.routes.push(outcome.route);
        saveProgress(key, entry);
        continue;
      }
      if (outcome.kind === 'hold') {
        held.push({ key, to, messages: groups.slice(i).flat(), created: clock(), reason: outcome.reason });
        saveHeld();
        entry.state = 'held';
        entry.held_reason = outcome.reason;
        saveProgress(key, entry);
        return failure({ to, key, kind: 'permanent', reason: `held_${outcome.reason}`, extra: { held: 'true' } });
      }
      if (outcome.kind === 'unknown') {
        entry.state = 'unknown';
        saveProgress(key, entry);
        return failure({ to, key, kind: 'permanent', reason: 'outcome_unknown' });
      }
      const extra = { chunks: String(messages.length), requests_sent: String(i), line_status: String(outcome.err?.status ?? 'no answer') };
      if (outcome.kind === 'transient') {
        saveProgress(key, entry);
        return failure({ to, key, kind: 'transient', reason: 'line_unavailable', extra });
      }
      deadLetters.write(to, { id: key, reason: 'line_refused', at: new Date(clock()).toISOString(), conversation_id: to, line_status: outcome.err?.status ?? null, line_message: String(outcome.err?.json?.message ?? ''), messages: groups.slice(i).flat() });
      log(`outbound dead letter (line_refused ${outcome.err?.status ?? ''}) for …${lastFour(to)}`);
      const refused = failure({ to, key, kind: 'permanent', reason: 'line_refused', extra });
      entry.receipt = refused.json;
      saveProgress(key, entry);
      return refused;
    }

    entry.receipt = {
      conversation: refOf(to),
      delivered: true,
      message_id: entry.ids[0] ?? '',
      idempotency_key: key,
      metadata: { chunks: String(messages.length), message_ids: entry.ids.join(','), route: entry.routes.join('+'), ...quote },
    };
    saveProgress(key, entry);
    if (sessionId) notices?.act(to, sessionId);
    if (origin !== 'cli' || !sessionId) return { status: 200, json: entry.receipt };
    // gc records its own publishes; one from the command line is recorded here.
    let recorded = false;
    try {
      const result = await gc.recordOutbound({ session_id: sessionId, conversation: refOf(to), text, idempotency_key: key });
      recorded = Boolean(result?.TranscriptEntry ?? result?.transcript_entry);
    } catch (err) { log(`transcript not recorded (${err.status ?? 'no answer'}); the send stands`); }
    return { status: 200, json: { ...entry.receipt, transcript_recorded: recorded } };
  }

  function parse(bodyText) {
    try { const body = JSON.parse(bodyText || '{}'); return body && typeof body === 'object' ? body : null; } catch { return null; }
  }
  const bad = (error) => ({ status: 400, json: { error } });

  async function handlePublish(bodyText) {
    const body = parse(bodyText);
    const to = body?.conversation?.conversation_id;
    if (typeof to !== 'string' || !to) return bad('conversation.conversation_id is required');
    if (typeof body.text !== 'string' || !chunkText(body.text).length) return bad('text is required');
    const key = typeof body.idempotency_key === 'string' && body.idempotency_key ? body.idempotency_key : `auto-${randomUUID()}`;
    if (!access.knows(to)) return failure({ to, key, kind: 'permanent', reason: 'unknown_conversation' });
    return serial(to, () => send({
      key, to, text: body.text,
      replyTo: typeof body.reply_to_message_id === 'string' ? body.reply_to_message_id : '',
      sessionId: typeof body.session_id === 'string' ? body.session_id : '',
      origin: typeof body.metadata?.origin === 'string' ? body.metadata.origin : '',
    }));
  }

  // The done signal: the mark and its fixed line, quoting the message.
  async function handleSignal(bodyText) {
    const body = parse(bodyText);
    if (typeof body?.to !== 'string' || !body.to || typeof body.message_id !== 'string' || !body.message_id) return bad('to and message_id are required');
    const text = signalLine(body.emoji, language);
    if (!text) return bad('emoji must be a mark of the reaction catalog (reactions.json)');
    const found = tokens.messageOf(body.message_id);
    if (!found || found.conversationId !== body.to) return { status: 404, json: { error: 'no message with that id is known in that conversation' } };
    const key = typeof body.idempotency_key === 'string' && body.idempotency_key ? body.idempotency_key : `auto-${randomUUID()}`;
    return serial(body.to, () => send({ key: `signal:${key}`, to: body.to, text, replyTo: body.message_id, sessionId: typeof body.session_id === 'string' ? body.session_id : '' }));
  }

  // Held answers of one conversation, oldest first, on its oldest live reply
  // tokens, leaving `keep` tokens for the mayor's own answer.
  function flushHeld(conversationId, keep = 0) {
    return serial(conversationId, async () => {
      for (;;) {
        const taken = riders(conversationId, MAX_MESSAGES_PER_REQUEST);
        if (!taken.length || tokens.replyTokenState(conversationId).count <= keep) return;
        const replyToken = tokens.takeOldestReplyToken(conversationId);
        if (!replyToken) return;
        try { await line.reply({ replyToken, messages: taken.map((t) => t.message) }); } catch (err) {
          if (err.noAnswer && !err.notSent) { await settleUnknown(taken); return; }
          if (isInvalidReplyToken(err)) continue; // try the next live token
          log(`held answers for …${lastFour(conversationId)} not sent (${err.status ?? 'no answer'}); they stay held`);
          return;
        }
        settleSent(taken);
      }
    });
  }

  // A message arrived in this conversation. With two live tokens the older
  // one carries the held answers now; with one, they wait for the mayor's
  // answer or for flushDue.
  async function onInbound(conversationId) {
    if (held.some((item) => item.to === conversationId)) await flushHeld(conversationId, 1);
  }

  // Held answers whose conversation has a token about to lapse go out on it.
  async function flushDue() {
    const after = Math.max(0, tokens.replyWindowMs - FLUSH_BEFORE_LAPSE_MS);
    for (const conversationId of new Set(held.map((item) => item.to))) {
      const state = tokens.replyTokenState(conversationId);
      if (state.count && state.oldestAgeMs >= after) await flushHeld(conversationId, 0);
    }
  }

  // A held answer older than a day: to the dead letter, and the mayor told.
  async function expireHeld() {
    const now = clock();
    const old = held.filter((item) => now - item.created > heldMaxAgeMs);
    if (!old.length) return;
    for (const item of old) {
      deadLetters.write(item.to, { id: item.key, reason: 'held_too_long', at: new Date(now).toISOString(), conversation_id: item.to, held_reason: item.reason, messages: item.messages });
      const entry = progress.get(item.key);
      if (entry) {
        entry.state = 'dead';
        entry.receipt = failure({ to: item.to, key: item.key, kind: 'permanent', reason: 'held_too_long' }).json;
        saveProgress(item.key, entry);
      }
    }
    held = held.filter((item) => !old.includes(item));
    saveHeld();
    for (const item of old) {
      try {
        await tellMayor('line: a held answer was not sent', `An answer held for the LINE conversation ending ${lastFour(item.to)} waited more than a day and was not sent.\nIt is in the outbound dead letter: ${deadLetters.dir}\nHeld because: ${item.reason}\nIf it still matters, send it again under a new key.\n`);
      } catch { log('the mayor was not told of an expired held answer; it is in the outbound dead letter'); }
    }
  }

  // Never-silent's one fixed line: free when a token is live, else a push.
  async function notice(conversationId, text, key, canPost = () => true) {
    if (!canPost()) return false;
    return serial(conversationId, async () => {
      const replyToken = tokens.takeReplyToken(conversationId);
      if (replyToken) {
        try { await line.reply({ replyToken, messages: [{ type: 'text', text }] }); return true; } catch (err) {
          if (err.noAnswer && !err.notSent) throw err;
        }
      }
      if (!push || !canPost()) return false;
      await line.push({ to: conversationId, messages: [{ type: 'text', text }], retryKey: retryKeyFor(key, conversationId, 0) });
      return true;
    });
  }

  return {
    handlePublish,
    handleSignal,
    onInbound,
    flushDue,
    expireHeld,
    notice,
    held: () => held.map((item) => ({ key: item.key, to: item.to, messages: item.messages.length, created: item.created, reason: item.reason })),
    status: () => ({ push, held: held.length, oldest_held_at: held.length ? new Date(Math.min(...held.map((item) => item.created))).toISOString() : null }),
  };
}
