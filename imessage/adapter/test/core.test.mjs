import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fixture } from './fake.mjs';

const start = async f => (await import('../core.mjs')).createAdapter(f.options);
const msg = (patch = {}) => ({ chat: 'direct', key: 'one', text: 'fixture payload', ...patch });
const group = { chat: 'group', kind: 'group', members: ['fixture-founder', 'external-test'] };
async function setup(t, policy, patch) {
  const f = fixture(t, policy);
  const a = await start(f);
  f.row(patch);
  await a.poll();
  return { f, a };
}

test('journal and posted boundary precede gc, only delivered settles, restart reads receipt', async t => {
  const f = fixture(t);
  const post = f.gc.post;
  f.gc.post = async turn => {
    await post(turn);
    return { delivery: { status: 'pending', receipt_id: 'fixture-receipt' } };
  };
  const a = await start(f);
  f.row();
  await a.poll();
  const [{ turn, saved }] = f.posts;
  assert.equal(saved.journal[turn.dedup_key].state, 'posted');
  assert.equal(f.read('state').journal[turn.dedup_key].state, 'pending');
  assert.match(turn.text, /reply-current/);
  assert.equal(turn.actor.id, f.policy.founders[0]);
  const b = await start(f);
  await b.poll();
  assert.equal(f.read('state').journal[turn.dedup_key].state, 'done');
  await (await start(f)).poll();
  assert.equal(f.posts.length, 1);
});

test('lost gc response holds without a second handover and no_route is dead', async t => {
  const f = fixture(t);
  let calls = 0;
  f.gc.post = async () => {
    if (++calls === 1) throw Error('lost');
    return { delivery: { status: 'no_route' } };
  };
  f.row();
  await (await start(f)).poll();
  f.row({ chat: 'unknown', text: 'unopened' });
  const b = await start(f);
  await b.poll();
  assert.equal(calls, 2);
  assert.equal(b.status().held.length, 1);
  assert.equal(b.status().dead.length, 1);
});

test('pin gates every reader and doctor, arm gates sends, non-Mac is red', async t => {
  const f = fixture(t);
  fs.unlinkSync(path.join(f.dir, 'pin.json'));
  let calls = 0;
  const inspect = f.reader.inspect;
  f.reader.inspect = () => { calls++; return inspect(); };
  await assert.rejects(start(f), /pin/);
  assert.equal(calls, 0);
  f.write('pin', f.pin);
  f.options.platform = 'linux';
  const off = await start(f);
  assert.equal((await off.doctor()).platform, 'red');
  assert.equal(calls, 0);
  f.options.platform = 'darwin';
  const a = await start(f);
  f.row();
  await a.poll();
  fs.unlinkSync(path.join(f.dir, 'arm.json'));
  await assert.rejects(a.send(msg()), /arm/);
  fs.unlinkSync(path.join(f.dir, 'pin.json'));
  await assert.rejects(a.poll(), /pin/);
  await assert.rejects(a.doctor(), /pin/);
  assert.equal(f.sent.length, 0);
});

test('closed text stays private, groups require actual founder, outside approvals bind one intent', async t => {
  const { f, a } = await setup(t, {}, { ...group, sender: 'external-test', text: 'closed secret' });
  assert.doesNotMatch(JSON.stringify(f.posts), /closed secret/);
  await assert.rejects(a.send(msg({ chat: 'group' })), /closed/);
  await assert.rejects(a.open('group', 'decision'), /direct/);
  f.row(group);
  await a.poll();
  await assert.rejects(a.send(msg({ chat: 'group' })), /word/);
  const req = msg({ chat: 'group', word: 'decision' });
  await a.send(req);
  f.tick();
  await assert.rejects(a.send({ ...req, key: 'two', text: 'different' }), /word/);
  await assert.rejects(a.send({ ...req, key: 'three' }), /word/);
  await assert.rejects(a.send({ ...req, text: 'different' }), /conflict/);
  assert.equal(f.sent.length, 1);
  const [intent] = f.sent[0].saved.sends;
  assert.equal(intent.word, req.word);
  assert.equal(intent.state, 'intent');
  assert.match(intent.hash, /^[a-f0-9]{64}$/);
});

test('fresh membership must agree, missing members never qualify as inside', async t => {
  const { f, a } = await setup(t, {}, { ...group, members: ['fixture-founder', 'member-test'] });
  f.targets.set('group', { ...f.targets.get('group'), ...group });
  await assert.rejects(a.send(msg({ chat: 'group' })), /membership/);
  f.row({ ...group, members: [] });
  await a.poll();
  await assert.rejects(a.send(msg({ chat: 'group', word: 'decision' })), /closed|membership/);
  assert.equal(f.sent.length, 0);
});

test('first contact requires its own word, plain text, daytime, then an answer', async t => {
  const { f, a } = await setup(t);
  await a.open('internal', 'open-ref');
  const first = msg({ chat: 'internal', word: 'first' });
  await assert.rejects(a.send({ ...first, word: undefined }), /word/);
  for (const text of ['https://example.invalid', 'www.example.invalid', 'a.example.invalid/foo'])
    await assert.rejects(a.send({ ...first, text }), /link/);
  await assert.rejects(a.send({ ...first, text: undefined, file: { type: 'text/plain', data: 'eA==' } }), /file/);
  await a.send(first);
  f.tick();
  await assert.rejects(a.send({ ...first, key: 'later', word: 'later' }), /answer/);
  f.row({ chat: 'internal', sender: 'member-test', members: ['member-test'], text: 'answer' });
  await a.poll();
  await a.send(msg({ chat: 'internal', key: 'later' }));
  assert.equal(f.sent.length, 2);
});

for (const cap of ['day', 'chatHour', 'gapMs', 'firstDay', 'firstWeek', 'from', 'until']) {
  test('cap ' + cap + ' holds once without a timed send', async t => {
    const { f, a } = await setup(t, { [cap]: cap === 'gapMs' ? 9000 : cap === 'from' ? 14 : cap === 'until' ? 8 : 1 });
    const first = cap.startsWith('first');
    if (first || ['from', 'until'].includes(cap)) await a.open('other', 'ref-open');
    if (first) await a.open('third', 'ref-next');
    if (first) await a.send(msg({ chat: 'third', word: 'ref-one' }));
    else if (!['from', 'until'].includes(cap)) await a.send(msg());
    f.tick();
    const request = msg({ key: 'next', text: 'second', chat: first || ['from', 'until'].includes(cap) ? 'other' : 'direct', word: 'ref-two' });
    for (let i = 0; i < 2; i++) await assert.rejects(a.send(request), /held/);
    assert.equal(a.status().held.length, 1);
    assert.equal(f.alerts.length, 1);
    f.tick(90000000);
    await a.poll();
    assert.ok(f.sent.length <= 1);
  });
}

test('no broadcast and no second send on concurrent or restarted retry', async t => {
  const { f, a } = await setup(t);
  f.row(group);
  await a.poll();
  await Promise.all([a.send(msg()), a.send(msg())]);
  const b = await start(f);
  await b.send(msg());
  await assert.rejects(b.send(msg({ key: 'new' })), /catching-up/);
  await b.poll();
  f.tick();
  await assert.rejects(b.send(msg({ chat: 'group', key: 'two', word: 'ref' })), /broadcast/);
  assert.equal(f.sent.length, 1);
  assert.equal(f.sent[0].request.service, 'iMessage');
});

for (const found of [true, false]) {
  test('crash after handoff reconciles once, row found = ' + found, async t => {
    const { f, a } = await setup(t);
    await a.send(msg());
    f.write('state', f.sent[0].saved);
    if (!found) f.rows.length = 0;
    const b = await start(f);
    await b.poll();
    assert.equal((await b.send(msg())).state, found ? 'delivered' : 'unsure');
    if (!found) {
      await b.resolve('one', 'sent');
      assert.equal((await b.send(msg())).state, 'sent');
    }
    assert.equal(f.sent.length, 1);
  });
}

test('unsure limit latches once and forbids further sends across restart', async t => {
  const f = fixture(t);
  f.options.sender = () => {};
  const a = await start(f);
  f.row();
  await a.poll();
  for (const key of ['k1', 'k2']) {
    assert.equal((await a.send(msg({ key }))).state, 'unsure');
    f.tick();
  }
  const b = await start(f);
  await assert.rejects(b.send(msg()), /wire/);
  assert.equal(f.alerts.length, 1);
  assert.ok(fs.existsSync(path.join(f.dir, 'tripwire.json')));
  assert.equal((await b.doctor()).wire, 'red');
});

for (const [reason, patch] of Object.entries({
  account: { account: 'foreign' }, line: { line: 'foreign' }, green: { mine: true, service: 'SMS' },
  failed: { mine: true, error: 9 }, old: { at: 1 }, edit: { event: 'edit', id: 11 },
})) {
  test('trip on ' + reason + ' without forwarding', async t => {
    const { f, a } = await setup(t);
    f.row({ ...patch, text: 'must stay private' });
    await a.poll();
    await assert.rejects(a.send(msg()), /wire/);
    assert.equal(f.alerts.length, 1);
    assert.equal(f.posts.length, 1);
    assert.doesNotMatch(JSON.stringify([f.alerts, f.read('state')]), /must stay private/);
    f.row({ text: 'after' });
    await a.poll();
    assert.equal(f.posts.length, ['failed', 'green'].includes(reason) ? 2 : 1);
  });
}

test('generation change and cursor rewind stop before scanning', async t => {
  for (const change of [{ generation: 'replaced' }, { newest: 0 }]) {
    const { f, a } = await setup(t);
    const count = f.queries.length;
    Object.assign(f.meta, change);
    await a.poll();
    assert.equal(f.queries.length, count);
    await assert.rejects(a.send(msg()), /wire/);
  }
});

test('floor, recovery and history stay bounded to opened chats, edits dedup, stop closes', async t => {
  const { f, a } = await setup(t);
  assert.equal(f.queries[0][1].after, null);
  const base = f.row({ text: 'newer' });
  await a.poll();
  f.history.push({ ...base, event: 'edit', text: 'edited', revision: 'rev' });
  const b = await start(f);
  await b.poll();
  await b.read('direct');
  const history = f.queries.filter(([kind]) => kind === 'history');
  assert.ok(history.length >= 2);
  assert.ok(history.every(([, q]) => q.chat === 'direct' && q.after === 101 && q.since >= Date.parse(f.pin.minute)));
  assert.equal(f.posts.filter(p => p.turn.text.includes('edited')).length, 1);
  f.row({ text: '  Unsubscribe ' });
  await b.poll();
  await assert.rejects(b.send(msg()), /closed/);
  await assert.rejects(b.read('direct'), /closed/);
  assert.equal(f.alerts.length, 1);
});

test('proof is on demand after warmup, reply follows the recorded id, status and alerts redact', async t => {
  const { f, a } = await setup(t);
  await assert.rejects(a.send({ proof: true, key: 'proof' }), /warm/);
  f.tick(9001);
  await a.send({ proof: true, key: 'proof' });
  f.row({ text: 'reply' });
  await a.poll();
  assert.ok(a.status().proof.answered);
  f.tick();
  await a.send(msg({ chat: undefined, to: f.posts[0].turn.provider_message_id }));
  assert.doesNotMatch(JSON.stringify([a.status(), await a.doctor(), f.alerts]), /fixture-founder|line-0000|fixture payload|fixture place|test-account/);
});

test('inbound files, reactions and unsends are represented without a path supplied by the sender', async t => {
  const { f, a } = await setup(t);
  f.row({ files: [{ type: 'text/plain', data: 'eA==', name: '../../outside' }] });
  f.row({ event: 'reaction', target: 'id-102', text: '🫧' });
  f.row({ event: 'unsend', target: 'id-102', text: '' });
  await a.poll();
  assert.ok(f.posts[1].turn.text.includes(path.join(f.dir, 'media')));
  assert.match(f.posts[2].turn.text, /reaction.*id-102/);
  assert.match(f.posts[3].turn.text, /unsend.*id-102/);
});

test('corrupt or lost state cannot silently reset the ledger', async t => {
  const { f } = await setup(t);
  f.write('state', {});
  await assert.rejects(start(f), /state/);
  fs.unlinkSync(path.join(f.dir, 'state.json'));
  await assert.rejects(start(f), /state/);
});
