// door-file.test.js — a clients' line: a file and a reaction to a person outside.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';

import { ANA } from './clients-rig.js';
import { SAYS, doorLine } from './door-rig.js';

const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
// --- send-file and react -----------------------------------------------------------

test('send-file: one file out of the media folder, with its caption', async (t) => {
  const r = await doorLine(t);
  r.media();
  await r.ready();
  const file = path.join(r.files, 'price list.png');
  fs.writeFileSync(file, PNG);
  fs.writeFileSync(path.join(r.files, 'words.txt'), 'Our prices\n');
  const got = await r.run('send-file', { chat: 'p-1234', file, caption_file: path.join(r.files, 'words.txt') });
  assert.deepEqual([got.exit, got.out], [0, ['sent 15:00:00Z dest=p-1234']]);
  assert.deepEqual([r.gw.sends[0].type, r.gw.sends[0].media.caption, r.gw.uploadCalls[0].name], ['image', 'Our prices', 'price list.png']);
  assert.ok(r.gw.uploadCalls[0].bytes.equals(PNG));
  const mine = r.rows(await r.read()).at(-1);
  assert.deepEqual([mine.who, mine.text, mine.holds, mine.file_name], ['assistant', 'Our prices', 'picture', 'price list.png']);
  assert.match((await r.run('send-file', { chat: 'p-1234', file })).text, /^sent/, 'without the caption it is another message');
  assert.match((await r.run('send-file', { chat: 'p-1234', file })).text, /this same file went to this chat/);
});

test('send-file: nothing from outside the media folder, no key, no bad caption; and a refusal uploads nothing', async (t) => {
  const r = await doorLine(t);
  r.media();
  await r.ready();
  const put = (name, bytes = PNG) => { const f = path.join(r.files, name); fs.writeFileSync(f, bytes); return f; };
  const good = put('a.png');
  const outside = path.join(path.dirname(r.files), 'plan.png');
  fs.writeFileSync(outside, PNG);
  fs.symlinkSync(outside, path.join(r.files, 'link.png'));
  for (const [body, says] of [
    [{ file: outside }, /outside the media folder/], [{ file: path.join(r.files, 'link.png') }, /outside the media folder/], [{ file: path.join(r.files, 'none.png') }, /no such file/],
    [{ file: 'a.png' }, /absolute/], [{ file: put('id_a.png') }, /secret\/key filename/], [{ file: put('b.pdf') }, /does not match/],
    [{ file: good, caption_file: outside }, /outside the media folder/], [{ file: good, caption_file: put('c.txt', '*bold*') }, /bold, italic/],
    [{ file: good, caption_file: put('d.txt', 'x'.repeat(1025)) }, /1025 characters.*1024/]]) {
    const got = await r.run('send-file', { chat: 'p-1234', ...body });
    assert.equal(got.exit, 2, got.text);
    assert.match(got.text, says);
    assert.match(got.text, /\(nothing sent\)/);
  }
  r.refused.set(ANA.id, 'office_chat');
  assert.deepEqual((await r.run('send-file', { chat: 'p-1234', file: good })).out, [SAYS.office_chat]);
  r.refused.clear();
  r.says(ANA, 'one more thing');
  assert.match((await r.run('send-file', { chat: 'p-1234', file: good })).text, /no read has shown you/);
  assert.equal(r.gw.uploadCalls.length + r.gw.sends.length, 0);
});

test('send-file: a line that comes in while the file goes up holds it back, and an upload that fails sends nothing', async (t) => {
  const r = await doorLine(t);
  r.media();
  await r.ready();
  const file = path.join(r.files, 'a.png');
  fs.writeFileSync(file, PNG);
  const real = r.line.gateway.upload;
  r.line.gateway.upload = async (...args) => { const got = await real(...args); r.says(ANA, 'never mind'); return got; };
  assert.match((await r.run('send-file', { chat: 'p-1234', file })).text, /no read has shown you/);
  r.line.gateway.upload = real;
  await r.read();
  r.gw.uploadFailures = [502];
  const got = await r.run('send-file', { chat: 'p-1234', file });
  assert.deepEqual([got.exit, /could not be handed to WhatsApp.*nothing sent/.test(got.text)], [3, true], got.text);
  assert.equal(r.gw.sends.length + r.gw.reads.length, 0);
  assert.equal((await r.run('send-file', { chat: 'p-1234', file })).exit, 0);
});

test('react: one that was cut off is known before the next is decided, and one that nobody knows of says what holds for it', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  const react = (emoji) => r.run('react', { chat: 'p-1234', id: 'wamid.in.1', emoji });
  r.gw.sendBehaviour = ['taken', 'ok'];
  assert.equal((await react('like')).exit, 5);
  assert.match((await react('off')).text, /what you sent them at 15:00Z did go out: run gc whatsapp read .* first \(nothing sent\)/);
  assert.match((await react('like')).text, /^already reacted/, 'and with that it is told');
  assert.match((await react('off')).text, /^reaction removed/);
  r.gw.sendBehaviour = ['unknown', 'ok'];
  const got = await react('love');
  assert.equal(got.exit, 5);
  assert.match(got.text, /^UNSURE: WhatsApp did not say whether it took the reaction/);
  assert.doesNotMatch(got.text, /--again/);
});

test('react: a name or the sign itself on a line of theirs, once, and off again', async (t) => {
  const r = await doorLine(t);
  await r.ready();
  const react = (id, emoji) => r.run('react', { chat: 'p-1234', id, emoji });
  assert.deepEqual((await react('wamid.in.1', 'like')).out, ['reacted 👍 to wamid.in.1 15:00:00Z dest=p-1234']);
  assert.deepEqual(r.gw.sends[0].reaction, { message_id: 'wamid.in.1', emoji: '👍' });
  assert.equal(await r.state(), 'quiet');
  const twice = await react('wamid.in.1', '👍');
  assert.deepEqual([twice.exit, twice.out], [0, ['already reacted 👍 to wamid.in.1 (nothing done); dest=p-1234']]);
  assert.deepEqual((await react('wamid.in.1', 'off')).out, ['reaction removed from wamid.in.1 15:00:00Z dest=p-1234']);
  assert.equal(r.gw.sends[1].reaction.emoji, '');
  assert.match((await react('wamid.in.1', 'off')).text, /^no reaction of yours is on that message/);
  assert.equal((await react('wamid.in.1', '❤')).exit, 0, 'the heart without its second sign');
  await r.send('Ten euros.');
  for (const [id, emoji, says] of [['wamid.in.1', '🦓', /react takes one of/], ['wamid.in.1', undefined, /react takes one of/], ['wamid.in.9', 'like', /no message with exactly that id/], [undefined, 'like', /no message with exactly that id/], ['wamid.out.4', 'like', /that message is your own/]]) {
    const got = await react(id, emoji);
    assert.equal(got.exit, 2, got.text);
    assert.match(got.text, says);
  }
  assert.equal(r.gw.sends.length, 4);
});
