// The webhook's signature check: Base64 of HMAC-SHA256 over the raw request
// body with the channel secret as the key, compared to x-line-signature
// (LINE: "Verify webhook signature", read 2026-12-08).

import test from 'node:test';
import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';

import { sign, verifySignature } from '../src/signature.js';
import { SECRET, fixtureBytes } from './fakes.js';

const raw = fixtureBytes('text-user.json');
// Computed here, apart from the code under test.
const good = createHmac('sha256', SECRET).update(raw).digest('base64');

test('a body signed with the channel secret is accepted', () => {
  assert.equal(sign(raw, SECRET), good);
  assert.equal(verifySignature(raw, good, SECRET), true);
});

test('a bad signature is refused', () => {
  const other = createHmac('sha256', 'another-secret').update(raw).digest('base64');
  assert.equal(verifySignature(raw, other, SECRET), false);
});

test('a body changed by one byte is refused', () => {
  const changed = Buffer.from(raw);
  changed[changed.length - 3] ^= 1;
  assert.equal(verifySignature(changed, good, SECRET), false);
});

test('a missing, empty, short, long or non-Base64 header is refused without throwing', () => {
  for (const header of [undefined, null, '', 'abc', `${good}AAAA`, '!!!not base64!!!', ['a', 'b'], 12]) {
    assert.equal(verifySignature(raw, header, SECRET), false, String(header));
  }
});

test('an empty secret never verifies anything', () => {
  const empty = createHmac('sha256', '').update(raw).digest('base64');
  assert.equal(verifySignature(raw, empty, ''), false);
});

test('the bytes are checked as they arrived: the same JSON spaced differently is another body', () => {
  const respaced = Buffer.from(JSON.stringify(JSON.parse(raw.toString('utf8'))));
  assert.notDeepEqual(respaced, raw);
  assert.equal(verifySignature(respaced, good, SECRET), false);
});
