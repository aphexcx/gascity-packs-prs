import test from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import fs from 'node:fs';
import { DatabaseSync } from 'node:sqlite';
import { createAdapter } from '../core.mjs';
import { program } from '../door/program.mjs';
import { hash, storage } from '../state.mjs';
import { fixture } from './fake.mjs';
import { chosen, testBuild } from './program.mjs';

// Every store but a new one has held an old chat before the first look.
const used = ({ chat, add }) => {
  const old = chat('old-target', 'old-account');
  add(old, 'never read', { at: 1, account: 'old-account' });
  return old;
};
async function prepare(t, seed = used) {
  const { createDoor } = await import('../door/reader.mjs');
  const f = fixture(t);
  const dbFile = path.join(f.dir, 'made-up.sqlite');
  const db = new DatabaseSync(dbFile);
  db.exec('PRAGMA synchronous=OFF');
  t.after(() => db.close());
  db.exec(
    'CREATE TABLE chat (id INTEGER PRIMARY KEY AUTOINCREMENT, guid, display_name, account_login, account_id, last_addressed_handle, service_name, style INTEGER);' +
    'CREATE TABLE handle (id TEXT); CREATE TABLE chat_handle_join (chat_id INTEGER, handle_id INTEGER);' +
    'CREATE TABLE chat_message_join (chat_id INTEGER, message_id INTEGER);' +
    'CREATE TABLE message (id INTEGER PRIMARY KEY AUTOINCREMENT, guid, date INTEGER, text, service, is_from_me INTEGER, handle_id INTEGER, error INTEGER, is_sent INTEGER, is_delivered INTEGER, date_edited INTEGER, date_retracted INTEGER, associated_message_guid, associated_message_type INTEGER, associated_message_emoji, thread_originator_guid, account, destination_caller_id, attributedBody BLOB, message_summary_info BLOB, is_audio_message INTEGER);' +
    'CREATE TABLE attachment (filename, mime_type, total_bytes INTEGER, transfer_name, uti, is_sticker INTEGER, user_info BLOB); CREATE TABLE message_attachment_join (message_id INTEGER, attachment_id INTEGER);');
  const handle = f.policy.founders[0];
  db.prepare('INSERT INTO handle VALUES (?)').run(handle);
  const accountID = 'iMessage;+;' + f.pin.account;
  f.pin.accountID = accountID;
  f.write('pin', f.pin);
  delete f.policy.proofChat;
  f.write('policy', f.policy);
  f.write('arm', { ...f.arm, accountID, mode: 'watched' });
  function chat(guid, account = f.pin.account, kind = 45) {
    const id = db.prepare('INSERT INTO chat VALUES(NULL,?,?,?,?,?,?,?)')
      .run(guid, 'invented', account, accountID, f.pin.line, 'iMessage', kind).lastInsertRowid;
    db.prepare('INSERT INTO chat_handle_join VALUES(?,1)').run(id);
    return id;
  }
  function add(id, text, { mine = false, at = f.now(), service = 'iMessage', error = 0,
    account = f.pin.account, line = f.pin.line } = {}) {
    const date = BigInt(at - Date.UTC(2001, 0, 1)) * 1000000n;
    const guid = 'row-' + (++f.meta.newest);
    const mid = db.prepare('INSERT INTO message VALUES(NULL,?,?,?,?,?,1,?,1,1,0,0,NULL,0,NULL,NULL,?,?,NULL,NULL,0)')
      .run(guid, date, text, service, +mine, error, account, line).lastInsertRowid;
    db.prepare('INSERT INTO chat_message_join VALUES(?,?)').run(id, mid);
    return mid;
  }
  const old = seed({ chat, add, db });
  const script = {
    inspect: () => ({ ...f.meta, accountID }),
    send: request => {
      f.sent.push(request);
      add(Number(request.chat), request.text ?? null, { mine: true });
    },
  };
  const options = { program: chosen({ dbFile, script }), build: () => f.meta.version,
    disk: storage(f.dir, { settingsOnly: true }), dir: f.dir, mediaRoot: f.dir, waitMs: 0 };
  function restart() {
    const door = createDoor(options);
    return { door, a: createAdapter({ ...f.options, ...door }) };
  }
  const { a, door } = restart();
  await a.poll();
  assert.equal(f.posts.length, 0);
  return { f, db, dbFile, add, chat, old, a, door, script, restart, options };
}

const send = id => ({ chat: String(id), key: 'test-key', text: 'private payload', word: 'arm-test' });

test('normal arm cannot skip the first witnessed native reply', async t => {
  const { f, chat, add, a } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  f.write('arm', { ...f.arm, accountID: f.pin.accountID });
  await assert.rejects(a.send(send(id)), /watched/);
  assert.equal(f.sent.length, 0);
});

test('same initial batch cannot project a body dated before its first message', async t => {
  const { f, chat, add, a } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  add(id, 'forbidden', { at: f.now() - 60000 });
  await a.poll();
  assert.equal(a.status().state, 'refused');
  assert.doesNotMatch(JSON.stringify(f.posts), /forbidden/);
});

test('new chat and message on the pinned identity, read-only receipt and no duplicate after restart', async t => {
  const { f, add, chat, a, restart } = await prepare(t);
  const fresh = chat('fresh-target');
  add(fresh, f.policy.opening);
  await a.poll();
  assert.equal(f.posts.length, 1);
  assert.equal((await a.send(send(fresh))).state, 'delivered');
  assert.equal(f.sent[0].guid, 'fresh-target');
  assert.equal(f.sent[0].account, f.pin.account);
  assert.equal(f.sent[0].service, 'iMessage');
  const b = restart().a;
  await b.poll();
  await b.send(send(fresh));
  assert.equal(f.sent.length, 1);
  assert.equal(f.posts.length, 1);
});

for (const kind of [45, 43]) {
  test('fresh inbound cannot authorize pre-floor chat style ' + kind, async t => {
    const { f, old, db, add, a } = await prepare(t);
    db.prepare('UPDATE chat SET account_login=?,style=? WHERE ROWID=?').run(f.pin.account, kind, old);
    add(old, f.policy.opening);
    await a.poll();
    await assert.rejects(a.send(send(old)));
    assert.equal(f.sent.length, 0);
  });
}

for (const reason of ['absent', 'wrong', 'ambiguous', 'stopped', 'other-chat-account']) {
  test('refuses unverified live binding ' + reason, async t => {
    const { f, chat, add, a, db, script } = await prepare(t);
    const id = chat('new-target');
    add(id, f.policy.opening);
    await a.poll();
    if (reason === 'absent') script.inspect = () => ({ ...f.meta, account: undefined });
    if (reason === 'wrong') f.meta.account = 'other-account';
    if (reason === 'ambiguous') chat('new-target');
    if (reason === 'stopped') f.meta.running = false;
    if (reason === 'other-chat-account') db.exec("UPDATE chat SET account_id='different'");
    await assert.rejects(a.send(send(id)));
    assert.equal(f.sent.length, 0);
  });
}

for (const [name, options] of Object.entries({
  'old date': { at: 1 }, 'wrong account': { account: 'old-account' },
  'wrong line': { line: 'other-line' }, green: { service: 'SMS', mine: true },
  error: { mine: true, error: 4 },
})) {
  test('store trips without passing on ' + name, async t => {
    const { f, chat, add, a } = await prepare(t);
    const id = chat('fresh');
    add(id, f.policy.opening);
    await a.poll();
    add(id, 'hidden row', options);
    await a.poll();
    assert.equal(a.status().state, 'refused');
    assert.equal(f.posts.length, 1);
    assert.doesNotMatch(JSON.stringify(f.read('state')), /hidden row/);
    await assert.rejects(a.send(send(id)));
    assert.equal(f.sent.length, 0);
  });
}

test('a different stored native account ID blocks the turn despite matching display fields', async t => {
  const { f, chat, add, a, db } = await prepare(t);
  const id = chat('fresh');
  db.prepare("UPDATE chat SET account_id='foreign-native' WHERE ROWID=?").run(id);
  add(id, f.policy.opening);
  await a.poll();
  assert.equal(a.status().state, 'refused');
  assert.equal(f.posts.length, 0);
});

test('a delayed delivery error trips even when the row number does not change', async t => {
  const { f, chat, add, a, db } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  await a.send(send(id));
  await a.poll();
  db.exec('UPDATE message SET error=4 WHERE is_from_me=1');
  await a.poll();
  assert.equal(a.status().state, 'refused');
  assert.equal(f.alerts.length, 1);
});

test('an edit to stop cannot slip between polls without advancing the cursor', async t => {
  const { f, chat, add, a, db } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  const next = add(id, 'earlier');
  await a.poll();
  db.prepare("UPDATE message SET date_edited=2,text='stop' WHERE ROWID=?").run(next);
  await assert.rejects(a.send(send(id)), /closed/);
  assert.equal(f.sent.length, 0);
});

test('an edit of the first message to stop closes the chat before a send', async t => {
  const { f, chat, add, a, db } = await prepare(t);
  const id = chat('fresh');
  const first = add(id, f.policy.opening);
  await a.poll();
  db.prepare("UPDATE message SET date_edited=2,text='stop' WHERE ROWID=?").run(first);
  await assert.rejects(a.send(send(id)), /closed/);
  assert.deepEqual([f.sent.length, a.list(), f.alerts.map(x => x.kind)], [0, [], ['stop']]);
  // Its cause can be read afterwards: the chat names the entry, the entry names the event.
  const { chats, journal } = f.read('state');
  const [c] = Object.values(chats);
  const entry = journal[c.closed.by];
  assert.deepEqual([c.open, c.closed.why, entry.state, entry.chat, entry.event, entry.why],
    [false, 'stop', 'done', c.chat, 'edit', 'stop']);
});

for (const which of ['first', 'later']) {
  test('one failed inspection before a send cannot hide a stop: an edit of the ' + which + ' message', async t => {
    const { f, chat, add, a, db, door } = await prepare(t);
    const id = chat('fresh');
    let row = add(id, f.policy.opening);
    await a.poll();
    if (which === 'later') {
      row = add(id, 'earlier');
      await a.poll();
    }
    db.prepare("UPDATE message SET date_edited=2,text='stop' WHERE ROWID=?").run(row);
    // Only the first inspection fails, the one in the poll. Every later one is good.
    const { inspect } = door.reader;
    let asked = 0;
    door.reader.inspect = () => asked++ ? inspect() : { version: f.meta.version, store: false };
    const outcome = await a.send(send(id)).then(() => 'went on', e => e.message);
    assert.deepEqual([outcome, f.sent.length], ['catching-up', 0]);
    assert.ok(asked > 1);
    await a.poll();
    await assert.rejects(a.send(send(id)), /closed/);
    assert.deepEqual([f.sent.length, a.list(), f.alerts.map(x => x.kind)], [0, [], ['stop']]);
  });
}

for (const [event, change, later] of [
  ['edit', "date_edited=2,text='corrected'", "date_edited=3,text='again'"],
  ['unsend', 'date_retracted=2,text=NULL', 'date_retracted=3'],
]) {
  test('a change of the first message reaches gc once, also over a restart: ' + event, async t => {
    const { f, chat, add, a, db, restart } = await prepare(t);
    const id = chat('fresh');
    const first = add(id, f.policy.opening);
    const heard = () => f.posts.map(x => x.turn.text.split('\n')[2].split(' ')[0]);
    await a.poll();
    await a.poll();
    assert.deepEqual(heard(), ['message']);
    db.prepare('UPDATE message SET ' + change + ' WHERE ROWID=?').run(first);
    await a.poll();
    await a.poll();
    const b = restart().a;
    await b.poll();
    await b.poll();
    assert.deepEqual(heard(), ['message', event]);
    // The next change comes while the service is down.
    db.prepare('UPDATE message SET ' + later + ' WHERE ROWID=?').run(first);
    const c = restart().a;
    await c.poll();
    await c.poll();
    assert.deepEqual(heard(), ['message', event, event]);
    assert.deepEqual([c.status().state, c.status().row, c.list().length], ['ready', first, 1]);
    // The history stays strictly above the floor.
    assert.deepEqual(await c.read(String(id)), []);
  });
}

test('pre-floor edits are never queried or replayed, newer edits reach gc once', async t => {
  const { f, chat, add, a, db, restart } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  f.tick();
  const next = add(id, 'before');
  await a.poll();
  // The row right below the floor. All but its number is made to fit.
  assert.equal(f.read('state').floor, 2);
  db.prepare("UPDATE message SET date_edited=1,text='forbidden',account=?,date=(SELECT date FROM message WHERE ROWID=2) WHERE ROWID=1")
    .run(f.pin.account);
  db.prepare('UPDATE chat_message_join SET chat_id=? WHERE message_id=1').run(id);
  db.prepare("UPDATE message SET date_edited=2,text='changed' WHERE ROWID=?").run(next);
  const b = restart().a;
  await b.poll();
  await b.poll();
  const turns = f.posts.map(x => x.turn.text);
  assert.equal(turns.filter(x => x.includes('changed')).length, 1);
  assert.doesNotMatch(JSON.stringify(turns), /forbidden/);
  assert.equal(b.status().state, 'ready');
});

const clearWire = f => fs.unlinkSync(path.join(f.dir, 'tripwire.json'));

for (const reason of ['old chat', 'wrong login', 'wrong line', 'wrong native id', 'early date',
  'first edit', 'first reaction', 'first account', 'first batch date']) {
  test('clearing passes only the refused row: ' + reason, async t => {
    const { f, chat, add, old, db, a, restart } = await prepare(t);
    const good = chat('allowed');
    const other = chat('unverified');
    const first = reason.startsWith('first');
    if (!first || reason === 'first batch date') add(good, f.policy.opening);
    if (!first) await a.poll();
    const before = a.status().row;
    const bad = add(reason === 'old chat' ? old : other, f.policy.opening + ' withheld', {
      ...(['wrong login', 'first account'].includes(reason) && { account: 'unverified' }),
      ...(reason === 'wrong line' && { line: 'mismatch' }),
      ...(reason.endsWith('date') && { at: f.now() - 1 }),
    });
    if (reason === 'wrong native id') db.prepare("UPDATE chat SET account_id='mismatch' WHERE ROWID=?").run(other);
    if (reason === 'first edit') db.prepare('UPDATE message SET date_edited=1 WHERE ROWID=?').run(bad);
    if (reason === 'first reaction') db.prepare('UPDATE message SET associated_message_type=2001 WHERE ROWID=?').run(bad);
    await a.poll();
    assert.equal(f.read('tripwire').reads, true);
    assert.equal(a.status().row, before);
    const later = add(good, f.policy.opening + ' later');
    await a.poll();
    assert.equal(a.status().row, before);
    assert.equal(a.status().rejected, 1);
    await assert.rejects(a.send(send(good)), /wire/);
    clearWire(f);
    const b = reason === 'first edit' ? a : restart().a;
    await b.poll();
    const snapshot = () => [b.status().row, b.status().rejected, f.posts.length, f.alerts.length];
    assert.deepEqual(snapshot(), [later, 1, first && reason !== 'first batch date' ? 1 : 2, 1]);
    assert.equal(b.status().state, 'ready');
    assert.match(f.posts.at(-1).turn.text, /later/);
    assert.deepEqual(b.list(), [{ chat: String(good), kind: 'dm' }]);
    assert.equal(Object.keys(f.read('state').chats).length, 1);
    db.prepare('UPDATE message SET date_edited=2 WHERE ROWID=?').run(bad);
    const c = restart().a;
    await c.poll();
    assert.equal(c.status().state, 'ready');
    assert.equal(c.status().rejected, 1);
    assert.equal(f.posts.length, Object.keys(f.read('state').journal).length);
    assert.doesNotMatch(JSON.stringify([f.posts, f.read('state'), f.alerts]), /withheld/);
  });
}

test('reviewed rows stay out of an open chat even after a later edit fixes their binding', async t => {
  const { f, chat, add, db, a, restart } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  const bad = add(id, 'withheld row', { line: 'other' });
  const good = add(id, 'visible row');
  await a.poll();
  clearWire(f);
  db.prepare('UPDATE message SET destination_caller_id=?, date_edited=1 WHERE ROWID=?').run(f.pin.line, bad);
  const b = restart().a;
  await b.poll();
  const history = await b.read(String(id));
  assert.deepEqual(history.map(row => row.text), ['visible row']);
  assert.deepEqual([b.status().row, b.status().rejected, f.posts.length], [good, 1, 2]);
  assert.doesNotMatch(JSON.stringify([f.read('state'), f.posts]), /withheld row/);
});

for (const [held, seed] of Object.entries({
  'no chat and no message': () => {},
  'a chat and no message': ({ chat }) => { chat('old-target'); },
  'a message and no chat': ({ add, db }) => { add(1, 'never read'); db.exec('DELETE FROM chat_message_join'); },
})) {
  test('a new account passes the inspection and its first message opens the line: ' + held, async t => {
    const { f, chat, add, a, door } = await prepare(t, seed);
    const { store, newest, newestChat } = await door.reader.inspect();
    assert.deepEqual([store, newest, newestChat], [true, +held.startsWith('a message'), +held.startsWith('a chat')]);
    assert.equal(a.status().state, 'ready');
    const id = chat('fresh');
    const first = add(id, f.policy.opening);
    await a.poll();
    const s = f.read('state');
    assert.deepEqual([s.floor, s.chatFloor, s.rejected, a.status().state], [first, newestChat, 0, 'ready']);
    assert.deepEqual([f.posts.length, f.alerts.length, a.list()], [1, 0, [{ chat: String(id), kind: 'dm' }]]);
    assert.equal((await a.send(send(id))).state, 'delivered');
    assert.deepEqual([f.sent.length, f.sent[0].guid], [1, 'fresh']);
  });
}

for (const [fault, spoil] of Object.entries({
  'a message and no number for it': ({ db }) => db.exec("DELETE FROM sqlite_sequence WHERE name='message'"),
  'a chat and no number for it': ({ db }) => db.exec("DELETE FROM sqlite_sequence WHERE name='chat'"),
  'a message under the number 0': ({ db }) => db.exec("UPDATE sqlite_sequence SET seq=0 WHERE name='message'"),
  'a chat under the number 0': ({ db }) => db.exec("UPDATE sqlite_sequence SET seq=0 WHERE name='chat'"),
  'empty tables and no table of numbers': ({ db, dbFile }) => {
    const tables = db.prepare("SELECT sql FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'").all();
    fs.renameSync(dbFile, dbFile + '.previous');
    const plain = new DatabaseSync(dbFile);
    for (const { sql } of tables) plain.exec(sql.replace(' AUTOINCREMENT', ''));
    plain.close();
  },
  'no database in the file': ({ dbFile }) => fs.writeFileSync(dbFile, 'not a database, '.repeat(64)),
  'no file': ({ dbFile }) => fs.unlinkSync(dbFile),
})) {
  test('a broken store still fails the inspection: ' + fault, async t => {
    const made = await prepare(t);
    assert.equal((await made.door.reader.inspect()).store, true);
    spoil(made);
    assert.equal((await made.door.reader.inspect()).store, false);
  });
}

test('install floor counts only unreviewed refusals and still checks new early dates', async t => {
  const { f, chat, add, a, door } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  add(id, 'too early', { at: 1 });
  await a.poll();
  const stopped = f.read('state');
  clearWire(f);
  await a.poll();
  const s = f.read('state');
  assert.deepEqual([stopped.unreviewed, s.unreviewed, s.rejected, s.cursor], [1, 0, 1, s.floor + 1]);
  assert.throws(() => door.reader.checkFloor(stopped, s.generation), /floor/);
  door.reader.checkFloor(s, s.generation);
  add(id, 'new early date', { at: 1 });
  assert.throws(() => door.reader.checkFloor(s, s.generation), /boundary/);
});

for (const cause of ['messages-closed', 'scripting-permission']) {
  test('unavailable reading holds only sends: ' + cause, async t => {
    const { f, chat, add, a, script } = await prepare(t);
    const id = chat('fresh');
    const live = script.inspect;
    script.inspect = () => ({ ...f.meta, account: null, line: null, running: cause !== 'messages-closed', scripting: false });
    add(id, f.policy.opening);
    await a.poll();
    await assert.rejects(a.send(send(id)));
    assert.deepEqual([a.status().rejected, f.posts.length, f.sent.length, f.alerts.map(x => x.kind)], [0, 1, 0, [cause]]);
    assert.equal((await a.doctor()).accountCause, cause);
    assert.equal((await a.doctor()).wire, 'green');
    script.inspect = live;
    await a.poll();
    assert.equal((await a.doctor()).account, 'green');
    assert.equal((await a.send(send(id))).state, 'delivered');
    assert.equal(f.sent.length, 1);
    script.inspect = () => ({ ...live(), accountID: 'different', account: null, line: null });
    await a.poll();
    assert.equal(f.read('tripwire').reads, true);
  });
}

test('replaced store blocks reading and dispatch', async t => {
  const { f, chat, add, a, dbFile } = await prepare(t);
  const id = chat('fresh');
  add(id, f.policy.opening);
  await a.poll();
  fs.renameSync(dbFile, dbFile + '.previous');
  fs.copyFileSync(dbFile + '.previous', dbFile);
  await a.poll();
  assert.equal(a.status().state, 'refused');
  await assert.rejects(a.send(send(id)));
  assert.equal(f.sent.length, 0);
});

test('operator scripts are separate, require explicit consent and contain no live settings', async () => {
  for (const name of ['measure', 'install', 'first-send']) {
    const code = fs.readFileSync('../../operator/' + name + '.mjs', 'utf8');
    assert.match(code, /confirm\(/);
    assert.doesNotMatch(code, /execSync|child_process/);
  }
});

// A made-up program: it writes down how it was started and answers with the given text.
function madeUpProgram(f, answer = {}) {
  const file = path.join(f.dir, 'made-up-program');
  const log = path.join(f.dir, 'started.json');
  fs.writeFileSync(file, [
    '#!' + process.execPath, 'const fs = require("fs");',
    'const started = [process.argv.slice(2), fs.readFileSync(0, "utf8")];',
    'fs.appendFileSync(' + JSON.stringify(log) + ', JSON.stringify(started) + "\\n");',
    'process.stdout.write(' + JSON.stringify(JSON.stringify(answer)) + ');', '',
  ].join('\n'), { mode: 0o700 });
  const starts = () => fs.existsSync(log)
    ? fs.readFileSync(log, 'utf8').trim().split('\n').map(line => JSON.parse(line)) : [];
  return { file, starts, sha256: hash(fs.readFileSync(file)) };
}

test('only the recorded build is started, and a private text is never an argument', t => {
  const f = fixture(t);
  const { file, starts, sha256 } = madeUpProgram(f, { ok: true });
  const at = (more = {}) => program({ file, sha256, store: '/made/up', ...more });
  assert.equal(at().fault(), undefined);
  assert.deepEqual(at().call({ op: 'send', text: 'private payload' }), { ok: true });
  assert.deepEqual(starts(), [[[], JSON.stringify({ op: 'send', text: 'private payload', store: '/made/up' })]]);
  for (const [cause, wrong] of [
    ['program-unpinned', at({ sha256: undefined })],
    ['program-changed', at({ sha256: hash('another build') })],
    ['program-missing', at({ file: file + '-gone' })],
  ]) {
    assert.equal(wrong.fault(), cause);
    assert.throws(() => wrong.call({ op: 'inspect' }), new RegExp(cause));
  }
  // A link and a program of another user are refused, even with the right digest.
  fs.symlinkSync(file, file + '-link');
  assert.equal(at({ file: file + '-link' }).fault(), 'program-changed');
  if (process.getuid()) assert.equal(at({ file: '/bin/ls', sha256: hash(fs.readFileSync('/bin/ls')) }).fault(), 'program-changed');
  fs.chmodSync(file, 0o722);
  assert.throws(() => at().call({ op: 'inspect' }), /program-changed/);
  assert.equal(starts().length, 1);
});

test('without the recorded build nothing is read and the store row is red', async t => {
  const { f, chat, add, options, restart } = await prepare(t);
  options.program = { fault: () => 'program-changed', call: () => assert.fail('started') };
  const { a, door } = restart();
  add(chat('fresh'), f.policy.opening);
  await a.poll();
  assert.equal((await a.doctor()).store, 'red');
  assert.equal(door.fault(), 'program-changed');
  assert.equal(f.posts.length, 0);
});

test('another macOS build starts nothing', async t => {
  const { options, restart } = await prepare(t);
  options.build = () => 'another build';
  options.program = { fault: () => undefined, call: () => assert.fail('started') };
  assert.deepEqual(await restart().door.reader.inspect(), { version: 'another build', store: false });
});

test('the first watch needs a store that the inspection could read', async t => {
  const { f, options, restart } = await prepare(t);
  options.program = { fault: () => undefined,
    call: ({ op }) => op === 'inspect' ? { store: false } : assert.fail('asked for rows') };
  const { reader } = restart().door;
  assert.throws(() => reader.watch({ since: f.now() }), /^Error: store$/);
  await reader.inspect();
  assert.throws(() => reader.watch({ since: f.now() }), /^Error: store$/);
});

test('a test send refuses a build that names the script runner of the system', t => {
  const f = fixture(t);
  const { file, starts } = madeUpProgram(f, { runner: 'system', submitted: true });
  const build = testBuild({ file, dbFile: path.join(f.dir, 'made-up.sqlite'),
    script: { inspect: () => f.meta, send: () => assert.fail('sent') } });
  assert.throws(() => build.call({ op: 'send' }), /not the file runner/);
  assert.deepEqual(starts().map(([, input]) => JSON.parse(input).op), ['inspect']);
});

// One opened chat and the request that the core would hand over for it.
async function ready(t) {
  const made = await prepare(t);
  const { f, chat, add, a } = made;
  const id = chat('fresh');
  const newest = add(id, f.policy.opening);
  await a.poll();
  const s = f.read('state');
  const bounds = { after: s.floor, since: s.floorAt, floorNanos: s.floorNanos, chatFloor: s.chatFloor,
    generation: s.generation };
  const request = { chat: String(id), kind: 'dm', members: [f.policy.founders[0]], epoch: f.arm.epoch,
    text: 'private payload', key: 'one-key', after: Number(newest), binding: 'fresh', bounds };
  return { ...made, id, request };
}

test('the hand-over itself works once everything agrees', async t => {
  const { f, door, request } = await ready(t);
  await door.sender(request);
  assert.deepEqual([f.sent.length, f.sent[0].guid, f.sent[0].text], [1, 'fresh', 'private payload']);
});

for (const [name, change] of Object.entries({
  'another epoch in the arm': f => f.write('arm', { ...f.arm, accountID: f.pin.accountID, epoch: 'later' }),
  'another account in the arm': f => f.write('arm', { ...f.arm, accountID: 'foreign' }),
  'a wire': f => f.write('tripwire', { kind: 'test', reads: false }),
  'a changed pin': f => f.write('pin', { ...f.pin, line: 'other-line' }),
})) {
  test('the last look at the private files stops the hand-over: ' + name, async t => {
    const { f, door, request } = await ready(t);
    change(f);
    await assert.rejects(door.sender(request));
    assert.equal(f.sent.length, 0);
  });
}

for (const [name, change] of Object.entries({
  members: r => { r.members = ['someone-else']; },
  chat: r => { r.binding = 'another-guid'; },
  kind: r => { r.kind = 'group'; },
  'no text and no file': r => { delete r.text; },
  'newer row': r => { r.after--; },
  generation: r => { r.bounds.generation = 'replaced'; },
  'no chat floor': r => { delete r.bounds.chatFloor; },
  'a chat at the floor': r => { r.bounds.chatFloor = Number(r.chat); },
})) {
  test('the program checks the store again in the same call as the send: ' + name, async t => {
    const { f, door, request } = await ready(t);
    change(request);
    await assert.rejects(door.sender(request));
    assert.equal(f.sent.length, 0);
  });
}

test('a send that the program does not confirm is a refusal', async t => {
  const { door, request, options } = await ready(t);
  options.program.call = () => ({});
  await assert.rejects(door.sender(request), /refused/);
});

test('a chat is named by its plain number only', async t => {
  const { id, door, request } = await ready(t);
  for (const name of [id + '.0', ' ' + id, '0x' + Number(id).toString(16), '0' + id])
    assert.throws(() => door.reader.target(name, request.bounds), /^Error: chat$/);
});

test('a chat from before the floor is no target, even on the pinned account', async t => {
  const { f, db, old, door, request } = await ready(t);
  db.prepare('UPDATE chat SET account_login=? WHERE ROWID=?').run(f.pin.account, old);
  assert.throws(() => door.reader.target(String(old), request.bounds), /target/);
  assert.equal(door.reader.target(request.chat, request.bounds).guid, 'fresh');
});

for (const column of ['account_id', 'account_login', 'last_addressed_handle', 'service_name', 'guid', 'style']) {
  test('a chat that differs in one thing is no target: ' + column, async t => {
    const { f, db, id, door, request } = await ready(t);
    assert.equal(door.reader.target(request.chat, request.bounds).guid, 'fresh');
    db.prepare('UPDATE chat SET ' + column + '=? WHERE ROWID=?').run(column === 'guid' ? '' : 'different', id);
    assert.throws(() => door.reader.target(request.chat, request.bounds), /target/);
    await assert.rejects(door.sender(request), /target/);
    assert.equal(f.sent.length, 0);
  });
}

for (const [name, sql] of Object.entries({
  'native id of the chat': "UPDATE chat SET account_id='different'",
  'login of the chat': "UPDATE chat SET account_login='different'",
  'line of the chat': "UPDATE chat SET last_addressed_handle='different'",
  'login of the message': "UPDATE message SET account='different'",
  'line of the message': "UPDATE message SET destination_caller_id='different'",
})) {
  test('a row that differs in one thing stays withheld: ' + name, async t => {
    const { f, db, add, id, a, door, request } = await ready(t);
    add(id, 'withheld body');
    const read = () => door.reader.history({ ...request.bounds, chat: String(id) });
    assert.deepEqual(read().map(row => [row.text, row.account]), [['withheld body', f.pin.account]]);
    db.exec(sql);
    assert.deepEqual(read().map(row => [row.text, row.account]), [[undefined, null]]);
    await a.poll();
    assert.equal(f.read('tripwire').reads, true);
    assert.doesNotMatch(JSON.stringify([f.posts, f.read('state')]), /withheld body/);
  });
}

test('a chat without members is never sent into', async t => {
  const { f, db, id, door, request } = await ready(t);
  db.prepare('DELETE FROM chat_handle_join WHERE chat_id=?').run(id);
  await assert.rejects(door.sender({ ...request, members: [] }), /message/);
  assert.equal(f.sent.length, 0);
});

test('a chat of another service is closed, not read', async t => {
  const { f, db, add, id, a } = await ready(t);
  db.prepare("UPDATE chat SET service_name='SMS' WHERE ROWID=?").run(id);
  add(id, 'withheld body');
  await a.poll();
  assert.deepEqual(a.list(), []);
  // The program gives no members of such a chat, and that is what the record says.
  assert.deepEqual(Object.values(f.read('state').chats).map(c => c.closed.why), ['members']);
  assert.doesNotMatch(JSON.stringify(f.posts), /withheld body/);
});

test('no text of a withheld row leaves the program', async t => {
  const { f, add, old, id, a, options } = await ready(t);
  const { call } = options.program;
  const answers = [];
  options.program.call = request => {
    const answer = call(request);
    answers.push(answer);
    return answer;
  };
  add(old, 'withheld old chat');
  add(id, 'withheld account', { account: 'unverified' });
  add(id, 'withheld line', { line: 'mismatch' });
  await a.poll();
  assert.equal(f.read('tripwire').reads, true);
  assert.equal(answers.find(x => x.rows).rows.filter(row => row.withheld).length, 3);
  assert.doesNotMatch(JSON.stringify(answers), /withheld (old|account|line)/);
});

test('a received file arrives whole, and a wrong type, size or place is withheld', async t => {
  const { f, db, add, id, door, request } = await ready(t);
  const inside = path.join(f.dir, 'inside.txt');
  const outside = f.dir + '-outside.txt';
  const link = path.join(f.dir, 'link.txt');
  const back = f.dir + '-back.txt';
  fs.writeFileSync(inside, 'inside');
  fs.writeFileSync(outside, 'inside');
  t.after(() => [outside, back].forEach(name => fs.unlinkSync(name)));
  fs.symlinkSync(outside, link);
  fs.symlinkSync(inside, back);
  const attach = (name, type, size) => {
    const row = add(id, 'with a file');
    const file = db.prepare('INSERT INTO attachment VALUES (?,?,?,?,?,0,NULL)')
      .run(name, type, size, 'made-up', 'made-up').lastInsertRowid;
    db.prepare('INSERT INTO message_attachment_join VALUES (?,?)').run(row, file);
  };
  attach(inside, 'text/plain', 6);
  attach(inside, 'text/html', 6);
  attach(inside, 'text/plain', 7);
  attach(outside, 'text/plain', 6);
  attach(link, 'text/plain', 6);
  attach(back, 'text/plain', 6);
  const rows = door.reader.history({ ...request.bounds, chat: String(id) });
  assert.deepEqual(rows.map(row => row.files),
    [[{ type: 'text/plain', data: Buffer.from('inside').toString('base64') }], [{}], [{}], [{}], [{}], [{}]]);
  assert.equal(rows[0].fileHash, hash('inside'));
});

for (const extensions of [undefined, {}, { 'text/plain': '../txt' }]) {
  test('an outgoing file needs a plain extension: ' + JSON.stringify(extensions), async t => {
    const { f, request, options, restart } = await ready(t);
    f.write('policy', { ...f.policy, extensions });
    options.disk = storage(f.dir, { settingsOnly: true });
    const file = { type: 'text/plain', data: 'eA==' };
    await assert.rejects(restart().door.sender({ ...request, text: undefined, file, fileHash: hash('x') }), /^Error: type$/);
    assert.equal(f.sent.length, 0);
  });
}

test('an outgoing file goes as a private copy under the name of its key', async t => {
  const { f, request, options, restart } = await ready(t);
  Object.assign(f.policy, { extensions: { 'text/plain': 'txt' } });
  f.write('policy', f.policy);
  options.disk = storage(f.dir, { settingsOnly: true });
  const file = { type: 'text/plain', data: 'eA==' };
  const { door } = restart();
  await assert.rejects(door.sender({ ...request, text: undefined, file, fileHash: hash('y') }), /file/);
  await door.sender({ ...request, text: undefined, file, fileHash: hash('x') });
  const [{ file: sent, text }] = f.sent;
  assert.equal(text, undefined);
  assert.equal(path.dirname(sent), f.dir);
  assert.equal(fs.readFileSync(sent, 'utf8'), 'x');
  assert.equal(fs.statSync(sent).mode & 0o777, 0o600);
});
