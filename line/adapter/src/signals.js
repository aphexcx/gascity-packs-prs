// signals.js — the reaction catalog's fixed meanings, said in words.
//
// On Slack, Google Chat and WhatsApp the mayor and the adapter place a
// reaction on a message, and each reaction has one fixed meaning
// (reactions.json). LINE's Messaging API has no reaction a bot can place.
// The meanings are kept, by other means:
//
//   - "I have your message and I am on it" at arrival is the read mark the
//     adapter places (and, one-to-one, the loading animation): inbound.js.
//   - Every row has one fixed line in ../../signals.json, in Japanese and in
//     English. A signal is the mark and that line, sent as one short message
//     that quotes the message it is about (outbound.js handleSignal).

import fs from 'node:fs';

let cached;

export function loadSignals() {
  cached ??= JSON.parse(fs.readFileSync(new URL('../../signals.json', import.meta.url), 'utf8'));
  return cached;
}

// "<mark> <fixed line>" in the language, English when the language has no
// line; null when the mark is not a row of the catalog.
export function signalLine(emoji, language = 'ja') {
  const row = loadSignals().lines[emoji];
  if (!row) return null;
  return `${emoji} ${row[language] ?? row.en}`;
}
