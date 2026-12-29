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
import { aboutFigure, accountKey, alone, closes, exampleOf, figureSaid, named, speaksOf, spellings, withCountry } from './owner-words.js';
import { loadJSON, saveJSON } from './people.js';

export const HEAR_MS = 5000;
const STOPS_SECONDS = 60;
const LOOK_BACK = 7 * 24 * 60 * 60; // an older line of the owner's is asked for anew
const TOOL_MS = 100 * 1000; // under the two minutes that a command waits
const STOP_LIST = fileURLToPath(new URL('../stop-list.py', import.meta.url));
const WORDS = JSON.parse(fs.readFileSync(new URL('../../door-words.json', import.meta.url), 'utf8'));
// A letter, a digit, a letter, a digit, none that reads like another one.
const CODE = ['ABCDEFGHJKMNPQRSTUVWXYZ', '23456789', 'ABCDEFGHJKMNPQRSTUVWXYZ', '23456789'];
// The Dynasty number's adapter did not send, or nobody can tell (outbound.js failure).
const NOT_SENT = new Set(['window_closed', 'not_bound', 'not_enrolled', 'rate_limited', 'not_configured', 'gateway_refused']);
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
const seconds = (text) => (/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/.test(text ?? '') ? Math.floor(Date.parse(text) / 1000) : NaN);

// What a command answers when it did not do what was asked. code: 2 it cannot be
// asked so, 3 it could not be done, 4 no line of the owner's says it.
class No extends Error {
  constructor(code, message) { super(message); this.code = code; }
}

// A program's stdout; what it printed is the reason when it fails, and code how it ended.
export function run(program, args, input, timeout = TOOL_MS) {
  return new Promise((resolve, reject) => {
    const env = Object.fromEntries(Object.entries(process.env).filter(([name]) => !name.startsWith('WHATSAPP_')));
    const child = execFile(program, args, { timeout, maxBuffer: 16 * 1024 * 1024, env }, (err, stdout, stderr) => {
      if (!err) resolve(stdout);
      else reject(Object.assign(new Error(`${stdout.trim().split('\n').at(-1) || stderr.trim().split('\n').at(-1) || err.message}`.slice(0, 300)), { code: err.code }));
    });
    child.stdin.on('error', () => {}); // a program that ended early has not read it
    child.stdin.end(input ?? '');
  });
}

export function openDoor(line, { gcAPIBase, city, stopFolder }) {
  const { gateway, people, log } = line;
  const file = path.join(line.dir, 'door.json');
  const now = () => Math.floor(line.clock() / 1000);
  const gc = createGcClient({ base: gcAPIBase, city });
  const state = {
    form: 1, owner: null, lang: 'en',
    // The last line of the owner's chat that was read: its place and id in gc's record
    // and its hour; the place of the last close; from which hour on a line is new.
    heard: { seq: 0, id: '', at: 0, shut: 0, since: 0 },
    ask: null, yes: null, closing: null, shut: null, hour: null, moved: null, cautioned: false, history: [],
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
            : err.status ? `the gateway said no (${err.json?.error ?? err.status})` : 'the gateway did not answer';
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
    state.ask = null;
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
    try { said = await run('python3', ['-I', state.owner.tool, ...args]); } catch (err) { throw new No(3, `the linked road's tool said: ${err.message}`); }
    try { return JSON.parse(said.trim().split('\n').at(-1)); } catch { throw new No(3, 'the linked road\'s tool gave no answer that can be read'); }
  }
  const toolLines = async (since) => {
    const { lines } = await tool('asked', '--after', utc(since));
    if (!Array.isArray(lines)) throw new No(3, 'the linked road\'s tool gave no answer that can be read');
    return lines.map((l) => ({ at: seconds(l.utc), id: l.id, text: String(l.text ?? '') })).filter((l) => l.at);
  };

  // The owner's lines since then, the newest first.
  async function lately(since) {
    if (!state.owner) throw new No(2, NOBODY);
    if (state.owner.road === 'linked') return (await toolLines(since)).reverse();
    return (await records({ order: 'desc', limit: 200 })).filter(isOwners).map(lineOf).filter((l) => l.at >= since);
  }

  // What the owner wrote, a line at a time and in its order. A throw says that
  // the line has to be read again.
  async function act(l) {
    const whole = withCountry(l.text);
    let nobodyHere = false;
    for (const key of new Set(l.text.split('\n').flatMap((row) => [...named('keep', row)]))) {
      try {
        const names = await keep(key, whole.has(key), l.at);
        nobodyHere ||= !names.length;
      } catch (err) {
        if (!final(err)) throw err;
        log(`door: a "keep" of the owner's was not taken: ${err.message}`);
      }
    }
    if (nobodyHere) log('door: the owner keeps somebody who has not written here: that needs the whole number, with + and its country code');
    if (state.ask && alone(l.text, false).toUpperCase() === state.ask.code) {
      try { await opens({ at: l.at, by: 'the owner\'s answer to the question', id: l.id }, shuts); } catch (err) {
        if (!final(err)) throw err;
        // Held by us or by a check: this yes opens nothing, now or later.
        state.ask = null;
        log(`door: the owner said yes and the door was not opened: ${err.message}`);
      }
    }
  }
  // A close among lines that came goes before all the rest of them, whenever it was
  // written: nothing that the gateway does not take now may hold it up, and one
  // closing too many costs a new yes, no more.
  async function heardClose() {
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
      body: { session_id: session || 'whatsapp-clients', conversation: conversationRef(city, state.owner.conversation_id), text, idempotency_key: key },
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
    const code = CODE.map((signs) => signs[crypto.randomInt(signs.length)]).join('');
    const text = WORDS[state.lang].question.replace('{code}', code);
    // Written down first: an answer can only be found to a question that stands.
    state.ask = { code, at: now() };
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

  // Everybody whom a key names: by the number's last digits, by a whole number in
  // another spelling (without its ninth digit, its country or its area), or by the
  // last signs of Meta's id where people.js names somebody so: Meta gives no number,
  // or two people have the same. Those two are both named by its digits.
  function known(key) {
    const all = people.all();
    const alike = (p) => p.number && all.some((q) => q.id !== p.id && q.number === p.number);
    return all.filter((p) => p.number?.endsWith(key)
      || (/^\d{8,}$/.test(key) && p.number && [0, 2, 4].some((n) => accountKey(p.number.slice(0, n) + key) === accountKey(p.number)))
      || ((!p.number || alike(p)) && p.id.replace(/[^0-9A-Za-z]/g, '').toLowerCase().endsWith(key.toLowerCase())));
  }

  // Somebody who has not written here is known by a whole number alone, and only the
  // + before it says that the country code is there: the gateway compares whole
  // numbers, so one without it would name nobody, or somebody else.
  const strange = (key, whole) => (whole && /^\d{8,15}$/.test(key) ? spellings(key) : []);
  const NEEDS = 'For somebody who has not written yet, say the whole number, with + and its country code';

  function keyOf(who) {
    const text = String(who ?? '').trim();
    const key = text.replace(/^p-/, '').replace(/^\+|[\s().-]/g, '');
    if (/^[0-9A-Za-z]{4,}$/.test(key)) return { key, whole: text.startsWith('+') };
    throw new No(2, `say whom: p- and the last four digits, as gc whatsapp people prints them. ${NEEDS}`);
  }
  // The one person a command names: {key, name, ids: what the gateway is given, id: when known here}.
  function whom(who) {
    const { key, whole } = keyOf(who);
    const those = known(key);
    if (those.length > 1) throw new No(2, `more than one person has these last digits: say ${those.map((p) => people.nameOf(p.id)).join(' or ')}`);
    if (those.length) return { key, name: people.nameOf(those[0].id), id: those[0].id, ids: [those[0].id] };
    return { key, name: `the number ending in ${key.slice(-4)}`, ids: strange(key, whole) };
  }
  const nobody = () => new No(2, `nobody with these last digits has written here. ${NEEDS}`);

  // The office's, by the owner's own word: every chat that the key names, for it
  // only shuts. since: the hour of the owner's line; without one, the gateway's own
  // now. Who was marked; none for somebody unknown whose whole number is not said.
  async function keep(key, whole, since) {
    const those = known(key);
    const ids = those.length ? those.map((p) => p.id) : strange(key, whole);
    for (const to of ids) {
      const mark = await marks(gateway.chats, { to, whose: 'office', keep: true, since });
      if (since === undefined && mark.whose !== 'office') throw new No(3, 'the gateway did not make that chat your owner\'s. SEND NOTHING THERE');
    }
    return those.length ? those.map((p) => people.nameOf(p.id)) : ids.slice(0, 1).map((id) => `the number ending in ${id.slice(-4)}`);
  }

  // The owner's newest line about this very person, when it says this word of them
  // and nothing else. several: whether a key names more people than are known here.
  async function wordOn(word, who, several = () => false) {
    const only = (key) => !several(key) && (who.id ? known(key).length === 1 && known(key)[0].id === who.id
      : who.key === key || (who.ids.length > 0 && accountKey(key) === accountKey(who.key)));
    // Fewer digits than a whole number can mean them too, when the line says no.
    const any = (key) => (who.id ? known(key).some((p) => p.id === who.id)
      : who.key.endsWith(key) || key.endsWith(who.key) || accountKey(key) === accountKey(who.key));
    const says = (w, l) => [...named(w, alone(l.text))].some(only);
    for (const l of await lately(now() - LOOK_BACK)) {
      if (says(word, l)) return l;
      if (!says(word === 'back' ? 'allow' : 'back', l) && [...speaksOf(l.text)].some(any)) break;
    }
    return null;
  }
  function sentenceFor(word, who) {
    const signs = who.id ? who.name.slice(2) : who.key.length < 8 ? who.key : 'THE WHOLE NUMBER';
    return `${word === 'back' ? 'give back' : 'allow'} ${/^\d+$|^THE/.test(signs) ? '' : 'p-'}${signs}`;
  }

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
    async owner({ to, linked, lang }) {
      if (Boolean(to) === Boolean(linked)) throw new No(2, 'say one of the two: --to CONVERSATION, or --linked /path/to/wa.py');
      if (!Object.hasOwn(WORDS, String(lang))) throw new No(2, '--lang is the language in which your owner is asked: en, pt or es');
      if (linked && !(path.isAbsolute(linked) && fs.existsSync(linked))) throw new No(2, '--linked takes the whole path of the linked road\'s wa.py, and there is no such file');
      const next = to ? { road: 'dynasty', conversation_id: String(to) } : { road: 'linked', tool: linked };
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
      // A look that is under way can have asked before the owner's newest line came.
      await hearing?.catch(() => {});
      await hear();
      // On the other road nothing listens: a close since its lists were written is looked for first.
      if (state.moved?.yes && !state.shut && state.owner?.road === 'linked' && (await toolLines(state.moved.written)).some((l) => closes(l.text))) await heardClose();
      const before = shuts;
      const d = await doorNow();
      if (shuts !== before) throw new No(3, 'the door was closed in this moment, and that counts (nothing opened, nothing asked)');
      if (d.state === 'open') return [`${isOpen(d)[0]} (nothing done)`, ...meta(d)];
      if (d.state === 'held') throw new No(2, `the door is held, and no yes opens it now: ${d.words ?? d.why}`);
      if (d.opened_at === null && !state.shut && (state.moved?.yes || d.joined_at)) {
        const answer = await opens({ at: now(), by: state.moved?.yes ? 'the yes on the linked road' : 'the sign-up sitting' }, before);
        // Between the sitting and the yes the gateway notes where the office answers.
        const early = !state.moved && now() < aWorkingDayAfter(d.joined_at)
          ? ['the sign-up is less than one working day old, so the gateway may not have seen yet whom your office is in the middle of a talk with. Tell your owner in one line: name those people with keep, or have a colleague write one line there'] : [];
        return [...isOpen(answer), limits(answer), ...early, ...(state.owner?.road === 'dynasty' ? [] : [state.owner ? NO_EAR : NOBODY])];
      }
      if (!state.owner) throw new No(2, NOBODY);
      if (!state.ask) return question(session);
      if (state.owner.road === 'linked') {
        const lines = await toolLines(state.ask.at);
        if (lines.some((l) => closes(l.text))) await heardClose();
        for (const l of lines) await act(l);
        const after = await doorNow();
        if (after.state === 'open' && !state.closing) return isOpen(after);
        if (!state.ask) throw new No(4, 'your owner closed it after the question, or the door is held: nothing is open, and no question stands any more');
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
      const { key, whole } = keyOf(who);
      const names = await keep(key, whole);
      if (!names.length) throw nobody();
      const here = known(key).length > 0;
      return [`${names.join(' and ')}: your owner's chat now. Nothing is read there and nothing is sent, until they write "${sentenceFor('back', { id: here, name: names[0], key })}" in their own chat`
        + (here ? '' : '. Nobody with this number has written here yet: when somebody does, the chat is theirs from the first line')];
    },

    async back({ who }) {
      const p = whom(who);
      if (!p.ids.length) throw nobody();
      const l = await wordOn('back', p);
      if (!l) throw new No(4, `${p.name} stays as it was: your owner's own chat shows no line "${sentenceFor('back', p)}", alone in a message, as their newest one about this person. Ask them to write just that`);
      // Also the other spelling of their number, under which they may have been kept before they wrote.
      // Not when somebody else has that number too: it would give theirs back.
      const { number } = p.id ? people.find(p.name) : {};
      const also = number && known(number).length === 1 && spellings(number).length > 1 ? spellings(number) : [];
      for (const to of [...p.ids, ...also]) {
        const mark = await ask(() => gateway.chats({ to, whose: 'assistant', since: l.at }));
        if (mark.whose === 'office') throw new No(4, `${p.name} stays the office's: after your owner's line of ${utc(l.at)} somebody of the office wrote there, or your owner kept it again`);
      }
      if (p.id) people.owed(p.id);
      return [`${p.name} is yours again, by your owner's line of ${utc(l.at)}. What the office writes there after it makes it theirs once more.${p.id ? ` Next: gc whatsapp read --chat ${p.name}` : ''}`];
    },

    async stop({ who }) {
      const p = whom(who);
      if (!p.ids.length) throw nobody();
      for (const to of p.ids) await ask(() => gateway.stops({ to, stop: true }));
      try { await shareNow(); } catch (err) {
        throw new No(3, `${p.name} said stop, and nothing is sent there on this number any more. But the list of this box's other numbers could not be written yet (${err.message}): it is tried again every minute`);
      }
      return [`${p.name} said stop: nothing is read there any more and nothing is sent, on every number of this box, and no last line goes out. Only your owner's own line "${sentenceFor('allow', p)}" ends that`];
    },

    async allow({ who }) {
      const p = whom(who);
      const before = new Map((await ask(() => gateway.stops())).stops.map((s) => [s.key, s]));
      let targets = p.ids.map((to) => ({ to }));
      if (!targets.length) {
        // Somebody who said stop on another number of this box, by the digits that the list prints.
        targets = [...before.values()].filter((s) => s.stopped && s.ends === p.key).map(({ key }) => ({ key }));
        if (!targets.length) throw nobody();
        if (targets.length > 1) throw new No(2, 'more than one person with these last digits said stop: say the whole number');
      }
      // Four digits can be those of somebody else who said stop, also on another number of this box.
      const several = (key) => key.length < 8 && [...before.values()].filter((s) => s.stopped && s.ends.toLowerCase() === key.slice(-4).toLowerCase()).length > 1;
      const l = await wordOn('allow', p, several);
      if (!l && several(p.id ? p.name.slice(2) : p.key)) throw new No(4, `${p.name} stays on the list of those who said stop: more than one person with these last digits said stop, so only a line of your owner's "allow THE WHOLE NUMBER" frees one of them. Never ask your owner to write it`);
      if (!l) throw new No(4, `${p.name} stays on the list of those who said stop: your owner's own chat shows no line "${sentenceFor('allow', p)}", alone in a message, as their newest one about this person. Never ask your owner to write it`);
      const rows = [];
      for (const target of targets) rows.push(await ask(() => gateway.stops({ ...target, stop: false, since: l.at })));
      if (rows.some((row) => row.stopped)) throw new No(4, `${p.name} stays on the list of those who said stop: their stop is as new as your owner's line of ${utc(l.at)}, or newer. Never ask your owner to write it again`);
      if (!rows.some((row) => before.get(row.key)?.stopped)) return [`${p.name} is not on the list of those who said stop (nothing changed)`];
      if (p.id) people.owed(p.id);
      await shareNow().catch((err) => log(`stops: ${err.message}`));
      return [`${p.name} is off the list of those who said stop, by your owner's line of ${utc(l.at)}, on every number of this box. A stop word from then on counts again.${p.id ? ` Next: gc whatsapp read --chat ${p.name}` : ''}`];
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
      let mine;
      for (const l of await lately(now() - LOOK_BACK)) {
        const said = figureSaid(alone(l.text));
        if (said?.name === name && said.n === n) { mine = l; break; }
        if (aboutFigure(name, l.text)) break;
      }
      if (!mine) throw new No(4, `${name} stays at ${told(was)}: your owner's newest line about it does not say ${told(n)} and nothing else, or there is none. Ask them to write just this, alone in a message: ${exampleOf(name, n)}`);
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
      for (const k of m.kept) for (const to of spellings(k.digits)) await ask(() => gateway.chats({ to, whose: 'office', keep: true, since: k.since }));
      if (m.lines) await ask(() => gateway.door({ lines: m.lines }));
      state.moved = { at: now(), written: m.written, yes: m.yes };
      story('moved', { stops: m.stops.length, chats: m.chats.length, kept: m.kept.length });
      save();
      return [
        `taken from the linked road of the number ending in ${m.ends}: ${m.stops.length} who said stop, ${m.chats.length} chat(s) that are the office's${m.lines ? `, and the figure of ${m.lines} lines` : ''}`,
        ...(m.unsure.length ? [`ASK YOUR OWNER ONCE MORE about those whom they keep and who have not written yet: ending in ${m.unsure.join(', ')}. Here only a whole number with + and the country code holds, and the list does not say which of these have it. Then for each: gc whatsapp door keep NUMBER`] : []),
        'people a day, the first week and the pause between two lines have no place on this road: there is no limit of people here',
        m.yes ? 'the door was open there, and that yes belongs to the number. Nothing is open here yet. Next: gc whatsapp door open' : 'the door was not open there, so no yes came along',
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
  const kept = rows('kept').map((k) => (/^\d{4,15}$/.test(k.digits) ? { digits: k.digits, since: at(k.since) } : wrong('a number in it cannot be read')));
  return {
    ends: /^\d{4}$/.test(m.number_ends) ? m.number_ends : wrong('number_ends is missing'),
    written: at(m.written),
    yes: m.yes ? at(m.yes.utc) : null,
    lines,
    chats: rows('chats').map((c) => ({ number: number(c.number), kept: c.kept === true, since: at(c.since) })),
    kept: kept.filter((k) => k.digits.length >= 8),
    unsure: kept.map((k) => k.digits.slice(-4)),
    stops: rows('stops').map((s) => (/^[0-9a-f]{32}$/.test(s.key) && /^\d{4}$/.test(s.ends)
      ? { key: s.key, ends: s.ends, utc: at(s.utc), off: s.off ? at(s.off) : 0 } : wrong('a stop in it cannot be read'))),
  };
}
