import test from 'node:test';
import assert from 'node:assert/strict';
import { createAdapter } from '../core.mjs';
import { fixture } from './fake.mjs';

async function opened(t, patch = {}) {
  const f = fixture(t);
  const a = createAdapter(f.options);
  f.row(patch);
  await a.poll();
  return { f, a };
}
const request = { key: 'q', chat: 'direct', text: 'fixture payload' };

test('a stop waiting between polls preempts the send', async t => {
  const { f, a } = await opened(t);
  f.row({ text: 'stop' });
  await assert.rejects(a.send(request), /closed|catching-up/);
  assert.equal(f.sent.length, 0);
});

test('a reply cannot cross chats or name an unknown turn', async t => {
  const { f, a } = await opened(t);
  await assert.rejects(a.send({ ...request, replyId: 'absent' }), /reply/);
  f.row({ chat: 'another' });
  await a.poll();
  await assert.rejects(a.send({ ...request, replyId: f.posts.at(-1).turn.provider_message_id }), /reply/);
  assert.equal(f.sent.length, 0);
});

test('refuse a stale direct target on another account and a stale group copy', async t => {
  for (const kind of ['dm', 'group']) {
    const { f, a } = await opened(t, { kind });
    f.targets.get('direct').account = 'unrelated';
    await assert.rejects(a.send(request), /target/);
    assert.equal(f.sent.length, 0);
  }
});

test('preflight account, process and generation are checked again before handoff', async t => {
  for (const change of [{ account: 'wrong' }, { running: false }, { generation: 'replacement' }, { epoch: 'reboot' }]) {
    const { f, a } = await opened(t);
    f.reader.target = id => {
      Object.assign(f.meta, change);
      return f.targets.get(id);
    };
    await assert.rejects(a.send(request));
    assert.equal(f.sent.length, 0);
  }
});

test('watched first send stands alone for the entire local day even after rearming', async t => {
  const { f, a } = await opened(t);
  f.write('arm', { ...f.arm, mode: 'watched' });
  await a.send({ ...request, word: f.arm.word });
  f.tick();
  f.write('arm', f.arm);
  await assert.rejects(a.send({ ...request, key: 'second' }), /watched/);
  assert.equal(f.sent.length, 1);
});

test('no readable account refuses even with a fresh founder confirmation', async t => {
  const { f, a } = await opened(t);
  delete f.meta.account;
  delete f.meta.line;
  f.meta.epoch = 'after-boot';
  await assert.rejects(a.send(request), /restart/);
  f.write('arm', { ...f.arm, epoch: f.meta.epoch });
  await assert.rejects(a.send(request), /account/);
  await assert.rejects(a.send({ ...request, word: f.arm.word }), /account/);
  assert.equal(f.sent.length, 0);
});

test('outgoing file digest is bound, one attachment under the same key', async t => {
  const { f, a } = await opened(t);
  const file = { type: 'text/plain', data: 'eA==' };
  const send = { chat: 'direct', file, key: 'file' };
  await assert.rejects(a.send({ ...send, file: { ...file, type: 'bad' } }), /file/);
  await a.send(send);
  await a.send(send);
  await assert.rejects(a.send({ ...send, file: { ...file, data: 'eQ==' } }), /conflict/);
  assert.equal(f.sent.length, 1);
});

test('multiple late rows make one notice and no text is retained', async t => {
  const { f, a } = await opened(t);
  f.row({ text: 'ancient secret' });
  f.row({ text: 'ancient secret' });
  f.tick(9 * 86400000);
  await a.poll();
  assert.equal(f.posts.length, 2);
  assert.doesNotMatch(JSON.stringify(f.read('state')), /ancient secret/);
  assert.match(f.posts[1].turn.text, /Late messages: 2/);
});

test('signed out, version drift and denied permissions hold every send', async t => {
  for (const patch of [{ account: null }, { version: 'new-build' }, { scripting: false }, { store: false }]) {
    const { f, a } = await opened(t);
    Object.assign(f.meta, patch);
    await assert.rejects(a.send(request));
    assert.equal(f.sent.length, 0);
  }
});

test('inbound wrong account on a mutation never gets a history turn', async t => {
  const { f } = await opened(t);
  const r = f.row({ text: 'arrived' });
  f.history.push({ ...r, account: 'wrong', event: 'edit', text: 'old secret' });
  const b = createAdapter(f.options);
  await b.poll();
  assert.equal(b.status().state, 'refused');
  assert.doesNotMatch(JSON.stringify(f.posts), /old secret/);
});
