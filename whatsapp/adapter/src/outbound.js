// outbound.js — the mayor's replies out to WhatsApp: POST /publish (from gc,
// and from `gc whatsapp publish --to <conversation_id> --text` through gc's
// /svc/whatsapp proxy) and POST /publish-update (from `gc whatsapp publish
// --update`), on the WeCom pack's outbound shape (chunking, per-key chunk
// progress, per-chat serialization, the CLI's transcript recording).
//
// THE WIRE. gc's extmsg HTTP adapter POSTs {session_id?, conversation,
// text, reply_to_message_id?, idempotency_key?, metadata?} and reads a 2xx
// body as {message_id?, conversation, delivered, failure_kind?, metadata?}
// (metadata is map[string]string; internal/extmsg/http_adapter.go at gc's
// fork head f22b3ed4a). Every outcome this adapter DECIDES is answered 200
// with that receipt, so gc reads the failure kind exactly; only a malformed
// request (400) and an idempotency conflict (409, which gc maps to
// permanent) are answered otherwise.
//
// THE WINDOW. The gateway is the authority: a text outside the owner's
// 24-hour window comes back 422 window_closed, answered here as the
// permanent failure with metadata.reason window_closed and a hint naming
// the one path that works outside it, `gc whatsapp publish --update`. The
// update is the dynasty_update template with the text as its one
// parameter; it is never refused on the window and never opens it.
// /publish-update refuses (409) when the box's own ledger says the window
// is open, a free reply being cheaper, and (400) on empty text. Every
// template send is appended to <stateDir>/updates.jsonl (0600, fsynced).
//
// IDEMPOTENCY. Chunk i of a publish goes to the gateway under
// textChunkKey(key, to, text, i) = `text:<sha256 of [key, to, the whole
// text]>:<i>`, an update under templateKey(key, to, template) =
// `template:<sha256 of [key, to, name, language, params]>` (disjoint
// namespaces, one message per key: the recipient and the whole message, the
// same fingerprint the progress store checks), and the gateway answers a
// repeated key with the same message_id without a second Meta call. The
// adapter also persists per-key
// progress (<stateDir>/outbound_progress.json: chunks delivered, their
// message ids, the settled receipt), so a retry under the same key resumes
// at the failed chunk and never asks for a delivered one again, and a
// settled key answers its receipt without a gateway call, across restarts.
// Text retries can reconstruct their chunk keys after a lost progress write.
// Files must persist their upload handle before sending. A missing file entry
// can still recover a completed send by its key, even after the window closes.
//
// THE RECIPIENT (gp-g02t; the mayor's (A), 12:05Z 11/6). A reply names its
// conversation, the key the inbound side files the owner under (render.js
// conversationOf). A conversation id that is a phone number names its owner
// alone only while that owner is bound and no other owner of the city shows
// the number, since PR 76's send resolves `to` by conversation_id, user_id or
// a shown number. So each publish and each update reads GET /v1/window once
// and sends to the user id of the entry whose conversation_id is the
// conversation (the design of record: every send goes to a user id):
//   - no such entry (the owner unbound, or not a conversation id at all):
//     not_bound, nothing sent;
//   - an entry whose user_id is null (an owner PR 73 bound by number alone):
//     not_bound, nothing sent;
//   - an entry with no user_id field (PR 73's gateway): the conversation id,
//     that contract's owner key.
// The gateway key stays bound to the conversation id. A number change that
// lands between the read and the send answers 403 not_bound; a retry under
// the same key reads the window again. An id the gateway still finds naming
// two owners (409 ambiguous_recipient, PR 76's rule R1) is the permanent
// gateway_refused with metadata.gateway_error ambiguous_recipient and the
// gateway's hint, never resent: see failure().
//
// THE CLI'S TRANSCRIPT. gc records the outbound transcript for its own
// publishes (HandleOutbound, step 6). A CLI publish reaches this adapter
// directly, so the adapter records it the way the WeCom adapter records
// media: after delivery it POSTs gc's /extmsg/outbound on the same
// conversation as the inbound envelope (conversationRef: account_id
// dynasty, conversation_id the owner's) with the SAME idempotency key; gc
// calls this adapter's /publish back with that key, which answers the
// settled receipt without re-sending, and then appends the transcript
// entry. A CLI publish is marked metadata.origin = "cli" (gc's own wire
// never carries it: its /extmsg/outbound input has no metadata). A
// recording failure is logged and reported (transcript_recorded false),
// never a failed send.
//
// Never logged: message text, a phone number in clear (last four digits
// only), the credential.

import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';

import { conversationRef } from './gc.js';
import { isTransient } from './http.js';
import { lastFour, writeFileAtomic } from './ledger.js';
import { killPoint } from './clock.js';
import { outboundRoots, prepareFile, readCaption, fileTranscript } from './outbound-file.js';

export const outboundChunkChars = 4096;
export const PROGRESS_FILE = 'outbound_progress.json';
export const UPDATES_FILE = 'updates.jsonl';
export const UPDATE_TEMPLATE = 'dynasty_update';
export const ATTRIBUTION_ERROR = 'publish requires session attribution: provide session_id or metadata.source_session_id';

const DAY_MS = 24 * 60 * 60 * 1000;

// chunkText splits text into WhatsApp-sized messages: at most 4096 UTF-16
// code units each (Meta's text body limit counts characters; a code unit
// count never undercounts it). It iterates code points, so a surrogate
// pair is never severed, and it breaks at the last newline in the window
// when that newline is past the window's midpoint, so a line is not cut
// mid-way for nothing.
export function chunkText(text) {
  const s = String(text ?? '');
  if (s.length <= outboundChunkChars) return [s];
  const chunks = [];
  let current = '';
  let lastNewline = -1; // index in current just past its last '\n'
  for (const ch of s) {
    if (current.length + ch.length > outboundChunkChars) {
      if (lastNewline > current.length / 2) {
        chunks.push(current.slice(0, lastNewline));
        current = current.slice(lastNewline);
      } else {
        chunks.push(current);
        current = '';
      }
      lastNewline = -1; // the carried tail holds no newline
    }
    current += ch;
    if (ch === '\n') lastNewline = current.length;
  }
  if (current.length > 0) chunks.push(current);
  return chunks;
}

const sha256Hex = (s) => crypto.createHash('sha256').update(String(s)).digest('hex');

// THE GATEWAY'S IDEMPOTENCY KEY (the codex gate r1's third finding and the
// Opus read r2's MAJOR 1 on PR 74). The gateway remembers one answer per key
// per city for 30 days and answers a repeat with it, with no Meta call and
// whoever the recipient. The progress store below refuses a caller key
// reused for another conversation, text or verb, but only while it remembers the
// key (7 days or 1024 keys). So a gateway key names exactly the message the
// store checks: the operation in its own namespace (a text chunk and a
// template never share a key: an update keyed "K:0" and a text keyed "K"
// once both went to the gateway as "K:0"), then the sha256 of a JSON array
// of the caller's key, the recipient and the WHOLE message (a text's whole
// text, never the chunk alone; a template's name, language and parameters
// in order), then a text chunk's index. A caller key the store has
// forgotten, reused for another owner or another message, is then a new
// gateway key, never the first message's receipt, and a text sharing an
// earlier text's first chunk is never answered with that chunk. A key is
// 73 characters for a template, 70 plus the index's digits for a text
// chunk, inside the gateway's 1-200 bound (gateway.ts:746 at 392f9c09). One
// caller key, recipient and message always give the same gateway keys: a
// retry still gets the gateway's first answer (its REPEATED KEY rule).
export const textChunkKey = (key, to, text, index) => `text:${sha256Hex(JSON.stringify([key, to, text]))}:${index}`;
export const templateKey = (key, to, { name, language, params }) => `template:${sha256Hex(JSON.stringify([key, to, name, language, params]))}`;
export const reactionKey = (key, to, messageId, emoji) => `reaction:${sha256Hex(JSON.stringify([key, to, messageId, emoji]))}`;
const validMessageId = (id) => typeof id === 'string' && id.length >= 1 && id.length <= 256 && !/[\s\x00-\x1f\x7f{}]/u.test(id);
const requestedQuote = (id) => id === undefined || id === '' ? null
  : typeof id === 'string' && id.length >= 1 && id.length <= 256 && !/[\s\x00-\x1f\x7f{}]/u.test(id)
    ? { message_id: id } : { reason: 'invalid_id' };
const quoteContext = (quote) => quote?.message_id ? { context: { message_id: quote.message_id } } : {};
function quoteMetadata(quote, answer) {
  if (!quote) return {};
  if (quote.reason) return { quoted: 'false', quote_reason: quote.reason };
  if (answer.quoted === 'true') return { quoted: 'true', quote_reason: '' };
  if (answer.quoted === 'unknown') return { quoted: 'unknown', quote_reason: 'replayed' };
  return { quoted: 'false', quote_reason: answer.quote_reason || 'gateway_without_quotes' };
}

const str = (v) => (typeof v === 'string' ? v.trim() : '');
const isObject = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);
const clone = (v) => JSON.parse(JSON.stringify(v));

// The per-key progress store: key -> {endpoint, conversation_id, text_sha256,
// transcript_sha256?, chunks, delivered, message_ids, receipt?, recording?,
// updated_at}. Text entries are bounded by age and count. File recovery records
// stay for the gateway's 30-day idempotency horizon and are never count-evicted:
// keeping the handle lets a pending send resume without another upload.
// Rewritten atomically on change; no media bytes are stored here.
// An entry written before gp-g02t names its conversation under wa_id, that
// field's old name; the value was always the conversation id gc (or the
// operator's --to) named, and entryConversation reads either.
const entryConversation = (entry) => (Object.hasOwn(entry, 'conversation_id') ? entry.conversation_id : entry.wa_id);
function createProgressStore({ file, clock, log, cap = 1024, ttlMs = 7 * DAY_MS }) {
  const entries = new Map();
  try {
    const raw = JSON.parse(fs.readFileSync(file, 'utf8'));
    for (const [key, e] of Object.entries(raw?.entries ?? {})) {
      if (isObject(e)) entries.set(key, e);
    }
  } catch (err) {
    if (err.code !== 'ENOENT') {
      try { fs.renameSync(file, `${file}.corrupt-${Date.now()}`); } catch { /* leave it */ }
      log(`outbound progress unreadable (${err.code ?? 'parse error'}); set aside, starting empty`);
    }
  }

  const prune = () => {
    const now = clock();
    for (const [key, e] of entries) {
      const retention = e.endpoint === 'file' ? 30 * DAY_MS : ttlMs;
      if (now - (Number(e.updated_at) || 0) > retention) entries.delete(key);
    }
    const counted = [...entries.entries()].filter(([, e]) => e.endpoint !== 'file');
    if (counted.length > cap) {
      const oldest = counted.sort((a, b) => (a[1].updated_at || 0) - (b[1].updated_at || 0));
      for (const [key] of oldest.slice(0, counted.length - cap)) entries.delete(key);
    }
  };

  return {
    get: (key) => entries.get(key),
    values: () => [...entries.values()],
    save(key, entry) {
      entry.updated_at = clock();
      entries.set(key, entry);
      prune();
      try {
        writeFileAtomic(file, `${JSON.stringify({ version: 1, entries: Object.fromEntries(entries) })}\n`);
        return true;
      } catch (err) {
        // Text can reconstruct its chunk key; file callers must check this
        // result before uploading or sending. Receipt writes can be retried
        // through the gateway's stored answer under the same send key.
        log(`outbound progress write failed (${err.code ?? err.message}); kept in memory`);
        return false;
      }
    },
  };
}

function appendLine(file, line) {
  fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
  const fd = fs.openSync(file, 'a', 0o600);
  try {
    try { fs.fchmodSync(fd, 0o600); } catch { /* the create mode already holds */ }
    fs.writeSync(fd, `${JSON.stringify(line)}\n`);
    fs.fsyncSync(fd);
  } finally {
    fs.closeSync(fd);
  }
}

// Whether a publish is the send that its key was first used for.
function sameSend(entry, conversationId, textSha) {
  return entryConversation(entry) === conversationId && (
    (entry.endpoint === 'publish' && entry.text_sha256 === textSha)
    || (Boolean(entry.receipt) && entry.transcript_sha256 === textSha)
  );
}

// For an adapter that waits for the one before it (lock.js): the receipt of a
// send which that one has settled, from its progress file. gc's call-back for
// a CLI publish reaches the waiting one as soon as gc has switched to it,
// while the running one waits for gc's answer. Held, neither would go on.
export function settledReceipt({ stateDir, raw }) {
  try {
    const pub = JSON.parse(raw);
    const { entries } = JSON.parse(fs.readFileSync(path.join(stateDir, PROGRESS_FILE), 'utf8'));
    const entry = entries[pub.idempotency_key];
    if (!entry?.receipt || pub.metadata?.origin === 'cli') return undefined;
    return sameSend(entry, str(pub.conversation.conversation_id), sha256Hex(pub.text)) ? entry.receipt : undefined;
  } catch { return undefined; }
}

export function createPublisher({
  stateDir,
  gateway,
  gc,
  city,
  clock = () => Date.now(),
  log = () => {},
  ledger,
  notices,
  onWindowClosed = () => {},
  updateLanguage = 'en_US',
  cityDir,
  mediaDir,
  outboundRootConfig,
  mediaGateway = gateway,
  stopwatch,
}) {
  const progress = createProgressStore({ file: path.join(stateDir, PROGRESS_FILE), clock, log });
  const updatesFile = path.join(stateDir, UPDATES_FILE);
  const inflight = new Map(); // key -> { promise, conversationId, textSha, endpoint }

  // Successful primary evidence retains its original sender and time. Recovery
  // precedes notice polling and never attributes old words to a retry caller.
  const activityByProof = new Map();
  const activityAttempts = new Map();
  const recoverActivity = notices?.status ? notices.status().enabled : Boolean(notices?.act);
  // This history is independent of the seven-day/count-bounded progress cache.
  // A gateway may still replay a proof after that cache has discarded its key.
  const activityFile = path.join(stateDir, 'never-silent-outbound.json');
  const validActivity = (a) => a?.conversation && a.proof && typeof a.session === 'string' && Number.isFinite(a.at);
  if (recoverActivity) {
    try {
      const saved = JSON.parse(fs.readFileSync(activityFile, 'utf8'));
      for (const a of saved.activities ?? []) {
        if (validActivity(a)) activityByProof.set(`${a.conversation}\0${a.proof}`, a);
      }
      for (const a of saved.attempts ?? []) {
        if (typeof a?.key === 'string' && validActivity({ ...a, proof: a.key })) activityAttempts.set(a.key, a);
      }
    } catch (err) { if (err.code !== 'ENOENT') throw err; }
  }
  function saveActivity(activities = [...activityByProof.values()], attempts = [...activityAttempts.values()]) {
    if (!recoverActivity) return;
    try { writeFileAtomic(activityFile, `${JSON.stringify({ activities, attempts })}\n`); }
    catch (err) { throw Object.assign(err, { activitySave: true }); }
  }
  function rememberActivity(activity, attemptKey) {
    const key = `${activity.conversation}\0${activity.proof}`;
    const original = activityByProof.get(key);
    if (original && !activityAttempts.has(attemptKey)) return original;
    // Commit the proof and retire its pending attempt in the same durable write.
    saveActivity(original ? [...activityByProof.values()] : [...activityByProof.values(), activity],
      [...activityAttempts.values()].filter((a) => a.key !== attemptKey));
    activityByProof.set(key, original ?? activity);
    activityAttempts.delete(attemptKey);
    return original ?? activity;
  }
  function restoreActivity(activity) {
    if (!validActivity(activity)) return;
    const original = rememberActivity(activity);
    notices?.act(original.conversation, original.session, original.at);
  }
  async function sendWithActivity(request, conversation, session) {
    const key = request.idempotency_key;
    const previous = activityAttempts.get(key);
    const current = { key, conversation, session, at: clock(), id: crypto.randomUUID() };
    if (recoverActivity) {
      // A crash or a lost answer after dispatch must retain the first possible
      // send's attribution, even if primary progress was never saved. Keep each
      // uncertain attempt so the gateway can identify the one it accepted after
      // its earlier send-key record expired, even if that new answer is lost too.
      const pending = previous ? { ...previous, retries: [...(previous.retries ?? []), current] } : current;
      saveActivity([...activityByProof.values()], [...activityAttempts.values()].filter((a) => a.key !== key).concat(pending));
      activityAttempts.set(key, pending);
    }
    let answer;
    try {
      answer = await gateway.send(recoverActivity ? { ...request, activity_attempt_id: current.id } : request);
      if (!str(answer?.message_id)) throw Object.assign(new Error('the gateway answered without a message id'), { noMessageId: true });
    } catch (err) {
      // A later refusal cannot disprove an earlier ambiguous attempt. In-flight,
      // unknown, malformed and generic 5xx answers are also not a refusal.
      const refused = err?.notSent || err?.config || err?.auth
        || (!err?.noAnswer && !err?.malformed && err?.status >= 400 && err.status < 500 && err.status !== 408
          && !['in_flight', 'outcome_unknown'].includes(err.json?.error))
        || (err?.json?.error === 'meta_error' && err.json.meta_status >= 400 && err.json.meta_status < 500);
      if (recoverActivity && refused) {
        saveActivity([...activityByProof.values()], [...activityAttempts.values()].filter((a) => a.key !== key).concat(previous ? [previous] : []));
        if (previous) activityAttempts.set(key, previous);
        else activityAttempts.delete(key);
      }
      throw err;
    }
    // Only the gateway can distinguish replay from a fresh send after its
    // idempotency record expired. Legacy gateways omit this optional signal;
    // retain their earliest uncertain attribution rather than invent new words.
    const pending = activityAttempts.get(key);
    const accepted = answer.activity_attempt_id && [pending, ...(pending?.retries ?? [])].find((a) => a?.id === answer.activity_attempt_id);
    if (answer.replayed === true && !accepted) {
      // A replay without one of our attempt ids proves no words at the retry's
      // time. Retire the speculative attempt without inventing activity.
      if (recoverActivity) {
        saveActivity([...activityByProof.values()], [...activityAttempts.values()].filter((a) => a.key !== key));
        activityAttempts.delete(key);
      }
      // A completed attempt has left the pending map, but its committed proof
      // still supplies the original activity. Reapply it if the notice-state
      // write failed after the proof was saved; never use the retry's time.
      const activity = activityByProof.get(`${conversation}\0${str(answer.message_id)}`);
      return { answer, activity };
    }
    const attempt = accepted || (recoverActivity && answer.replayed === false ? current : pending);
    const activity = rememberActivity({ conversation, session: attempt?.session ?? session,
      proof: str(answer.message_id), at: attempt?.at ?? clock() }, key);
    return { answer, activity };
  }
  if (recoverActivity) {
    for (const activity of activityByProof.values()) restoreActivity(activity);
    for (const entry of progress.values()) {
      for (const activity of entry.activities ?? []) restoreActivity(activity);
      restoreActivity(entry.activity);
    }
    try {
      for (const line of fs.readFileSync(updatesFile, 'utf8').split('\n')) {
        try { restoreActivity(JSON.parse(line).notice_activity); } catch (err) {
          if (!(err instanceof SyntaxError)) throw err;
        }
      }
    } catch (err) { if (err.code !== 'ENOENT') throw err; }
  }

  // Per-conversation serialization: two publishes to one owner never
  // interleave their chunks; different owners stay concurrent.
  const chains = new Map();
  function chain(conversationId, fn) {
    const prev = chains.get(conversationId) ?? Promise.resolve();
    const next = prev.catch(() => {}).then(fn);
    chains.set(conversationId, next);
    next.catch(() => {}).then(() => {
      if (chains.get(conversationId) === next) chains.delete(conversationId);
    });
    return next;
  }

  const bad = (error) => ({ status: 400, json: { error } });

  function conflict(conversation, key) {
    return {
      status: 409,
      json: {
        conversation,
        delivered: false,
        failure_kind: 'permanent',
        idempotency_key: key,
        error: 'this idempotency key was already used for a different message (another conversation, text or verb); use a fresh key',
        metadata: { reason: 'idempotency_conflict' },
      },
    };
  }

  // failure maps a gateway error to gc's receipt, answered 200.
  function failure(err, { conversationId, conversation, key, chunks, delivered, reaction = false }) {
    let kind = 'permanent';
    let reason = 'gateway_refused';
    let hint = '';
    let gatewayError = '';
    if (err?.status === 422 && err.json?.error === 'window_closed') {
      reason = 'window_closed';
      hint = 'The 24-hour WhatsApp window for this conversation is closed: Meta refuses a free-form message until the owner writes again. '
        + `An actual update goes as the approved template: gc whatsapp publish --update --to ${conversationId} --text "<the update>". `
        + 'Otherwise wait for the owner\'s next message; this reply can then be retried with the same idempotency key.';
      if (reaction) hint = 'The 24-hour WhatsApp window for this conversation is closed, and a reaction is a free-form message: it was not placed. '
        + 'Say it in words by the window rule, or wait for the owner\'s next message.';
    } else if (reaction && err?.status === 422 && err.json?.error === 'unknown_message') {
      reason = 'unknown_message';
      hint = 'The reaction was not placed: the message is unknown to this gateway or older than its record. Say it in words by the window rule.';
    } else if (reaction && err?.json?.error === 'meta_error' && err.json.meta_status >= 400 && err.json.meta_status < 500 && err.json.meta_status !== 429) {
      gatewayError = 'meta_error';
      hint = 'The reaction was not placed: Meta refused it. The message may be gone or too old. Say it in words by the window rule.';
    } else if (err?.status === 409 && err.json?.error === 'ambiguous_recipient') {
      // PR 76's rule R1 (gp-0g2s): `to` names two owners of this city and the
      // gateway sent nothing. Since gp-g02t a send names the owner's user id
      // from the window (THE RECIPIENT), which names one owner. A `to` is a
      // phone number only when the window read came from PR 73's gateway and
      // the send reached PR 76's, in the minutes of the deploy: this is the
      // guard for that. Refused, never resent (gateway_refused, the ambiguity
      // named).
      gatewayError = 'ambiguous_recipient';
      const gatewayHint = typeof err.json.hint === 'string' && err.json.hint ? ` (the gateway's hint: "${err.json.hint}")` : '';
      hint = `The gateway found two owners of this city answering to this conversation's id (a phone number another owner of this city now shows: a recycled number) and sent nothing${gatewayHint}. `
        + 'This adapter does not resend.';
    } else if (err?.status === 403) {
      reason = 'not_bound';
      if (err.recipient === 'not_listed') {
        hint = `The gateway lists no owner of this city under ${conversationId} (unbound, or not a conversation id): nothing was sent. `
          + 'Name the conversation id gc shows (whatsapp/<conversation_id>); an unbound owner joins again with a code from gc whatsapp invite.';
      } else if (err.recipient === 'no_user_id') {
        hint = 'This owner was bound by its phone number alone (PR 73) and has no WhatsApp user id, so nothing can be sent to it: '
          + 'unbind it and give it a new invite code (the gateway README, Deploy step 7).';
      } else {
        hint = 'This conversation is not bound to this city at the gateway; the owner joins by texting a code from gc whatsapp invite to the Dynasty number.';
      }
    } else if (err?.status === 401 || err?.auth) {
      kind = 'auth';
      reason = 'not_enrolled';
      hint = 'The gateway refused this city\'s credential: run gc whatsapp enroll.';
    } else if (err?.status === 429) {
      kind = 'rate_limited';
      reason = 'rate_limited';
      hint = 'Retry later with the same idempotency key.';
    } else if (err?.config) {
      reason = 'not_configured';
      hint = 'WHATSAPP_GATEWAY_URL is not set in the adapter\'s env.';
    } else if (err?.json?.error === 'outcome_unknown') {
      // The gateway's reading 4 (update 2): Meta may have sent this chunk and
      // the key is spent; a repeat under it never calls Meta again.
      reason = 'outcome_unknown';
      hint = `The gateway cannot tell whether WhatsApp sent part ${delivered + 1} of ${chunks}: check the chat before resending. `
        + 'A resend needs a fresh idempotency key (run gc whatsapp publish again without --idempotency-key), at the risk of the owner reading it twice.';
    } else if (err?.json?.error === 'in_flight') {
      kind = 'transient';
      reason = 'in_flight';
      hint = 'The gateway is still sending this key to WhatsApp: retry shortly with the same idempotency key.';
    } else if (err?.activitySave) {
      kind = 'transient';
      reason = 'outbound_activity_unavailable';
      hint = 'The send is paused because its activity journal could not be saved. Restore state-directory writes, then retry with the same idempotency key.';
    } else if (err?.progressSave) {
      kind = 'transient';
      reason = 'outbound_progress_unavailable';
      hint = 'The file send is paused because its journal could not be saved. Restore state-directory writes, then retry with the same idempotency key.';
    } else if (isTransient(err) || err?.malformed || err?.noMessageId) {
      kind = 'transient';
      reason = 'gateway_unavailable';
      hint = 'Retry with the same idempotency key: delivered chunks are never sent again.';
    }
    log(`send to …${lastFour(conversationId)} failed at chunk ${delivered + 1}/${chunks}: ${reason} (${err?.status ?? 'no answer'})`);
    const metadata = { reason, chunks: String(chunks), chunks_delivered: String(delivered) };
    if (gatewayError) metadata.gateway_error = gatewayError;
    if (reaction && gatewayError === 'meta_error' && err.json.meta_code != null) metadata.meta_code = String(err.json.meta_code);
    if (hint) metadata.hint = hint;
    if (err?.recipient) metadata.recipient = err.recipient; // refused here: the gateway answered nothing
    else if (Number.isInteger(err?.status)) metadata.gateway_status = String(err.status);
    return {
      status: 200,
      json: { conversation, delivered: false, failure_kind: kind, idempotency_key: key, error: hint || reason, metadata },
    };
  }

  // THE RECIPIENT AT SEND TIME (header). One GET /v1/window; the entry whose
  // conversation_id is the conversation names the owner.
  async function recipientFor(conversationId) {
    const answer = await gateway.window();
    const entries = Array.isArray(answer?.windows) ? answer.windows : [];
    const entry = entries.find((w) => isObject(w) && String(w.conversation_id) === conversationId);
    if (!entry) return { refused: 'not_listed' };
    if (!Object.hasOwn(entry, 'user_id')) return { to: conversationId, closes: entry.window_closes_at }; // PR 73's window: its owner key
    const userId = typeof entry.user_id === 'string' ? entry.user_id.trim() : '';
    return userId ? { to: userId, closes: entry.window_closes_at } : { refused: 'no_user_id' };
  }

  // Resolves the recipient, then sends to it; a failed read or a refusal is
  // gc's receipt (failure()), and nothing is sent.
  async function toOwner(context, send) {
    let resolved;
    try {
      resolved = await recipientFor(context.conversationId);
    } catch (err) {
      return failure(err, context);
    }
    if (resolved.refused) {
      return failure(Object.assign(new Error('no recipient'), { status: 403, recipient: resolved.refused }), context);
    }
    return send(resolved.to, resolved.closes);
  }

  // Runs one key's work once: a concurrent call with the same key awaits
  // the same answer; one with the same key and another message conflicts.
  async function once(key, fingerprint, conversation, work) {
    const running = inflight.get(key);
    if (running) {
      if (running.conversationId !== fingerprint.conversationId || running.textSha !== fingerprint.textSha || running.endpoint !== fingerprint.endpoint) {
        return conflict(conversation, key);
      }
      return clone(await running.promise);
    }
    const promise = work();
    inflight.set(key, { promise, ...fingerprint });
    try {
      return clone(await promise);
    } finally {
      if (inflight.get(key)?.promise === promise) inflight.delete(key);
    }
  }

  async function sendChunks({ key, conversationId, to, text, textSha, conversation, sessionId }) {
    const chunks = chunkText(text);
    let entry = progress.get(key);
    if (entry?.receipt) return { status: 200, json: entry.receipt };
    if (!entry) {
      entry = { endpoint: 'publish', conversation_id: conversationId, text_sha256: textSha, chunks: chunks.length, delivered: 0, message_ids: [] };
    }
    for (let i = entry.delivered; i < chunks.length; i++) {
      let answer, activity;
      const sendKey = textChunkKey(key, conversationId, text, i);
      const uncertain = (await stopwatch?.attempt(sendKey)) ?? false;
      try {
        ({ answer, activity } = await sendWithActivity({ to, idempotency_key: sendKey, type: 'text', text: chunks[i],
          ...(i === 0 ? quoteContext(entry.quote) : {}) },
          conversationId, entry.delivered > 0 ? (entry.session_id ?? sessionId) : sessionId));
        stopwatch?.words(conversationId, answer.message_id, uncertain);
      } catch (err) {
        if (entry.delivered > 0) progress.save(key, entry);
        if (err?.status === 422 && err.json?.error === 'window_closed') {
          ledger?.noteWindowClosed?.(conversationId, clock());
          try { onWindowClosed(conversationId); } catch (hookErr) { log(`onWindowClosed hook failed: ${hookErr?.message ?? hookErr}`); }
        }
        return failure(err, { conversationId, conversation, key, chunks: chunks.length, delivered: entry.delivered });
      }
      const messageId = str(answer.message_id);
      entry.message_ids[i] = messageId;
      if (i === 0) entry.session_id = activity?.session ?? sessionId;
      if (i === 0) entry.quote_result = quoteMetadata(entry.quote, answer);
      entry.delivered = i + 1;
      entry.activities ??= [];
      if (activity) entry.activities.push(activity);
      progress.save(key, entry);
      ledger?.noteSend?.(conversationId, { type: 'text', message_id: messageId, at: activity?.at ?? clock() });
      restoreActivity(activity);
    }
    entry.receipt = {
      message_id: entry.message_ids[chunks.length - 1],
      conversation,
      delivered: true,
      idempotency_key: key,
      metadata: { chunks: String(chunks.length), message_ids: entry.message_ids.join(','), ...entry.quote_result },
    };
    progress.save(key, entry);
    log(`publish to …${lastFour(conversationId)} delivered (${chunks.length} chunk${chunks.length === 1 ? '' : 's'})`);
    return { status: 200, json: entry.receipt };
  }

  // recordTranscript posts a delivered CLI publish to gc's /extmsg/outbound
  // under the same key. 'attempting' is written before the POST so a
  // concurrent or post-crash retry never posts twice; only a DEFINITE miss
  // (gc answered, nothing appended) may be re-attempted by a later retry.
  async function recordTranscript({ key, entry, sessionId, conversationId, text }) {
    entry.recording = 'attempting';
    progress.save(key, entry);
    try {
      const result = await gc.recordOutbound({
        session_id: sessionId,
        conversation: conversationRef(city, conversationId),
        text,
        idempotency_key: key,
      });
      entry.recording = (result?.TranscriptEntry ?? result?.transcript_entry) ? 'recorded' : 'not_recorded';
      if (entry.recording !== 'recorded') log(`transcript for …${lastFour(conversationId)}: gc recorded no entry`);
    } catch (err) {
      entry.recording = Number.isInteger(err?.status) ? 'not_recorded' : 'unknown';
      log(`transcript for …${lastFour(conversationId)}: recording failed (${err?.status ?? 'no answer'}); the send stands`);
    }
    progress.save(key, entry);
    return entry.recording;
  }

  async function withTranscript(answer, { key, sessionId, conversationId, text }) {
    const entry = progress.get(key);
    if (answer.status !== 200 || !answer.json.delivered || !entry?.receipt) return answer;
    const recordable = entry.recording === undefined || entry.recording === 'not_recorded';
    const outcome = recordable ? await recordTranscript({ key, entry, sessionId, conversationId, text }) : entry.recording;
    const json = { ...answer.json, transcript_recorded: outcome === 'recorded' };
    if (outcome !== 'recorded') {
      json.transcript_note = outcome === 'not_recorded'
        ? 'delivered, but gc recorded no transcript entry (retry with the same key to record it)'
        : 'delivered; whether gc recorded the transcript is unknown, so it is not posted again';
    }
    return { status: 200, json };
  }

  async function handleFile(pub, { key, sessionId, conversationId, conversation, cli }) {
    let file, caption;
    try {
      if (pub.text !== undefined && pub.text !== '') return bad('use caption or caption_file with file, not text');
      if (pub.caption !== undefined && pub.caption_file !== undefined) return bad('use caption or caption_file, not both');
      if (pub.caption !== undefined && typeof pub.caption !== 'string') return bad('caption must be text');
      const roots = outboundRoots({ cityDir, mediaDir, configured: outboundRootConfig });
      // Both files stand under one rule, so a refusal says which one it means.
      const take = (what, name, read) => {
        try { return read(name, { roots }); } catch (err) {
          throw new Error(`${what} ${name}: ${err.code ? `file refused: ${err.code}` : err.message}`);
        }
      };
      file = take('file', pub.file, prepareFile);
      caption = pub.caption_file !== undefined ? take('caption file', pub.caption_file, readCaption) : (pub.caption ?? '');
      if ([...caption].length > 1024) return bad(`${pub.caption_file !== undefined ? `caption file ${pub.caption_file}: ` : ''}caption exceeds 1024 characters`);
      if (file.kind === 'audio' && caption) return bad('WhatsApp audio does not support a caption');
    } catch (err) { return bad(err.message); }
    const descriptor = { name: file.name, size: file.size, sha256: file.sha256, mime: file.mime, kind: file.kind };
    const text = fileTranscript(descriptor, caption);
    const textSha = sha256Hex(JSON.stringify([conversationId, descriptor, caption]));
    const existing = progress.get(key);
    if (existing && (existing.endpoint !== 'file' || entryConversation(existing) !== conversationId || existing.text_sha256 !== textSha)) return conflict(conversation, key);
    if (existing?.receipt) {
      const answer = { status: 200, json: clone(existing.receipt) };
      return cli ? withTranscript(answer, { key, sessionId, conversationId, text }) : answer;
    }
    const context = { conversationId, conversation, key, chunks: 1, delivered: 0 };
    const answer = await once(key, { conversationId, textSha, endpoint: 'file' }, conversation,
      () => {
        // Only the in-flight key owner may reserve progress or choose a quote.
        // A previous failed write may have left this entry only in memory.
        const reserved = existing ?? { endpoint: 'file', conversation_id: conversationId, text_sha256: textSha,
          transcript_sha256: sha256Hex(text), file: descriptor, caption, chunks: 1, delivered: 0, message_ids: [],
          quote: requestedQuote(pub.reply_to_message_id) };
        if (!progress.save(key, reserved)) return failure({ progressSave: true }, context);
        return chain(conversationId, () => toOwner(context, async (to, closes) => {
          let entry = progress.get(key);
          if (!entry) {
            entry = { endpoint: 'file', conversation_id: conversationId, text_sha256: textSha,
              transcript_sha256: sha256Hex(text), file: descriptor, caption, chunks: 1, delivered: 0, message_ids: [] };
          }
          const operation = sha256Hex(JSON.stringify([key, conversationId, textSha]));
          let uploading = false;
          try {
            const recoverOnly = !entry.media_id && (!Number.isFinite(closes) || closes * 1000 <= clock());
            const saveBeforeSend = () => {
              if (!progress.save(key, entry)) throw Object.assign(new Error('file journal write failed'), { progressSave: true });
            };
            if (!entry.media_id && !recoverOnly) {
              saveBeforeSend();
              killPoint('before-media-upload', key);
              uploading = true;
              const uploaded = await mediaGateway.upload(file, `file-upload:${operation}`);
              uploading = false;
              killPoint('after-media-upload', key);
              if (!str(uploaded?.media_id) || !Number.isFinite(uploaded.expires_at)) throw Object.assign(new Error('invalid upload answer'), { malformed: true });
              entry.media_id = uploaded.media_id;
              entry.media_expires_at = uploaded.expires_at;
            }
            // A delayed resume starts the send's retention horizon now, not at
            // upload time. Save before sending so a lost reply cannot age it out.
            if (!recoverOnly) saveBeforeSend();
            killPoint('after-media-journal', key);
            // With no journal handle, probe the existing send key before refusing.
            // The gateway checks that key before the window and grant. This sentinel
            // is not a gateway UUID handle, so even a window reopening during the
            // request cannot cause a new Meta send. No upload is made for the probe.
            const uncertain = (await stopwatch?.attempt(`file-send:${operation}`)) ?? false;
            const request = { to, idempotency_key: `file-send:${operation}`, type: file.kind, ...quoteContext(entry.quote),
              media: { id: entry.media_id ?? `unuploaded:${operation}`, ...(caption ? { caption } : {}), ...(file.kind === 'document' ? { filename: file.name } : {}) } };
            const { answer: sent, activity } = caption.trim()
              ? await sendWithActivity(request, conversationId, sessionId)
              : { answer: await gateway.send(request) };
            killPoint('after-media-send', key);
            if (!str(sent?.message_id)) throw Object.assign(new Error('missing message id'), { noMessageId: true });
            stopwatch?.words(conversationId, sent.message_id, uncertain || recoverOnly);
            entry.delivered = 1;
            entry.message_ids = [sent.message_id];
            entry.receipt = { conversation, delivered: true, message_id: sent.message_id, idempotency_key: key,
              metadata: { chunks: '1', message_ids: sent.message_id, file_name: file.name, file_bytes: String(file.size), file_sha256: file.sha256,
                ...quoteMetadata(entry.quote, sent) } };
            if (activity) entry.activity = activity;
            progress.save(key, entry);
            killPoint('after-media-receipt', key);
            ledger?.noteSend?.(conversationId, { type: file.kind, message_id: sent.message_id, at: clock() });
            restoreActivity(entry.activity);
            return { status: 200, json: entry.receipt };
          } catch (err) {
            if (err?.status === 422 && err.json?.error === 'window_closed') ledger?.noteWindowClosed?.(conversationId, clock());
            const refused = failure(err, context);
            if (!entry.media_id && err?.json?.error === 'media_not_found') {
              refused.json.failure_kind = 'transient';
              refused.json.metadata.reason = 'window_changed';
              refused.json.metadata.hint = 'No completed send was found and the window changed during recovery. Retry with the same idempotency key.';
              refused.json.error = refused.json.metadata.hint;
            } else if (err?.json?.error === 'media_not_found' || err?.json?.error === 'media_expired') {
              refused.json.failure_kind = 'permanent';
              refused.json.metadata.reason = 'media_expired';
              refused.json.metadata.hint = 'The upload handle is unavailable or expired. The gateway found no completed send under this key. '
                + 'Check the chat, then start a new publish with a fresh key if the owner still needs the file; repeating this key cannot restore the handle.';
              refused.json.error = refused.json.metadata.hint;
            }
            if (uploading && err?.json?.error === 'outcome_unknown') {
              refused.json.metadata.hint = 'Meta may have kept the upload, but the gateway has no confirmed handle. Nothing was sent to the owner. '
                + 'This key will not upload again; an operator must decide whether to start a new publish with a fresh key.';
              refused.json.error = refused.json.metadata.hint;
            }
            if (refused.json.metadata.reason === 'window_closed') {
              refused.json.metadata.hint = 'Files can be sent only after the owner writes again. A file cannot use the update template. '
                + `Retry with the same --idempotency-key ${key} to recover any completed send without sending twice.`;
              refused.json.error = refused.json.metadata.hint;
            }
            return refused;
          }
        }));
      });
    return cli ? withTranscript(answer, { key, sessionId, conversationId, text }) : answer;
  }

  async function handlePublish(raw) {
    try {
      let pub;
      try { pub = JSON.parse(raw); } catch { return bad('invalid JSON'); }
      if (!isObject(pub)) return bad('the body must be a JSON object');
      const metadata = isObject(pub.metadata) ? pub.metadata : {};
      const sessionId = str(pub.session_id) || str(metadata.source_session_id);
      if (!sessionId) return { status: 400, json: { error: ATTRIBUTION_ERROR } };
      const conversationId = str(pub.conversation?.conversation_id);
      if (!conversationId) return bad('conversation.conversation_id (the owner\'s conversation id) is required');
      if (pub.idempotency_key !== undefined && (typeof pub.idempotency_key !== 'string' || !pub.idempotency_key)) {
        return bad('idempotency_key must be a non-empty string when given');
      }
      const key = pub.idempotency_key || `whatsapp-${crypto.randomUUID()}`;
      const conversation = { ...conversationRef(city, conversationId), ...pub.conversation, conversation_id: conversationId };
      const cli = metadata.origin === 'cli';
      if (Object.hasOwn(pub, 'file')) return await handleFile(pub, { key, sessionId, conversationId, conversation, cli });
      if (typeof pub.text !== 'string' || !pub.text.trim()) return bad('text is required');
      if (pub.caption !== undefined || pub.caption_file !== undefined) return bad('a caption requires a file');
      const textSha = sha256Hex(pub.text);

      // A settled key answers its receipt: gc's retry, and gc's call-back
      // for a CLI publish (or an update) under the same key, never re-send.
      const entry = progress.get(key);
      if (entry) {
        if (!sameSend(entry, conversationId, textSha)) return conflict(conversation, key);
        if (entry.receipt) {
          const answer = { status: 200, json: clone(entry.receipt) };
          return cli ? withTranscript(answer, { key, sessionId, conversationId, text: pub.text }) : answer;
        }
      }

      const answer = await once(key, { conversationId, textSha, endpoint: 'publish' }, conversation,
        () => {
          const reserved = entry ?? { endpoint: 'publish', conversation_id: conversationId, text_sha256: textSha,
            chunks: chunkText(pub.text).length, delivered: 0, message_ids: [],
            quote: requestedQuote(pub.reply_to_message_id) };
          if (!progress.save(key, reserved)) return failure({ progressSave: true },
            { conversationId, conversation, key, chunks: reserved.chunks, delivered: reserved.delivered });
          return chain(conversationId, () => toOwner(
            { conversationId, conversation, key, chunks: chunkText(pub.text).length, delivered: progress.get(key)?.delivered ?? 0 },
            (to) => sendChunks({ key, conversationId, to, text: pub.text, textSha, conversation, sessionId }),
          ));
        });
      return cli ? withTranscript(answer, { key, sessionId, conversationId, text: pub.text }) : answer;
    } catch (err) {
      log(`publish failed inside the adapter: ${err?.message ?? err}`);
      return { status: 500, json: { delivered: false, failure_kind: 'transient', error: 'internal adapter error; retry with the same idempotency key' } };
    }
  }

  async function handleReact(raw) {
    try {
      let body;
      try { body = JSON.parse(raw); } catch { return bad('invalid JSON'); }
      if (!isObject(body)) return bad('the body must be a JSON object');
      const metadata = isObject(body.metadata) ? body.metadata : {};
      const sessionId = str(body.session_id) || str(metadata.source_session_id);
      if (!sessionId) return bad(ATTRIBUTION_ERROR);
      const conversationId = str(body.conversation?.conversation_id);
      if (!conversationId) return bad('conversation.conversation_id is required');
      if (!validMessageId(body.message_id)) return bad('message_id must be 1 to 256 characters without whitespace, controls or braces');
      if (typeof body.emoji !== 'string' || body.emoji.length > 32 || /[a-z0-9\s\x00-\x1f\x7f]/i.test(body.emoji)) {
        return bad('emoji takes the emoji character itself (or an empty string to remove it), at most 32 UTF-16 units, without ASCII letters, digits or whitespace');
      }
      if (body.idempotency_key !== undefined && (typeof body.idempotency_key !== 'string' || !body.idempotency_key)) return bad('idempotency_key must be a non-empty string when given');
      const key = body.idempotency_key || `whatsapp-reaction-${crypto.randomUUID()}`;
      const conversation = { ...conversationRef(city, conversationId), ...body.conversation, conversation_id: conversationId };
      const textSha = sha256Hex(JSON.stringify([body.message_id, body.emoji]));
      const text = body.emoji ? `[reaction ${body.emoji} to ${body.message_id}]` : `[reaction removed from ${body.message_id}]`;
      const existing = progress.get(key);
      if (existing && (existing.endpoint !== 'reaction' || entryConversation(existing) !== conversationId || existing.text_sha256 !== textSha)) return conflict(conversation, key);
      let answer;
      if (existing?.receipt) answer = { status: 200, json: clone(existing.receipt) };
      else {
        const context = { conversationId, conversation, key, chunks: 1, delivered: 0, reaction: true };
        answer = await once(key, { conversationId, textSha, endpoint: 'reaction' }, conversation,
          () => chain(conversationId, () => toOwner(context, async (to) => {
            const entry = progress.get(key) ?? { endpoint: 'reaction', conversation_id: conversationId, text_sha256: textSha,
              transcript_sha256: sha256Hex(text) };
            progress.save(key, entry);
            try {
              const { answer: sent, activity } = await sendWithActivity({ to, idempotency_key: reactionKey(key, conversationId, body.message_id, body.emoji),
                type: 'reaction', reaction: { message_id: body.message_id, emoji: body.emoji } }, conversationId, sessionId);
              entry.activity = activity;
              entry.receipt = { conversation, delivered: true, message_id: sent.message_id, idempotency_key: key,
                metadata: { reaction: body.emoji ? 'placed' : 'removed', reacted_to: body.message_id } };
              progress.save(key, entry);
              ledger?.noteSend?.(conversationId, { type: 'reaction', message_id: sent.message_id, at: activity?.at ?? clock() });
              restoreActivity(activity);
              // The session's reaction for the stopwatch, as the Google Chat
              // and Slack react verbs record it; a removal is none.
              if (body.emoji) stopwatch?.record({ event: 'reaction', conversation: conversationId, message: body.message_id, at: new Date(clock()).toISOString(), actor: 'agent' });
              log(`reaction to …${lastFour(conversationId)} ${body.emoji ? 'placed' : 'removed'}`);
              return { status: 200, json: entry.receipt };
            } catch (err) {
              if (err?.status === 422 && err.json?.error === 'window_closed') {
                ledger?.noteWindowClosed?.(conversationId, clock());
                try { onWindowClosed(conversationId); } catch { log('reaction window-closed hook failed'); }
              }
              return failure(err, context);
            }
          })));
      }
      return metadata.origin === 'cli' ? withTranscript(answer, { key, sessionId, conversationId, text }) : answer;
    } catch {
      log('reaction failed inside the adapter');
      return { status: 500, json: { delivered: false, failure_kind: 'transient', error: 'internal adapter error; retry with the same idempotency key' } };
    }
  }

  async function sendUpdate({ key, to, recipient, text, textSha, conversation, sessionId }) {
    const existing = progress.get(key);
    if (existing?.receipt) return { status: 200, json: existing.receipt };
    const template = { name: UPDATE_TEMPLATE, language: updateLanguage, params: [text] };
    let answer, activity;
    const sendKey = templateKey(key, to, template);
    const uncertain = (await stopwatch?.attempt(sendKey)) ?? false;
    try {
      ({ answer, activity } = await sendWithActivity({ to: recipient, idempotency_key: sendKey, type: 'template', template }, to, sessionId));
      stopwatch?.words(to, answer.message_id, uncertain);
    } catch (err) {
      return failure(err, { conversationId: to, conversation, key, chunks: 1, delivered: 0 });
    }
    const messageId = str(answer.message_id);
    const at = clock();
    let journaled = true;
    try {
      appendLine(updatesFile, {
        at: new Date(at).toISOString(),
        to,
        text,
        idempotency_key: key,
        message_id: messageId,
        template: UPDATE_TEMPLATE,
        language: updateLanguage,
        notice_activity: activity,
      });
    } catch (err) {
      journaled = false;
      log(`update to …${lastFour(to)} sent but not journaled (${err.code ?? err.message})`);
    }
    // The send ledger only: a template never opens or extends the window.
    ledger?.noteSend?.(to, { type: 'template', message_id: messageId, at });
    restoreActivity(activity);
    const entry = {
      endpoint: 'update',
      conversation_id: to,
      text_sha256: textSha,
      transcript_sha256: sha256Hex(updateTranscriptText(text)),
      chunks: 1,
      delivered: 1,
      activity,
      message_ids: [messageId],
      receipt: {
        message_id: messageId,
        conversation,
        delivered: true,
        idempotency_key: key,
        metadata: { template: UPDATE_TEMPLATE, language: updateLanguage, ...(journaled ? {} : { journaled: 'false' }),
          ...quoteMetadata(existing?.quote, answer) },
      },
    };
    progress.save(key, entry);
    log(`update to …${lastFour(to)} sent as the ${UPDATE_TEMPLATE} template`);
    return { status: 200, json: entry.receipt };
  }

  async function handlePublishUpdate(raw) {
    try {
      let body;
      try { body = JSON.parse(raw); } catch { return bad('invalid JSON'); }
      if (!isObject(body)) return bad('the body must be a JSON object');
      if (Object.hasOwn(body, 'file') || body.caption !== undefined || body.caption_file !== undefined) return bad('files cannot use the update template');
      const to = str(body.to);
      if (!to) return bad('to (the owner\'s conversation id) is required');
      if (typeof body.text !== 'string' || !body.text.trim()) {
        return bad('text is required: the update template carries one text parameter');
      }
      if (body.idempotency_key !== undefined && (typeof body.idempotency_key !== 'string' || !body.idempotency_key)) {
        return bad('idempotency_key must be a non-empty string when given');
      }
      const key = body.idempotency_key || `whatsapp-update-${crypto.randomUUID()}`;
      const text = body.text;
      const textSha = sha256Hex(text);
      const conversation = conversationRef(city, to);
      const sessionId = str(body.session_id);

      const entry = progress.get(key);
      if (entry) {
        if (entry.endpoint !== 'update' || entryConversation(entry) !== to || entry.text_sha256 !== textSha) return conflict(conversation, key);
        if (entry.receipt) {
          const answer = { status: 200, json: clone(entry.receipt) };
          return sessionId ? withTranscript(answer, { key, sessionId, conversationId: to, text: updateTranscriptText(text) }) : answer;
        }
      }

      // The recipient first (an unbound owner's conversation is not_bound,
      // whatever the box's ledger says of its window), then the window.
      const windowOpen = () => {
        const closes = ledger.windowClosesAt(to);
        return {
          status: 409,
          json: {
            conversation,
            delivered: false,
            failure_kind: 'permanent',
            error: `the 24-hour window for this conversation is open until ${new Date(closes).toISOString()}: a free-form reply is cheaper than the template; send it with gc whatsapp publish --to ${to} --text "<the reply>"`,
            metadata: { reason: 'window_open', window_closes_at: new Date(closes).toISOString() },
          },
        };
      };
      const answer = await once(key, { conversationId: to, textSha, endpoint: 'update' }, conversation,
        () => {
          const reserved = entry ?? { endpoint: 'update', conversation_id: to, text_sha256: textSha,
            quote: requestedQuote(body.reply_to_message_id) ? { reason: 'template' } : null };
          if (!progress.save(key, reserved)) return failure({ progressSave: true }, { conversationId: to, conversation, key, chunks: 1, delivered: 0 });
          return chain(to, () => toOwner(
            { conversationId: to, conversation, key, chunks: 1, delivered: 0 },
            (recipient) => (ledger?.windowOpen?.(to) ? windowOpen() : sendUpdate({ key, to, recipient, text, textSha, conversation, sessionId })),
          ));
        });
      return sessionId ? withTranscript(answer, { key, sessionId, conversationId: to, text: updateTranscriptText(text) }) : answer;
    } catch (err) {
      log(`publish-update failed inside the adapter: ${err?.message ?? err}`);
      return { status: 500, json: { delivered: false, failure_kind: 'transient', error: 'internal adapter error; retry with the same idempotency key' } };
    }
  }

  // Owner notices deliberately bypass publish, transcript and reply bookkeeping.
  // A refusal never becomes an update template or an automatic retry.
  async function notice(conversationId, text, key, canPost = () => true) {
    return chain(conversationId, async () => {
      const recipient = await recipientFor(conversationId);
      if (recipient.refused) throw new Error('never-silent recipient unavailable');
      if (!canPost()) return false;
      const answer = await gateway.send({ to: recipient.to, idempotency_key: key, type: 'text', text });
      if (!str(answer?.message_id)) throw new Error('never-silent send uncertain');
      return true;
    });
  }

  return { handlePublish, handlePublishUpdate, handleReact, notice };
}

// The outbound transcript line for an update: the template is Meta-side
// text around this one parameter, so the record says which it was.
export function updateTranscriptText(text) {
  return `[update sent as the ${UPDATE_TEMPLATE} template] ${text}`;
}
