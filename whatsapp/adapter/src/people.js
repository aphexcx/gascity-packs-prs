// people.js — the people who write to a clients' line, and the talk with each.
//
//   data/people.json          by person: who they are and how far their talk is
//   data/talk/<hash>.jsonl    one person's talk, both sides, a line each
//
// This is the only place on the box that holds a client's words: none of them
// goes to gc, whose store cannot give up one person's lines again. So to
// forget a person is to remove one file and one entry. The process is the one
// writer; a command asks it.
//
// A person's key is the id the gateway files them under (render.js
// conversationOf). It is never shown: a command names somebody p-1234.
//
// Every line of a talk has a number n. A person's entry says how far each side
// is: `in` is their last line that wants an answer, `seen` how far a read has
// shown, `done` how far it is answered. Whoever has a line behind `seen` waits.
// `names` are those under which the last read showed this person: a name is the end
// of a number, and a number can pass to somebody else.
// `said` is their last line that says something new. `word` is what the gateway last
// said of a send to them, `word_on` what `said` was when it was asked: a word does not
// speak for a line that came after it.
// `given` says how far their talk was when the owner's word counted: `back` gave the
// chat back, `allow` allowed them again, each with the number of the last line that was
// there. `stopped` is how far it was when a stop was first seen, for as long as it stands.
// Times are Unix seconds, as at the gateway.

import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';

import { conversationOf, numberOf } from './render.js';

export const KEPT_SECONDS = 90 * 24 * 60 * 60;

// What wants an answer: the types that open the 24 hours at the gateway
// (gateway/src/clients.ts isLine), and somebody's first message when Meta says
// that it could not pass it on (NOT_PASSED_ON): it stands on the business's phone,
// and here it is a line without words. Only their first: the same notice comes
// when an old device of theirs receives a line of the business, and would answer
// each answer. A reaction, an edit, a deletion and what else Meta calls unsupported
// make nobody wait.
const WANTS = new Set(['text', 'image', 'audio', 'video', 'document', 'sticker', 'location', 'contacts', 'interactive', 'button', 'order']);
const NOT_PASSED_ON = 131060;
export const notPassedOn = ({ kind, message }) => kind === 'message' && message?.errors?.[0]?.code === NOT_PASSED_ON;

// The gateway's words by which the chat is the assistant's: a line may go, or none may
// go now for its number or its hour alone, which the gateway looks at last. With any
// other word, and with none, nothing of the chat is shown.
export const OURS = new Set([null, 'window_closed', 'lines_spent', 'day_spent']);

const SAYS = {
  text: (m) => m.body,
  order: (m) => m.text,
  reaction: (m) => m.emoji,
  button: (m) => m.text,
  interactive: (m) => (m.button_reply ?? m.list_reply)?.title,
  location: (m) => [m.name, m.address, [m.latitude, m.longitude].join(', ')].filter(Boolean).join(', '),
  edit: (m) => m.message?.text?.body ?? m.message?.[m.message?.type]?.caption,
};

export const wants = (line) => line.by === 'them' && (WANTS.has(line.type) || line.first === true);
// Beside those a new wording; a reaction and a deletion say nothing new.
const says = (line) => wants(line) || (line.by === 'them' && line.type !== 'reaction' && Boolean(line.text));
// Makes nobody wait, and an answer may not hold any more.
export const changes = (line) => line.by === 'them' && (line.type === 'edit' || line.type === 'revoke');
// What the gateway looks at before it looks for a stop (gateway/src/clients.ts verdict):
// it says nothing of one.
const BEFORE_A_STOP = new Set(['not_bound', 'door_closed', 'no_line']);
const refuse = (status, message) => Object.assign(new Error(message), { status });

// One delivery as a line of a talk; null for a report that says nothing new.
function lineOf({ kind, message = {}, received_at: received }, now) {
  const at = Math.min(Number(message.timestamp) || received || now, now);
  if (kind === 'status') {
    if (message.status !== 'failed') return null;
    return { at, by: 'meta', type: 'failed', id: `${message.id}:failed`, of: message.id, code: message.errors?.[0]?.code };
  }
  const type = String(message.type ?? 'unknown');
  const said = message[type] ?? {};
  const text = SAYS[type] ? SAYS[type](said) : said.caption;
  // An empty field is left out: JSON.stringify drops what is undefined.
  return {
    at, by: 'them', type, id: message.id, text: text || undefined, name: said.filename,
    of: said.message_id ?? said.original_message_id ?? message.context?.id, code: message.errors?.[0]?.code,
  };
}

// All of it, or an error: a disk that fills up takes a part and says so only by
// the count.
function write(fd, text) {
  const bytes = Buffer.from(text);
  for (let done = 0; done < bytes.length;) done += fs.writeSync(fd, bytes, done);
}

function sync(fd) {
  try { fs.fsyncSync(fd); } finally { fs.closeSync(fd); }
}

// The whole file or the old one, never a half, also after a power cut.
export function saveJSON(file, value) {
  const fd = fs.openSync(`${file}.new`, 'w', 0o600);
  try { write(fd, JSON.stringify(value)); } finally { sync(fd); }
  fs.renameSync(`${file}.new`, file);
  sync(fs.openSync(path.dirname(file), 'r'));
}

export function loadJSON(file, fallback) {
  let text;
  try { text = fs.readFileSync(file, 'utf8'); } catch (err) {
    if (err.code === 'ENOENT') return fallback;
    throw err;
  }
  // Never the parser's own words, which quote the file.
  try { return JSON.parse(text); } catch { throw new Error(`${file} cannot be read; it is left as it is`); }
}

// now: () => Unix seconds
export function openPeople({ dir, now }) {
  const file = path.join(dir, 'people.json');
  const talks = path.join(dir, 'talk');
  fs.mkdirSync(talks, { recursive: true, mode: 0o700 });
  const people = new Map(Object.entries(loadJSON(file, { people: {} }).people));
  // What the gateway taught and is not in the file yet, by person: of each thing what this
  // process knew before, and what it knows now.
  const unkept = new Map();
  function learned(id, what, was, is) {
    const mine = unkept.get(id) ?? {};
    unkept.set(id, { ...mine, [what]: [what in mine ? mine[what][0] : was, is] });
  }

  const save = () => saveJSON(file, { form: 1, people: Object.fromEntries(people) });
  const hash = (id) => crypto.createHash('sha256').update(id).digest('hex').slice(0, 32);
  const talkFile = (id) => path.join(talks, `${hash(id)}.jsonl`);

  function talk(id) {
    let text;
    try { text = fs.readFileSync(talkFile(id), 'utf8'); } catch (err) {
      if (err.code === 'ENOENT') return [];
      throw err;
    }
    // What stands behind the last line's end was cut off by a crash: nobody was
    // told that we have it, so it comes again.
    const lines = text.slice(0, text.lastIndexOf('\n') + 1).split('\n').filter(Boolean);
    try { return lines.map((line) => JSON.parse(line)); } catch { throw new Error('a talk cannot be read; it is left as it is'); }
  }

  // Puts lines behind the talk, each message once, in one write; the number of
  // each. The full message can follow the notice that it was not passed on under
  // the same id, and is no copy of it.
  function add(id, person, lines) {
    const key = (l) => (l.code === NOT_PASSED_ON ? `${l.id}:notice` : l.id);
    const had = new Map(talk(id).map((l) => [key(l), l.n]));
    let last = Math.max(person.n, ...had.values());
    let text = '';
    const numbers = lines.map((line) => {
      if (line.id && had.has(key(line))) return had.get(key(line));
      last += 1;
      had.set(key(line), last);
      text += `${JSON.stringify({ n: last, ...line })}\n`;
      return last;
    });
    if (text) {
      const fd = fs.openSync(talkFile(id), 'a+', 0o600);
      try {
        const whole = fs.readFileSync(fd).lastIndexOf(0x0a) + 1;
        if (whole < fs.fstatSync(fd).size) fs.ftruncateSync(fd, whole);
        write(fd, text);
      } finally { sync(fd); }
    }
    person.n = last;
    return numbers;
  }

  // Who still waits, after a line came or a read or an answer moved a mark.
  function count(id, person) {
    const open = person.in > person.seen ? talk(id).filter((l) => wants(l) && l.n > person.seen) : [];
    Object.assign(person, { unread: open.length, since: open[0]?.at ?? null });
  }

  function entry(id) {
    const person = people.get(id);
    if (!person) throw refuse(404, 'nothing is kept of this person any more');
    return person;
  }

  // The signs a person is named by: the number's, or those of Meta's id when it
  // gives no number, or when two have the same (a number that somebody new has).
  function ending(end) {
    const has = new Map();
    for (const { number } of people.values()) has.set(number, (has.get(number) ?? 0) + 1);
    return [...people]
      .map(([id, { number }]) => ({ id, signs: number && has.get(number) === 1 ? number : id.replace(/[^0-9A-Za-z]/g, '') }))
      .filter(({ signs }) => signs.endsWith(end));
  }

  function nameOf(id) {
    const own = (ending('').find((p) => p.id === id) ?? entry(id)).signs;
    let k = 4;
    while (k < own.length && ending(own.slice(-k)).length > 1) k += 1;
    return `p-${own.slice(-k)}`;
  }

  function change(id, how) {
    const person = entry(id);
    how(person);
    count(id, person);
    save();
    return person;
  }

  // at: the second of the owner's line. The word stands behind the lines that were there
  // and are not newer; what comes in later stands below it, whatever its hour, for to
  // stop once too often is the safe side.
  function settle(id, p, word, at) {
    const newer = talk(id).find((l) => l.at > at);
    p.given = { ...p.given, [word]: newer ? newer.n - 1 : p.n };
    if (word === 'allow') delete p.stopped;
  }

  function forget(ids) {
    // The words first: what ends in between leaves an entry, which can be
    // forgotten again, and never a talk that nobody finds.
    const gone = ids.map((id) => [id, people.get(id)]);
    for (const id of ids) {
      fs.rmSync(talkFile(id), { force: true });
      people.delete(id);
    }
    try {
      if (ids.length) save();
    } catch (err) {
      for (const [id, person] of gone) people.set(id, person);
      throw new Error(`the talk is gone, but the list of people could not be written (${err.code}): say it again`);
    }
    return ids.length;
  }

  return {
    talk,
    nameOf,
    all: () => [...people].map(([id, person]) => ({ id, ...person })),

    // What the gateway delivered, each into its person's own file. The ids of
    // those that are safe there when this returns: only they may be confirmed.
    // What cannot be written stays at the gateway and holds up nobody else.
    // counted(delivery): whether the gateway took it for a line of theirs. Somebody
    // who was forgotten is unknown here and known there, and a notice about them is
    // no first message.
    take(deliveries, { counted = () => false, onFault = () => {}, onNotice = () => {} } = {}) {
      const safe = [];
      const came = new Map();
      for (const delivery of deliveries) {
        try {
          const line = lineOf(delivery, now());
          const id = conversationOf(delivery);
          if (!line) safe.push(delivery.id);
          else if (!id) throw new Error('it names no person');
          else came.set(id, [...(came.get(id) ?? []), { delivery, line }]);
        } catch (err) { onFault(err); }
      }
      for (const [id, those] of came) {
        try {
          // Only a line makes somebody known: a report or a reaction about a talk
          // that is forgotten says nothing.
          const first = those.find(({ delivery, line }) => wants(line) || (notPassedOn(delivery) && counted(delivery)))?.line;
          if (first?.code === NOT_PASSED_ON && !people.has(id)) first.first = true;
          if (people.has(id) || first) {
            const person = people.get(id) ?? { number: null, user_id: null, first: first.at, last: first.at, n: 0, in: 0, seen: 0, done: 0, since: null, unread: 0, told: null };
            // First, so that somebody whose newest line cannot be written down does not
            // count as one who has been gone for 90 days.
            for (const { line } of those) if (line.by === 'them') person.last = Math.max(person.last, line.at);
            const numbers = add(id, person, those.map(({ line }) => line));
            those.forEach(({ delivery, line }, i) => {
              if (line.by !== 'them') return;
              person.number = numberOf(delivery) || person.number;
              person.user_id = delivery.user_id ?? person.user_id;
              if (wants(line)) person.in = Math.max(person.in, numbers[i]);
              if (says(line)) person.said = Math.max(person.said ?? 0, numbers[i]);
            });
            count(id, person);
            people.set(id, person);
          } else if (those.some(({ delivery }) => notPassedOn(delivery))) onNotice();
          safe.push(...those.map(({ delivery }) => delivery.id));
        } catch (err) { onFault(err); }
      }
      if (safe.length) save();
      return safe;
    },

    // The one person a name means, or why there is none. `who` tells them from
    // somebody else who has the name later, without their id.
    find(chat) {
      const end = /^p-([0-9A-Za-z]{4,})$/.exec(String(chat ?? ''))?.[1];
      if (!end) throw refuse(400, 'a person is named p- and the last four signs or more, as gc whatsapp people prints them');
      const [one, two] = ending(end).map(({ id }) => id);
      if (!one) throw refuse(404, 'nobody with these last signs is kept here (gc whatsapp people lists who wrote in the last 24 hours). Nobody is written to who did not write first');
      if (two) throw refuse(409, `more than one person has these last signs: say ${ending(end).map(({ id }) => nameOf(id)).join(' or ')}`);
      return { id: one, who: hash(one), chat: nameOf(one), ...entry(one) };
    },

    // A read has shown the talk as far as line n, to somebody who calls the person by
    // these names. Each of them means this person now and nobody else.
    seen: (id, n, names = []) => change(id, (p) => {
      for (const other of people.values()) if (other.names) other.names = other.names.filter((name) => !names.includes(name));
      Object.assign(p, { seen: Math.max(p.seen, Math.min(n, p.n)), told: null, names: [...(p.names ?? []), ...names] });
    }),

    // A line of ours that the gateway took. It answers what a read had shown, or
    // their lines up to `after` when it says so (door.js); a line that came in
    // since then waits on.
    wrote: (id, line) => change(id, (p) => {
      add(id, p, [{ at: now(), by: 'us', ...line }]);
      p.done = Math.max(p.done, line.after ?? p.seen);
    }),

    // Nobody waits there any more: the chat was handed over.
    settled: (id) => change(id, (p) => Object.assign(p, { seen: p.n, done: p.n, told: null })),

    // Their last line waits again, to be looked at: the chat was given back, and
    // what the gateway had said of it before holds no more: it took that change. Only of
    // the office's chat does that say whose it is now. owing (back or allow, what is
    // under way) is written down before the gateway is asked for that, and holds until
    // owed is said. word and at: as counts takes them.
    owing: (id, word) => change(id, (p) => { p.owing = word; }),
    owed: (id, word, at) => change(id, (p) => {
      const before = Math.max(p.in - 1, 0);
      if (p.word === 'office_chat') Object.assign(p, { word: null, word_on: p.said });
      else if (!OURS.has(p.word)) Object.assign(p, { word: undefined, word_on: undefined });
      Object.assign(p, { seen: Math.min(p.seen, before), done: Math.min(p.done, before), told: null, owing: undefined });
      if (word) settle(id, p, word, at);
    }),
    // The owner's word counts for this person, and nobody waits by it.
    counts: (id, word, at) => change(id, (p) => settle(id, p, word, at)),
    stopped: (id) => change(id, (p) => { p.stopped ??= p.n; }),

    // A wake told of these people, as all() gave them when it went. Whoever was
    // read or forgotten while it was on its way was not told of.
    told(those, at) {
      for (const { id, seen } of those) {
        const person = people.get(id);
        if (person?.seen === seen) person.told = { at, times: (person.told?.times ?? 0) + 1 };
      }
      save();
    },

    // The gateway's word on whoever wrote in the last 24 hours (GET /v1/window): the
    // code a send would be refused with, or null. After that it says nothing more of
    // them, and the last word still tells whose chat it was. It is only remembered
    // here, for a command that asks must write nothing; the loop calls keep().
    // asked: by person, what `said` was when it was asked. An answer that leaves the code
    // out is no word.
    // Whoever was stopped and is not any more was allowed again, by whatever road. When
    // the owner said it is not known then, so the word stands where the stop was first
    // seen: what they wrote since counts as new. The answer: whom it found allowed again.
    heard(windows, asked) {
      const freed = [];
      for (const { conversation_id: id, refused } of windows) {
        const person = people.get(id);
        if (!person || refused === undefined) continue;
        const on = asked.get(id);
        const { word, word_on: wordOn, stopped, given } = person;
        Object.assign(person, { word: refused, word_on: on });
        if (word !== refused || wordOn !== on) learned(id, 'word', word, refused);
        if (refused === 'stopped' && stopped === undefined) {
          person.stopped = person.n;
          learned(id, 'stopped', undefined, person.n);
        } else if (refused !== 'stopped' && stopped !== undefined && !BEFORE_A_STOP.has(refused)) {
          person.given = { ...given, allow: stopped };
          delete person.stopped;
          learned(id, 'allow', given?.allow, stopped);
          learned(id, 'stopped', stopped, undefined);
          freed.push(id);
        }
      }
      return freed;
    },
    // Only these words go in, beside what the file holds now: while the pack moves to
    // another commit a second process can have written somebody down, or forgotten them.
    // Of the owner's word and of a stop what that one wrote meanwhile stays.
    keep() {
      if (!unkept.size) return;
      const { people: kept } = loadJSON(file, { people: {} });
      for (const [id, { word, stopped, allow }] of unkept) {
        if (!people.has(id) || !Object.hasOwn(kept, id)) continue;
        const p = kept[id];
        const mine = !stopped || p.stopped === stopped[0]; // nobody else has touched it
        if (word) Object.assign(p, { word: people.get(id).word, word_on: people.get(id).word_on });
        if (allow && mine && p.given?.allow === allow[0]) p.given = { ...p.given, allow: allow[1] };
        if (stopped && mine) p.stopped = stopped[1];
      }
      saveJSON(file, { form: 1, people: kept });
      unkept.clear();
    },

    forget,
    forgetAll() {
      fs.rmSync(talks, { recursive: true, force: true });
      fs.mkdirSync(talks, { mode: 0o700 });
      return forget([...people.keys()]);
    },
    // 90 days after a person's last line.
    forgetOld: () => forget([...people].filter(([, p]) => p.last < now() - KEPT_SECONDS).map(([id]) => id)),
  };
}
