// app.js — the adapter's parts wired together, with no process concern in
// it (index.js holds those), so the tests build the same adapter on fakes.
//
// Two listeners, kept apart:
//   webhook    PUBLIC. One route, POST <webhookPath>, which hands the raw
//              bytes and the x-line-signature header to inbound.intake.
//              Everything else is 404. It never serves a publish or a status.
//   internal   PRIVATE, behind gc's /svc/line proxy: /publish, /signal,
//              /invite, /status, /healthz.

import path from 'node:path';

import { createAccess } from './access.js';
import { createDeadLetters } from './deadletter.js';
import { createGcClient } from './gc.js';
import { createInbound } from './inbound.js';
import { openJournal } from './journal.js';
import { createLineClient } from './lineapi.js';
import { createMedia } from './media.js';
import { createNeverSilent } from './never-silent.js';
import { createPublisher } from './outbound.js';
import { createTokens } from './tokens.js';

export const WEBHOOK_MAX_BYTES = 1024 * 1024;
const INTERNAL_MAX_BYTES = 1024 * 1024;

function readBody(req, maxBytes) {
  return new Promise((resolve, reject) => {
    const declared = Number(req.headers['content-length']);
    if (Number.isFinite(declared) && declared > maxBytes) { reject(Object.assign(new Error('body too large'), { status: 413 })); return; }
    const chunks = [];
    let size = 0;
    req.on('data', (chunk) => {
      size += chunk.length;
      if (size > maxBytes) { reject(Object.assign(new Error('body too large'), { status: 413 })); req.destroy(); return; }
      chunks.push(chunk);
    });
    req.on('end', () => resolve(Buffer.concat(chunks)));
    req.on('error', reject);
  });
}

const end = (res, status, json) => { res.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(json ?? {})); };

export function createApp({ config, clock = () => Date.now(), log = () => {}, tellMayor = async () => {}, tellOperator, fetchImpl } = {}) {
  const abort = new AbortController();
  const { stateDir, city, accountId } = config;

  const journal = openJournal({ stateDir, clock });
  const deadLetters = createDeadLetters({ stateDir, name: 'inbound_dead_letter' });
  const outboundDeadLetters = createDeadLetters({ stateDir, name: 'outbound_dead_letter' });
  const access = createAccess({ stateDir, clock });
  const tokens = createTokens({ stateDir, clock, replyWindowMs: config.replyWindowMs, log });
  const line = createLineClient({
    channelId: config.channelId, channelSecret: config.channelSecret, accessToken: config.accessToken,
    apiBase: config.lineApiBase, dataBase: config.lineDataBase, timeoutMs: config.lineTimeoutMs,
    clock, fetchImpl, signal: abort.signal,
  });
  const gc = createGcClient({ base: config.gcApiBase, city, postTimeoutMs: config.gcPostTimeoutMs, fetchImpl, signal: abort.signal });
  const media = createMedia({ mediaDir: config.mediaDir, line, maxBytes: config.mediaMaxBytes, log });

  let publisher;
  const notices = createNeverSilent({
    enabled: Boolean(config.neverSilent), language: config.language, stateDir, healthFile: config.healthFile ?? path.join(stateDir, 'mayor-health.json'),
    city, operatorContext: config.operatorContext ?? '', operatorAgent: config.operatorAgent ?? 'mayor', localAgent: config.routeAgent ?? 'mayor',
    clock, log,
    post: (message, text, canPost) => publisher.notice(message.conversation, text, `never-silent:${message.id}:${message.created}`, canPost),
    send: tellOperator,
    sendLocal: (message, text) => tellMayor('line: delivery', `A message on LINE remains unresolved.\n${text ? `The adapter told its sender: ${JSON.stringify(text)}\n` : ''}Status: gc line status\n`),
  });
  publisher = createPublisher({
    line, tokens, access, gc, city, accountId, stateDir, deadLetters: outboundDeadLetters, notices,
    push: config.push !== false, language: config.language, heldMaxAgeMs: config.heldMaxAgeMs,
    clock, log, tellMayor,
  });
  const inbound = createInbound({
    secret: config.channelSecret, journal, access, tokens, line, gc, city, accountId, deadLetters, media, notices, publisher,
    language: config.language, clock, log, retryLadderMs: config.retryLadderMs, maxAgeMs: config.inboundMaxAgeMs,
  });

  // --- the public listener ----------------------------------------------------

  const webhookMaxBytes = config.webhookMaxBytes ?? WEBHOOK_MAX_BYTES;
  async function webhook(req, res) {
    try {
      // The request target is compared as it came, never parsed: anyone can
      // send this listener any bytes, and nothing they send may throw here.
      if (req.method !== 'POST' || req.url !== config.webhookPath) { end(res, 404, { error: 'not found' }); return; }
      let raw;
      try { raw = await readBody(req, webhookMaxBytes); } catch (err) { end(res, err.status === 413 ? 413 : 400, {}); return; }
      let result;
      try { result = await inbound.intake(raw, req.headers['x-line-signature']); } catch (err) {
        // Not journaled: no 200, so LINE can send it again.
        log(`webhook not taken: ${err.message}`);
        end(res, 500, {});
        return;
      }
      end(res, result.status, {});
    } catch {
      // Whatever went wrong, the process stays up and the caller learns nothing.
      try { if (!res.headersSent) end(res, 500, {}); else res.destroy(); } catch { /* the socket is gone */ }
    }
  }

  // --- the private listener ---------------------------------------------------

  const health = () => ({ ok: true, city, account: accountId, push: config.push !== false, never_silent: Boolean(config.neverSilent) });
  const status = () => ({ health: health(), inbound: inbound.status(), outbound: publisher.status(), outbound_dead_letters: outboundDeadLetters.count(), access: access.summary(), never_silent: notices.status() });
  const routes = {
    'GET /healthz': async () => ({ status: 200, json: health() }),
    'GET /status': async () => ({ status: 200, json: status() }),
    'POST /publish': (body) => publisher.handlePublish(body),
    'POST /signal': (body) => publisher.handleSignal(body),
    'POST /invite': async () => ({ status: 200, json: access.createInvite() }),
  };
  async function internal(req, res) {
    let pathname = '';
    try { pathname = new URL(req.url, 'http://adapter').pathname; } catch { /* no route matches */ }
    const handler = routes[`${req.method} ${pathname}`];
    if (!handler) { end(res, 404, { error: 'not found' }); return; }
    try {
      const body = req.method === 'POST' ? (await readBody(req, INTERNAL_MAX_BYTES)).toString('utf8') : '';
      const answer = await handler(body);
      end(res, answer.status, answer.json);
    } catch (err) {
      end(res, err.status === 413 ? 413 : 500, { error: err.status === 413 ? 'body too large' : 'internal adapter error' });
    }
  }

  async function tick() {
    await inbound.tick();
    await publisher.flushDue();
    await publisher.expireHeld();
    await notices.poll().catch(() => log('never-silent: poll failed; durable state retained'));
  }

  return {
    config, journal, deadLetters, outboundDeadLetters, access, tokens, line, gc, media, notices, publisher, inbound,
    webhook, internal, tick, status, health,
    close() { inbound.stop(); abort.abort(new Error('adapter closed')); journal.close(); },
  };
}
