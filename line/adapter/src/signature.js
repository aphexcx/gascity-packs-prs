// signature.js — the gate on the public listener.
//
// LINE signs each webhook: the header x-line-signature is the Base64 of
// HMAC-SHA256 over the request body, keyed with the channel secret ("Verify
// webhook signature", developers.line.biz, read 2026-12-08). The body is
// checked as the bytes that arrived: parsing or re-encoding it first makes a
// true webhook look forged. LINE publishes no IP list and asks that none be
// used, so this check is the only thing that tells LINE from anyone else.

import { createHmac, timingSafeEqual } from 'node:crypto';

export function sign(rawBody, secret) {
  return createHmac('sha256', secret).update(rawBody).digest('base64');
}

// True only for a present, well-formed signature of exactly these bytes under
// a non-empty secret. Never throws: every other input is a refusal.
export function verifySignature(rawBody, header, secret) {
  if (typeof secret !== 'string' || secret === '') return false;
  if (typeof header !== 'string' || !/^[A-Za-z0-9+/]{43}=$/.test(header)) return false;
  if (!Buffer.isBuffer(rawBody)) return false;
  const expected = createHmac('sha256', secret).update(rawBody).digest();
  const given = Buffer.from(header, 'base64');
  return given.length === expected.length && timingSafeEqual(given, expected);
}
