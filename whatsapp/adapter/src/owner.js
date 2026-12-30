// owner.js — the door of a clients' line on the box: the owner opens and closes
// it, sets the figures, keeps a chat or gives it back. `gc whatsapp door` asks the
// routes below. What holds back a send is the gateway's (gateway/README.md, "The
// clients' mode"); this file brings it the owner's word, and proves it first.
//
// WHAT NEEDS PROOF. Closing, keeping a chat and a stop only shut something: they
// need none. What opens something (the yes after a close, "give back", "allow", a
// figure) counts only by a line of the owner's own, in their own chat with the
// assistant, that this file has found there itself. No word of the assistant's is
// ever taken for one. The first yes is the sign-up sitting: the gateway says when
// it was done.
//
// WHERE THE OWNER'S CHAT IS (door owner):
//   the Dynasty number        gc's own record of that conversation is read, every few
//                             seconds, from where the last look ended. "Close the
//                             door", "keep 1234" and the code of a standing question
//                             act by themselves, in the order in which they came. That
//                             number's adapter is asked for one thing, to send the
//                             question, and is otherwise not touched.
//   the assistant's own       the linked road's tool (whatsapp-web-kit, wa.py ask and
//   number                    asked) types the question and hands over the owner's
//                             lines, when a command asks. Nothing listens there.
//
// CLOSING HOLDS FROM THE FIRST MOMENT. It is written down before the gateway is
// asked, this process sends nothing from then on, and it is tried until the gateway
// has it. An opening and a closing never overlap, and a closing wins.
//
// data/door.json is this file's own: where the owner's chat is, how far it is read,
// the standing question, the last yes and what it rested on, the hour of the day's
// line, the last openings and closings. No client's number and no client's word.

import { execFile } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { conversationRef, createGcClient } from './gc.js';
import { requestJSON } from './http.js';
import { linkedTool } from './linked.js';
import { accountKey, alone, closes, exampleOf, figureSaid, isTwo, named, sentenceOf, speaksOf, spellings, takesBack, unsaysYes, withCountry } from './owner-words.js';
import { loadJSON, saveJSON } from './people.js';

export const HEAR_MS = 5000;
const STOPS_SECONDS = 60;
const LOOK_BACK = 7 * 24 * 60 * 60; // an older line of the owner's is asked for anew
const TOOL_MS = 100 * 1000; // under the two minutes that a command waits
const STOP_LIST = fileURLToPath(new URL('../stop-list.py', import.meta.url));
const WORDS = JSON.parse(fs.readFileSync(new URL('../../door-words.json', import.meta.url), 'utf8'));
// A letter, a digit, a letter, a digit, none that reads like another one.
const CODE = ['ABCDEFGHJKMNPQRSTUVWXYZ', '23456789', 'ABCDEFGHJKMNPQRSTUVWXYZ', '23456789'];
const LAST_CODES = 50; // none of these is asked with again
// The Dynasty number's adapter did not send, or nobody can tell (outbound.js failure).
const NOT_SENT = new Set(['window_closed', 'not_bound', 'not_enrolled', 'rate_limited', 'not_configured', 'gateway_refused']);
// How the linked road's `ask` ends when it surely typed nothing. 0: the question stands
// in the chat. Any other end, and nobody can tell.
const NOT_TYPED = new Set([2, 3, 4, 8, 9]);
const FIGURES = {
  lines: { key: 'lines', takes: (n) => n >= 1 && n <= 99, range: 'a number from 1 to 99' },
  day: { key: 'day', none: 'none', takes: (n) => n <= 99999, range: 'a number from 0 to 99999, or none for no limit' },
  'quiet-days': { key: 'quiet_days', none: 'off', takes: (n) => n >= 1 && n <= 365, range: 'a number from 1 to 365, or off' },
};

const utc = (at) => `${new Date(at * 1000).toISOString().slice(0, 19)}Z`;
const day = (at) => utc(at).slice(0, 10);
// A whole day after that second, and not one that ends on a Saturday or a Sunday.
function aWorkingDayAfter(at) {
  let end = at;
  do end += 24 * 60 * 60; while ([0, 6].includes(new Date(end * 1000).getDay()));
  return end;
}
// The linked road's name for the file of a number that said stop (door.py stop_file),
// and the gateway's key for it.
const stopKey = (number) => crypto.createHash('sha256').update(`wwk-stopped:${accountKey(number)}`).digest('hex').slice(0, 32);
const seconds = (text) => (/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/.test(text ?? '') ? Math.floor(Date.parse(text) / 1000) : NaN);

// What a command answers when it did not do what was asked. code: 2 it cannot be
// asked so, 3 it could not be done, 4 no line of the owner's says it.
class No extends Error {
  constructor(code, message) { super(message); this.code = code; }
}

// A program's stdout; what it printed is the reason when it fails, and exit how it ended.
export function run(program, args, input, timeout = TOOL_MS) {
  return new Promise((resolve, reject) => {
    const env = Object.fromEntries(Object.entries(process.env).filter(([name]) => !name.startsWith('WHATSAPP_')));
    const child = execFile(program, args, { timeout, maxBuffer: 16 * 1024 * 1024, env }, (err, stdout, stderr) => {
      if (!err) resolve(stdout);
      else reject(Object.assign(new Error(`${stdout.trim().split('\n').at(-1) || stderr.trim().split('\n').at(-1) || err.message}`.slice(0, 300)), { exit: err.code }));
    });
    child.stdin.on('error', () => {}); // a program that ended early has not read it
    child.stdin.end(input ?? '');
  });
}

// random: a whole number below n; a test gives its own.
export function openDoor(line, { gcAPIBase, city, stopFolder, random = crypto.randomInt }) {
  const { gateway, people, log } = line;
  const file = path.join(line.dir, 'door.json');
  const now = () => Math.floor(line.clock() / 1000);
  const gc = createGcClient({ base: gcAPIBase, city });
  const state = {
    form: 1, owner: null, lang: 'en',
    // The last line of the owner's chat that was read: its place and id in gc's record
    // and its hour; the place of the last close; from which hour on a line is new.
    heard: { seq: 0, id: '', at: 0, shut: 0, since: 0 },
    // unsaid: the owner took their yes back; told: since when the assistant knows it.
    ask: null, unsaid: null, codes: [], yes: null, closing: null, shut: null, hour: null, moved: null, cautioned: false, history: [],
    ...loadJSON(file, {}),
  };
  const save = () => saveJSON(file, state);
  const story = (what, more) => { state.history = [...state.history, { at: now(), what, ...more }].slice(-100); };

  // One change of the door at a time.
  let last = Promise.resolve();
  const inTurn = (act) => { const mine = last.then(act); last = mine.catch(() => {}); return mine; };

  // --- the gateway ----------------------------------------------------------------

  // A kept connection that the other side has closed shows only at its next use, so
  // a call without an answer is made once more. Every one here may be repeated.
  const twice = (call) => call().catch((err) => { if (err.noAnswer) return call(); throw err; });
  // An answer that a repeat will not change.
  const final = (err) => err.status >= 400 && err.status < 500 && ![401, 408, 429].includes(err.status);
  async function ask(call) {
    try { return await twice(call); } catch (err) {
      if (err instanceof No) throw err;
      const why = err.auth ? 'the gateway does not know this box: gc whatsapp enroll --line clients'
        : err.json?.error === 'other_box' ? 'the door of this number belongs to another box'
          : [404, 405].includes(err.status) ? 'this gateway does not know this question: it is not a clients\' line\'s, or an older one'
            : err.status ? `the gateway said no (${err.json?.error ?? err.status})` : err.noAnswer ? 'the gateway did not answer' : err.message;
      throw Object.assign(new No(3, why), { status: err.status, json: err.json });
    }
  }
  const doorNow = () => ask(() => gateway.door());
  // For what only shuts. The gateway refuses a time that is still to come by its own
  // clock, and a second between two clocks must not lose a "keep" or a stop: then it
  // counts from the gateway's own now.
  const marks = (call, { since, ...mark }) => ask(() => call({ ...mark, since }))
    .catch((err) => { if (err.status === 400) return ask(() => call(mark)); throw err; });

  let shuts = 0;
  function shut(by) {
    shuts += 1;
    state.shut = now(); // from here on no yes is the first one
    state.closing = { at: state.shut, by };
    state.ask = null;
    // A disk that takes nothing keeps no door open.
    try { save(); } catch (err) { log(`door: the closing is not written down (${err.message}); it is carried out all the same`); }
  }
  // Until the gateway has the closing it would still let an answer go. So no send and
  // no read leaves this process, whichever piece asks. 403, as for all that is refused
  // before a send's key is looked up: it says nothing of an earlier try with that key.
  for (const name of ['send', 'read']) {
    const call = gateway[name];
    gateway[name] = async (...args) => {
      if (!state.closing) return call(...args);
      const words = 'The door is closed: nobody is answered on this number until it is opened again. Nothing was sent.';
      throw Object.assign(new Error(words), { status: 403, json: { error: 'door_closed', words } });
    };
  }
  const settle = () => inTurn(async () => {
    if (!state.closing) return;
    await ask(() => gateway.door({ state: 'closed' }));
    story('closed', { by: state.closing.by });
    state.closing = null;
    save();
    log('door: closed');
  });

  // yes: {at, by, id?}: what the opening rests on. before: how many closings there
  // were when that was looked at; one more, and it is not opened.
  const opens = (yes, before) => inTurn(async () => {
    if (state.closing || shuts !== before) throw new No(3, 'the door was closed in this moment, and that counts (nothing opened)');
    state.yes = yes;
    save();
    const answer = await ask(() => gateway.door({ state: 'open' }));
    story('yes', yes);
    Object.assign(state, { ask: null, unsaid: null });
    save();
    log(`door: open, by ${yes.by}`);
    return answer;
  });

  // --- the owner's own chat ---------------------------------------------------------

  const records = async (more) => {
    try {
      return (await twice(() => gc.transcript({ scopeId: city, conversationId: state.owner.conversation_id, ...more }))).items ?? [];
    } catch (err) { throw new No(3, `gc did not give the owner's chat, so nobody can tell what they wrote (${err.message})`); }
  };
  // A line that this very person sent. The window-keeper and Meta's reports on
  // our own sends stand in the same record.
  const isOwners = (r) => r.Kind === 'inbound' && r.Actor?.id === state.owner.conversation_id && !r.Actor.is_bot
    && !String(r.ProviderMessageID).includes(':status:');
  const lineOf = (r) => ({
    at: Math.floor(Date.parse(r.CreatedAt) / 1000), // Meta's stamp of the message (inbound.js posts it as received_at)
    id: r.ProviderMessageID,
    text: String(r.Text ?? '').replace(/^\[redelivery [^\n]*\]\n/, ''),
  });

  // The linked road's tool; its answer is the last line it prints.
  async function tool(...args) {
    let said;
    let file;
    const name = state.owner.line ? ['--line', state.owner.line] : []; // a box can have two linked lines
    try { file = linkedTool(state.owner.tool, line.noTools); } catch (err) {
      throw Object.assign(new No(3, `the linked road's tool is not run: ${err.message}`), { notSent: true });
    }
    try { said = await run('python3', ['-I', file, ...name, ...args]); } catch (err) {
      throw Object.assign(new No(3, `the linked road's tool said: ${err.message}`), { notSent: NOT_TYPED.has(err.exit) });
    }
    try { return JSON.parse(said.trim().split('\n').at(-1)); } catch { throw new No(3, 'the linked road\'s tool gave no answer that can be read'); }
  }
  const toolLines = async (since) => {
    const { lines } = await tool('asked', '--after', utc(since));
    if (!Array.isArray(lines)) throw new No(3, 'the linked road\'s tool gave no answer that can be read');
    return lines.map((l) => ({ at: seconds(l.utc), id: l.id, text: String(l.text ?? '') })).filter((l) => l.at);
  };

  const linesSince = async (since) => (state.owner.road === 'linked' ? toolLines(since)
    : (await records({ order: 'desc', limit: 200 })).filter(isOwners).map(lineOf).filter((l) => l.at >= since));

  // The owner's newest line that says it, when no line as new or newer takes it back.
  // By the lines' own time: one can arrive late. Of the same second nobody knows which
  // came first.
  async function newest(says, back) {
    if (!state.owner) throw new No(2, NOBODY);
    let mine = null;
    for (const l of (await linesSince(now() - LOOK_BACK)).sort((a, b) => b.at - a.at)) {
      if (mine && l.at < mine.at) break;
      if (says(l)) mine ??= l;
      else if (back(l)) return null;
    }
    return mine;
  }

  // What the owner wrote, a line at a time and in its order. A throw says that
  // the line has to be read again. lines: what they wrote, where that is known already.
  async function act(l, lines) {
    const whole = withCountry(l.text);
    const not = new Set();
    for (const key of new Set(l.text.split('\n').flatMap((row) => [...named('keep', row)]))) {
      try { await keep(whom({ key, whole: whole.has(key) }, await everybody()), l.at); } catch (err) {
        if (err.code !== 2 && !final(err)) throw err;
        not.add(err.code === 2 ? 'nobody, or more than one, has these last digits. That needs the whole number, with + and its country code' : err.message);
      }
    }
    for (const why of not) log(`door: a "keep" of the owner's was not taken: ${why}`);
    if (state.ask && alone(l.text, false).toUpperCase() === state.ask.code) {
      // This yes opens nothing, now or later: a new one needs a new code.
      const lost = (why, unsaid = null) => { Object.assign(state, { ask: null, unsaid }); save(); log(`door: the owner said yes and the door was not opened: ${why}`); };
      // Looked for anew: a line that takes it back can have come after the page that is being
      // read. A yes from before the newest lines of that chat cannot be judged.
      const since = lines ?? await linesSince(l.at);
      if (!since.some((m) => m.id === l.id)) return lost('too much was written after it');
      if (since.some((m) => m.at >= l.at && unsaysYes(m.text))) return lost('a line of theirs after it takes it back', {});
      try { await opens({ at: l.at, by: 'the owner\'s answer to the question', id: l.id }, shuts); } catch (err) {
        if (!final(err)) throw err;
        lost(err.message); // held by us or by a check
      }
    }
  }
  // A close among lines that came goes before all the rest of them, whenever it was
  // written: nothing that the gateway does not take now may hold it up, and one
  // closing too many costs a new yes, no more.
  async function heardClose() {
    if (state.ask) state.unsaid = {};
    shut('your owner wrote it');
    await settle().catch((err) => log(`door: the owner closed it, and it is not closed yet: ${err.message}`));
  }

  let hearing;
  const hear = () => { hearing ??= hearOnce().finally(() => { hearing = undefined; }); return hearing; };
  async function hearOnce() {
    await settle(); // what is not carried out yet comes first
    if (state.owner?.road !== 'dynasty') return;
    const PAGE = 200;
    let page = await records({ after: Math.max(state.heard.seq - 1, 0), limit: PAGE });
    let full = page.length === PAGE;
    if (page[0]?.Sequence === state.heard.seq && page[0].ProviderMessageID === state.heard.id) page = page.slice(1);
    else {
      // The last line heard does not stand there any more: gc's store was put back to
      // an older copy and counts on from there. It is gone through once more, and
      // what is older than that last line is old.
      if (state.heard.seq > 0) log('door: gc\'s record of the owner\'s chat is an older copy: it is read again');
      state.heard = { seq: 0, id: '', at: state.heard.at, shut: 0, since: state.heard.at };
      page = await records({ after: 0, limit: PAGE });
      full = page.length === PAGE;
    }
    const at = state.heard;
    while (page.length) {
      const news = new Set(page.filter((r) => isOwners(r) && lineOf(r).at >= at.since));
      const last = [...news].filter((r) => r.Sequence > at.shut && closes(lineOf(r).text)).at(-1);
      if (last) { at.shut = last.Sequence; await heardClose(); }
      for (const r of page) {
        const l = lineOf(r);
        if (news.has(r)) await act(l);
        Object.assign(at, { seq: r.Sequence, id: l.id, at: Math.max(at.at, l.at || 0) });
      }
      save();
      if (!full) break;
      page = await records({ after: at.seq, limit: PAGE });
      full = page.length === PAGE;
    }
    if (at.since) { at.since = 0; save(); } // the older copy is gone through
  }

  // --- the question -------------------------------------------------------------------

  async function publish(text, key, session) {
    let answer;
    let cut = false; // a first call that ended without an answer may have gone out, whatever becomes of the second
    const call = () => requestJSON(`${gc.root}/svc/whatsapp/publish`, {
      method: 'POST', headers: { 'X-GC-Request': 'gc-whatsapp-clients' }, timeoutMs: 50000,
      // As `gc whatsapp publish` sends: it stands in gc's record of the owner's chat then,
      // and the assistant sees there what its owner was asked.
      body: { session_id: session || 'whatsapp-clients', conversation: conversationRef(city, state.owner.conversation_id), text, idempotency_key: key, metadata: { origin: 'cli' } },
    });
    try {
      // The same key both times: that number never sends one twice.
      answer = await call().catch((err) => {
        if (!err.noAnswer) throw err;
        cut = !err.notSent;
        return call();
      });
    } catch (err) { throw Object.assign(new No(3, `the Dynasty number did not answer (${err.message})`), { reason: err.json?.metadata?.reason, notSent: !cut && (err.notSent || err.status < 500) }); }
    const reason = answer.metadata?.reason;
    if (!answer.delivered) throw Object.assign(new No(3, String(answer.error)), { reason, notSent: !cut && NOT_SENT.has(reason) });
  }

  async function question(session) {
    let code;
    // An old code that is still on its way answers no new question.
    do code = CODE.map((signs) => signs[random(signs.length)]).join(''); while (state.codes.includes(code));
    const text = WORDS[state.lang].question.replace('{code}', code);
    // Written down first: an answer can only be found to a question that stands.
    state.ask = { code, at: now() };
    state.codes = [...state.codes, code].slice(-LAST_CODES);
    save();
    try {
      if (state.owner.road === 'dynasty') await publish(text, `door-${code}-${state.ask.at}`, session);
      else {
        const paper = path.join(line.dir, 'question.txt');
        fs.writeFileSync(paper, text, { mode: 0o600 });
        try { await tool('ask', paper); } finally { fs.rmSync(paper, { force: true }); }
      }
    } catch (err) {
      if (err.notSent) { state.ask = null; save(); }
      throw new No(3, err.notSent ? `the question was not sent, so none stands: ${err.message}`
        : `nobody can tell whether the question went out: ${err.message}. It stands: run this again when your owner has answered. When they never got it: gc whatsapp door close, and then this again`);
    }
    return [`asked. NOTHING IS OPEN YET. Your owner says yes by answering with the code ${code} alone, in their own chat. When they wrote, run this same command again: it looks for that line itself. Explain what they ask, and never answer for them`];
  }

  // --- one person ------------------------------------------------------------------------

  // Everybody whom the box and the gateway know, each once: who has written here, whose
  // chat is the office's, who ever said stop on a number of this box. With 50 new people
  // a day the same four digits come up every few days, so whom they mean is looked up
  // among all of these. {id: here; to: what the gateway is given; number; signs: of
  // Meta's id; key, ends: all that a stop tells of the number; office, stop: the gateway's rows}
  async function everybody() {
    await ask(() => line.take()); // somebody may have written a moment ago
    const [{ chats }, { stops }] = await Promise.all([ask(() => gateway.chats()), ask(() => gateway.stops())]);
    const all = [];
    const by = new Map();
    const of = (name) => by.get(name) ?? [];
    const put = (p) => {
      all.push(p);
      for (const name of new Set([p.id, p.user, p.to, p.key, p.number, p.number && stopKey(p.number)])) if (name) by.set(accountKey(name), [...of(accountKey(name)), p]);
      return p;
    };
    const idSigns = (id) => (/^\d+$/.test(id) ? '' : id.replace(/[^0-9A-Za-z]/g, ''));
    for (const { id, number, user_id: user, names } of people.all()) put({ id, to: id, user, names, number: number ?? (/^\d+$/.test(id) ? id : null), signs: idSigns(id) });
    for (const row of chats) {
      const those = of(accountKey(row.to));
      for (const p of those.length ? those : [put({ to: row.to, number: /^\d+$/.test(row.to) ? row.to : null, signs: idSigns(row.to), ends: row.ends })]) p.office = row;
    }
    for (const row of stops) {
      const those = of(row.key);
      const hashed = /^[0-9a-f]{32}$/.test(row.key);
      for (const p of those.length ? those : [put({ ...(hashed ? { key: row.key, signs: '' } : { to: row.key, signs: idSigns(row.key) }), number: null, ends: row.ends })]) p.stop = row;
    }
    // By digits: the number's last ones, or a whole one in another spelling (without its
    // ninth digit, its country or its area). By the signs of Meta's id where people.js
    // names somebody so: Meta gives no number, or two people have the same.
    const ends = (p, key) => (p.number
      ? p.number.endsWith(key) || (/^\d{8,}$/.test(key) && [0, 2, 4].some((n) => accountKey(p.number.slice(0, n) + key) === accountKey(p.number)))
        || (of(accountKey(p.number)).length > 1 && p.signs.endsWith(key))
      : p.signs.endsWith(key) || p.ends === key.slice(-4));
    // Allowed again, and known by nothing else: they stand in nobody's way.
    const past = (p) => !p.id && !p.office && !p.number && p.stop?.stopped === false;
    return {
      put,
      stopped: (key) => stops.some((row) => row.key === key && row.stopped),
      // Whom a key can mean. whole: a number with its + is that number and no other.
      fits(key, whole) {
        if (whole) return [...new Set([...of(accountKey(key)), ...of(stopKey(key))])];
        const those = all.filter((p) => ends(p, key));
        const live = those.some((p) => !past(p)) ? those.filter((p) => !past(p)) : those;
        // Of whom four digits are all that is known, nobody can tell whether a longer number
        // is theirs: they stand in its way, and it never picks them.
        const [p, ...more] = live;
        return p && !more.length && !p.number && p.ends !== key && !p.signs.endsWith(key) ? [] : live;
      },
    };
  }

  const NEEDS = 'say the whole number, with + and its country code';
  const nobody = () => new No(2, `nobody with these last digits is known here. For somebody who has not written yet, ${NEEDS}`);

  function keyOf(who) {
    const text = String(who ?? '').trim();
    if (isTwo(text)) throw new No(2, `that reads like more than one number, so nothing was done: ${NEEDS}, one at a time`);
    const key = text.replace(/^p-/i, '').replace(/^\+|[\s().-]/g, '');
    if (/^[0-9A-Za-z]{4,}$/.test(key)) return { key, whole: text.startsWith('+') };
    throw new No(2, `say whom: p- and the last four digits, as gc whatsapp people prints them. For somebody who has not written yet, ${NEEDS}`);
  }
  // The last signs that name this person alone among all: four, or some more, but never
  // so many that a number is printed. '' when there are none.
  function ownSigns(p, known) {
    const here = p.id ? people.nameOf(p.id).slice(2) : '';
    const full = p.number?.endsWith(here) ? p.number : p.signs || p.ends || '';
    for (let n = Math.max(4, here.length); n <= Math.min(full.length, 7); n += 1) if (known.fits(full.slice(-n)).length === 1) return full.slice(-n);
    return '';
  }
  // The one person whom a key names. When it fits two nobody is touched. named: what is
  // asked is meant for whom a read showed under this name, and is done to nobody else
  // who has it now (door.js whom).
  function whom({ key, whole }, known, { named: asRead = false } = {}) {
    const those = known.fits(key, whole);
    // Asked first: the names of those who have it now would lead past whom it was meant for.
    if (asRead && !whole && people.all().some((q) => q.names?.includes(`p-${key}`) && !those.some((p) => p.id === q.id))) {
      throw new No(2, `p-${key} is not any more whom a read under that name showed you, so nothing was done: run gc whatsapp people, and read first`);
    }
    if (those.length > 1) {
      const names = those.filter((p) => p.id).map((p) => ownSigns(p, known)).filter(Boolean).map((signs) => `p-${signs}`);
      throw new No(2, `more than one person ${whole ? 'has this number' : 'has these last digits'}, so nothing was done: ${[...(whole && names.length ? [] : [NEEDS]), ...(names.length ? [`${whole ? 'say ' : ''}${names.join(' or ')}`] : [])].join(', or ')}`);
    }
    // Of a stop on another number only its file's name is known: the whole number fills it in.
    if (those.length) return whole ? Object.assign(those[0], { to: those[0].to ?? key, number: those[0].number ?? key }) : those[0];
    // The gateway compares whole numbers, and only the + says that the country code is
    // there: one without it would name nobody, or somebody else.
    if (whole && /^\d{8,15}$/.test(key)) return known.put({ to: key, number: key, signs: '' });
    throw nobody();
  }
  // For stop alone, which only shuts: a client's wish not to be written to has to work
  // every time. A name means whom the last read under it showed (people.js names), also
  // when somebody known from the stops alone has the same digits.
  function shown(who, { fits }) {
    const [p, ...more] = fits(keyOf(who).key).filter((q) => q.id || q.office);
    return !more.length && p?.names?.includes(String(who).trim()) ? p : null;
  }
  // What the gateway is given for their chat. Somebody who has not written here is
  // marked in both spellings of a Brazilian mobile.
  function given(p) {
    if (!p.to) throw new No(2, `${nameOf(p)} is known here only as somebody who said stop: ${NEEDS}`);
    return p.id || !p.number ? [p.to] : spellings(p.number);
  }
  function nameOf(p) {
    if (p.id) return people.nameOf(p.id);
    const four = (p.number ?? p.ends ?? p.signs).slice(-4);
    return /^\d{4}$/.test(four) ? `the number ending in ${four}` : `p-${four}`;
  }

  // The office's, by the owner's own word. since: the hour of the owner's line; without
  // one, the gateway's own now.
  async function keep(p, since) {
    for (const to of given(p)) {
      const mark = await marks(gateway.chats, { to, whose: 'office', keep: true, since });
      if (since === undefined && mark.whose !== 'office') throw new No(3, 'the gateway did not make that chat your owner\'s. SEND NOTHING THERE');
    }
  }

  // The owner's newest line about this very person, when it says this word of them and
  // nothing else. A line takes it back when it can mean them at all.
  function wordOn(word, p, known) {
    const says = (w, l) => {
      const whole = withCountry(l.text);
      return [...named(w, sentenceOf(l.text))].some((key) => { const those = known.fits(key, whole.has(key)); return those.length === 1 && those[0] === p; });
    };
    const alike = (signs, key) => { const n = Math.min(signs.length, key.length, 8); return n > 0 && signs.slice(-n).toLowerCase() === key.slice(-n).toLowerCase(); };
    const about = (l) => {
      const whole = withCountry(l.text);
      return [...speaksOf(l.text)].some((key) => (whole.has(key) && p.number ? accountKey(key) === accountKey(p.number)
        : [p.number, p.signs, p.ends].some((signs) => signs && alike(signs, key))));
    };
    return newest((l) => says(word, l), (l) => !says(word === 'back' ? 'allow' : 'back', l) && about(l));
  }
  // The line that would say it: by the signs that name nobody else.
  function sentenceFor(word, p, known) {
    const signs = ownSigns(p, known);
    return `${word === 'back' ? 'give back' : 'allow'} ${!signs ? 'THE WHOLE NUMBER, with + and its country code' : /^\d+$/.test(signs) ? signs : `p-${signs}`}`;
  }
  // What gives somebody back to the assistant: their last line waits again, once for
  // each time, also when the gateway did it and its answer got lost: word (back or allow)
  // is written down until that is known. at: the second of the owner's line. act answers
  // whether it changed anything. When it did not, or the gateway refused it, their talk
  // stays as it was.
  async function release(word, at, p, act) {
    const before = owing(p);
    const asBefore = () => { if (p.id) people.owing(p.id, before === word ? undefined : before); };
    if (p.id) people.owing(p.id, word);
    try {
      const did = await act();
      if (!did) asBefore(); else if (p.id) people.owed(p.id, word, at);
      return did;
    } catch (err) {
      if (err.code === 4 || final(err)) asBefore();
      throw err;
    }
  }
  const owing = (p) => people.all().find((q) => q.id === p.id)?.owing;

  // --- the shared list of those who said stop ----------------------------------------------

  // The newer of the two times counts, on both sides; the gateway sorts them itself.
  async function tellStop({ key, ends, utc: since, off }, row) {
    if (since > (row?.since ?? 0)) await marks(gateway.stops, { key, ends, stop: true, since });
    if (off && off > (row?.off ?? 0)) await ask(() => gateway.stops({ key, stop: false, since: off }));
  }
  let stopsAt = 0;
  let folderAt;
  const folderTime = () => { try { return fs.statSync(stopFolder).mtimeMs; } catch { return undefined; } };

  let sharing;
  const shareStops = () => { sharing ??= shareOnce().finally(() => { sharing = undefined; }); return sharing; };
  // For a stop of this moment: a run that is under way has read the list before it.
  const shareNow = async () => { await sharing?.catch(() => {}); await shareStops(); };
  async function shareOnce() {
    const stamp = stopFolder ? folderTime() : undefined;
    if (stamp === undefined) return; // no linked road on this box
    // Set before the try: one that fails is made again a minute later.
    stopsAt = now();
    folderAt = stamp;
    const rows = new Map((await ask(() => gateway.stops())).stops.map((row) => [row.key, row]));
    const { files, odd } = JSON.parse(await run('python3', ['-I', STOP_LIST, stopFolder], JSON.stringify([...rows.values()])));
    if (odd) log(`stops: ${odd} file(s) of the box's list cannot be read; they are left as they are`);
    let failed;
    for (const note of files) await tellStop(note, rows.get(note.key)).catch((err) => { failed = err; });
    if (failed) throw failed;
  }

  // --- the commands ----------------------------------------------------------------------------

  const NOBODY = 'nobody has said where your owner\'s own chat with you is: gc whatsapp door owner --to CONVERSATION (the Dynasty number), or --linked /path/to/wa.py (your own number), with --lang en, pt or es';
  const NO_EAR = 'Nothing listens there by itself: on any word of your owner\'s that means close, run gc whatsapp door close at once';
  // What Meta says of the number and the owner should hear.
  const meta = ({ health: h }) => [
    ...(['YELLOW', 'RED'].includes(h?.mark) ? [`Meta's mark for this number is ${h.mark}: tell your owner in one line`] : []),
    ...(h?.card_missing ? ['Meta has no card on file for this number: tell your owner in one line'] : []),
  ];
  const limits = ({ figures: f, answers_last_day: n }) => `the figures: ${f.lines} lines to one person after their last one; ${f.day === null ? 'no limit of answers a day' : `${f.day} answers a day`} (${n} in the last 24 hours); `
    + `${f.quiet_days ? `a chat comes back after ${f.quiet_days} quiet days` : 'no chat comes back by itself'}`;
  const isOpen = (d) => [`the door of this number is open since ${utc(d.opened_at)}: gc whatsapp people says who waits`, ...meta(d)];

  const commands = {
    async owner({ to, linked, line: name, lang }) {
      if (Boolean(to) === Boolean(linked)) throw new No(2, 'say one of the two: --to CONVERSATION, or --linked /path/to/wa.py');
      if (!Object.hasOwn(WORDS, String(lang))) throw new No(2, '--lang is the language in which your owner is asked: en, pt or es');
      if (linked) {
        try { linkedTool(linked, line.noTools); } catch (err) { throw new No(2, `--linked takes the whole path of the linked road's wa.py, and ${err.message}`); }
      }
      if (name && (to || typeof name !== 'string' || !/^[^\s-]\S*$/.test(name))) throw new No(2, '--line is the name of one of the linked road\'s lines, and goes with --linked');
      const next = to ? { road: 'dynasty', conversation_id: String(to) } : { road: 'linked', tool: linked, ...(name ? { line: name } : {}) };
      if (JSON.stringify(state.owner) === JSON.stringify(next)) {
        state.lang = lang;
        save();
        return [`your owner is asked in ${lang} from now on; their chat stays the one it is`];
      }
      if (state.owner && (await doorNow()).state === 'open') {
        throw new No(2, 'the door is open, and your owner\'s chat is changed only while it is closed: gc whatsapp door close first');
      }
      const before = { owner: state.owner, heard: state.heard };
      state.owner = next;
      try {
        // Read from here on: what they wrote before is no word on this door.
        if (to) {
          const [newest] = await records({ order: 'desc', limit: 1 });
          if (!newest) throw new No(2, 'gc has no line of that conversation: name it as gc shows it, whatsapp/CONVERSATION');
          const { at, id } = lineOf(newest);
          state.heard = { seq: newest.Sequence, id, at, shut: 0, since: 0 };
        }
      } catch (err) { Object.assign(state, before); throw err; }
      Object.assign(state, { lang, ask: null });
      story('owner', { road: next.road });
      save();
      return [`your owner's own chat is ${to ? 'the one on the Dynasty number. "Close the door" and "keep 1234" act there by themselves, within seconds' : `the one on your own number. ${NO_EAR}`}`];
    },

    async open({ session_id: session }) {
      // Said once, however long ago it was, and nobody is asked anew in that minute.
      const taken = () => {
        state.unsaid = { told: state.unsaid?.told ?? now() };
        save();
        return new No(4, 'your owner took it back or closed it after the question, or the door is held: nothing is open, and no question stands any more. Only when they want it open all the same, run this again in a minute: it asks them with a new code');
      };
      // A look that is under way can have asked before the owner's newest line came.
      await hearing?.catch(() => {});
      await hear();
      let before = shuts;
      let d = await doorNow();
      // On the other road nothing listens: a close since the sitting is looked for first.
      if (d.opened_at === null && d.joined_at && !state.shut && state.owner?.road === 'linked' && (await toolLines(d.joined_at)).some((l) => closes(l.text))) {
        await heardClose();
        before = shuts;
        d = await doorNow();
      }
      if (shuts !== before) throw new No(3, 'the door was closed in this moment, and that counts (nothing opened, nothing asked)');
      if (d.state === 'open') return [`${isOpen(d)[0]} (nothing done)`, ...meta(d)];
      if (d.state === 'held') throw new No(2, `the door is held, and no yes opens it now: ${d.words ?? d.why}`);
      if (d.opened_at === null && !state.shut && d.joined_at) {
        const answer = await opens({ at: now(), by: 'the sign-up sitting' }, before);
        // Between the sitting and the yes the gateway notes where the office answers.
        const early = !state.moved && now() < aWorkingDayAfter(d.joined_at)
          ? ['the sign-up is less than one working day old, so the gateway may not have seen yet whom your office is in the middle of a talk with. Tell your owner in one line: name those people with keep, or have a colleague write one line there'] : [];
        return [...isOpen(answer), limits(answer), ...early, ...(state.owner?.road === 'dynasty' ? [] : [state.owner ? NO_EAR : NOBODY])];
      }
      if (!state.owner) throw new No(2, NOBODY);
      if (!state.ask) {
        if (state.unsaid && now() - (state.unsaid.told ?? now()) < 60) throw taken();
        return question(session);
      }
      if (state.owner.road === 'linked') {
        const lines = await toolLines(state.ask.at);
        if (lines.some((l) => closes(l.text))) await heardClose();
        for (const l of lines) await act(l, lines);
        const after = await doorNow();
        if (after.state === 'open' && !state.closing) return isOpen(after);
        if (!state.ask) throw taken();
      }
      throw new No(4, `your owner has not answered yet: only a line of theirs with the code ${state.ask.code} alone, in their own chat, opens the door. The question of ${utc(state.ask.at)} stands, and nothing was sent again`);
    },

    async close() {
      const asked = Boolean(state.ask);
      shut('the assistant, by a command');
      try { await settle(); } catch (err) {
        throw new No(3, `the door is not closed yet: ${err.message}. SEND NOTHING TO ANYBODY on this number. It is tried again every few seconds until it is done: gc whatsapp door list says when`);
      }
      return [`the door of this number is closed: nobody is answered here. Only a new yes of your owner's opens it${asked ? '. The question to them does not stand any more' : ''}`];
    },

    async list() {
      const [d, { stops }, { chats }] = await Promise.all([doorNow(), ask(() => gateway.stops()), ask(() => gateway.chats())]);
      const said = stops.filter((s) => s.stopped);
      const here = new Map(people.all().map((p) => [p.id, p]));
      // One row a person: a Brazilian mobile was marked in both its spellings.
      const theirs = [...new Map(chats.map((c) => [accountKey(here.get(c.to)?.number ?? c.to), c])).values()];
      const ends = (c) => (here.has(c.to) ? people.nameOf(c.to).slice(2) : c.ends ?? c.to.slice(-4));
      return [
        state.closing ? 'the door of this number is being closed, and the gateway does not have it yet: SEND NOTHING'
          : d.state === 'open' ? isOpen(d)[0]
            : d.state === 'held' ? `the door of this number is held since ${utc(d.changed_at)}: ${d.words ?? d.why}`
              : d.opened_at === null ? 'the door of this number was never opened'
                : `the door of this number is closed since ${utc(d.changed_at)}${d.words ? `: ${d.words}` : ''}`,
        ...meta(d), limits(d),
        ...said.map((s) => `said stop: ${s.ends}, on ${day(s.since)} (${s.by === 'person' ? 'by their own word' : 'put there by the assistant'})`),
        ...theirs.map((c) => `${c.kept ? 'your owner keeps' : 'the office\'s chat'}: ${ends(c)}, since ${day(c.since)}${c.kept && !here.has(c.to) ? '; also as soon as they write' : ''}`),
        `done ${said.length} said stop (on all numbers of this box), ${theirs.length} chat(s) are the office's; nothing was opened`,
      ];
    },

    async keep({ who }) {
      const known = await everybody();
      const p = whom(keyOf(who), known, { named: true });
      await keep(p);
      return [`${nameOf(p)}: your owner's chat now. Nothing is read there and nothing is sent, until they write "${sentenceFor('back', p, known)}" in their own chat`
        + (p.id ? '' : '. Nobody with this number has written here yet: when somebody does, the chat is theirs from the first line')];
    },

    async back({ who }) {
      const known = await everybody();
      const p = whom(keyOf(who), known);
      const name = nameOf(p);
      const chat = given(p);
      if (p.id && !p.office && owing(p) !== 'back') return [`${name} is yours already (nothing changed)`];
      const l = await wordOn('back', p, known);
      if (!l) throw new No(4, `${name} stays as it was: your owner's own chat shows no line "${sentenceFor('back', p, known)}", alone in a message, as their newest one about this person. Ask them to write just that`);
      // Also the other spelling of their number, under which they may have been kept before they wrote.
      // Not when somebody else has that number too: it would give theirs back.
      const also = p.number && known.fits(p.number, true).length === 1 && spellings(p.number).length > 1 ? spellings(p.number) : [];
      await release('back', l.at, p, async () => {
        for (const to of new Set([...chat, ...also])) {
          const mark = await ask(() => gateway.chats({ to, whose: 'assistant', since: l.at }));
          if (mark.whose === 'office') throw new No(4, `${name} stays the office's: after your owner's line of ${utc(l.at)} somebody of the office wrote there, or your owner kept it again`);
        }
        return true;
      });
      return [`${name} is yours again, by your owner's line of ${utc(l.at)}. What the office writes there after it makes it theirs once more.${p.id ? ` Next: gc whatsapp read --chat ${name}` : ''}`];
    },

    async stop({ who }) {
      const known = await everybody();
      const read = shown(who, known);
      const p = read ?? whom(keyOf(who), known, { named: true });
      const name = read ? String(who).trim() : nameOf(p);
      for (const change of p.to ? given(p).map((to) => ({ to })) : [{ key: p.stop.key, ends: p.stop.ends }]) await ask(() => gateway.stops({ ...change, stop: true }));
      if (p.id) people.stopped(p.id);
      try { await shareNow(); } catch (err) {
        throw new No(3, `${name} said stop, and nothing is sent there on this number any more. But the list of this box's other numbers could not be written yet (${err.message}): it is tried again every minute`);
      }
      return [`${name} said stop: nothing is read there any more and nothing is sent, on every number of this box, and no last line goes out. Only your owner's own line "${sentenceFor('allow', p, known)}" ends that`];
    },

    async allow({ who }) {
      const asked = keyOf(who);
      // The other numbers of this box first: a stop that was said there counts too, and
      // can be somebody else's with the same digits.
      try { await shareNow(); } catch (err) {
        throw new No(3, `nobody can tell who said stop on the other numbers of this box (${err.message}): nothing was changed. Run this again`);
      }
      const known = await everybody();
      const p = whom(asked, known);
      const name = nameOf(p);
      const none = [`${name} is not on the list of those who said stop (nothing changed)`];
      // The list is kept by the number. Of somebody whose number Meta hides only the
      // gateway can say whether they are on it.
      const hidden = Boolean(p.id) && !p.number && !p.stop;
      const brokeOff = owing(p) === 'allow'; // the last try
      if (!hidden && !p.stop?.stopped) {
        if (p.stop && brokeOff) people.owed(p.id, 'allow', p.stop.off);
        return none;
      }
      const stays = `${name} stays on the list of those who said stop`;
      const l = await wordOn('allow', p, known);
      if (!l) throw new No(4, `${stays}: your owner's own chat shows no line "${sentenceFor('allow', p, known)}", alone in a message, as their newest one about this person. Never ask your owner to write it`);
      const freed = (row) => {
        if (row?.stopped) throw new No(4, `${stays}: they said stop at ${utc(row.since)} (${row.by === 'person' ? 'by their own word' : 'put there by the assistant'}), and your owner's line of ${utc(l.at)} is not newer. Never ask your owner to write it again`);
      };
      // The list has no name for somebody whose number Meta hides. Who that was shows in
      // the gateway's own list of people: the one who is stopped until now, and then not.
      const freedNow = async () => {
        const asked = new Map(people.all().map(({ id, said }) => [id, said]));
        return people.heard((await twice(() => gateway.window())).windows, asked);
      };
      const nameless = !p.id && await freedNow().then(() => true, () => false);
      const lifted = await release('allow', l.at, p, async () => {
        const row = await ask(() => gateway.stops({ ...(p.stop && /^[0-9a-f]{32}$/.test(p.stop.key) ? { key: p.stop.key } : { to: p.stop?.key ?? p.to }), stop: false, since: l.at }));
        try { await shareNow(); } catch (err) {
          throw new No(3, `your owner's line of ${utc(l.at)} was taken on this number, but the list of this box's other numbers could not be written yet (${err.message}): ${name} is not off it there. It is tried again every minute; run this again then`);
        }
        // Judged by what stands now: a newer stop keeps them on the list, also one that was
        // said on another number meanwhile and came in with that.
        freed((await ask(() => gateway.stops())).stops.find((other) => other.key === row.key));
        // since is 0 for whoever never said stop. One that was off already is no news.
        return row.since > 0 && (brokeOff || p.stop?.stopped || known.stopped(row.key));
      });
      if (!lifted) return none;
      if (nameless) {
        const [one, ...others] = await freedNow().catch(() => []);
        if (one && !others.length) people.counts(one, 'allow', l.at);
      }
      return [`${name} is off the list of those who said stop, by your owner's line of ${utc(l.at)}, on every number of this box. A stop word from then on counts again.${p.id ? ` Next: gc whatsapp read --chat ${name}` : ''}`];
    },

    async set({ name, value }) {
      if (name === 'hour') {
        if (!/^\d{1,2}$/.test(value) || Number(value) > 23) throw new No(2, 'hour takes a whole number from 0 to 23');
        state.hour = Number(value);
        save();
        return [`your owner's line of the day comes at ${state.hour}:00`];
      }
      const figure = Object.hasOwn(FIGURES, String(name)) ? FIGURES[name] : null;
      if (!figure) throw new No(2, 'set takes lines, day, quiet-days or hour');
      const n = figure.none && value === figure.none ? null : /^\d{1,6}$/.test(value) ? Number(value) : NaN;
      if (n !== null && !figure.takes(n)) throw new No(2, `${name} takes ${figure.range} (nothing changed)`);
      const was = (await doorNow()).figures[figure.key] ?? null;
      const told = (x) => x ?? figure.none;
      if (was === n) return [`${name} is ${told(n)} on this number already (nothing changed)`];
      const says = (l) => { const said = figureSaid(alone(l.text)); return said?.name === name && said.n === n; };
      const mine = await newest(says, (l) => takesBack(name, l.text));
      if (!mine) throw new No(4, `${name} stays at ${told(was)}: your owner's newest line about it does not say ${told(n)} and nothing else, or there is none, or a newer one can mean no. Ask them to write just this, alone in a message: ${exampleOf(name, n)}`);
      await ask(() => gateway.door({ [figure.key]: n }));
      const say = [`${name} is ${told(n)} on this number from now on, by your owner's line of ${utc(mine.at)}`];
      if (name === 'day' && !state.cautioned && was !== null && (n === null || n > was)) {
        state.cautioned = true;
        save();
        say.push(`TELL YOUR OWNER THIS ONCE, in their language, and ask nothing back: ${WORDS[state.lang].caution}`);
      }
      return say;
    },

    // The linked road's lists, once. What each field means: README.md, "The move".
    async move({ file: from }) {
      if (state.moved) return [`the linked road's lists were taken already at ${utc(state.moved.at)} (nothing done)`];
      const m = readMove(from);
      for (const s of m.stops) await tellStop(s);
      for (const c of m.chats) for (const to of spellings(c.number)) await ask(() => gateway.chats({ to, whose: 'office', ...(c.kept ? { keep: true } : {}), since: c.since }));
      if (m.lines) await ask(() => gateway.door({ lines: m.lines }));
      state.moved = { at: now() };
      story('moved', { stops: m.stops.length, chats: m.chats.length, kept: m.kept.length });
      save();
      return [
        `taken from the linked road of the number ending in ${m.ends}: ${m.stops.length} who said stop, ${m.chats.length} chat(s) that are the office's${m.lines ? `, and the figure of ${m.lines} lines` : ''}`,
        // Without its country code a number names nobody at the gateway, or somebody else.
        ...(m.kept.length ? [`NOT KEPT HERE YET are those whom your owner keeps and who have not written: ending in ${m.kept.join(', ')}. The list does not say which of these numbers have their country code. BEFORE THE DOOR IS OPENED tell your owner whom you could not keep: until then these people are answered like everybody. For each they write "keep" and the whole number, with + and the country code. Then for each: gc whatsapp door keep NUMBER`] : []),
        'people a day, the first week and the pause between two lines have no place on this road: there is no limit of people here',
        'No yes came along, for nobody can tell here on which number it was given. Nothing is open. After the sign-up sitting: gc whatsapp door open',
      ];
    },
  };

  // A fault is logged when it begins, when it changes and when it ends.
  const faults = {};
  async function told(what, act) {
    const fault = await act.then(() => '', (err) => err.message);
    if (fault !== (faults[what] ?? '')) log(`door: ${what}: ${fault || 'in order again'}`);
    faults[what] = fault;
  }
  return {
    get closing() { return Boolean(state.closing); },
    get hour() { return state.hour; },
    get owner() { return state.owner; },
    get lang() { return state.lang; },
    // Whom gc gives the owner's own chat to, for the doctor: {road, agent}; null when nobody
    // has said where that chat is. agent is null when the chat has no binding, for then the
    // city's routes decide; there is none on the linked road, nor when gc does not say.
    async assistant() {
      const { road, conversation_id: chat } = state.owner ?? {};
      if (road !== 'dynasty') return road ? { road } : null;
      try {
        const [bound] = (await gc.bindings(chat)).items;
        const agent = bound ? bound.AgentName || (await gc.session(bound.SessionID)).template : null;
        return { road, agent };
      } catch { return { road }; }
    },
    // A line of the tool's own into the owner's chat on the Dynasty number (handover.js).
    publish: (text, key) => publish(text, key),

    // Every few seconds: what the owner wrote, and the shared list of stops.
    // Side by side: a long list of stops holds up no close.
    async turn() {
      const due = folderTime() !== folderAt || now() - stopsAt >= STOPS_SECONDS;
      await Promise.all([told('the owner\'s lines', hear()), due && told('the list of stops', shareStops())]);
    },

    // POST /door/<verb>: {code, say}: the command prints the lines and ends with the code.
    routes: Object.fromEntries(Object.entries(commands).map(([verb, command]) => [`POST /door/${verb}`, async (body) => {
      try { return { status: 200, json: { code: 0, say: await command(body ?? {}) } }; } catch (err) {
        if (!(err instanceof No)) throw err;
        return { status: 200, json: { code: err.code, say: [err.code === 4 ? err.message : `ERR ${err.message}`] } };
      }
    }])),
  };
}

// The file of `wa.py door export`, whole and right or not at all.
function readMove(from) {
  const wrong = (what) => { throw new No(2, `this is no file of the linked road's lists: ${what} (nothing done)`); };
  let m;
  try { m = JSON.parse(fs.readFileSync(String(from), 'utf8')); } catch { return wrong('it cannot be read'); }
  if (m?.form !== 1) wrong('its form is not 1');
  const at = (text) => seconds(text) || wrong('a time in it cannot be read');
  const rows = (name) => (Array.isArray(m[name]) ? m[name] : wrong(`${name} is missing`));
  const number = (text) => (/^\d{8,15}$/.test(text) ? text : wrong('a number in it cannot be read'));
  const lines = m.figures?.lines ?? null;
  if (lines !== null && !(Number.isInteger(lines) && FIGURES.lines.takes(lines))) wrong('the figure of lines cannot be read');
  return {
    ends: /^\d{4}$/.test(m.number_ends) ? m.number_ends : wrong('number_ends is missing'),
    lines,
    chats: rows('chats').map((c) => ({ number: number(c.number), kept: c.kept === true, since: at(c.since) })),
    kept: rows('kept').map((k) => (/^\d{4,15}$/.test(k.digits) ? k.digits.slice(-4) : wrong('a number in it cannot be read'))),
    stops: rows('stops').map((s) => (/^[0-9a-f]{32}$/.test(s.key) && /^\d{4}$/.test(s.ends)
      ? { key: s.key, ends: s.ends, utc: at(s.utc), off: s.off ? at(s.off) : 0 } : wrong('a stop in it cannot be read'))),
  };
}
