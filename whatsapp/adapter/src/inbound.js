// inbound.js — the gateway inbox to gc extmsg, through the write-ahead
// journal (design line 114; the pack-adapter spec's SCOPE item 3).
//
// The engine is a function of the journal and the clock. tick() is called
// often; every decision (poll, post, read-back, in-doubt resolution, pending
// deadline, watermark read, ack, compaction) is taken from the fold and
// clock(), so a restart recomputes the whole schedule and a SIGKILL anywhere
// loses nothing the gateway does not still hold.
//
// The order per delivery: received (full envelope) -> posted (lookup
// boundary) -> POST /extmsg/inbound -> accepted (verdict, terminal,
// sequence) -> on a delivered verdict the ack by id -> acknowledged. Pending
// is read back on a schedule fixed by the accepted line, and settled sooner by
// a look at the session's log or by the mayor's own answer; a copy gc could
// not type is kept and tried again until it lands; a terminal hold
// waits for the operator; no answer leaves the entry posted for the in-doubt
// rule; every dead entry owes its ack until the gateway confirms it.

import { createHash } from 'node:crypto';

import { killPoint } from './clock.js';
import { readWholeInbox } from './gateway.js';
import { recordField } from './gc.js';
import { isRetryableAnswer, isTransient, ladderDelay } from './http.js';
import { ackOwed, entryState, typedNothing } from './journal.js';
import { toMs } from './ledger.js';
import { pasteFound, probeShape } from './evidence.js';
import {
  conversationOf, inboundAtMs, lastFour, pmidOfRid, providerMessageId, renderMessage, ridFor, statusOf,
} from './render.js';
import { createLink } from './link.js';

export const READBACK_FAST_MS = 5000;
export const READBACK_FAST_FOR_MS = 10 * 60 * 1000;
export const READBACK_SLOW_MS = 60000;
export const READBACK_SLOW_UNTIL_MS = 60 * 60 * 1000;
export const READBACK_TAIL_MS = 5 * 60 * 1000;
// While a later message waits for a receipt it is read this often, for the
// first minute: gc has most outcomes within a second or two.
const READBACK_WAITED_MS = 1000;
const READBACK_WAITED_FOR_MS = 60000;
export const PENDING_DEADLINE_MS = 24 * 60 * 60 * 1000;
// The tries of a kept copy are a minute apart. A longer silence is a clock that
// jumped, or an adapter that was away.
const TRIES_STOPPED_MS = 2 * 60 * 1000;
export const REPOST_BOUND = 3;
export const GRACE_MARGIN_MS = 10000;
const ADMISSION_CHECK_MS = 2000;
// The look at the log of a session with pending messages (lookAtLogs): not
// before gc has had this long to conclude the receipt itself, then once a
// minute, one read per session however many messages wait there. No message
// waits on a look, so it gives a loaded gc the whole minute to answer.
export const LOG_LOOK_AFTER_MS = 10000;
export const LOG_LOOK_MS = 60000;
export const ACK_BATCH = 100;
// A delivery the gateway took this long before the journal's genesis may have
// been posted by a lost journal (the margin absorbs clock skew between the
// gateway and the box).
export const LOST_JOURNAL_MARGIN_MS = 60000;

// THE CLASSIFICATION OF A NEW RID (the codex gate r1's second finding on PR
// 74). One function decides what a delivery the journal has never seen IS,
// and the decision is written IN that delivery's received line (journal.js
// applies it in the fold), so no crash and no failed append can leave the
// delivery looking fresh to advance():
//   - a dead-letter file line names it: a journal that is gone dead-lettered
//     it; dead again, its ack owed, never posted;
//   - fresh only on positive proof: both instants finite and the gateway
//     took it at or after this journal's genesis less the margin (the
//     margin, kept from the first cut, absorbs a box clock ahead of the
//     gateway's; it also admits a delivery taken up to a minute before the
//     genesis as fresh: a design question for the mayor, since moving it
//     the other way delays every delivery of a new journal's first minute);
//   - otherwise in doubt (a lost journal may have posted it): the in-doubt
//     rule from a lookup at zero, never a plain first post; the grace and
//     the pending deadline run from the gateway's receipt, or from now when
//     the delivery carries none.
export function classifyNew({ receivedAtMs, genesisAt, deadLetter, now }) {
  if (deadLetter) return { recovery: 'dead', recovery_reason: deadLetter.reason };
  if (Number.isFinite(receivedAtMs) && Number.isFinite(genesisAt) && receivedAtMs >= genesisAt - LOST_JOURNAL_MARGIN_MS) return {};
  return { recovery: 'in_doubt', recovery_at: Number.isFinite(receivedAtMs) ? receivedAtMs : now };
}

// Logs and operator surfaces name an entry by a digest, never by its rid: a
// wamid base64-encodes the sender's phone number.
export function ref(rid) {
  return `m-${createHash('sha256').update(String(rid)).digest('hex').slice(0, 10)}`;
}

// The gateway's reading 7 (its README and window.ts CUSTOMER_MESSAGE_TYPES at 392f9c09), order included.
const WINDOW_TYPES = new Set(['text', 'reaction', 'image', 'audio', 'video', 'document', 'sticker', 'location', 'contacts', 'interactive', 'button', 'order']);
const CHAIN_STATES = new Set(['received', 'posted', 'redeliver', 'accepted:failed', 'accepted:partial', 'accepted:no_route']);

export const NO_ROUTE_ON_MARKED_NOTE = 'gc took this message; either it was already delivered (gc suppressed the marked copy as a repeat) '
  + 'or nobody is routed to the conversation; do not re-send it from here';

// --- receipt verdicts (the WeCom adapter's receiptVerdict, inbound.js:138-155
// at 8cb01a83, with the terminal flag read FIRST and partial kept apart) ----

// gc counts the bytes only when a fan-out is over: these say that a whole copy
// is in a session.
const wholeCopy = (delivery) => (Array.isArray(delivery?.members) ? delivery.members : [])
  .some((m) => m?.expected_bytes > 0 && m.delivered_bytes >= m.expected_bytes);

const key = (value) => (typeof value === 'string' ? value.toLowerCase().replace(/[_\s-]/g, '') : '');

function shortfall(item) {
  const delivered = item?.delivered_bytes;
  const expected = item?.expected_bytes;
  return Number.isSafeInteger(delivered) && delivered >= 0 && Number.isSafeInteger(expected) && expected > 0 && delivered < expected;
}

export function verdictOf(delivery) {
  if (!delivery || typeof delivery !== 'object' || Array.isArray(delivery)) return { verdict: 'unsupported', terminal: false };
  const status = key(delivery.status);
  const members = Array.isArray(delivery.members) ? delivery.members : [];
  // The terminal hold is read before any other mapping: wecom's verdict code
  // never reads it, and its followReceipt holds a concluded pending until
  // expiry (inbound.js:935); this design holds it apart for the operator.
  if (status === 'pending' && delivery.terminal === true) return { verdict: 'pending', terminal: true };
  if (status === 'pending') return { verdict: 'pending', terminal: false };
  if (members.some((m) => key(m?.status) === 'partial')) return { verdict: 'partial', terminal: false };
  // The session's input line already held text, so gc typed nothing and asks
  // for the message to be kept: a failure that no count of repeats bounds.
  if (status === 'held') return { verdict: 'failed', terminal: false, held: true };
  if (members.some((m) => key(m?.status) === 'failed' || (key(m?.status) === 'delivered' && shortfall(m)))) {
    return { verdict: 'failed', terminal: false };
  }
  if (status === 'partial') return { verdict: 'partial', terminal: false };
  if (status === 'failed') return { verdict: 'failed', terminal: false };
  if (status === 'delivered') {
    if (members.some((m) => key(m?.status) === 'pending')) return { verdict: 'pending', terminal: false };
    return { verdict: shortfall(delivery) ? 'failed' : 'delivered', terminal: false };
  }
  if (status === 'noroute') return { verdict: 'no_route', terminal: false };
  return { verdict: 'unsupported', terminal: false };
}

function membersOf(delivery) {
  const members = Array.isArray(delivery?.members) ? delivery.members : [];
  return members.map((m) => m?.session_id).filter((id) => typeof id === 'string' && id);
}

export function readbackInterval(sinceAcceptedMs) {
  if (sinceAcceptedMs < READBACK_FAST_FOR_MS) return READBACK_FAST_MS;
  if (sinceAcceptedMs < READBACK_SLOW_UNTIL_MS) return READBACK_SLOW_MS;
  return READBACK_TAIL_MS;
}

export function createInbound({
  journal,
  deadLetters,
  gateway,
  gc,
  city,
  clock,
  log = () => {},
  media,
  ledger,
  keeper,
  arrival,
  notices,
  pollMs = 2000,
  gcPostTimeoutMs = 30000,
  watermarkCheckMs = 60000,
  compactMs = 10 * 60 * 1000,
  routeAgent = 'mayor',
  onAuthFailure = () => {},
  heldConnection,
}) {
  const graceMs = gcPostTimeoutMs + GRACE_MARGIN_MS;
  const ackOwedIds = new Map(); // gateway delivery id -> rid (null for a status delivery that is only acked)
  const ridBusy = new Set();
  // A slow POST can still own its rid when gc has already taken the turn.
  // Key these hints by the exact journal line. A retry or restart must
  // establish its own evidence, and an old read cannot release a new POST.
  const admitted = new WeakMap();
  const admissionDue = new WeakMap();
  const nextAt = new Map();
  const attempts = new Map();
  const httpRefused = new Set();
  const inFlightPost = new Set();
  const readCounts = new Map();
  const pendingMembers = new Map(); // rid -> the sessions gc named only when it read a pending receipt back
  // The pending answers (accepted lines) of which gc has said the fan-out is
  // over: the message is in the session, only its turn was not seen. Any other
  // pending can still end as held or failed, so the next message waits for it.
  const landed = new WeakSet();
  const undecided = (e) => entryState(e) === 'accepted:pending' && !landed.has(e.accepted);
  const waited = new Set(); // rids posted before that now stand behind an earlier message
  const stats = { polls: 0, lastPollAt: null, lastPollError: '', acks: 0, lastWatermarkReadAt: null, lastCompactAt: null };

  let started = false;
  let authFailed = false;
  let polling = false;
  let pollFailures = 0;
  let nextPollAt = 0;
  let acking = false;
  let ackAttempt = 0;
  let ackNextAt = 0;
  let watermarkWanted = true;
  let watermarkFailures = 0;
  let watermarkNextTryAt = 0;
  let watermarkChain = Promise.resolve();
  let watermarkRunning = false;
  let nextCompactAt = 0;
  let looking = false;
  let nextLookAt = 0;
  let stopped = false;
  let keeperBusy = false;
  // Polls are single-flight; an acknowledged rid is dropped by compaction
  // only once a poll that BEGAN after its ack has completed, since a page the
  // gateway computed before deleting the delivery may still bring it back.
  let pollSeq = 0;
  let lastCompletedPollSeq = 0;
  const ackedAtPoll = new Map();
  const malformedSeen = new Set();

  const entries = () => journal.entries;
  // Delivered (its ack owed or confirmed), dead, or compacted away since. A
  // look at the log or the mayor's answer can settle an entry while another
  // step waits on gc, so each step asks again before it writes or posts.
  const settled = (rid) => {
    const e = entries().get(rid);
    return !e || ackOwed(e) || entryState(e) === 'acknowledged';
  };
  const sessionsOf = (e) => (e.members.length ? e.members : pendingMembers.get(e.rid) ?? []);

  // --- startup ---------------------------------------------------------------

  function startup() {
    // A kill between the dead-letter file line and the dead journal line:
    // the file holds the rid, the fold does not show it dead. Repeat the
    // transition from the file line, with no second file line.
    for (const line of deadLetters.entries()) {
      const e = entries().get(line.rid);
      if (e && !e.dead && !e.acknowledged) {
        journal.append({ t: 'dead', rid: line.rid, reason: line.reason, replayed: true });
        log(`${ref(line.rid)}: dead-letter line found without its journal line; dead transition repeated (${line.reason})`);
      }
    }
    for (const e of entries().values()) {
      // Only previously enrolled sidecar entries can change here. Replaying
      // the journal never enrolls old traffic when the feature is enabled.
      if (e.accepted?.via === 'operator' && e.accepted.verdict === 'delivered') notices?.forget(e.rid);
      else if (e.held?.never_silent_kind === 'delivered') {
        notices?.result(e.rid, 'delivered', e.held.members ?? [], e.held.at);
      }
      else if (e.accepted?.verdict === 'delivered' || e.accepted?.never_silent_kind === 'delivered') {
        notices?.result(e.rid, 'delivered', e.accepted.members ?? [], e.accepted.at);
      }
      if (e.dead) notices?.stop(e.rid, definiteStop(e, e.dead.reason), e.dead.at);
      else if (e.held && e.held.never_silent_kind !== 'delivered' && e.accepted?.never_silent_kind !== 'delivered') notices?.stop(e.rid, false, e.held.at);
      if (ackOwed(e) && e.deliveryId !== undefined) ackOwedIds.set(e.deliveryId, e.rid);
      // Every pending entry is read back at once; the schedule is the fold's.
      if (entryState(e) === 'accepted:pending') nextAt.set(e.rid, 0);
      // A kill between a join's received line and its bind loses nothing.
      if (e.kind === 'joined' && e.received?.envelope) bindJoined(e.rid);
    }
    watermarkWanted = true;
    compact('start');
    started = true; // only once all of the above held: a throw is retried next tick
    void driveAcks(true);
  }

  // The invite's keeper fields (consent, hours, zone) move onto the owner
  // that joined with its code, keyed by the received line's conversation
  // (the keeper's rows are the gateway's GET /v1/window conversation_ids).
  // Called at the join's first sight, at every
  // later sight, at startup for every joined entry in the journal, and at
  // every poll for each bind still owed: keeper.bindInvite is idempotent.
  // A failed keeper write is never swallowed (the codex gate r1's MINOR on
  // PR 74): the rid is a bind OWED, and driveAcks holds its ack until the
  // bind is saved, so the gateway keeps the delivery and the journal keeps
  // its envelope (compaction drops only an acknowledged rid) for the retry,
  // across a restart too.
  const emptyCodeSeen = new Set();
  const bindOwed = new Set();
  function bindJoined(rid) {
    const e = entries().get(rid);
    const delivery = e?.received?.envelope;
    if (e?.kind !== 'joined' || !delivery || !keeper?.bindInvite) return;
    const who = `${ref(rid)} (…${lastFour(e.conversationId)})`;
    const code = String(delivery.message?.text?.body ?? delivery.message?.code ?? '').trim();
    if (!code) {
      if (!emptyCodeSeen.has(rid)) log(`${who}: joined with no invite code; the keeper stays OFF for that conversation until gc whatsapp consent --on`);
      emptyCodeSeen.add(rid);
      return;
    }
    try {
      keeper.bindInvite(code, e.conversationId);
    } catch (err) {
      if (!bindOwed.has(rid)) log(`${who}: the invite's keeper fields were not bound (${err?.message ?? err}); the join stays unacknowledged until the bind is saved (retried at every poll)`);
      bindOwed.add(rid);
      return;
    }
    if (bindOwed.delete(rid)) {
      log(`${who}: the invite's keeper fields are bound; the join's ack goes now`);
      void driveAcks(true);
    }
  }

  function retryOwedBinds() {
    for (const rid of [...bindOwed]) {
      if (entries().get(rid)?.received?.envelope) bindJoined(rid);
      else bindOwed.delete(rid); // no entry left to bind from
    }
  }

  // --- the gateway poll ------------------------------------------------------

  let pollWanted = false;
  // A connect or a wake asked for a read that has not yet succeeded: its retry,
  // though timed, is still the announced read.
  let readAsked = false;
  let nextBindRetryAt = 0;
  const link = createLink({
    ...heldConnection,
    enabled: heldConnection?.enabled ?? false,
    clock,
    onRead: () => { pollWanted = true; },
    onDown: () => { nextPollAt = Math.min(nextPollAt, clock()); },
  });
  const heldPollMs = heldConnection?.pollMs ?? 300000;

  async function poll() {
    polling = true;
    // A read that a connect or a wake asked for was announced; a timed read was not.
    readAsked ||= pollWanted;
    pollWanted = false;
    const seq = ++pollSeq;
    try {
      const deliveries = await readWholeInbox(gateway);
      pollFailures = 0;
      lastCompletedPollSeq = seq;
      stats.polls += 1;
      stats.lastPollAt = clock();
      stats.lastPollError = '';
      let gotDelivery = false;
      for (const delivery of deliveries) {
        if (await takeDelivery(delivery)) gotDelivery = true;
      }
      if (gotDelivery) {
        // Rule 1: the all-watermark read runs after every poll that returned a delivery.
        watermarkWanted = true;
        keeper?.noteDelivery?.();
      }
      // A timed read on an up link found a new delivery, and no wake or connect
      // came while it ran: the gateway cannot wake this box. Read at pollMs until
      // the next wake or reconnect (link.held turns true again).
      if (gotDelivery && !readAsked && !pollWanted) link.unannounced();
      readAsked = false;
      nextPollAt = clock() + (link.held ? heldPollMs : pollMs);
    } catch (err) {
      stats.lastPollError = err.message;
      if (err.auth) {
        authFailed = true;
        link.stop('unauthorized');
        log('gateway answered 401: the credential is unknown or revoked; polling stopped (gc whatsapp enroll)');
        onAuthFailure(err);
        return;
      }
      const delay = isTransient(err) ? ladderDelay(pollFailures++) : pollMs;
      log(`gateway inbox poll failed (${err.message}); next poll in ${delay / 1000}s`);
      nextPollAt = clock() + delay;
    } finally {
      polling = false;
    }
    // Rule 2: an owed ack is re-driven at every poll until the gateway confirms it.
    await driveAcks(false);
  }

  async function takeDelivery(delivery) {
    const firstSeen = clock();
    const pmid = providerMessageId(delivery);
    // THE OWNER'S KEY (render.js conversationOf): PR 76's conversation_id, or
    // the contract v1's wa_id. A delivery with a number and no owner is
    // never filed under the number.
    const conversationId = conversationOf(delivery);
    if (!pmid || delivery?.id === undefined || !conversationId) {
      if (!malformedSeen.has(delivery?.id)) {
        malformedSeen.add(delivery?.id);
        log(`gateway delivery ${JSON.stringify(delivery?.id)} has no message id or no conversation id; left unacknowledged`);
      }
      return false;
    }
    if (delivery.kind === 'status' && statusOf(delivery) !== 'failed') {
      // A sent/delivered/read status updates nothing gc needs; ack it.
      ackOwedIds.set(delivery.id, null);
      return false;
    }
    const rid = ridFor(pmid);
    const existing = entries().get(rid);
    if (!existing) {
      // Classified first, then ONE received line carrying the decision.
      const verdict = classifyNew({
        receivedAtMs: toMs(delivery.received_at), // integer epoch seconds on the wire (the gateway's reading 1)
        genesisAt: journal.genesisAt,
        deadLetter: deadLetters.get(rid),
        now: clock(),
      });
      killPoint('before-received', rid);
      // Persist enrollment before the admission record: a crash after either
      // write cannot turn a new message into ineligible replay traffic.
      if (!verdict.recovery && delivery.kind === 'message' && WINDOW_TYPES.has(delivery.message?.type) && delivery.message.type !== 'reaction') {
        notices?.track({ id: rid, conversation: conversationId, created: clock() });
      }
      journal.append({
        t: 'received',
        rid,
        delivery_id: delivery.id,
        kind: delivery.kind,
        conversation_id: conversationId,
        profile_name: delivery.profile_name ?? '',
        envelope: delivery,
        received_at: delivery.received_at ?? null,
        ...verdict,
      });
      killPoint('after-received', rid);
      if (!verdict.recovery) arrival?.observe(delivery, { seen: firstSeen });
      if (verdict.recovery === 'dead') {
        // Dead-lettered by a journal that is gone (its ack never confirmed):
        // the file line is the record. Dead again, ack owed, never posted.
        log(`${ref(rid)}: already dead-lettered (${verdict.recovery_reason}) by a lost journal; ack owed, never posted`);
        bindJoined(rid);
        oweAck(rid);
        return true;
      }
      if (verdict.recovery === 'in_doubt') {
        log(`${ref(rid)}: received by the gateway before this journal began; resolved by the in-doubt rule`);
      }
      // The window moves on the owner's message of every known type, the
      // reaction included, never on a system notice or an unsupported type
      // (the gateway's reading 7, update 2); the gateway stays the authority.
      if (delivery.kind === 'joined' || (delivery.kind === 'message' && WINDOW_TYPES.has(String(delivery.message?.type ?? '')))) {
        ledger?.noteInbound?.(conversationId, inboundAtMs(delivery));
      }
      bindJoined(rid);
      return true;
    }
    bindJoined(rid); // every sight: a no-op once bound
    // The gateway re-reads everything unacknowledged: the fold decides.
    // A dead entry whose ack failed meets its dead line here, never the
    // no-entry branch (the gate r7's second rule).
    if (ackOwed(existing) && existing.deliveryId !== undefined) ackOwedIds.set(existing.deliveryId, rid);
    if (existing.deliveryId !== undefined && existing.deliveryId !== delivery.id && entryState(existing) === 'acknowledged') {
      ackOwedIds.set(delivery.id, null);
    }
    // A held delivery the gateway returns again is not a new delivery.
    return false;
  }

  // --- acks ------------------------------------------------------------------

  function confirmAcked(batch) {
    for (const [id, rid] of batch) {
      if (rid) {
        const e = entries().get(rid);
        if (e && !e.acknowledged) {
          // The acknowledged line first: if it cannot be written, the ack
          // stays owed and is sent again (the gateway's ack is idempotent).
          journal.append({ t: 'acknowledged', rid });
          ackedAtPoll.set(rid, pollSeq);
          stats.acks += 1;
          nextAt.delete(rid);
          attempts.delete(rid);
        }
      }
      if (ackOwedIds.get(id) === rid) ackOwedIds.delete(id);
    }
  }

  // Acks go in batches of at most ACK_BATCH ids; a batch the gateway refuses
  // with a 4xx (a parameter cap, a bad id) is split to single ids so one bad
  // id never wedges every ack.
  async function driveAcks(force) {
    if (acking || ackOwedIds.size === 0 || authFailed) return;
    if (!force && clock() < ackNextAt) return;
    // A join whose keeper bind is owed is not retired yet (bindJoined).
    const owed = [...ackOwedIds.entries()].filter(([, rid]) => !rid || !bindOwed.has(rid));
    if (!owed.length) return;
    acking = true;
    const batches = [];
    for (let i = 0; i < owed.length; i += ACK_BATCH) batches.push(owed.slice(i, i + ACK_BATCH));
    let failed = 0;
    let lastError = '';
    try {
      killPoint('before-ack', owed.find(([, rid]) => rid)?.[1] ?? '');
      for (const batch of batches) {
        try {
          await gateway.ack(batch.map(([id]) => id));
          confirmAcked(batch);
        } catch (err) {
          if (err.auth) {
            authFailed = true;
            onAuthFailure(err);
            throw err;
          }
          const refused = Number.isInteger(err.status) && err.status >= 400 && err.status < 500 && !isRetryableAnswer(err);
          if (refused && batch.length > 1) {
            for (const one of batch) {
              try {
                await gateway.ack([one[0]]);
                confirmAcked([one]);
              } catch (inner) {
                failed += 1;
                lastError = inner.message;
              }
            }
          } else {
            failed += batch.length;
            lastError = err.message;
          }
        }
      }
    } catch (err) {
      failed = ackOwedIds.size;
      lastError = err.message;
    } finally {
      acking = false;
    }
    if (failed) {
      const delay = ladderDelay(ackAttempt++);
      ackNextAt = clock() + delay;
      log(`gateway ack of ${failed} id(s) failed (${lastError}); the dead or delivered lines stay owed, retry in ${delay / 1000}s`);
    } else {
      ackAttempt = 0;
      ackNextAt = 0;
    }
  }

  function oweAck(rid) {
    const e = entries().get(rid);
    if (e?.deliveryId !== undefined) ackOwedIds.set(e.deliveryId, rid);
    void driveAcks(true);
  }

  // --- the all-watermark read (THE GATE r7's FIRST RULE) ------------------------
  //
  // Reads the store at EVERY retained watermark, never the entry's
  // conversation alone: a gc-only restore can take conversation A's newer
  // records while B's older watermark stays intact. BEHIND anywhere writes
  // that conversation's restore_gap line, and while any gap stands every
  // in-doubt entry of every conversation takes the marked path.

  async function readWatermarksOnce(reason) {
    watermarkRunning = true;
    try {
      for (const [conversationId, wm] of [...journal.watermarks]) {
        if (!Number.isSafeInteger(wm.sequence) || wm.sequence <= 0) continue;
        const page = await gc.transcript({ scopeId: city, conversationId, after: wm.sequence - 1, limit: 1, order: 'asc' });
        const record = Array.isArray(page?.items) ? page.items[0] : undefined;
        const intact = record !== undefined
          && recordField(record, 'Sequence') === wm.sequence
          && recordField(record, 'ProviderMessageID') === wm.provider_message_id;
        if (intact || journal.gaps.has(conversationId)) continue;
        // DETECTED: the store's record at this watermark's sequence is not
        // the watermark's message. The gap line is written NOW, before any
        // further await (the codex gate r1's first finding on PR 74), so an
        // acceptance that raises the watermark meanwhile, a failed head read
        // or a crash cannot un-make the detection: the record this read
        // found missing stays missing whatever the watermark does next, and
        // the gap stands until the operator's clear-gap, which runs on
        // watermarkChain with every read, never inside one.
        const gap = journal.append({
          t: 'restore_gap',
          conversation_id: conversationId,
          watermark_sequence: wm.sequence,
          watermark_accepted_at: wm.accepted_at ?? null,
          head_sequence: null, // unknown until the head read below
          head_created_at: null,
          found_at: clock(),
          found_by: reason,
        });
        // The store's head is the operator's context only (status, the
        // doctor row, clear-gap's print): read after, recorded on the same
        // gap; a failed read leaves it unknown.
        let headNote;
        try {
          const headPage = await gc.transcript({ scopeId: city, conversationId, limit: 1, order: 'desc' });
          const head = Array.isArray(headPage?.items) ? headPage.items[0] : undefined;
          const headSequence = head ? recordField(head, 'Sequence') ?? 0 : 0;
          journal.append({ ...gap, head_sequence: headSequence, head_created_at: head ? recordField(head, 'CreatedAt') ?? null : null });
          headNote = `head ${headSequence}`;
        } catch (err) {
          headNote = `head unknown: ${err.message}`;
        }
        log(`restore gap: conversation ...${lastFour(conversationId)} watermark ${wm.sequence} not in the gc store (${headNote}); in-doubt entries everywhere take the marked path until gc whatsapp inbound clear-gap`);
      }
      stats.lastWatermarkReadAt = clock();
      watermarkFailures = 0;
      log(`watermark read (${reason}): ${journal.watermarks.size} watermark(s), ${journal.gaps.size} gap(s) standing`);
    } finally {
      watermarkRunning = false;
    }
  }

  // Serialized, and a caller always gets a read that STARTED after its call:
  // the precondition of a plain post is a read taken after the probe.
  function readAllWatermarks(reason) {
    const run = watermarkChain.catch(() => {}).then(() => readWatermarksOnce(reason));
    watermarkChain = run.catch(() => {});
    return run;
  }

  async function scheduledWatermarkRead() {
    watermarkWanted = false;
    try {
      await readAllWatermarks('schedule');
    } catch (err) {
      watermarkWanted = true;
      watermarkNextTryAt = clock() + ladderDelay(watermarkFailures++);
      log(`watermark read failed (${err.message}); retrying on the ladder`);
    }
  }

  // --- the post --------------------------------------------------------------

  function boundaryFor(conversationId) {
    let boundary = journal.watermarks.get(conversationId)?.sequence ?? 0;
    for (const e of entries().values()) {
      if (e.conversationId === conversationId && Number.isSafeInteger(e.accepted?.sequence) && e.accepted.sequence > boundary) {
        boundary = e.accepted.sequence;
      }
    }
    return boundary;
  }

  async function postEntry(rid, { marked, reposts }) {
    const e = entries().get(rid);
    const message = await renderMessage(e.received.envelope, { city, conversationId: e.conversationId, marked, media });
    if (settled(rid)) return;
    killPoint('before-posted', rid);
    const posted = journal.append({
      t: 'posted',
      rid,
      at: clock(),
      reposts,
      boundary: boundaryFor(e.conversationId),
      marked: Boolean(marked),
      waited: waited.delete(rid) || undefined,
    });
    killPoint('after-posted', rid);
    inFlightPost.add(rid);
    httpRefused.delete(rid);
    let answer;
    try {
      answer = await gc.postInbound(message);
    } catch (err) {
      const unreachable = err.notSent || err.status >= 500 || (err.status === 404 && err.json?.code === 'city-not-found');
      notices?.result(rid, unreachable ? 'unreachable' : 'unknown');
      if (err.notSent || isRetryableAnswer(err)) {
        // The connection was refused (the request never left), or gc answered
        // 5xx/404/408/429 before any fan-out: a repeat is clean.
        httpRefused.add(rid);
        const attempt = attempts.get(rid) ?? 0;
        attempts.set(rid, attempt + 1);
        nextAt.set(rid, clock() + ladderDelay(attempt));
        log(`${ref(rid)}: gc ${err.notSent ? 'unreachable (not sent)' : `answered ${err.status}`}; retry ${attempt + 1} in ${ladderDelay(attempt) / 1000}s`);
        return;
      }
      if (err.noAnswer || err.malformed) {
        // No HTTP answer: gc may have taken it. Never re-posted on the ladder;
        // the in-doubt rule resolves it after the grace.
        log(`${ref(rid)}: gc post got no answer (${err.message}); in doubt after the grace`);
        nextAt.set(rid, posted.at + graceMs);
        return;
      }
      if (err.status >= 400 && err.status < 500) {
        await deadLetter(rid, 'rejected', { detail: `gc answered ${err.status}: ${String(err.body ?? '').slice(0, 300)}` });
        return;
      }
      nextAt.set(rid, posted.at + graceMs);
      return;
    } finally {
      inFlightPost.delete(rid);
    }
    attempts.delete(rid);
    await onAnswer(rid, answer, 'post');
  }

  async function onAnswer(rid, answer, via) {
    if (settled(rid)) return;
    const e = entries().get(rid);
    const delivery = answer?.delivery;
    const { verdict, terminal, held } = verdictOf(delivery);
    // A repeat that gc has only taken in (pending) is no news for the alarm:
    // its failure clock runs on until the receipt concludes.
    const repeating = verdict === 'pending' && !terminal && typedNothing(e.accepted);
    if (!repeating) observeDelivery(rid, delivery, terminal);
    const transcriptEntry = answer?.TranscriptEntry;
    const sequence = recordField(transcriptEntry, 'Sequence');
    if (verdict === 'unsupported') {
      // A 2xx without a usable receipt is no verdict: never an ack on it. The
      // entry stays posted and the in-doubt rule decides after the grace.
      log(`${ref(rid)}: gc answered without a usable receipt; in doubt after the grace`);
      nextAt.set(rid, (e.lastPosted?.at ?? clock()) + graceMs);
      return;
    }
    const landedNowhere = held || (verdict === 'failed' && definiteFailure(delivery));
    const firstAcceptance = !landedNowhere && !e.everTaken;
    const watermarkBefore = journal.watermarks.get(e.conversationId)?.sequence;
    const accepted = journal.append({
      t: 'accepted',
      rid,
      receipt_id: typeof delivery?.receipt_id === 'string' ? delivery.receipt_id : '',
      verdict,
      held,
      terminal: terminal || undefined,
      sequence: Number.isSafeInteger(sequence) ? sequence : undefined,
      provider_message_id: recordField(transcriptEntry, 'ProviderMessageID') ?? pmidOfRid(rid),
      members: answer.sessions ?? membersOf(delivery),
      never_silent_definite_failure: definiteFailure(delivery),
      never_silent_kind: neverSilentDeliveryKind(delivery, terminal),
      via,
      at: clock(),
    });
    if (wholeCopy(delivery)) landed.add(accepted);
    killPoint('after-accepted', rid);
    // The accepted line raised the watermark in the fold; the explicit
    // watermark line is what survives the compaction of that rid.
    const wm = journal.watermarks.get(e.conversationId);
    if (wm && wm.sequence !== watermarkBefore) {
      journal.append({ t: 'watermark', conversation_id: e.conversationId, ...wm });
    }
    // On gc's first acceptance the owner sees the read receipt (the blue
    // ticks and the typing indicator), and not on an answer that says nothing
    // was typed. Best effort: it changes no state.
    if (firstAcceptance && e.kind === 'message') {
      gateway.read(pmidOfRid(rid)).catch((err) => log(`${ref(rid)}: read receipt failed (${err.message})`));
    }
    await afterVerdict(rid, verdict, terminal, delivery);
  }

  function definiteFailure(delivery) {
    const { verdict } = verdictOf(delivery);
    return (verdict === 'failed' || verdict === 'no_route') && !(delivery?.delivered_bytes > 0) && (delivery?.members ?? []).every((m) => !m.delivered_bytes && m.status !== 'partial');
  }

  function neverSilentDeliveryKind(delivery, concluded) {
    const members = Array.isArray(delivery?.members) ? delivery.members : [];
    const { verdict, held } = verdictOf(delivery);
    const wholePaste = concluded && verdict === 'pending' && members.length > 0 && members.every((m) => Number.isSafeInteger(m.expected_bytes) && m.expected_bytes > 0 && m.delivered_bytes >= m.expected_bytes);
    return verdict === 'delivered' || wholePaste ? 'delivered' : definiteFailure(delivery) && !held ? 'failed' : 'pending';
  }

  function observeDelivery(rid, delivery, concluded) {
    notices?.result(rid, neverSilentDeliveryKind(delivery, concluded), membersOf(delivery));
  }

  async function afterVerdict(rid, verdict, terminal, delivery) {
    const e = entries().get(rid);
    if (terminal) {
      const noticeKind = neverSilentDeliveryKind(delivery, true);
      journal.append({ t: 'held_terminal', rid, receipt_id: delivery?.receipt_id ?? e.accepted?.receipt_id ?? '', members: membersOf(delivery), never_silent_kind: noticeKind });
      nextAt.delete(rid);
      if (noticeKind !== 'delivered') notices?.stop(rid, false);
      log(`${ref(rid)}: TERMINAL HOLD (gc: stop polling, do not redeliver); waiting for gc whatsapp inbound resolve`);
      return;
    }
    switch (verdict) {
      case 'delivered':
        oweAck(rid);
        return;
      case 'pending':
        nextAt.set(rid, clock() + READBACK_FAST_MS);
        return;
      case 'failed':
      case 'partial': {
        // advance() decides, and knows the rung.
        nextAt.set(rid, 0);
        return;
      }
      case 'no_route':
        nextAt.set(rid, 0);
        return;
      default:
        return;
    }
  }

  // --- the chain step --------------------------------------------------------

  async function advance(rid) {
    const e = entries().get(rid);
    const state = entryState(e);
    const now = clock();
    switch (state) {
      case 'received':
        return postEntry(rid, { marked: false, reposts: 0 });
      case 'posted': {
        if (inFlightPost.has(rid)) return undefined;
        if (httpRefused.has(rid)) return postEntry(rid, { marked: e.lastPosted?.marked, reposts: e.lastPosted?.reposts ?? 0 });
        const due = (e.lastPosted?.at ?? 0) + graceMs;
        if (now < due) { nextAt.set(rid, due); return undefined; }
        return resolveInDoubt(rid);
      }
      case 'redeliver':
        return postEntry(rid, { marked: true, reposts: e.lastPosted?.reposts ?? 0 });
      case 'accepted:failed':
      case 'accepted:partial': {
        // Held, or failed whole: the same copy may go again, with its mark or
        // without one, for 24 hours from gc's first answer: a gc that was away
        // used none of them. After a time without tries there is one more,
        // whatever the clock says; behind an earlier message, the 24 hours
        // begin anew with it.
        // REPOST_BOUND is for a copy that landed in part.
        if (typedNothing(e.accepted)) {
          const triedUntil = now - e.accepted.at < TRIES_STOPPED_MS ? now : e.accepted.at;
          if (triedUntil - e.firstAccepted.at >= PENDING_DEADLINE_MS) {
            return deadLetter(rid, 'held_deadline', { detail: `gc still could not type ${e.redelivered ? 'the marked copy' : 'the message'} into the session 24 hours after gc's first answer (its last: ${e.accepted.held ? 'held' : 'failed'})` });
          }
          const again = (e.accepted.at ?? 0) + ladderDelay(e.posts - 1);
          if (now < again) { nextAt.set(rid, again); return undefined; }
          return postEntry(rid, { marked: e.redelivered, reposts: e.lastPosted?.reposts ?? 0 });
        }
        if (e.markedPosted) return deadLetter(rid, 'in_doubt', { detail: 'gc could not deliver the marked copy' });
        const reposts = e.lastPosted?.reposts ?? 0;
        if (reposts >= REPOST_BOUND) return deadLetter(rid, 'repost_bound', { detail: `gc answered ${e.accepted.verdict} after ${reposts} reposts` });
        const due = (e.accepted?.at ?? 0) + ladderDelay(reposts);
        if (now < due) { nextAt.set(rid, due); return undefined; }
        return postEntry(rid, { marked: e.redelivered, reposts: reposts + 1 });
      }
      case 'accepted:no_route':
        return noRoute(rid);
      default:
        return undefined;
    }
  }

  // --- THE IN-DOUBT RULE -------------------------------------------------------

  // The message key survives a lost POST response. A pending claim is
  // already queued: recover its id and follow the normal receipt schedule.
  // A transport failure or malformed response never licenses a second send.
  async function messageEvidence(e, timeoutMs) {
    // A failed attempt may name an older session. Prefer the current
    // receipt and keep those members only as fallback probe targets.
    let answer;
    try {
      answer = await gc.messageReceipt(e.conversationId, pmidOfRid(e.rid), timeoutMs);
    } catch (err) {
      if (err.status === 404 || err.status === 405) return { sessions: e.members };
      throw err;
    }
    const state = key(answer?.state);
    if (state === 'unknown') return { sessions: e.members };
    const id = answer?.receipt_id;
    if (!['pending', 'concluded'].includes(state) || typeof id !== 'string' || !id
      || (answer.delivery?.receipt_id && answer.delivery.receipt_id !== id)) {
      throw new Error('gc returned an invalid message receipt');
    }
    const ids = Array.isArray(answer.session_ids) ? answer.session_ids.filter((s) => typeof s === 'string' && s) : [];
    const delivery = state === 'pending' ? { status: 'pending' } : { ...answer.delivery };
    delivery.receipt_id = id;
    const members = membersOf(delivery);
    const named = members.length ? members : ids;
    const sessions = named.length ? named : e.members;
    if (!['delivered', 'pending'].includes(verdictOf(delivery).verdict) && ofEarlierTry(e, id, answer.begun_at)) {
      // What an earlier try put nowhere says nothing of this one, which may
      // have gone to another session since.
      return { sessions: [...new Set([...sessions, ...await targetSessions([], timeoutMs)])] };
    }
    return { delivery, sessions, running: state === 'pending' };
  }

  // Whether the receipt gc names for the message was there before the post that
  // got no answer. By its time, which gc takes when it admits a try: gc keeps
  // one receipt id for all tries of a message. By the id where it gives none.
  function ofEarlierTry(e, receiptId, begunAt) {
    const begun = Date.parse(begunAt);
    return begun > 0 ? begun < e.lastPosted.at : receiptId === e.accepted?.receipt_id;
  }

  async function resolveInDoubt(rid) {
    const e = entries().get(rid);
    const proof = entryState(e) === 'posted' && admitted.get(e.lastPosted);
    if (proof?.found) return markDelivered(rid, 'probe');
    const evidence = proof || await messageEvidence(e);
    if (verdictOf(evidence.delivery).verdict !== 'unsupported') {
      return onAnswer(rid, evidence, 'message-receipt');
    }
    if (e.redelivered && e.markedPosted) {
      // In doubt again after its one marked copy: never posted a third time.
      return deadLetter(rid, 'in_doubt', { detail: 'in doubt again after the marked copy' });
    }
    // Step 1, before the lookup, the probe and any post: EVERY watermark.
    await readAllWatermarks('in-doubt');
    const present = await lookup(e);
    if (await probe(rid, evidence.sessions)) return markDelivered(rid, 'probe');
    // An entry first posted before the operator's last clear-gap went into a
    // store that has since been rebased: its absence proves nothing either.
    const postedBeforeClear = (journal.lastGapClearedAt ?? -Infinity) > (e.firstPosted?.at ?? Infinity);
    if (present || e.everAccepted || journal.gaps.size > 0 || postedBeforeClear) {
      // PRESENT, or the journal's own acceptance outranks the store's silence
      // (the restore rule), or a gap stands anywhere (or stood when it was
      // posted): the probe, then the marked copy; never a plain post.
      return redeliver(rid);
    }
    // The precondition of ANY plain post: a fresh read of every watermark
    // taken after the probe and immediately before the post.
    await readAllWatermarks('before-plain-post');
    if (journal.gaps.size > 0) return redeliver(rid);
    log(`${ref(rid)}: absent from the gc store with every watermark intact and the probe NOT FOUND; one plain post`);
    return postEntry(rid, { marked: false, reposts: e.lastPosted?.reposts ?? 0 });
  }

  async function lookup(e) {
    const pmid = pmidOfRid(e.rid);
    const boundary = e.firstPosted?.boundary ?? 0;
    if (await scanTranscript(e.conversationId, boundary, pmid)) return true;
    // The pass from zero decides: a store rebuilt or restored restarts the
    // conversation at next_sequence 1, below any boundary.
    if (boundary > 0 && await scanTranscript(e.conversationId, 0, pmid)) return true;
    return false;
  }

  async function scanTranscript(conversationId, after, pmid) {
    let cursor = after;
    for (let page = 0; page < 10000; page++) {
      const answer = await gc.transcript({ scopeId: city, conversationId, after: cursor, limit: 500, order: 'asc' });
      const items = Array.isArray(answer?.items) ? answer.items : [];
      for (const record of items) {
        const kind = recordField(record, 'Kind');
        if (recordField(record, 'ProviderMessageID') === pmid && (kind === undefined || kind === 'inbound')) return true;
      }
      if (items.length < 500) return false;
      const last = recordField(items[items.length - 1], 'Sequence');
      if (!Number.isSafeInteger(last) || last <= cursor) return false;
      cursor = last;
    }
    return false;
  }

  // A receipt names the actual targets. Older gc can resolve the configured
  // default route directly.
  async function targetSessions(sessions, timeoutMs) {
    if (sessions?.length) return sessions;
    let session;
    try {
      session = await gc.session(routeAgent, timeoutMs);
    } catch (err) {
      // In recovery a missing or ambiguous session is an empty target
      // list. A missing city still means gc is unavailable.
      if (!timeoutMs && (err.status === 409 || (err.status === 404 && err.json?.code !== 'city-not-found'))) return [];
      // The transcript endpoint accepts the same alias, without session
      // enrichment. Only the short, positive-only admission check may use
      // this shortcut.
      if (!timeoutMs || !isTransient(err)) throw err;
      log(`gc route lookup failed (${err.message}); checking the configured alias`);
      return [routeAgent];
    }
    if (typeof session?.id !== 'string' || !session.id) throw new Error('gc route returned no session id');
    return [session.id];
  }

  // The paste probe under THE EVIDENCE RULE. A 404 or 409 is an answer (not
  // found); a 5xx or no answer throws so the caller retries on the ladder.
  // gc answers with the log of the session's current run alone. A handoff
  // starts a new one, and gc keeps no name for the log before it, so no call
  // can ask for that: what only the old log shows is NOT FOUND here. That is
  // why a pending entry is looked at while it waits (lookAtLogs).
  async function probe(rid, targets, timeoutMs) {
    const e = entries().get(rid);
    const pmid = pmidOfRid(rid);
    const sessions = await targetSessions(targets, timeoutMs);
    if (!sessions.length) {
      journal.append({ t: 'probe', rid, session_id: '', shape: 'none', found: false });
      return false;
    }
    for (const sessionId of sessions) {
      let answer;
      try {
        answer = await gc.sessionTranscript(sessionId, timeoutMs);
      } catch (err) {
        if (err.status === 404 || err.status === 409) {
          journal.append({ t: 'probe', rid, session_id: sessionId, shape: 'none', found: false });
          continue;
        }
        throw err;
      }
      const shape = probeShape(answer);
      const found = pasteFound(answer, e.conversationId, pmid);
      journal.append({ t: 'probe', rid, session_id: sessionId, shape, found });
      if (shape === 'pane') log(`${ref(rid)}: session ${sessionId} answered a terminal snapshot (format text): no evidence`);
      if (found) return true;
    }
    return false;
  }

  // While gc says pending its receipt cannot tell a turn the mayor took from
  // a paste nobody saw, and gc forgets the receipt an hour after the fan-out.
  // Positive only: a turn that is not there, a terminal snapshot and a failed
  // read change nothing and write nothing.
  async function lookAtLogs(waiting) {
    const bySession = new Map();
    const failed = (what, err, count) => log(`look at the log of ${what} failed (${err.message}); ${count} pending message(s) wait for the next one`);
    const unnamed = waiting.filter((e) => !sessionsOf(e).length);
    let routed = []; // one route lookup for all entries whose sessions gc never named
    if (unnamed.length) {
      try { routed = await targetSessions([], LOG_LOOK_MS); } catch (err) { failed('the routed session', err, unnamed.length); }
    }
    for (const e of waiting) {
      for (const id of unnamed.includes(e) ? routed : sessionsOf(e)) bySession.set(id, [...(bySession.get(id) ?? []), e]);
    }
    for (const [sessionId, list] of bySession) {
      let answer;
      try {
        answer = await gc.sessionTranscript(sessionId, LOG_LOOK_MS);
      } catch (err) {
        failed(`session ${sessionId}`, err, list.length);
        continue;
      }
      for (const e of list) {
        if (entryState(e) !== 'accepted:pending' || !pasteFound(answer, e.conversationId, pmidOfRid(e.rid))) continue;
        journal.append({ t: 'probe', rid: e.rid, session_id: sessionId, shape: 'log', found: true });
        await markDelivered(e.rid, 'log');
      }
    }
  }

  // The mayor's delivered answer names the message it answers (a quoted
  // reply, a reaction): the proof that it was read which a handoff cannot
  // take away, and the only one for a message taken in the middle of a turn,
  // which gc's transcript answer leaves out. It counts from a session the
  // message was sent to, or from the routed agent's current one. A terminal
  // hold stays the operator's.
  async function answered({ conversationId, messageId, sessionId, by }) {
    const e = entries().get(ridFor(messageId));
    if (!e || e.conversationId !== conversationId || !e.posts) return;
    try {
      const theirs = sessionsOf(e).includes(sessionId) || (await targetSessions()).includes(sessionId);
      if (settled(e.rid) || entryState(e) === 'held') return;
      if (!theirs) {
        log(`${ref(e.rid)}: a ${by} from session ${sessionId || '(unnamed)'}, neither one it was sent to nor the mayor's; not settled by it`);
        return;
      }
      await markDelivered(e.rid, by);
    } catch (err) {
      log(`${ref(e.rid)}: answered, and not settled by it (${err.message})`);
    }
  }

  async function markDelivered(rid, via) {
    if (settled(rid)) return;
    journal.append({ t: 'accepted', rid, receipt_id: '', verdict: 'delivered', via, at: clock() });
    notices?.result(rid, 'delivered');
    log(`${ref(rid)}: delivered (${via})`);
    oweAck(rid);
  }

  async function redeliver(rid) {
    if (settled(rid)) return undefined;
    const e = entries().get(rid);
    journal.append({ t: 'redelivered', rid });
    killPoint('after-redelivered', rid);
    return postEntry(rid, { marked: true, reposts: e.lastPosted?.reposts ?? 0 });
  }

  async function noRoute(rid) {
    // ONE PATH (design line 114): the suppression answer and the empty
    // membership answer are the same bytes. So after any earlier post one more
    // probe, else the dead letter.
    const e = entries().get(rid);
    if (e.posts > 1) {
      const evidence = await messageEvidence(e);
      if (await probe(rid, evidence.sessions)) return markDelivered(rid, 'probe');
    }
    if (e.redelivered) return deadLetter(rid, 'redelivery_no_route', { detail: NO_ROUTE_ON_MARKED_NOTE });
    return deadLetter(rid, 'no_route', { detail: 'gc answered no_route: nobody is routed to this conversation (the default route to the mayor is missing?)' });
  }

  // --- the dead letter: AN ACKNOWLEDGEMENT OWED (THE GATE r7's SECOND RULE) ------

  const definiteStop = (e, reason) => lastWord(e, reason).reached === 'no';

  // The reason alone does not tell a lost message from one that arrived. What
  // gc said last does, with whether any copy before may have landed.
  function lastWord(e, reason) {
    const line = e.last === 'accepted' ? e.accepted : null;
    const step = reason === 'rejected' ? reason : line?.held ? 'held' : line?.verdict ?? 'no_answer';
    const nothing = reason === 'rejected' || line?.never_silent_definite_failure;
    return { last_step: step, reached: nothing && !e.mayHaveLanded ? 'no' : 'perhaps' };
  }

  async function deadLetter(rid, reason, { detail = '' } = {}) {
    if (settled(rid)) return;
    const e = entries().get(rid);
    const reads = readCounts.get(rid);
    deadLetters.write(e.conversationId, {
      rid,
      reason,
      ...lastWord(e, reason),
      detail,
      conversation_id: e.conversationId,
      delivery_id: e.deliveryId,
      envelope: e.received?.envelope,
      receipt_id: e.accepted?.receipt_id ?? '',
      read_count: reads?.count ?? 0,
      last_read_at: reads?.last ?? null,
      at: clock(),
    });
    killPoint('between-deadletter-and-dead', rid);
    journal.append({ t: 'dead', rid, reason });
    notices?.stop(rid, definiteStop(e, reason));
    nextAt.delete(rid);
    log(`${ref(rid)}: dead-lettered (${reason}); ack owed until the gateway confirms it`);
    oweAck(rid);
  }

  // --- the read-back ---------------------------------------------------------

  // The receipt is read FIRST, every time: a conclusion that lands just
  // before the deadline is acted on; only a receipt that still reads
  // pending at the deadline is dead-lettered.
  async function readBack(rid) {
    const e = entries().get(rid);
    const pastDeadline = () => clock() - (e.since?.at ?? clock()) >= PENDING_DEADLINE_MS;
    const expire = () => deadLetter(rid, 'pending_deadline', { detail: 'gc receipt still pending 24 hours after the first post' });
    const receiptId = e.accepted?.receipt_id;
    if (!receiptId) return resolveInDoubt(rid);
    const answer = await gc.receipt(receiptId);
    if (settled(rid)) return undefined;
    const reads = readCounts.get(rid) ?? { count: 0, last: null };
    readCounts.set(rid, { count: reads.count + 1, last: clock() });
    const state = key(answer?.state);
    const schedule = () => (pastDeadline() ? expire() : nextAt.set(rid, clock() + readbackInterval(clock() - (e.accepted?.at ?? clock()))));
    if (answer?.receipt_id !== receiptId && answer?.receipt_id !== undefined) {
      log(`${ref(rid)}: receipt answer names another id; read again later`);
      return schedule();
    }
    if (state === 'pending') return schedule();
    if (state === 'unknown') {
      log(`${ref(rid)}: receipt reads unknown; the in-doubt rule`);
      return resolveInDoubt(rid);
    }
    if (state !== 'concluded') return schedule();
    observeDelivery(rid, answer.delivery, true);
    const { verdict, terminal, held } = verdictOf(answer.delivery);
    if (terminal) return afterVerdict(rid, verdict, terminal, answer.delivery);
    if (verdict === 'pending') { // gc's hold: stays on the schedule until gc forgets it
      landed.add(e.accepted);
      pendingMembers.set(rid, membersOf(answer.delivery));
      return schedule();
    }
    if (verdict === 'unsupported') {
      // A concluded receipt without a usable delivery is no verdict.
      log(`${ref(rid)}: concluded receipt without a usable delivery; the in-doubt rule`);
      return resolveInDoubt(rid);
    }
    journal.append({ t: 'accepted', rid, receipt_id: receiptId, verdict, held, members: membersOf(answer.delivery), never_silent_definite_failure: definiteFailure(answer.delivery), never_silent_kind: neverSilentDeliveryKind(answer.delivery, true), via: 'readback', at: clock() });
    return afterVerdict(rid, verdict, false, answer.delivery);
  }

  // --- the tick --------------------------------------------------------------

  // A follower need not wait for an HTTP response, the grace or the retry
  // ladder once we can prove that its predecessor reached the session. This
  // read can race the POST. It never acks, reposts or changes its verdict.
  // Only a positive answer releases the next message: a receipt that still runs
  // is none, since it can end as held or failed. On older gc a row in
  // the conversation transcript precedes fan-out and cannot establish this.
  async function checkAdmission(e) {
    const posted = e.lastPosted;
    admissionDue.set(posted, Infinity);
    try {
      const evidence = await messageEvidence(e, ADMISSION_CHECK_MS);
      const { verdict } = verdictOf(evidence.delivery);
      if (verdict === 'delivered' || (verdict === 'pending' && !evidence.running)) {
        admitted.set(posted, evidence);
      } else if (verdict === 'unsupported' && await probe(e.rid, evidence.sessions, ADMISSION_CHECK_MS)) {
        admitted.set(posted, { found: true });
      }
      if (admitted.has(posted) && e.lastPosted === posted && entryState(e) === 'posted' && !httpRefused.has(e.rid)) {
        // A prior lookup may be on the long retry ladder. Consume the proof
        // at the grace boundary or immediately if that boundary has passed.
        nextAt.set(e.rid, posted.at + graceMs);
      }
    } catch (err) {
      log(`${ref(e.rid)}: admission check failed (${err.message})`);
    } finally {
      admissionDue.set(posted, clock() + ADMISSION_CHECK_MS);
    }
  }

  // A later message waits for this receipt. A read that failed stays on its ladder.
  function readSoon(e, now) {
    const last = Math.max(e.accepted.at, readCounts.get(e.rid)?.last ?? 0);
    if (!attempts.get(e.rid) && now - e.accepted.at < READBACK_WAITED_FOR_MS && now - last >= READBACK_WAITED_MS) nextAt.set(e.rid, now);
  }

  function runRid(rid, task) {
    ridBusy.add(rid);
    task()
      .catch((err) => {
        // A lookup, watermark, probe or read-back call that failed is retried
        // on the ladder; the entry stays where it is.
        const attempt = attempts.get(rid) ?? 0;
        attempts.set(rid, attempt + 1);
        nextAt.set(rid, clock() + ladderDelay(attempt));
        log(`${ref(rid)}: step failed (${err.message}); retry in ${ladderDelay(attempt) / 1000}s`);
      })
      .finally(() => ridBusy.delete(rid));
  }

  const standBehind = (later) => { for (const e of later) if (e.posts) waited.add(e.rid); };

  function chains() {
    const bySender = new Map();
    for (const e of entries().values()) {
      if (!e.received) continue;
      if (!bySender.has(e.conversationId)) bySender.set(e.conversationId, []);
      bySender.get(e.conversationId).push(e);
    }
    for (const list of bySender.values()) list.sort((a, b) => Number(a.deliveryId) - Number(b.deliveryId));
    return bySender;
  }

  function compact(reason) {
    try {
      // An acknowledged rid goes only once a poll that began after its ack
      // has completed (a page computed before the gateway's delete would
      // otherwise bring it back to the no-entry branch).
      const result = journal.compact((e) => lastCompletedPollSeq > (ackedAtPoll.get(e.rid) ?? 0));
      for (const rid of ackedAtPoll.keys()) if (!entries().has(rid)) ackedAtPoll.delete(rid);
      for (const rid of pendingMembers.keys()) if (!entries().has(rid)) pendingMembers.delete(rid);
      for (const rid of waited) if (!entries().has(rid)) waited.delete(rid);
      stats.lastCompactAt = clock();
      log(`journal compacted (${reason}): ${result.droppedEntries} acknowledged entr(ies) dropped, ${result.lines} line(s) kept`);
    } catch (err) {
      log(`journal compaction failed (${err.message}); the journal is unchanged`);
    }
    nextCompactAt = clock() + compactMs;
  }

  async function tick() {
    if (stopped) return;
    if (!started) startup();
    const now = clock();

    if (authFailed) link.stop('unauthorized');
    else link.tick();
    if (!authFailed && now >= nextBindRetryAt) {
      retryOwedBinds();
      nextBindRetryAt = now + pollMs;
    }
    if (!authFailed && !polling && (pollWanted || now >= nextPollAt)) void poll();
    if (!acking && ackOwedIds.size && now >= ackNextAt) void driveAcks(false);

    if (journal.watermarks.size && !watermarkRunning
      && now >= watermarkNextTryAt
      && (watermarkWanted || now >= (stats.lastWatermarkReadAt ?? 0) + watermarkCheckMs)) {
      void scheduledWatermarkRead();
    }

    for (const list of chains().values()) {
      const chain = list.filter((e) => CHAIN_STATES.has(entryState(e)) || undecided(e));
      for (const [i, e] of chain.entries()) {
        const later = chain.slice(i + 1);
        if (undecided(e)) {
          if (later.length) readSoon(e, now);
          // Not before the first read: after a restart that alone tells
          // whether this message is in the session already.
          if (readCounts.has(e.rid)) standBehind(later);
          break; // the read-back below decides
        }
        const posted = entryState(e) === 'posted' && !httpRefused.has(e.rid) && e.lastPosted;
        const released = posted && admitted.has(posted);
        // Never race a probe with a decision to re-send. A running admission
        // read has a short deadline and gets to finish before recovery.
        if (!ridBusy.has(e.rid) && admissionDue.get(posted) !== Infinity && (nextAt.get(e.rid) ?? 0) <= now) {
          runRid(e.rid, () => advance(e.rid));
        }
        if (released) continue; // recovery still runs above, independently
        if (posted && later.length && (!ridBusy.has(e.rid) || inFlightPost.has(e.rid))
          && now >= (admissionDue.get(posted) ?? posted.at + ADMISSION_CHECK_MS)) {
          void checkAdmission(e);
        }
        standBehind(later);
        break; // keep ordered admission, including rendering and known failures
      }
    }

    for (const e of entries().values()) {
      if (entryState(e) !== 'accepted:pending' || ridBusy.has(e.rid)) continue;
      if ((nextAt.get(e.rid) ?? 0) > now) continue;
      runRid(e.rid, () => readBack(e.rid));
    }

    if (!looking && now >= nextLookAt) {
      const waiting = [...entries().values()].filter((e) => entryState(e) === 'accepted:pending' && now - (e.accepted.at ?? 0) >= LOG_LOOK_AFTER_MS);
      if (waiting.length) {
        looking = true;
        void lookAtLogs(waiting)
          .catch((err) => log(`look at the session logs failed (${err.message})`))
          .finally(() => { looking = false; nextLookAt = clock() + LOG_LOOK_MS; });
      }
    }

    if (now >= nextCompactAt) compact('cadence');
    if (keeper?.tick && !keeperBusy) {
      keeperBusy = true;
      Promise.resolve()
        .then(() => keeper.tick())
        .catch((err) => log(`keeper tick failed (${err.message})`))
        .finally(() => { keeperBusy = false; });
    }
  }

  // --- the operator's verbs --------------------------------------------------

  // The operator names a hold by its ref (what status and the doctor show)
  // or by its rid (the journal's received line).
  async function resolve(name, as) {
    let e = entries().get(name);
    if (!e) e = [...entries().values()].find((x) => ref(x.rid) === name);
    if (!e) return { status: 404, json: { error: `no journal entry for ${name}` } };
    const rid = e.rid;
    if (entryState(e) !== 'held') return { status: 409, json: { error: `${ref(rid)} is not a terminal hold (state ${entryState(e)})` } };
    const info = {
      ref: ref(rid),
      conversation_last4: lastFour(e.conversationId),
      receipt_id: e.held?.receipt_id ?? e.accepted?.receipt_id ?? '',
      held_at: e.held?.at ?? null,
    };
    if (as === 'delivered') {
      journal.append({ t: 'accepted', rid, receipt_id: info.receipt_id, verdict: 'delivered', via: 'operator', at: clock() });
      notices?.forget(rid);
      oweAck(rid);
    } else if (as === 'dead') {
      await deadLetter(rid, 'held_terminal', { detail: 'the operator resolved the terminal hold with --dead' });
    } else {
      return { status: 400, json: { error: 'as must be delivered or dead' } };
    }
    return { status: 200, json: { ok: true, as, ...info } };
  }

  // Serialized with the watermark reads, so a read in flight can never write
  // a gap from the watermark the clear just rebased.
  function clearGap(conversationId) {
    const run = watermarkChain.catch(() => {}).then(() => clearGapNow(String(conversationId)));
    watermarkChain = run.catch(() => {});
    return run;
  }

  async function clearGapNow(conversationId) {
    const gap = journal.gaps.get(conversationId);
    if (!gap) return { status: 404, json: { error: `no restore gap stands for ...${lastFour(conversationId)}` } };
    const headPage = await gc.transcript({ scopeId: city, conversationId, limit: 1, order: 'desc' });
    const head = Array.isArray(headPage?.items) ? headPage.items[0] : undefined;
    journal.append({ t: 'gap_cleared', conversation_id: conversationId });
    if (head) {
      // REBASE: the operator's word is the one hand that may lower a watermark.
      journal.append({
        t: 'watermark',
        conversation_id: conversationId,
        sequence: recordField(head, 'Sequence'),
        provider_message_id: recordField(head, 'ProviderMessageID'),
        accepted_at: recordField(head, 'CreatedAt'),
        rebased_at: clock(),
      });
    } else {
      journal.append({ t: 'watermark_cleared', conversation_id: conversationId });
    }
    return {
      status: 200,
      json: {
        ok: true,
        gap,
        head: head ? { sequence: recordField(head, 'Sequence'), created_at: recordField(head, 'CreatedAt') } : null,
      },
    };
  }

  function status() {
    const counts = {};
    const held = [];
    for (const e of entries().values()) {
      const state = entryState(e);
      counts[state] = (counts[state] ?? 0) + 1;
      if (state === 'held') held.push({ ref: ref(e.rid), conversation_last4: lastFour(e.conversationId), receipt_id: e.held?.receipt_id ?? e.accepted?.receipt_id ?? '', held_at: e.held?.at ?? null });
    }
    return {
      auth_failed: authFailed,
      link: link.status(),
      last_poll_at: stats.lastPollAt,
      last_poll_error: stats.lastPollError,
      polls: stats.polls,
      entries: counts,
      acks_owed: ackOwedIds.size,
      binds_owed: bindOwed.size,
      held,
      gaps: [...journal.gaps.values()].map((g) => ({ ...g, conversation_id: `...${lastFour(g.conversation_id)}` })),
      watermarks: journal.watermarks.size,
      dead_letters: deadLetters.count(),
      dead_letters_newest_at: deadLetters.newestAt(),
      last_watermark_read_at: stats.lastWatermarkReadAt,
    };
  }

  return {
    tick,
    answered,
    resolve,
    clearGap,
    status,
    stop() { stopped = true; link.stop(); },
    get authFailed() { return authFailed; },
    // exposed for tests and the doctor's runtime view
    _readAllWatermarks: readAllWatermarks,
  };
}
