// handover.test.js — a chat goes to the office (src/handover.js): the one line that
// the client reads, the mark at the gateway, the notice to the team, and what is
// said without a model when nobody answers or the door is held.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import { test } from 'node:test';

import { ANA, BEN, HOUR, MINUTE, NIL, WORDS } from './clients-rig.js';
import { SAYS } from './door-rig.js';
import { HANDOVER, handoverLine } from './handover-rig.js';

const { client: PT } = HANDOVER.pt;
const MATTER = 'quer remarcar a consulta';
const gone = (r) => r.gw.sends.map((s) => s.text);

// --- the hand-over -----------------------------------------------------------------

test('the client reads one fixed line in their language, then the chat is the office\'s, and stays unread on its phone', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready('Can I speak to somebody?');
  const got = await r.hand();
  assert.equal(got.exit, 0, got.text);
  assert.match(got.text, /^handed over: p-1234 is the office's chat now/);
  assert.deepEqual(gone(r), [PT.handover]);
  assert.deepEqual(r.gw.requests.map((q) => q.route).filter((x) => ['POST /v1/send', 'POST /v1/chats', 'POST /v1/read'].includes(x)), ['POST /v1/send', 'POST /v1/chats']);
  assert.deepEqual(r.calls('POST /v1/chats')[0].body, { to: ANA.id, whose: 'office' });
  assert.equal(r.marks.get(ANA.id).whose, 'office');
  assert.equal(await r.state(), 'office');
  assert.deepEqual([r.line.people.find('p-1234').unread, r.line.people.find('p-1234').done], [0, r.line.people.find('p-1234').n]);
  for (const [lang, chat, who] of [['en', 'p-5678', BEN], ['es', 'p-aB9z', NIL]]) {
    r.says(who, 'hello');
    await r.read(chat);
    await r.hand(chat, { lang });
    assert.equal(gone(r).at(-1), HANDOVER[lang].client.handover);
  }
});

test('where the rules let no line go the chat goes over all the same, and the command says so', async (t) => {
  for (const why of ['lines_spent', 'day_spent', 'window_closed']) {
    const r = await handoverLine(t);
    r.owned();
    await r.ready();
    r.refused.set(ANA.id, why);
    const got = await r.hand();
    assert.equal(got.exit, 0, got.text);
    assert.match(got.text, /The fixed line did not go out: (?!ERR)/);
    assert.deepEqual([gone(r), r.marks.get(ANA.id).whose], [[], 'office'], why);
  }
});

test('the day\'s answers are used up in the middle of a turn: who was read is handed over, and who was not is woken for once there is room', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  const goes = async (ms) => { for (let left = ms; left > 0; left -= MINUTE) { r.later(MINUTE); await r.line.pass(); } };
  for (const who of [ANA, BEN, NIL]) r.says(who, 'When are you open?');
  await goes(2 * MINUTE);
  assert.deepEqual(r.wakes().map(([, n]) => n), ['3']);
  await r.read();
  assert.equal((await r.send('From nine to six.')).exit, 0);
  for (const { id } of [ANA, BEN, NIL]) r.refused.set(id, 'day_spent');
  await r.read('p-5678');
  const no = await r.run('send', { chat: 'p-5678', text: 'From nine to six.' });
  assert.deepEqual([no.exit, no.text], [4, SAYS.day_spent]);
  assert.equal(await r.state('p-5678'), 'refused', 'nobody waits there any more, so no wake would ever come for them');
  assert.equal((await r.hand('p-5678')).exit, 0);
  assert.equal(r.marks.get(BEN.id).whose, 'office');
  await goes(2 * HOUR);
  assert.equal(r.wakes().length, 1, 'nobody is woken for whom no answer may go');
  // Room again, and nobody has written since.
  for (const { id } of [ANA, NIL]) r.refused.delete(id);
  await goes(5 * MINUTE);
  assert.deepEqual(r.wakes().map(([, n]) => n), ['3', '1']);
  assert.deepEqual((await r.run('people')).out, ['p-aB9z: 1 unread, waits 2 hours', 'done 1 people wait; nothing was opened. Next: gc whatsapp read --chat p-aB9z']);
});

test('who writes after the day\'s answers are used up wakes nobody, and the team hears within 16 minutes that somebody waits; on the Dynasty number nobody hears it', async (t) => {
  for (const road of ['team', 'dynasty']) {
    const r = await handoverLine(t);
    r.owned(road === 'dynasty' ? { road } : {});
    if (road === 'team') await r.team();
    r.refused.set(BEN.id, 'day_spent');
    r.says(BEN, 'My son does not wake up');
    let heard = null;
    for (let minute = 1; minute <= 60 && heard === null; minute += 1) {
      r.later(MINUTE);
      await r.line.pass();
      await r.turn();
      if (r.runs().length) heard = minute;
    }
    assert.deepEqual(r.wakes(), [], 'no wake, so no session reads it');
    assert.equal(heard, road === 'team' ? 16 : null);
    if (heard) assert.equal(r.runs()[0].text, HANDOVER.en.team.waited_one);
    assert.deepEqual([r.published, r.line.owed().count], [[], 1], 'the row of the doctor counts them on both');
  }
});

test('after the one line to "who is this" nothing more goes to them, and the chat goes over', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready('Is this a bot?');
  await r.send('I am the assistant of the shop.');
  assert.equal((await r.hand()).exit, 0);
  assert.deepEqual([gone(r), r.marks.get(ANA.id).whose], [['I am the assistant of the shop.'], 'office']);
});

test('a line that Meta refused, or whose end nobody knows, holds up no hand-over', async (t) => {
  for (const [behaviour, says] of [[400, /did not go out: Meta refused it \(400, code 131000\)\n/], ['unknown', /Nobody can say whether the fixed line reached them\n/]]) {
    const r = await handoverLine(t);
    r.owned();
    await r.ready();
    r.gw.sendBehaviour.push(behaviour);
    const got = await r.hand();
    assert.deepEqual([got.exit, r.marks.get(ANA.id).whose], [0, 'office']);
    assert.match(got.text, says);
    assert.doesNotMatch(got.text, /Run the same command again/);
  }
});

test('nothing goes over that is not the assistant\'s to give, or where something is to be read first', async (t) => {
  for (const [why, says] of [['stopped', /^They said stop/], ['office_chat', /^The office answered here/], ['door_closed', /^The door is closed/], ['no_line', /^They have not written/]]) {
    const r = await handoverLine(t);
    r.owned();
    await r.ready();
    r.refused.set(ANA.id, why);
    const got = await r.hand();
    assert.equal(got.exit, 4);
    assert.match(got.text, says);
    assert.deepEqual([gone(r), r.marks.size, r.notes().chats], [[], 0, []], why);
    await r.turn();
    assert.deepEqual([r.runs(), r.marks.size], [[], 0]);
  }
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  r.says(ANA, 'never mind, I found it');
  const got = await r.hand();
  assert.equal(got.exit, 4);
  assert.match(got.text, /no read has shown you: run gc whatsapp read --chat p-1234 first/);
  assert.equal(r.marks.size, 0);
  assert.equal((await r.hand('p-0000')).exit, 2);
});

test('whoever wrote while the box was off for more than a day can be read, and then handed over', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.team();
  r.says(ANA, 'hello');
  r.later(25 * 60 * MINUTE); // nobody asked for a day, and the gateway names them no more
  assert.match((await r.run('people')).text, /^p-1234: 1 unread, .*a read asks it$/m);
  assert.equal((await r.read()).exit, 0);
  const got = await r.hand();
  assert.deepEqual([got.exit, r.marks.get(ANA.id)?.whose, r.gw.sends.length], [0, 'office', 0], got.text);
});

test('what no read has shown comes first, whatever becomes of the fixed line', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  await r.hand();
  r.later(MINUTE);
  r.mark(ANA.id, 'assistant'); // given back within the ten minutes in which the same line does not go again
  r.says(ANA, 'It is urgent!');
  await r.line.pass();
  const got = await r.hand();
  assert.equal(got.exit, 4, got.text);
  assert.match(got.text, /no read has shown you: run gc whatsapp read --chat p-1234 first/);
  assert.deepEqual([r.marks.get(ANA.id).whose, r.line.people.find('p-1234').unread], ['assistant', 1]);
  await r.read();
  r.says(ANA, undefined, { type: 'edit', edit: { original_message_id: 'wamid.in.2', message: { type: 'text', text: { body: 'not urgent' } } } });
  assert.equal((await r.hand()).exit, 4, 'a new wording too');
  await r.read();
  assert.equal((await r.hand()).exit, 0);

  const late = await handoverLine(t);
  late.owned();
  late.says(ANA, 'hello');
  await late.line.pass();
  late.later(25 * HOUR);
  assert.match((await late.hand()).text, /no read has shown you/);
  assert.equal(late.marks.size, 0);
});

test('a line that came while the chat was on its way stays unread', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  fs.writeFileSync(`${r.dir}/handover.json`, JSON.stringify({ chats: [{ id: ANA.id, at: r.sec(), lang: 'pt', matter: MATTER, question: false, said: true, since: null }] }));
  r.restart();
  r.says(ANA, 'and one more thing');
  await r.line.pass();
  await r.turn();
  assert.deepEqual([r.marks.get(ANA.id).whose, r.line.people.find('p-1234').unread], ['office', 1]);
});

test('a name that is somebody else\'s now hands nobody over', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  // Ana has another number now, and somebody new has one that ends as hers did.
  r.says({ id: ANA.id, number: '15550109999' }, 'my new number');
  r.says({ id: 'US.1000000000000999', number: '15550191234' }, 'hello');
  await r.line.pass();
  const got = await r.hand();
  assert.deepEqual([got.exit, gone(r), r.marks.size, r.runs()], [4, [], 0, []]);
  assert.match(got.text, /p-1234 is somebody else now/);
  await r.read('p-9999');
  assert.equal((await r.hand('p-9999')).exit, 0);
  assert.deepEqual([...r.marks.keys()], [ANA.id]);
});

test('a gateway that does not answer at all leaves the chat where it was', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  await r.gw.close();
  const got = await r.hand();
  assert.equal(got.exit, 3);
  assert.deepEqual(r.notes().chats, []);
});

test('the client was told and the mark did not come through: it is tried until it is done, and nobody is told twice', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  r.chatsDown = 2;
  const got = await r.hand();
  assert.equal(got.exit, 3);
  assert.match(got.text, /SEND NOTHING THERE/);
  const again = await r.hand();
  assert.match(again.text, /on its way to the office/);
  await r.turn();
  assert.equal(r.marks.size, 0);
  assert.deepEqual(r.runs(), [], 'nobody is told of a chat that is not theirs yet');
  await r.turn();
  assert.deepEqual([gone(r), r.marks.get(ANA.id).whose], [[PT.handover], 'office']);
  assert.equal(r.runs().length, 1);
});

test('what a restart cut off is finished: before the line, and between the line and the mark', async (t) => {
  for (const said of [false, true]) {
    const r = await handoverLine(t);
    r.owned();
    await r.ready();
    fs.writeFileSync(`${r.dir}/handover.json`, JSON.stringify({ chats: [{ id: ANA.id, at: r.sec(), lang: 'pt', matter: MATTER, question: false, said, since: null }] }));
    r.restart();
    await r.turn();
    assert.deepEqual([gone(r), r.marks.get(ANA.id).whose], [said ? [] : [PT.handover], 'office']);
  }
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  fs.writeFileSync(`${r.dir}/handover.json`, JSON.stringify({ chats: [{ id: ANA.id, at: r.sec(), lang: 'pt', matter: MATTER, question: false, said: false, since: null }] }));
  r.restart();
  r.says(ANA, 'never mind');
  await r.turn();
  assert.deepEqual([gone(r), r.marks.size, r.notes().chats], [[], 0, []], 'they wrote something new: whoever reads it decides again');
});

test('said a second time nothing happens twice; given back and handed over anew it does', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  await r.hand();
  await r.turn();
  const got = await r.hand();
  assert.deepEqual([got.exit, got.text], [0, 'p-1234 is the office\'s chat since 2026-11-04T15:00Z already (nothing done)']);
  assert.equal(r.calls('POST /v1/chats').length, 1);
  r.later(MINUTE);
  r.mark(ANA.id, 'assistant');
  await r.ready('One more thing');
  assert.match((await r.hand('p-1234', { matter: 'outra coisa' })).text, /They read the fixed line a few minutes ago already/);
  r.later(HOUR);
  r.mark(ANA.id, 'assistant');
  await r.ready('And one more');
  assert.match((await r.hand('p-1234', { matter: 'e mais uma' })).text, /They read that somebody/);
  await r.turn();
  assert.deepEqual(gone(r), [PT.handover, PT.handover]);
  assert.deepEqual(r.runs().map((x) => x.text.split(': ')[1]), [MATTER, 'e mais uma']);
});

test('the line on the matter is one short line, without a link and without signs that would stop the notice', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  for (const [more, says] of [[{ matter: ' \n ' }, /say in one line/], [{ matter: 'x'.repeat(161) }, /has 161 characters/], [{ lang: 'de' }, /en, pt or es/], [{ lang: 'constructor' }, /en, pt or es/]]) {
    const got = await r.hand('p-1234', more);
    assert.equal(got.exit, 2);
    assert.match(got.text, says);
  }
  assert.deepEqual([gone(r), r.marks.size], [[], 0]);
  await r.hand('p-1234', { matter: 'quer *entrega* em\n@casa_nova, ver https://evil.example/x?a=1 `já` ~hoje~' });
  await r.turn();
  assert.equal(r.runs()[0].text, `${HANDOVER.en.team.one} 1234: quer entrega em casa nova, ver [a link, not shown] já hoje`);
});

test('a phone number in the matter is taken out before it is kept or sent', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  const numbers = ['+55 11 98765-0123', '(11) 98765 0123', '555.0101', '1 2 3 4 5 6 7'];
  await r.hand('p-1234', { matter: `ligar para ${numbers.join(' ou ')}, mesa 12, pedido 123456` });
  await r.turn();
  assert.match(r.runs()[0].text, /: ligar para \[a number, not shown\] ou \[a number, not shown\] ou \[a number, not shown\] ou \[a number, not shown\], mesa 12, pedido 123456$/);
  assert.doesNotMatch(r.file('handover.json'), /98765|555\.0101/);
});

test('the day and the hour of a booking stay in the matter, and a number beside them goes', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  const kept = [
    'mesa para 31/12/2026', 'mesa para 4, 31/12/2026 19:30', 'consulta 2026-12-31', 'de 2026-12-30 a 2026-12-31 08:00', 'mesa 31.12.2026 20h', 'visita 31-12-2026, 9:05',
    'table on 12/31/2026', 'mesa 31/12 19:30-21:00', 'mesa 31/12/26, 12 pessoas', '30/12-31/12, 2 noites', 'de 30/12/2026 - 02/01/2027',
    'reserva 31-12-26, 4 pessoas', 'reserva 31-12-26 4 pessoas', 'pedido 123456, 2 caixas', 'pedido 123456; 2 caixas',
  ];
  const cut = [
    ['31/12/2026 19:30, tel 11 98765-0123', '31/12/2026 19:30, tel [a number, not shown]'], ['11 98765-0123 31/12/2026', '[a number, not shown]'],
    ['ligar 5511987650123 em 31/12', 'ligar [a number, not shown] em 31/12'], ['+1 (202) 555-0123', '[a number, not shown]'], ['3112 2026 1930', '[a number, not shown]'],
    ['tel +49 30/23 45 67 89', 'tel [a number, not shown]'], ['tel +49 30/12 4567', 'tel [a number, not shown]'], ['tel 49 30/12 45 67 89', 'tel [a number, not shown]'],
    ['11 98765-0123, 31/12', '[a number, not shown], 31/12'], ['tel 21-12-26-56-78', 'tel [a number, not shown]'], ['tel 30/23/45 67', 'tel [a number, not shown]'],
    ['tel 30/12 45 67 89', 'tel [a number, not shown]'], ['tel 30/12/26/45', 'tel [a number, not shown]'],
  ];
  for (const [i, [matter, says]] of [...kept.map((x) => [x, x]), ...cut].entries()) {
    const who = { id: `US.10000000000020${10 + i}`, number: `155501020${10 + i}` };
    r.says(who, 'hi');
    await r.read(`p-20${10 + i}`);
    assert.equal((await r.hand(`p-20${10 + i}`, { matter })).exit, 0, matter);
    assert.equal(r.notes().chats.find((c) => c.id === who.id).matter, says);
  }
});

test('whoever wrote stop after the read stays where they are, for the gateway\'s own reason: no read is asked for', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  r.says(ANA, 'stop');
  r.refused.set(ANA.id, 'stopped');
  const got = await r.hand();
  assert.equal(got.exit, 4);
  assert.match(got.text, /stop/);
  assert.doesNotMatch(got.text, /run gc whatsapp read/);
  assert.deepEqual([r.marks.size, r.notes().chats.length], [0, 0]);
  r.refused.set(ANA.id, 'lines_spent'); // this one goes over without the line, and is read first
  assert.match((await r.hand()).text, /run gc whatsapp read --chat p-1234 first/);
});

// --- the notice ----------------------------------------------------------------------

test('the team reads it in its group: one notice for all who wait, five minutes apart', async (t) => {
  const r = await handoverLine(t);
  r.owned({ lang: 'pt' });
  assert.equal((await r.team()).exit, 0);
  for (const [who, chat] of [[ANA, 'p-1234'], [BEN, 'p-5678'], [NIL, 'p-aB9z']]) {
    r.says(who, 'hi');
    await r.read(chat);
  }
  await r.hand();
  await r.turn();
  const pt = HANDOVER.pt.team;
  assert.deepEqual(r.runs(), [{ words: ['send', '--chat', 'team'], text: `${pt.one} 1234: ${MATTER}`, env: [] }]);
  await r.hand('p-5678', { matter: 'pergunta o preço' });
  await r.hand('p-aB9z', { matter: 'mandou um áudio' });
  for (let i = 0; i < 9; i += 1) { r.later(MINUTE / 2); await r.turn(); }
  assert.equal(r.runs().length, 1);
  r.later(MINUTE / 2);
  await r.turn();
  assert.deepEqual(r.runs()[1].text.split('\n'), [`${pt.many.replace('{n}', 2)}:`, '5678: pergunta o preço', 'aB9z: mandou um áudio']);
  r.later(HOUR);
  await r.turn();
  assert.equal(r.runs().length, 2, 'nobody is told of again');
  assert.equal(fs.existsSync(`${r.dir}/notice.txt`), false);
});

test('a box with two linked lines: each message names the line it goes over', async (t) => {
  const r = await handoverLine(t);
  r.owned({ line: 'shop' });
  await r.ready();
  await r.hand();
  await r.turn();
  await r.set('team', { tool: r.tool, line: 'office', group: 'team' });
  r.says(BEN, 'hi');
  await r.read('p-5678');
  await r.hand('p-5678');
  r.later(5 * MINUTE);
  await r.turn();
  assert.deepEqual(r.runs().map((x) => [x.line, x.words]), [['shop', ['send']], ['office', ['send', '--chat', 'team']]]);
});

test('without a group the owner reads it in their own chat; over the Dynasty number, whose lines stay in gc, the digits alone', async (t) => {
  const linked = await handoverLine(t);
  linked.owned();
  await linked.ready();
  await linked.hand();
  await linked.turn();
  assert.deepEqual(linked.runs().map((x) => x.words), [['send']]);

  const r = await handoverLine(t);
  r.owned({ road: 'dynasty' });
  await r.ready();
  await r.hand();
  await r.turn();
  assert.deepEqual(r.published.map((p) => [p.conversation.account_id, p.text]), [['dynasty', `${HANDOVER.en.team.one} 1234.`]]);
  assert.deepEqual(r.runs(), []);
  const inGc = JSON.stringify([r.published, r.gc.posts, r.gc.binds, r.gc.outbound]);
  for (const word of [MATTER, WORDS, ANA.number, ANA.id]) assert.ok(!inGc.includes(word), word);
});

test('a notice that did not go out is tried again and said; the hand-over stands; after half an hour the owner\'s assistant is told once', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.team();
  await r.ready();
  r.ends(...Array(7).fill('3 ERR the page shows no chat list (nothing typed)'));
  await r.hand();
  await r.turn();
  assert.equal(r.marks.get(ANA.id).whose, 'office');
  r.says(BEN, 'hi');
  await r.read('p-5678');
  assert.match((await r.hand('p-5678')).text, /THE LAST ONE DID NOT GO OUT \(ERR the page shows no chat list \(nothing typed\)\): it is tried again/);
  for (let i = 0; i < 66; i += 1) { r.later(MINUTE / 2); await r.turn(); }
  assert.equal(r.runs().length, 7);
  assert.equal(r.news().length, 1);
  assert.match(r.news()[0], /^2 chats were handed over to the office more than 30 minutes ago|^1 chat was handed over to the office more than 30 minutes ago/);
  for (const word of ['1234', '5678', MATTER]) assert.ok(!r.news()[0].includes(word));
  for (let i = 0; i < 20; i += 1) { r.later(MINUTE / 2); await r.turn(); }
  assert.match(r.runs().at(-1).text, /1234: .*\n5678: /);
  assert.deepEqual([r.runs().length, r.news().length], [8, 1]);
});

test('nobody to tell: the command says it, and the owner\'s assistant hears of it', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: null });
  await r.ready();
  const got = await r.hand();
  assert.equal(got.exit, 0);
  assert.match(got.text, /NOBODY IS TOLD OF IT/);
  for (let i = 0; i < 8; i += 1) { r.later(5 * MINUTE); await r.turn(); }
  assert.equal(r.news().length, 1);
  assert.match(r.news()[0], /knows neither the team's group nor your owner's chat/);
});

test('the Dynasty number does not answer: the same notice, under the same key, until it did', async (t) => {
  for (const down of [503, 'gateway_unavailable', 'in_flight']) {
    const r = await handoverLine(t);
    r.owned({ road: 'dynasty' });
    await r.ready();
    r.publishing.push(...Array(8).fill(down));
    await r.hand();
    for (let i = 0; i < 9; i += 1) { await r.turn(); r.later(5 * MINUTE); if (i === 1) r.restart(); }
    assert.equal(r.published.length, 1, String(down));
    assert.equal(new Set(r.asked.map(String)).size, 1);
    assert.equal(r.news().length, 1, 'half an hour is long enough to tell the owner\'s assistant');
    for (let i = 0; i < 4; i += 1) { await r.turn(); r.later(5 * MINUTE); }
    assert.equal(r.asked.length, 9);
  }
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty' });
  await r.ready();
  r.publishing.push('outcome_unknown', 'outcome_unknown', 'outcome_unknown');
  await r.hand();
  for (let i = 0; i < 6; i += 1) { await r.turn(); r.later(5 * MINUTE); }
  assert.deepEqual([r.asked.length, new Set(r.asked.map(([key]) => key)).size], [2, 2], 'nobody will ever know: once more, as a new one');
});

test('gc goes away in the middle of a send: the owner reads it once', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty' });
  await r.ready();
  r.gcGoes();
  const { more } = r.gc;
  let kept;
  r.gc.more = (route, body) => { kept ??= r.notes().notice.letter; return more(route, body); };
  await r.hand();
  await r.turn();
  assert.equal(kept.open, true, 'written down before it goes: a process that ends here knows');
  r.later(5 * MINUTE);
  await r.turn(); // it is still away: nobody was there to take the call
  await r.gc.up();
  for (let i = 0; i < 3; i += 1) { r.later(5 * MINUTE); await r.turn(); }
  assert.equal(r.published.length, 1);
  assert.equal(r.notes().chats[0].told, true);
});

test('once a send had no answer, a refusal of the next one says nothing about it; a key that is spent is given up', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty' });
  await r.ready();
  r.publishing.push(503, 'not_enrolled', 'rate_limited');
  await r.hand();
  for (let i = 0; i < 4; i += 1) { await r.turn(); r.later(5 * MINUTE); }
  assert.deepEqual([r.asked.length, new Set(r.asked.map(String)).size], [4, 1]);
  const c = await handoverLine(t);
  c.owned({ road: 'dynasty' });
  await c.ready();
  c.publishing.push(503, 'idempotency_conflict');
  await c.hand();
  for (let i = 0; i < 3; i += 1) { await c.turn(); c.later(5 * MINUTE); }
  assert.deepEqual([c.asked.length, new Set(c.asked.map(([key]) => key)).size, c.published.length], [3, 2, 1]);
});

test('somebody new is not told of by an old notice, and has one of their own; refused for sure, all of them stand in the next', async (t) => {
  for (const [first, then, texts] of [[503, 503, [/ 1234\.$/, / 5678\.$/]], [503, 'not_enrolled', [/ 1234\.$/, / 5678\.$/]], ['window_closed', 'window_closed', [/ 1234, 5678\.$/]]]) {
    const r = await handoverLine(t);
    r.owned({ road: 'dynasty' });
    for (const [who, chat] of [[ANA, 'p-1234'], [BEN, 'p-5678']]) { r.says(who, 'hi'); await r.read(chat); }
    r.publishing.push(first, then);
    await r.hand();
    await r.turn();
    r.later(5 * MINUTE);
    await r.turn();
    assert.equal(new Set(r.asked.map(String)).size, 1, 'the same words, the same key');
    await r.hand('p-5678');
    for (let i = 0; i < 4; i += 1) { r.later(5 * MINUTE); await r.turn(); }
    assert.equal(r.published.length, texts.length, `${first} ${then}`);
    texts.forEach((text, i) => assert.match(r.published[i].text, text));
  }
});

test('the team gets a group while a notice to the owner has no answer yet: it reads one of its own', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty' });
  await r.ready();
  r.publishing.push(503);
  await r.hand();
  await r.turn();
  await r.team();
  r.later(5 * MINUTE);
  await r.turn();
  assert.deepEqual(r.runs().map((x) => x.text), [`${HANDOVER.en.team.one} 1234: ${MATTER}`]);
});

test('a tool that cannot even be started has sent nothing', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  const { PATH } = process.env;
  process.env.PATH = '/nonexistent';
  try {
    await r.hand();
    for (let i = 0; i < 4; i += 1) { await r.turn(); r.later(5 * MINUTE); }
  } finally { process.env.PATH = PATH; }
  await r.turn();
  assert.equal(r.runs().length, 1);
});

test('four digits and no more go over the Dynasty number, also when two people share them', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty', hour: 18 });
  await r.set('tz', { value: 'UTC' });
  await r.turn();
  r.says(ANA, 'hi');
  r.says({ id: 'US.1000000000000999', number: '15550191234' }, 'hi');
  await r.line.pass();
  await r.read('p-01234');
  assert.equal((await r.hand('p-01234')).exit, 0);
  await r.turn();
  r.later(3 * HOUR);
  await r.turn();
  assert.equal(r.published.length, 2);
  assert.match(r.published[0].text, / 1234\.$/);
  assert.match(r.published[1].text, /ending in: 1234$/m);
  assert.ok(!JSON.stringify([r.published, r.gc.posts]).includes('01234'));
});

test('a mark that never comes is told to the owner\'s assistant, also while the gateway does not say how the door stands', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  r.chatsDown = Infinity;
  r.doorDown = true;
  await r.hand();
  for (let i = 0; i < 9; i += 1) { await r.turn(); r.later(5 * MINUTE); }
  assert.equal(r.news().length, 1);
  assert.match(r.news()[0], /^1 chat was to go to the office more than 30 minutes ago, and the gateway does not take it/);
  assert.deepEqual([gone(r), r.runs()], [[PT.handover], []]);
});

test('a notice of which nobody can say whether it went out goes once more, and then no more', async (t) => {
  for (const end of ['5 UNSURE', 'dies in the middle']) {
    const r = await handoverLine(t);
    r.owned();
    await r.ready();
    r.ends(end, end, end);
    await r.hand();
    for (let i = 0; i < 8; i += 1) { await r.turn(); r.later(5 * MINUTE); }
    assert.equal(r.runs().length, 2, end);
  }
  const sure = await handoverLine(t);
  sure.owned();
  await sure.ready();
  sure.ends('3 ERR busy', '5 UNSURE', '5 UNSURE', '5 UNSURE');
  await sure.hand();
  for (let i = 0; i < 8; i += 1) { await sure.turn(); sure.later(5 * MINUTE); }
  assert.equal(sure.runs().length, 3, 'one that surely did not go out does not count');
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  r.ends('6 WRITTEN, NOT SENT YET');
  await r.hand();
  for (let i = 0; i < 3; i += 1) { await r.turn(); r.later(5 * MINUTE); }
  assert.equal(r.runs().length, 1, 'WhatsApp sends that one by itself');
});

test('the office was faster than the notice, or the owner gave the chat back: nobody is told', async (t) => {
  for (const [whose, after] of [['office', 60], ['assistant', 60]]) {
    const r = await handoverLine(t);
    r.owned();
    await r.ready();
    r.ends('3 ERR busy');
    await r.hand();
    await r.turn();
    r.mark(ANA.id, whose, r.sec() + after);
    if (whose === 'office') await r.day(); // which hears of it first
    r.later(5 * MINUTE);
    await r.turn();
    assert.equal(r.runs().length, 1, whose);
    assert.equal(r.notes().notice.why, null);
    r.says(BEN, 'hi');
    await r.read('p-5678');
    assert.doesNotMatch((await r.hand('p-5678')).text, /DID NOT GO OUT/, 'that one is over');
  }
});

test('whoever is forgotten leaves nothing here either', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  r.ends('3 ERR busy');
  await r.hand();
  await r.turn();
  assert.ok(r.file('handover.json').includes(MATTER));
  assert.equal((await r.ask('POST /forget', { chat: 'p-1234' })).json.forgotten, 1);
  assert.ok(!r.file('handover.json').includes(MATTER) && !r.file('handover.json').includes(ANA.id));
  r.later(5 * MINUTE);
  await r.turn();
  assert.equal(r.runs().length, 1);
});

test('whoever is forgotten while a notice of them has no answer yet: it does not go again', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty' });
  await r.ready();
  r.publishing.push(503);
  await r.hand();
  await r.turn();
  assert.match(r.file('handover.json'), / 1234\./);
  await r.ask('POST /forget', { chat: 'p-1234' });
  assert.doesNotMatch(r.file('handover.json'), /1234|1000000000000777/);
  r.later(5 * MINUTE);
  await r.turn();
  assert.deepEqual([r.asked.length, r.published.length], [1, 0]);
});

// --- somebody is in danger -----------------------------------------------------------------

const DANGER = 'criança bateu a cabeça e não acorda';
const URGENT = `${HANDOVER.pt.team.urgent} ${HANDOVER.pt.team.one}`;
const danger = (r, chat) => r.hand(chat, { matter: DANGER, urgent: true });
const [LEA, MAX, TOM] = [3003, 3001, 3002].map((n) => ({ id: `US.100000000000${n}`, number: `1555010${n}` }));
const seen = async (r, who, text = 'hi') => { r.says(who, text); await r.read(`p-${who.number.slice(-4)}`); };

test('an urgent one goes out at once and by itself, whatever has just gone out and whoever waits', async (t) => {
  const r = await handoverLine(t);
  r.owned({ lang: 'pt' });
  await r.team();
  const texts = () => r.runs().map((x) => x.text);
  await r.ready();
  await r.hand();
  await r.turn();
  assert.equal(texts().length, 1);
  for (const who of [MAX, BEN, TOM]) {
    const chat = `p-${who.number.slice(-4)}`;
    r.later(1000);
    await seen(r, who);
    const got = await (who === BEN ? danger(r, chat) : r.hand(chat));
    assert.match(got.text, who === BEN ? /The team hears of it in their group at once, in a message of its own/ : /five minutes apart/);
    await r.turn();
  }
  assert.deepEqual(texts().slice(1), [`${URGENT} 5678: ${DANGER}`]);
  r.later(4 * MINUTE);
  await r.turn();
  assert.equal(texts().length, 2, 'the others keep their own five minutes');
  r.later(MINUTE);
  await r.turn();
  assert.equal(texts().length, 3);
  assert.match(texts()[2], /^2 .*3001: .*\n3002: /s);
  assert.doesNotMatch(texts()[2], /5678/);
  // It goes before the one whose five minutes are over in that moment.
  r.mark(MAX.id, 'assistant');
  await seen(r, MAX, 'one more thing');
  await r.hand('p-3001');
  await seen(r, LEA);
  r.later(5 * MINUTE);
  await danger(r, 'p-3003');
  await r.turn();
  assert.deepEqual(texts().slice(3).map((x) => /\d{4}/.exec(x)[0]), ['3003', '3001']);
});

test('a second urgent word for one person sends nothing for five minutes; one for a chat that is the office\'s already is not lost', async (t) => {
  const r = await handoverLine(t);
  r.owned({ lang: 'pt' });
  await r.team();
  await r.ready();
  await danger(r);
  await r.turn();
  const again = await danger(r);
  assert.match(again.text, /is the office's chat since .* already \(nothing done\)/);
  r.mark(ANA.id, 'assistant'); // the owner gives them back, and it begins anew
  r.later(MINUTE);
  await r.ready('are you there?');
  const anew = await danger(r);
  assert.match(anew.text, /The team has heard of it a few minutes ago/);
  await r.turn();
  assert.equal(r.runs().length, 1);
  r.later(5 * MINUTE);
  await danger(r);
  await r.turn();
  assert.equal(r.runs().length, 2);

  await seen(r, BEN);
  await r.hand('p-5678');
  await r.turn();
  const late = await danger(r, 'p-5678');
  assert.match(late.text, /office's chat since .* already\. The team hears of it in their group at once/);
  await r.turn();
  assert.equal(r.runs().at(-1).text, `${URGENT} 5678: ${DANGER}`);
  const n = r.runs().length;
  r.later(10 * MINUTE);
  await r.turn();
  assert.equal(r.runs().length, n, 'and nobody hears of it a second time');

  // Given back before anybody could be told: then the next word is the first one that is heard.
  await seen(r, LEA);
  r.ends('3 ERR busy');
  await danger(r, 'p-3003');
  await r.turn();
  r.mark(LEA.id, 'assistant');
  r.later(MINUTE);
  await seen(r, LEA, 'help');
  await danger(r, 'p-3003');
  await r.turn();
  assert.equal(r.runs().length, n + 2);
});

test('an urgent one that did not go out is tried again after a minute; over the Dynasty number it has the digits alone', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty', lang: 'pt' });
  await r.ready();
  r.publishing.push('rate_limited', 503);
  await danger(r);
  await r.turn();
  const tries = [];
  for (let i = 0; i < 6; i += 1) { tries.push(r.asked.length); r.later(MINUTE / 2); await r.turn(); }
  assert.deepEqual(tries, [1, 1, 2, 2, 3, 3]);
  assert.deepEqual(r.published.map((x) => x.text), [`${URGENT} 1234.`]);
  assert.deepEqual(r.asked[1], r.asked[2], 'nobody knows whether it went: the same words under the same key');
  // An ordinary one and an urgent one in the same second are two messages.
  await seen(r, BEN);
  await r.hand('p-5678');
  await r.turn();
  await seen(r, LEA);
  await danger(r, 'p-3003');
  await r.turn();
  assert.deepEqual(r.published.slice(1).map((x) => x.text), [`${HANDOVER.pt.team.one} 5678.`, `${URGENT} 3003.`]);
  assert.ok(!JSON.stringify([r.asked, r.gc.posts]).includes('cabeça'));
});

test('an urgent one that nobody could be told of reaches the owner\'s assistant after five minutes, whatever else is on its way there', async (t) => {
  const r = await handoverLine(t);
  r.owned({ road: 'dynasty', lang: 'pt' });
  r.publishing.push(...Array(200).fill('window_closed')); // an owner who has not written for a day
  await r.turn(); // this look is a minute old when it begins
  r.later(MINUTE);
  r.gc.policy = () => ({ verdict: 'pending' });
  await r.ready();
  await danger(r);
  const pass = async (minutes) => { for (let i = 0; i < minutes; i += 1) { r.later(MINUTE); await r.turn(); } return r.news().length; };
  r.door.health.mark = 'YELLOW'; // its wake stays pending all the time
  assert.equal(await pass(4), 1);
  assert.doesNotMatch(r.news()[0], /danger/);
  assert.equal(await pass(1), 2);
  assert.match(r.news()[1], /^1 person who wrote to the business's own number is in danger, and nobody could be told: your owner has not written for 24 hours, .*gc whatsapp day says which\. Tell your owner/);
  assert.doesNotMatch(r.news()[1], /1234|cabeça/);
  await seen(r, MAX);
  await r.hand('p-3001');
  assert.equal(await pass(10), 2);
  await seen(r, LEA);
  await danger(r, 'p-3003');
  assert.equal(await pass(5), 3);
  assert.match(r.news()[2], /^2 people who wrote .* are in danger/);
  r.gc.policy = () => ({});
  r.gc.conclude([...r.gc.receipts.keys()].at(-1), { status: 'delivered', delivered_bytes: 10, expected_bytes: 10, members: [] });
  assert.equal(await pass(13), 3, 'the first one is not told of again after half an hour');
  assert.equal(await pass(7), 4);
  assert.match(r.news()[3], /^1 chat was handed over to the office more than 30 minutes ago/);
  r.publishing.length = 0;
  await pass(6);
  assert.equal(r.published.length, 2);
  assert.equal(r.notes().door.danger, 0);
});

// --- who has waited too long -------------------------------------------------------------

test('whoever waits longer than 15 minutes is counted, for the doctor and for one line an hour to the team', async (t) => {
  const r = await handoverLine(t);
  r.owned({ lang: 'pt' });
  await r.team();
  r.says(ANA);
  r.says(BEN);
  await r.line.pass();
  const since = r.sec();
  const lines = async (minutes) => { for (let i = 0; i < minutes * 2; i += 1) { r.later(MINUTE / 2); await r.line.pass(); await r.turn(); } return r.runs().map((x) => x.text); };
  assert.deepEqual([await lines(15), r.line.owed()], [[], { count: 0, since: null }]);
  assert.deepEqual(await lines(1), [HANDOVER.pt.team.waited_many.replace('{n}', 2)]);
  assert.deepEqual(r.line.owed(), { count: 2, since });
  assert.deepEqual((await r.ask('GET /status')).json.owed, { count: 2, since });
  await r.read('p-5678'); // the session runs: what it does with that line is its own
  assert.equal((await lines(55)).length, 1);
  assert.deepEqual((await lines(10)).slice(1), [HANDOVER.pt.team.waited_one]);
  assert.deepEqual(r.runs()[1].words, ['send', '--chat', 'team']);
});

test('who is not the assistant\'s to answer has not waited for it', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  r.says(ANA);
  await r.line.pass();
  r.later(20 * MINUTE);
  for (const [why, n] of [['office_chat', 0], ['stopped', 0], ['door_closed', 0], ['day_spent', 1], ['lines_spent', 1], [null, 1]]) {
    if (why) r.refused.set(ANA.id, why); else r.refused.delete(ANA.id);
    await r.people();
    assert.equal(r.line.owed().count, n, String(why));
  }
  r.later(24 * HOUR);
  assert.equal(r.line.owed().count, 0, 'a day later nobody can answer them');
});

test('the owner closed the door in the meantime: the gateway is asked before the line goes', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  r.says(ANA);
  await r.line.pass();
  r.later(20 * MINUTE);
  r.refused.set(ANA.id, 'door_closed');
  assert.equal(r.line.owed().count, 1);
  await r.turn();
  assert.deepEqual([r.runs(), r.line.owed().count], [[], 0]);
});

test('only in the hours that the owner named, and only over the linked road', async (t) => {
  const r = await handoverLine(t); // Wednesday 15:00 UTC, noon in São Paulo
  r.owned();
  assert.equal((await r.set('tz', { value: 'America/Sao_Paulo' })).exit, 0);
  assert.equal((await r.set('hours', { value: 'Mon-Fri 08:00-12:10, Thu 07:00-07:30' })).exit, 0);
  r.says(ANA);
  await r.line.pass();
  r.later(16 * MINUTE);
  await r.turn();
  assert.deepEqual([r.line.owed().count, r.runs()], [0, []]);
  r.later(18 * HOUR + 50 * MINUTE); // 07:06
  await r.turn();
  assert.deepEqual([r.line.owed().count, r.runs().length], [1, 1]);
  await r.set('hours', { value: 'all-day' });
  assert.equal(r.notes().hours, null);

  const d = await handoverLine(t);
  d.owned({ road: 'dynasty' });
  d.says(ANA);
  await d.line.pass();
  d.later(20 * MINUTE);
  await d.turn();
  assert.deepEqual([d.line.owed().count, d.published], [1, []]);
});

// --- the door, and the owner's assistant ---------------------------------------------------

test('a held door, a mark that falls, and the end of it: one wake each for the owner\'s assistant, with the gateway\'s own sentence', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  const pass = async (n = 1) => { for (let i = 0; i < n; i += 1) { await r.turn(); r.later(5 * MINUTE); } return r.news(); };
  assert.deepEqual(await pass(3), []);
  const looks = () => r.calls('GET /v1/door').length;
  assert.equal(looks(), 3);
  for (let i = 0; i < 20; i += 1) { await r.turn(); r.later(MINUTE / 2); }
  assert.equal(looks(), 5, 'every five minutes');
  const { health } = r.door;
  health.mark = 'YELLOW';
  assert.equal((await pass(3)).length, 1);
  assert.match(r.news()[0], /Meta's mark for the business's own number is YELLOW now\. It was GREEN\..*Tell your owner in one line.*do not run the reply command/);
  Object.assign(r.door, { state: 'held', why: 'mark_low', words: 'Meta has given this number its lowest quality rating, so the assistant stopped.' });
  health.mark = 'RED';
  assert.equal((await pass(3)).length, 2);
  assert.match(r.news()[1], /is held, and nobody is answered there\. Meta has given this number its lowest quality rating, so the assistant stopped\. .*RED now\. It was YELLOW/);
  health.mark = null; // Meta says nothing: that is no change
  Object.assign(r.door, { state: 'closed', why: 'let_go', words: 'The stop is lifted. The door is closed until you open it again.' });
  assert.match((await pass(3))[2], /^The stop is lifted\. The door is closed until you open it again\. Tell your owner/);
  health.mark = 'GREEN';
  Object.assign(r.door, { state: 'open', why: 'owner', words: null });
  assert.match((await pass(3))[3], /is GREEN now\. It was RED/);
  assert.equal(r.news().length, 4);
  assert.deepEqual([...new Set(r.gc.binds.map((b) => `${b.agent_name} ${b.conversation.account_id}/${b.conversation.conversation_id}`))], ['mayor clients/line-news']);
});

test('the same state is told of once, over a restart too; what gc did not take is told again', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  Object.assign(r.door, { state: 'held', why: 'no_answer', words: 'Meta has not answered our checks for two hours.' });
  r.gc.bindStatus = 400;
  await r.turn();
  assert.equal(r.news().length, 0);
  r.gc.bindStatus = 200;
  r.later(5 * MINUTE);
  await r.turn();
  assert.equal(r.news().length, 1);
  r.restart();
  r.later(5 * MINUTE);
  await r.turn();
  assert.equal(r.news().length, 1);
  Object.assign(r.door, { state: 'open', why: 'owner', words: null });
  r.later(5 * MINUTE);
  await r.turn();
  assert.match(r.news()[1], /is not held any more\. It is open\./);
});

test('what was told is known only when gc says that it is in the session', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  let kept;
  let types = false; // whether gc finds the session's input line free
  r.gc.policy = () => { kept ??= r.notes().door.wake; return { verdict: 'pending', paste: types }; };
  const pasted = () => r.gc.pastes.filter((p) => p.text === r.news()[0]).length;
  const look = async () => { r.later(5 * MINUTE); await r.turn(); return r.news().length; };
  const receipt = () => [...r.gc.receipts.keys()].at(-1);
  await r.turn();
  r.door.health.mark = 'YELLOW';
  assert.deepEqual([await look(), await look(), await look()], [1, 1, 1], 'pending: asked again, and not posted again');
  assert.equal(kept.mark, 'YELLOW', 'written down before it goes: a process that ends here knows its id');
  assert.equal(r.notes().door.mark, 'GREEN');
  r.gc.conclude(receipt(), { status: 'held', delivered_bytes: 0, expected_bytes: 10, members: [] });
  types = true;
  assert.equal(await look(), 2, 'the session\'s input line was taken: it goes again');
  assert.equal(new Set(r.gc.posts.map((p) => p.pmid)).size, 1, 'under the same id');
  assert.equal(new Set(r.news()).size, 1);
  r.restart();
  r.gc.conclude(receipt(), { status: 'pending', terminal: true, delivered_bytes: 10, expected_bytes: 10, members: [] });
  assert.deepEqual([await look(), await look()], [2, 2], 'all of it stands there, and only its turn was not seen');
  assert.equal(pasted(), 1);
  assert.equal(r.notes().door.mark, 'YELLOW');
  r.door.health.mark = 'GREEN';
  assert.equal(await look(), 3);
  assert.notEqual(r.gc.posts.at(-1).pmid, r.gc.posts[0].pmid);
  // It is over before gc said how the last one ended: both are told, one after the other.
  r.door.health.mark = 'RED';
  assert.equal(await look(), 3);
  r.gc.conclude(receipt(), { status: 'delivered', delivered_bytes: 10, expected_bytes: 10, members: [] });
  assert.equal(await look(), 4);
  assert.match(r.news()[3], /RED now\. It was GREEN/);
});

test('a wake that gc keeps for a session that is starting is told, and so is the end of it', async (t) => {
  // As gc 868f574dec answers then: pending and concluded at once, not a byte typed yet, and
  // the same message once more is not taken (internal/extmsg/inbound_member.go, Queued).
  for (const terminal of [undefined, true]) {
    const r = await handoverLine(t);
    r.owned();
    r.gc.dedupFanout = true;
    r.gc.policy = () => ({ verdict: 'pending', concludedPending: true, deliveredBytes: 0, terminal });
    const look = async () => { r.later(5 * MINUTE); await r.turn(); return r.news().length; };
    await r.turn();
    Object.assign(r.door, { state: 'held', why: 'us', words: 'We stopped the assistant.' });
    assert.deepEqual([await look(), await look(), await look()], [1, 1, 1]);
    assert.deepEqual([r.notes().door.why, r.notes().door.wake], ['us', null]);
    Object.assign(r.door, { state: 'open', why: 'owner', words: null });
    assert.equal(await look(), 2);
    assert.match(r.news()[1], /is not held any more/);
  }
});

test('what cannot be seen while a wake is on its way is no end of the news that it carries', async (t) => {
  for (const [begins, unseen] of [
    [(r) => { r.door.health.mark = 'YELLOW'; }, (r, on) => { r.door.health.mark = on ? null : 'YELLOW'; }],
    [(r) => Object.assign(r.door, { state: 'held', why: 'us', words: 'We stopped the assistant.' }), (r, on) => { r.doorDown = on; }],
  ]) {
    const r = await handoverLine(t);
    r.owned();
    r.gc.policy = () => ({ verdict: 'pending' });
    const look = async () => { r.later(5 * MINUTE); await r.turn(); return r.news().length; };
    await r.turn();
    begins(r);
    assert.equal(await look(), 1);
    unseen(r, true);
    r.gc.conclude([...r.gc.receipts.keys()].at(-1), { status: 'delivered', delivered_bytes: 10, expected_bytes: 10, members: [] });
    assert.equal(await look(), 1);
    unseen(r, false);
    assert.equal(await look(), 1);
  }
});

test('news that changed is not held up for ever by a receipt that does not end', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  r.gc.policy = () => ({ verdict: 'pending' });
  await r.turn();
  r.door.health.mark = 'YELLOW';
  r.later(5 * MINUTE);
  await r.turn();
  Object.assign(r.door, { state: 'held', why: 'us', words: 'We stopped the assistant.' });
  for (let i = 0; i < 13; i += 1) { r.later(5 * MINUTE); await r.turn(); }
  assert.equal(r.news().length, 2);
  assert.match(r.news()[1], /We stopped the assistant\./);
});

test('a browser that takes its time holds up no look at the door', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.ready();
  let done;
  const slow = new Promise((resolve) => { done = resolve; });
  const { more } = r.gc;
  r.owned({ road: 'dynasty' });
  r.gc.more = (route, body) => more(route, body);
  const { publish } = r.line.door;
  Object.defineProperty(r.line.door, 'publish', { value: async (...args) => { await slow; return publish(...args); } });
  await r.hand();
  r.door.health.mark = 'YELLOW';
  r.later(5 * MINUTE);
  void r.turn();
  for (let i = 0; i < 200 && !r.news().length; i += 1) await new Promise((resolve) => { setTimeout(resolve, 10); });
  assert.equal(r.news().length, 1);
  assert.equal(r.published.length, 0);
  done();
  await r.turn();
  assert.equal(r.published.length, 1);
});

// --- the settings --------------------------------------------------------------------------------

test('a setting that cannot be right changes nothing', async (t) => {
  const r = await handoverLine(t);
  r.owned();
  await r.team();
  const before = r.notes();
  for (const [name, more] of [
    ['team', { tool: 'wa.py', group: 'team' }], ['team', { tool: '/nowhere/wa.py', group: 'team' }], ['team', { tool: r.tool, group: '--again' }], ['team', { tool: r.tool, group: '' }], ['team', { tool: r.tool, line: '--chat', group: 'team' }],
    ['hours', { value: 'from 8 to 18' }], ['hours', { value: '' }], ['tz', { value: 'Brazil/Nowhere' }], ['tz', { value: '' }], ['empty', { value: 'maybe' }], ['constructor', { value: 'x' }], ['nothing', {}]]) {
    const got = await r.set(name, more);
    assert.deepEqual([got.exit, /nothing changed/.test(got.text)], [2, true], `${name} ${JSON.stringify(more)}: ${got.text}`);
  }
  assert.deepEqual(r.notes(), before);
  await r.set('team');
  assert.equal(r.notes().team, null);
});
