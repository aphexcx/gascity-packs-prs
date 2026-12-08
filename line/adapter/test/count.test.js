// Length as LINE counts it: UTF-16 code units, at most 5,000 in one text
// message (LINE: "Character counting in a text" and the reference's Text
// message, read 2026-12-08). Japanese text is carried whole.

import test from 'node:test';
import assert from 'node:assert/strict';

import { MAX_MESSAGES_PER_REQUEST, MAX_TEXT_UNITS, batches, chunkText, units } from '../src/count.js';

test('the limits are LINE\'s', () => {
  assert.equal(MAX_TEXT_UNITS, 5000);
  assert.equal(MAX_MESSAGES_PER_REQUEST, 5);
});

test('units are UTF-16 code units: an emoji and a rare kanji count two', () => {
  assert.equal(units('あ'), 1);
  assert.equal(units('🍎'), 2);
  assert.equal(units('𠮷'), 2);
  assert.equal(units('𠮷野家'), 4);
});

test('Japanese text of exactly the maximum length is one message, unchanged', () => {
  const text = 'あいうえお'.repeat(1000);
  assert.equal(units(text), 5000);
  assert.deepEqual(chunkText(text), [text]);
});

test('one unit over the maximum makes two messages that join back to the text', () => {
  const text = `${'漢'.repeat(5000)}字`;
  const chunks = chunkText(text);
  assert.equal(chunks.length, 2);
  assert.equal(chunks.join(''), text);
  for (const chunk of chunks) assert.ok(units(chunk) <= 5000);
});

test('a character of two units is never split at the cut', () => {
  const text = `${'あ'.repeat(4999)}🍎${'い'.repeat(10)}`;
  const chunks = chunkText(text);
  assert.equal(chunks.join(''), text);
  assert.equal(units(chunks[0]), 4999);
  assert.ok(chunks[1].startsWith('🍎'));
  for (const chunk of chunks) assert.equal(chunk.isWellFormed(), true);
});

test('a joined emoji and a letter with its mark stay in one message', () => {
  const family = '👨‍👩‍👧';
  const ga = 'が'; // か with a combining voiced mark
  for (const cluster of [family, ga]) {
    const text = `${'あ'.repeat(4999)}${cluster}${'い'.repeat(5)}`;
    const chunks = chunkText(text);
    assert.equal(chunks.join(''), text);
    assert.ok(chunks[1].startsWith(cluster), 'the cluster moved whole to the next message');
  }
});

test('the cut prefers a line break in the second half of the message', () => {
  const first = 'あ'.repeat(3000);
  const second = 'い'.repeat(3000);
  const chunks = chunkText(`${first}\n${second}`);
  assert.deepEqual(chunks, [first, second]);
});

test('a text that is only whitespace or empty makes no message', () => {
  assert.deepEqual(chunkText(''), []);
  assert.deepEqual(chunkText(' \n\t'), []);
});

test('chunks go five to a request', () => {
  assert.deepEqual(batches([1, 2, 3, 4, 5, 6, 7]), [[1, 2, 3, 4, 5], [6, 7]]);
  assert.deepEqual(batches([]), []);
});
