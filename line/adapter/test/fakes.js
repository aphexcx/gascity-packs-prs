// fakes.js — the stand-ins every test runs on: a fake LINE Platform and a
// fake gc on loopback, a hand-moved clock, the fixtures, and a guard that
// fails the run if any test tries to reach a host that is not loopback.
// No test opens a connection to LINE.

import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { after } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';

import { sign } from '../src/signature.js';

export const TEST_DIR = path.dirname(fileURLToPath(import.meta.url));
export const CITY = 'test-city';
export const ACCOUNT = 'main';
export const SECRET = 'invented-channel-secret-for-tests';
export const CHANNEL_ID = '1000000001';
export const BOT = 'U000000000000000000000000000000b0';
export const OWNER = 'U000000000000000000000000000000a1';
export const HELPER = 'U000000000000000000000000000000a2';
export const STRANGER = 'U000000000000000000000000000000e9';
export const GROUP = 'C000000000000000000000000000000c1';
export const ROOM = 'R000000000000000000000000000000d1';
export const T0 = 1796698800000; // the fixtures' base time, 2026-12-08T03:00:00Z

// --- no test may leave loopback ------------------------------------------------

const realFetch = globalThis.fetch;
const outside = [];
globalThis.fetch = (input, init) => {
  const url = new URL(typeof input === 'string' ? input : input.url);
  if (!['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname)) {
    outside.push(url.origin);
    return Promise.reject(new Error(`test tried to reach ${url.origin}`));
  }
  return realFetch(input, init);
};
after(() => assert.deepEqual(outside, [], 'a test tried to reach a host that is not loopback'));

// --- small helpers -------------------------------------------------------------

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// Polls until predicate holds; fails loudly instead of waiting for ever.
export async function waitFor(predicate, what = 'condition', timeoutMs = 5000) {
  const deadline = Date.now() + timeoutMs;
  while (!(await predicate())) {
    if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`);
    await sleep(5);
  }
}

export function tempDir(prefix = 'line-') {
  return fs.mkdtempSync(path.join(os.platform() === 'darwin' ? '/tmp' : os.tmpdir(), prefix));
}

export function createClock(start = T0 + 1000) {
  let now = start;
  const clock = () => now;
  clock.set = (ms) => { now = ms; };
  clock.advance = (ms) => { now += ms; return now; };
  return clock;
}

export function fixtureBytes(name) {
  return fs.readFileSync(path.join(TEST_DIR, 'fixtures', name));
}

export function fixture(name) {
  return JSON.parse(fixtureBytes(name).toString('utf8'));
}

// A webhook body with its events changed by `edit`, as bytes and signature.
export function signed(name, edit = (body) => body, secret = SECRET) {
  const loaded = fixture(name);
  const body = edit(loaded) ?? loaded;
  const raw = Buffer.from(JSON.stringify(body), 'utf8');
  return { raw, signature: sign(raw, secret), body };
}

function listen(server) {
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve(`http://127.0.0.1:${server.address().port}`)));
}

function readBody(req) {
  return new Promise((resolve) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => resolve(Buffer.concat(chunks)));
  });
}

function answer(res, status, json, headers = {}) {
  const body = Buffer.isBuffer(json) ? json : Buffer.from(JSON.stringify(json ?? {}));
  res.writeHead(status, { 'Content-Type': Buffer.isBuffer(json) ? 'application/octet-stream' : 'application/json', ...headers });
  res.end(body);
}

// --- the fake LINE Platform ----------------------------------------------------
//
// Routes as LINE documents them (Messaging API reference, 2026-12-08):
//   POST /oauth2/v3/token            stateless channel access token
//   POST /v2/bot/message/reply       {replyToken, messages[<=5]}
//   POST /v2/bot/message/push        {to, messages[<=5]}, X-Line-Retry-Key
//   POST /v2/bot/chat/markAsRead     {markAsReadToken}
//   POST /v2/bot/chat/loading/start  {chatId, loadingSeconds} -> 202
//   GET  /v2/bot/profile/{userId}
//   GET  /v2/bot/group/{groupId}/member/{userId}
//   GET  /v2/bot/room/{roomId}/member/{userId}
//   GET  /v2/bot/group/{groupId}/summary
//   GET  /v2/bot/message/{id}/content
// `calls` records each request; `script(route, ...answers)` queues answers
// ({status, json}) that replace the default for the next requests of a route.
export async function createFakeLine({ names = {}, content = {} } = {}) {
  const calls = [];
  const scripts = new Map();
  const validReplyTokens = new Set();
  const usedRetryKeys = new Set();
  let sent = 0;
  let tokens = 0;

  const server = http.createServer(async (req, res) => {
    const { pathname } = new URL(req.url, 'http://line');
    const route = `${req.method} ${pathname}`;
    const raw = await readBody(req);
    let body;
    if (pathname === '/oauth2/v3/token') body = Object.fromEntries(new URLSearchParams(raw.toString('utf8')));
    else { try { body = raw.length ? JSON.parse(raw.toString('utf8')) : undefined; } catch { body = { __raw: raw.toString('utf8') }; } }
    calls.push({ route, body, headers: req.headers });

    const queued = scripts.get(route);
    if (queued?.length) {
      const next = queued.shift();
      if (next.hang) return; // never answers: the caller's deadline decides
      return answer(res, next.status, next.json);
    }
    if (route === 'POST /oauth2/v3/token') {
      if (body.client_id !== CHANNEL_ID || body.client_secret !== SECRET) return answer(res, 400, { error: 'invalid_client' });
      tokens += 1;
      return answer(res, 200, { token_type: 'Bearer', access_token: `stateless-token-${tokens}`, expires_in: 900 });
    }
    if (!/^Bearer stateless-token-\d+$|^Bearer static-token$/.test(req.headers.authorization ?? '')) {
      return answer(res, 401, { message: 'Authentication failed due to the following reason: invalid token' });
    }
    const sentMessages = (messages) => ({ sentMessages: messages.map(() => { sent += 1; return { id: `7000000000000000${String(sent).padStart(2, '0')}`, quoteToken: `sent-quote-${sent}` }; }) });
    if (route === 'POST /v2/bot/message/reply') {
      if (!validReplyTokens.delete(body.replyToken)) return answer(res, 400, { message: 'Invalid reply token' });
      return answer(res, 200, sentMessages(body.messages));
    }
    if (route === 'POST /v2/bot/message/push') {
      const key = req.headers['x-line-retry-key'];
      if (key && usedRetryKeys.has(key)) return answer(res, 409, { message: 'The retry key is already accepted' }, { 'x-line-accepted-request-id': 'accepted-1' });
      if (key) usedRetryKeys.add(key);
      return answer(res, 200, sentMessages(body.messages));
    }
    if (route === 'POST /v2/bot/chat/markAsRead') return answer(res, 200, {});
    if (route === 'POST /v2/bot/chat/loading/start') return answer(res, 202, {});
    let m;
    if ((m = /^\/v2\/bot\/profile\/([^/]+)$/.exec(pathname)) || (m = /^\/v2\/bot\/(?:group|room)\/[^/]+\/member\/([^/]+)$/.exec(pathname))) {
      const displayName = names[m[1]];
      return displayName ? answer(res, 200, { userId: m[1], displayName }) : answer(res, 404, { message: 'Not found' });
    }
    if ((m = /^\/v2\/bot\/group\/([^/]+)\/summary$/.exec(pathname))) {
      return names[m[1]] ? answer(res, 200, { groupId: m[1], groupName: names[m[1]] }) : answer(res, 404, { message: 'Not found' });
    }
    if ((m = /^\/v2\/bot\/message\/([^/]+)\/content$/.exec(pathname))) {
      const item = content[m[1]];
      if (!item) return answer(res, 404, { message: 'not found' });
      res.writeHead(200, { 'Content-Type': item.type });
      return res.end(item.bytes);
    }
    return answer(res, 404, { message: 'Not found' });
  });
  const url = await listen(server);
  return {
    url,
    calls,
    of: (route) => calls.filter((c) => c.route === route),
    script: (route, ...answers) => { scripts.set(route, [...(scripts.get(route) ?? []), ...answers]); },
    // LINE knows a reply token from the webhook that carried it.
    issueReplyTokens: (body) => { for (const e of body.events ?? []) if (e.replyToken) validReplyTokens.add(e.replyToken); },
    expireReplyTokens: () => validReplyTokens.clear(),
    close: () => new Promise((resolve) => { server.closeAllConnections?.(); server.close(resolve); }),
  };
}

// --- the fake gc ---------------------------------------------------------------
//
//   POST /v0/city/{city}/extmsg/inbound   {message} -> {delivery: {status}}
//   POST /v0/city/{city}/extmsg/adapters  registration
//   POST /v0/city/{city}/extmsg/outbound  the CLI publish's transcript
// One transcript record per dedup_key, as gc keeps it.
export async function createFakeGc() {
  const inbound = [];
  const outbound = [];
  const registrations = [];
  const scripts = [];
  const seen = new Set();
  let hung = 0;
  const server = http.createServer(async (req, res) => {
    const { pathname } = new URL(req.url, 'http://gc');
    const raw = await readBody(req);
    const body = raw.length ? JSON.parse(raw.toString('utf8')) : {};
    const root = `/v0/city/${CITY}`;
    if (req.method === 'POST' && pathname === `${root}/extmsg/inbound`) {
      const next = scripts.shift();
      if (next?.hang) { hung += 1; return; }
      if (next && next.status !== 200) return answer(res, next.status, next.json ?? { error: 'scripted' });
      const duplicate = seen.has(body.message.dedup_key);
      seen.add(body.message.dedup_key);
      if (!duplicate) inbound.push(body.message);
      return answer(res, 200, next?.json ?? { Duplicate: duplicate, delivery: { receipt_id: `r-${inbound.length}`, status: 'delivered', members: [{ session_id: 's-mayor', status: 'delivered' }] } });
    }
    if (req.method === 'POST' && pathname === `${root}/extmsg/adapters`) { registrations.push(body); return answer(res, 200, {}); }
    if (req.method === 'POST' && pathname === `${root}/extmsg/outbound`) { outbound.push(body); return answer(res, 200, { TranscriptEntry: { Sequence: outbound.length } }); }
    return answer(res, 404, { error: 'not found' });
  });
  const url = await listen(server);
  return {
    url,
    inbound,
    outbound,
    registrations,
    hung: () => hung,
    script: (...answers) => scripts.push(...answers),
    close: () => new Promise((resolve) => { server.closeAllConnections?.(); server.close(resolve); }),
  };
}
