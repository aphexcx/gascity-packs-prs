// count.js — length as LINE counts it.
//
// A text message holds at most 5,000 characters, and LINE counts "in UTF-16
// code units": an emoji or a kanji outside the basic plane is two ("Character
// counting in a text" and the reference's Text message, read 2026-12-08). A
// JavaScript string's length is that same count. One request carries at most
// five message objects.
//
// A long answer is cut into several messages. A cut never falls inside a
// character as a reader sees it (a surrogate pair, a joined emoji, a kana
// with its combining mark), so Japanese text arrives whole.

export const MAX_TEXT_UNITS = 5000;
export const MAX_MESSAGES_PER_REQUEST = 5;

export const units = (text) => String(text).length;

const segmenter = new Intl.Segmenter(undefined, { granularity: 'grapheme' });

// The largest end <= limit that sits on a character boundary of text.
function boundaryBefore(text, start, limit) {
  let end = start;
  for (const { segment, index } of segmenter.segment(text.slice(start, limit + 64))) {
    const next = start + index + segment.length;
    if (next > limit) break;
    end = next;
  }
  // One character longer than a whole message cannot be kept together.
  return end > start ? end : limit;
}

export function chunkText(text, max = MAX_TEXT_UNITS) {
  const whole = String(text ?? '');
  if (!whole.trim()) return [];
  const chunks = [];
  let start = 0;
  while (whole.length - start > max) {
    let end = boundaryBefore(whole, start, start + max);
    // Prefer the last line break in the second half: the break itself is dropped.
    const br = whole.lastIndexOf('\n', end - 1);
    let next = end;
    if (br >= start + Math.floor(max / 2)) { end = br; next = br + 1; }
    else if (whole[end] === '\n') next = end + 1;
    chunks.push(whole.slice(start, end));
    start = next;
  }
  if (whole.length > start) chunks.push(whole.slice(start));
  return chunks.filter((chunk) => chunk.length > 0);
}

export function batches(items, size = MAX_MESSAGES_PER_REQUEST) {
  const out = [];
  for (let i = 0; i < items.length; i += size) out.push(items.slice(i, i + size));
  return out;
}
