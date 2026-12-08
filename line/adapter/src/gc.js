// gc.js — the gc API calls this adapter makes, at the wire shapes the
// WhatsApp pack's adapter uses (whatsapp/adapter/src/gc.js):
//
//   POST /v0/city/{city}/extmsg/inbound   {message} -> {Duplicate?, delivery: {status, members[]}}
//   POST /v0/city/{city}/extmsg/adapters  (registration)
//   POST /v0/city/{city}/extmsg/outbound  (the transcript of a publish from the command line)

import { requestJSON } from './http.js';

export function createGcClient({ base, city, postTimeoutMs = 30000, readTimeoutMs = 15000, fetchImpl, signal } = {}) {
  const root = `${String(base || '').replace(/\/+$/, '')}/v0/city/${encodeURIComponent(city || '')}`;
  const headers = { 'X-GC-Request': 'gc-line-adapter' };
  const post = (path, body, timeoutMs = readTimeoutMs) => requestJSON(`${root}${path}`, { method: 'POST', headers, body, timeoutMs, fetchImpl, signal });
  return {
    root,
    postInbound: (message) => post('/extmsg/inbound', { message }, postTimeoutMs),
    register: (body) => post('/extmsg/adapters', body),
    recordOutbound: (body) => post('/extmsg/outbound', body),
  };
}

// The conversation ref every inbound envelope and outbound transcript uses.
// kind is dm for a one-to-one chat and room for a group or multi-person chat.
export function conversationRef(city, accountId, conversationId, kind) {
  return {
    scope_id: city,
    provider: 'line',
    account_id: accountId,
    conversation_id: String(conversationId),
    kind,
  };
}

const key = (value) => (typeof value === 'string' ? value.toLowerCase().replace(/[_\s-]/g, '') : '');

// gc's word on one inbound post, reduced to what this adapter acts on:
//   delivered   every routed session has the message (or will: gc holds it)
//   failed      gc took the post and could not hand it over; try again
//   no_route    nobody is routed to this conversation; trying again cannot help
export function verdictOf(result) {
  if (result?.Duplicate === true || result?.duplicate === true) return 'delivered';
  const delivery = result?.delivery;
  if (!delivery || typeof delivery !== 'object') return 'failed';
  const status = key(delivery.status);
  const members = Array.isArray(delivery.members) ? delivery.members : [];
  if (status === 'noroute') return 'no_route';
  if (members.some((m) => ['failed', 'partial'].includes(key(m?.status)))) return 'failed';
  if (status === 'delivered' || status === 'pending') return 'delivered';
  return 'failed';
}
