// voice-text.test.js — a voice note's words by the box's own command,
// ~/.local/bin/voice-text, on a city whose CLAUDE.md holds the line that says
// its owner was told. The command here is a small shell script that notes each
// run; ElevenLabs is a fetch that notes each call, and a key is always there,
// so a fallback would show.
//
// Run from whatsapp/adapter: node --test test/voice-text.test.js

import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';

import { createMedia, describeAttachments } from '../src/media.js';
import { rig, waitFor } from './fakes.js';

const PHONE = '15551234567';
const OGG = Buffer.concat([Buffer.from('OggS'), Buffer.alloc(60, 3)]);
const RULE = '# The city\n\n# BEGIN teale voice notes (placed by the operator)\n## Voice notes\n# END teale voice notes\n';
const HEARD = 'printf \'%s\\n\' \'{"status":"ok","text":"bom dia, são 15 caixas","language":"pt"}\'';
const NO_ANSWER = 'the service did not answer; the note is kept, try it once more in 15 minutes';

function writeCommand(file, body) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, `#!/bin/sh\nprintf '%s\\n' "$*" >> "$0.runs"\n${body}\n`, { mode: 0o755 });
}

// A city, a home and a media store of its own; `command` and `rule` are left
// out with null.
function box(t, { command = HEARD, rule = RULE, ...options } = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'wa-voice-'));
  t.after(() => {
    for (const p of [b.claude, path.dirname(b.voiceText)]) if (fs.existsSync(p)) fs.chmodSync(p, 0o755);
    fs.rmSync(dir, { recursive: true, force: true });
  });
  const b = {
    dir,
    voiceText: path.join(dir, 'home', '.local', 'bin', 'voice-text'),
    claude: path.join(dir, 'CLAUDE.md'),
    lines: [],
    scribeCalls: 0,
    runs: () => (fs.existsSync(`${b.voiceText}.runs`) ? fs.readFileSync(`${b.voiceText}.runs`, 'utf8').trim().split('\n') : []),
  };
  if (command !== null) writeCommand(b.voiceText, command);
  if (rule !== null) fs.writeFileSync(b.claude, rule);
  // Again: the adapter restarted, on the same files.
  b.start = () => { b.media = createMedia({
    mediaDir: path.join(dir, 'media'),
    gateway: { media: async () => ({ bytes: OGG, contentType: 'audio/ogg' }) },
    log: (line) => b.lines.push(String(line)),
    minFreeBytes: 0,
    apiKey: () => 'k-test',
    fetchImpl: async () => {
      b.scribeCalls += 1;
      return new Response(JSON.stringify({ text: 'words from the other service' }), { status: 200 });
    },
    cityDir: dir,
    voiceText: b.voiceText,
    ...options,
  }); };
  b.start();
  b.note = (wamid = 'wamid.V1') => b.media.hydrate({
    conversationId: PHONE,
    wamid,
    kind: 'audio',
    media: { id: `m-${wamid}`, mime_type: 'audio/ogg; codecs=opus', sha256: crypto.createHash('sha256').update(OGG).digest('base64'), voice: true },
  });
  return b;
}

test('switched on: the note\'s words come from voice-text, run once on the saved file', async (t) => {
  const b = box(t);
  const r = await b.note();
  assert.equal(r.transcript, 'bom dia, são 15 caixas');
  assert.deepEqual(b.runs(), [r.path]);
  assert.equal(b.scribeCalls, 0);
  assert.match(describeAttachments([r]), /\[voice note transcript: .+\]\nbom dia, são 15 caixas$/);
});

test('the words are kept beside the file and asked for before a second run', async (t) => {
  const b = box(t);
  const first = await b.note();
  assert.equal(fs.statSync(`${first.path}.transcript.txt`).mode & 0o777, 0o600);
  const again = await b.note();
  assert.equal(again.transcript, 'bom dia, são 15 caixas');
  assert.equal(b.runs().length, 1);
});

for (const [name, rule] of [
  ['the city\'s CLAUDE.md does not hold the line', '# The city\nThe line "# BEGIN teale voice notes" is not placed yet.\n'],
  ['the city has no CLAUDE.md', null],
]) {
  test(`the command is there and ${name}: voice-text is not run, all is as before`, async (t) => {
    const b = box(t, { rule });
    const r = await b.note();
    assert.equal(r.transcript, 'words from the other service');
    assert.equal(b.scribeCalls, 1);
    assert.deepEqual(b.runs(), []);
  });
}

test('the line is there and the command is not: all is as before', async (t) => {
  const b = box(t, { command: null });
  const r = await b.note();
  assert.equal(r.transcript, 'words from the other service');
  assert.equal(b.scribeCalls, 1);
});

test('the switch is read at each note: on and off again with no restart', async (t) => {
  const b = box(t, { rule: '# The city\n' });
  await b.note('wamid.BEFORE');
  fs.writeFileSync(b.claude, RULE);
  await b.note('wamid.ON');
  fs.writeFileSync(b.claude, '# The city\n');
  await b.note('wamid.AFTER');
  assert.equal(b.runs().length, 1);
  assert.match(b.runs()[0], /wamid\.ON/);
  assert.equal(b.scribeCalls, 2);
});

// A file that cannot be read says nothing about the switch, so no service gets
// the recording.
for (const [name, target] of [
  ['the city\'s CLAUDE.md cannot be read', (b) => b.claude],
  ['the command cannot be looked at', (b) => path.dirname(b.voiceText)],
]) {
  test(`switched on and ${name}: a note not transcribed, and no second service is asked`, async (t) => {
    const b = box(t);
    fs.chmodSync(target(b), 0o000);
    const r = await b.note();
    assert.equal(r.ok, true, 'the note itself is saved');
    assert.equal(b.scribeCalls, 0);
    assert.equal(r.transcript, undefined);
    assert.match(describeAttachments([r]), /not transcribed: the city's switch for voice notes could not be read\]$/);
    assert.ok(b.lines.some((l) => /not transcribed \(voice-text switch EACCES\)/.test(l)), b.lines.join('\n'));
    assert.ok(b.lines.every((l) => !l.includes(b.dir)), 'no path is logged');
    fs.chmodSync(target(b), 0o755);
    assert.equal((await b.note()).transcript, 'bom dia, são 15 caixas', 'the same note again, once the file can be read');
  });
}

test('the command cannot be looked at and the line is not there: all is as before', async (t) => {
  const b = box(t, { rule: '# The city\n' });
  fs.chmodSync(path.dirname(b.voiceText), 0o000);
  assert.equal((await b.note()).transcript, 'words from the other service');
});

for (const [code, reason] of [
  [2, 'no speech in it'],
  [3, NO_ANSWER],
  [4, 'the service asked for money, which this box never pays'],
  [5, 'this is not a voice note the service can use (it takes Ogg Opus, what WhatsApp sends)'],
  [13, 'voice notes are not set up right on this box; run voice-text --ready'],
]) {
  test(`voice-text ends with ${code}: the message gives its reason, no second service is asked, nothing is kept as words`, async (t) => {
    const b = box(t, { command: `echo 'NOT TRANSCRIBED: ${reason}'; exit ${code}` });
    const r = await b.note();
    assert.equal(r.ok, true, 'the note itself is saved');
    assert.equal(r.transcript, undefined);
    assert.ok(describeAttachments([r]).endsWith(`[voice note saved to ${r.path}; not transcribed: ${reason}]`), describeAttachments([r]));
    assert.equal(b.scribeCalls, 0);
    assert.equal(fs.existsSync(`${r.path}.transcript.txt`), false);
  });
}

for (const [name, command] of [
  ['exit 0 with no JSON', 'echo hello'],
  ['exit 0 with no text in the JSON', 'echo \'{"status":"ok"}\''],
  ['another exit with no reason', 'echo "Traceback: something"; exit 1'],
  ['a command that cannot start', null],
]) {
  test(`an answer that cannot be used (${name}) is a note not transcribed, never words`, async (t) => {
    const b = box(t, { command: command ?? 'exit 0' });
    if (command === null) fs.chmodSync(b.voiceText, 0o644);
    const r = await b.note();
    assert.equal(r.transcript, undefined);
    assert.match(describeAttachments([r]), /not transcribed: voice-text gave no answer that can be used\]$/);
    assert.equal(b.scribeCalls, 0);
  });
}

test('empty words are a note not transcribed', async (t) => {
  const b = box(t, { command: 'echo \'{"status":"ok","text":"  "}\'' });
  const r = await b.note();
  assert.equal(r.transcript, undefined);
  assert.match(describeAttachments([r]), /not transcribed: empty transcript\]$/);
});

// While the session cannot be typed into, the message is tried again about once
// a minute for up to a day, and each try renders it anew.
const MINUTE = 60 * 1000;
const scribe = (b, answer) => async () => { b.scribeCalls += 1; return answer(b.scribeCalls); };
const json = (text) => new Response(JSON.stringify({ text }), { status: 200 });
const SECOND_RUN = '[ "$(wc -l < "$0.runs")" -ge 2 ]';
for (const [road, refuses, reason, heardAtLast] of [
  ['voice-text', { command: `echo 'NOT TRANSCRIBED: ${NO_ANSWER}'; exit 3` }, NO_ANSWER,
    { command: `if ${SECOND_RUN}; then ${HEARD}; else echo 'NOT TRANSCRIBED: ${NO_ANSWER}'; exit 3; fi` }],
  ['voice-text with empty words', { command: 'echo \'{"text":""}\'' }, 'empty transcript',
    { command: `if ${SECOND_RUN}; then ${HEARD}; else echo '{"text":""}'; fi` }],
  ['Scribe', { rule: null, answer: () => new Response('', { status: 503 }) }, 'Scribe answered 503',
    { rule: null, answer: (n) => (n > 1 ? json('bom dia, são 15 caixas') : new Response('', { status: 503 })) }],
  ['Scribe with empty words', { rule: null, answer: () => json('') }, 'Scribe returned an empty transcript',
    { rule: null, answer: (n) => json(n > 1 ? 'bom dia, são 15 caixas' : '') }],
]) {
  const held = (t, { answer, ...options }) => {
    let now = Date.parse('2026-11-04T15:00:00Z');
    const b = box(t, { clock: () => now, ...options, ...(answer && { fetchImpl: (...args) => scribe(b, answer)(...args) }) });
    b.asked = () => b.runs().length + b.scribeCalls;
    b.tryFor = async (minutes) => { for (let i = 0; i < minutes; i++) { now += MINUTE; b.last = await b.note(); } };
    return b;
  };

  test(`${road} gives no words: asked once, once more after 15 minutes, and never again that day`, async (t) => {
    const b = held(t, refuses);
    await b.note();
    await b.tryFor(7);
    b.start();
    await b.tryFor(7);
    assert.equal(b.asked(), 1, 'one ask in 14 minutes, over a restart');
    assert.ok(describeAttachments([b.last]).endsWith(`; not transcribed: ${reason}]`), describeAttachments([b.last]));
    await b.tryFor(1);
    assert.equal(b.asked(), 2, 'the one more');
    await b.tryFor(60);
    b.start();
    await b.tryFor(60);
    assert.equal(b.asked(), 2);
    assert.ok(describeAttachments([b.last]).endsWith(`; not transcribed: ${reason}]`), describeAttachments([b.last]));
    assert.equal(b.lines.filter((l) => /not transcribed/.test(l)).length, 2, 'one log line an ask, not one a try');
    await b.note('wamid.V2');
    assert.equal(b.asked(), 3, 'another note is asked for on its own');
  });

  test(`${road} gives words at the second ask: the waiting message carries them`, async (t) => {
    const b = held(t, heardAtLast);
    await b.note();
    await b.tryFor(14);
    assert.equal(b.last.transcript, undefined);
    await b.tryFor(1);
    assert.equal(b.last.transcript, 'bom dia, são 15 caixas');
    b.start();
    await b.tryFor(30);
    assert.equal(b.last.transcript, 'bom dia, são 15 caixas');
    assert.equal(b.asked(), 2);
    assert.deepEqual(fs.readdirSync(path.dirname(b.last.path)).sort(), [path.basename(b.last.path), `${path.basename(b.last.path)}.transcript.txt`]);
  });
}

test('the kept answer is no file of the message: private, and not named as one', async (t) => {
  const b = box(t, { command: `echo 'NOT TRANSCRIBED: ${NO_ANSWER}'; exit 3` });
  const { path: file } = await b.note();
  const beside = fs.readdirSync(path.dirname(file)).filter((name) => name !== path.basename(file));
  assert.equal(beside.length, 1);
  // `gc whatsapp inbound show` lists every name that begins with the message id.
  assert.ok(!beside[0].startsWith('wamid.V1'), beside[0]);
  assert.equal(fs.statSync(path.join(path.dirname(file), beside[0])).mode & 0o777, 0o600);
});

// The conversation id, the message id and the file name are the sender's, and
// they name the file that the answer is kept beside, and later removed from.
test('nothing a sender sends takes the kept answer, or its removal, out of the store', async (t) => {
  let now = Date.parse('2026-11-04T15:00:00Z');
  let words = '';
  const b = box(t, { rule: null, command: null, clock: () => now, fetchImpl: async () => json(words) });
  fs.mkdirSync(path.join(b.dir, 'outside'));
  fs.writeFileSync(path.join(b.dir, 'outside', 'x'), 'the city\'s own');
  const files = (dir) => fs.readdirSync(dir, { recursive: true, withFileTypes: true })
    .filter((e) => e.isFile()).map((e) => path.relative(b.dir, path.join(e.parentPath, e.name))).sort();
  const outside = () => files(b.dir).filter((f) => !f.startsWith('media/')).map((f) => [f, fs.readFileSync(path.join(b.dir, f), 'utf8')]);
  const kept = () => files(path.join(b.dir, 'media')).filter((f) => f.endsWith('.no-words.json')).length;
  const before = outside();
  for (const raw of ['../outside/x', '../../outside/x', `${b.dir}/outside/x`, '..']) {
    for (const field of ['conversationId', 'wamid', 'filename']) {
      const sent = { conversationId: PHONE, wamid: `wamid.${now}`, filename: undefined, [field]: raw };
      const ask = () => b.media.hydrate({
        conversationId: sent.conversationId, wamid: sent.wamid, kind: 'audio', media: { id: 'm-1', mime_type: 'audio/ogg', filename: sent.filename, voice: true },
      });
      words = '';
      assert.equal((await ask()).transcriptNote, 'Scribe returned an empty transcript');
      assert.equal(kept(), 1, `${field} ${raw}: kept in the store`);
      assert.deepEqual(outside(), before, `${field} ${raw}: kept`);
      now += 15 * MINUTE;
      words = 'bom dia';
      assert.equal((await ask()).transcript, 'bom dia');
      assert.equal(kept(), 0, `${field} ${raw}: removed from the store`);
      assert.deepEqual(outside(), before, `${field} ${raw}: removed`);
    }
  }
});

test('no key is no ask: with a key the next try has the words', async (t) => {
  let key = '';
  const b = box(t, { rule: null, apiKey: () => key });
  assert.match(describeAttachments([await b.note()]), /not transcribed: no key\]$/);
  key = 'k-test';
  assert.equal((await b.note()).transcript, 'words from the other service');
});

test('at the time limit voice-text is told to stop, and its own reason is given', async (t) => {
  const b = box(t, {
    command: `trap 'echo "NOT TRANSCRIBED: ${NO_ANSWER}"; exit 3' TERM\nwhile :; do sleep 0.05; done`,
    transcribeTimeoutMs: 1000,
  });
  const started = Date.now();
  const r = await b.note();
  assert.ok(Date.now() - started >= 1000, 'not before the limit');
  assert.ok(describeAttachments([r]).endsWith(`not transcribed: ${NO_ANSWER}]`), describeAttachments([r]));
  assert.equal(b.scribeCalls, 0);
});

test('a voice-text that does not stop when told is ended, so later messages are not held', { timeout: 20000 }, async (t) => {
  const b = box(t, { command: 'trap "" TERM\nwhile :; do sleep 0.05; done', transcribeTimeoutMs: 300, voiceTextGraceMs: 300 });
  const r = await b.note();
  assert.match(describeAttachments([r]), /not transcribed: voice-text gave no answer that can be used\]$/);
});

// The program a wrapper runs is its child and holds the same output pipe. The
// stop reaches the wrapper alone.
for (const [name, command, transcribeTimeoutMs, voiceTextGraceMs] of [
  ['a wrapper that ends at the stop', 'sleep 20', 300, 300],
  ['a wrapper with more time', '/bin/sleep 20', 2500, 500],
  ['a wrapper that has to be killed', 'trap "" TERM\nsleep 20\nsleep 20', 300, 300],
]) {
  test(`${name}, and its program lives on with the pipe: the note is given up all the same`, { timeout: 60000 }, async (t) => {
    const b = box(t, { command, transcribeTimeoutMs, voiceTextGraceMs });
    const started = Date.now();
    const r = await b.note();
    const ms = Date.now() - started;
    assert.ok(ms >= transcribeTimeoutMs && ms < 12000, `the note waited ${ms} ms`);
    assert.match(describeAttachments([r]), /not transcribed: voice-text gave no answer that can be used\]$/);
    assert.equal(b.scribeCalls, 0);
  });
}

test('voice-text ends with the words and leaves a program behind that holds the pipe: the words arrive', { timeout: 60000 }, async (t) => {
  const b = box(t, { command: `sleep 20 &\n${HEARD}` });
  const started = Date.now();
  assert.equal((await b.note()).transcript, 'bom dia, são 15 caixas');
  assert.ok(Date.now() - started < 12000, 'not held until that program ends');
});

test('nothing of a note is logged: not its words, its path, nor what voice-text printed', async (t) => {
  const heard = box(t);
  await heard.note();
  const failed = box(t, { command: 'echo "NOT TRANSCRIBED: SECRET-REASON $1"; exit 3' });
  await failed.note();
  for (const b of [heard, failed]) {
    for (const line of b.lines) {
      for (const secret of [PHONE, 'wamid.', b.dir, 'caixas', 'SECRET-REASON']) assert.ok(!line.includes(secret), `logged ${secret}: ${line}`);
    }
  }
  assert.ok(failed.lines.some((l) => /not transcribed \(voice-text exit 3\)/.test(l)), failed.lines.join('\n'));
});

test('the adapter itself: a voice note reaches the mayor with its words', { timeout: 60000 }, async (t) => {
  const r = await rig({ extra: { WHATSAPP_MEDIA_MIN_FREE_BYTES: '0' } });
  t.after(() => r.close());
  // The city and the home are the same directory in this rig.
  writeCommand(path.join(r.dir, '.local', 'bin', 'voice-text'), HEARD);
  fs.writeFileSync(path.join(r.dir, 'CLAUDE.md'), RULE);
  r.gw.media.set('m-voice', { bytes: OGG, mime: 'audio/ogg; codecs=opus' });
  r.start();
  r.gw.addDelivery({
    wa_id: PHONE,
    message: {
      from: PHONE, id: 'wamid.WHOLE', timestamp: String(Math.floor(r.clock.now() / 1000)), type: 'audio',
      audio: { id: 'm-voice', mime_type: 'audio/ogg; codecs=opus', sha256: crypto.createHash('sha256').update(OGG).digest('base64'), voice: true },
    },
  });
  await waitFor(() => r.gc.pastes.length === 1, { what: 'the message to the mayor' });
  assert.match(r.gc.pastes[0].text, /\[voice note transcript: .+\]\nbom dia, são 15 caixas/);
});

test('the adapter itself: a message held for long asks for its words twice, over restarts, and lands once with them', { timeout: 120000 }, async (t) => {
  const r = await rig({ extra: { WHATSAPP_MEDIA_MIN_FREE_BYTES: '0' } });
  t.after(() => r.close());
  let free = false;
  r.gc.messageReceipts = true;
  r.gc.dedupFanout = true;
  r.gc.policy = () => (free ? { logPaste: true } : { verdict: 'held', paste: false, deliveredBytes: 0 });
  const command = path.join(r.dir, '.local', 'bin', 'voice-text');
  writeCommand(command, `if ${SECOND_RUN}; then ${HEARD}; else echo 'NOT TRANSCRIBED: ${NO_ANSWER}'; exit 3; fi`);
  const runs = () => fs.readFileSync(`${command}.runs`, 'utf8').trim().split('\n').length;
  fs.writeFileSync(path.join(r.dir, 'CLAUDE.md'), RULE);
  r.gw.media.set('m-voice', { bytes: OGG, mime: 'audio/ogg; codecs=opus' });
  r.start();
  r.gw.addDelivery({
    wa_id: PHONE,
    message: {
      from: PHONE, id: 'wamid.HELD', timestamp: String(Math.floor(r.clock.now() / 1000)), type: 'audio',
      audio: { id: 'm-voice', mime_type: 'audio/ogg; codecs=opus', sha256: crypto.createHash('sha256').update(OGG).digest('base64'), voice: true },
    },
  });
  // gc's answer to the newest try is in. More lines can follow it at once.
  const answered = () => {
    const kinds = r.journal().map((line) => line.t);
    return kinds.lastIndexOf('accepted') > kinds.lastIndexOf('posted');
  };
  await waitFor(() => r.gc.posts.length === 1 && answered(), { what: 'the first try' });
  const minutes = async (n) => {
    for (let i = 0; i < n; i++) {
      const before = r.gc.posts.length;
      r.clock.advance(MINUTE);
      await waitFor(() => r.gc.posts.length > before, { what: `a try after minute ${i + 1} of ${n}` });
      // The next try counts from gc's answer, so the clock stands until that is in.
      await waitFor(answered, { what: 'gc\'s answer' });
    }
  };
  await minutes(5);
  await r.restart();
  await minutes(5);
  assert.equal(runs(), 1, 'one ask in ten minutes');
  assert.ok(r.gc.posts.at(-1).text.endsWith(`not transcribed: ${NO_ANSWER}]`), r.gc.posts.at(-1).text);
  await minutes(7);
  assert.equal(runs(), 2);
  await r.restart();
  await minutes(3);
  free = true;
  await minutes(1);
  await waitFor(() => r.gc.pastes.length === 1, { what: 'the message to the mayor' });
  assert.match(r.gc.pastes[0].text, /\[voice note transcript: .+\]\nbom dia, são 15 caixas/);
  const posts = r.gc.posts.length;
  await r.pump(30 * MINUTE, { stepMs: MINUTE });
  assert.deepEqual([r.gc.posts.length, r.gc.pastes.length, runs()], [posts, 1, 2], 'landed: no try, no ask');
});
