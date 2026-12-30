// day.js — the owner's one short message a day about a clients' line: when it is
// due, what is counted for it, and its words. Every figure in it is counted here,
// from the talks on this box and from the gateway's own lists; none is anybody's
// memory. It sends nothing: handover.js does.
//
// WHERE A DAY ENDS. At the moment of the count, for everything in it, and the next one
// begins there: `next` says how far each talk was counted, and which stops. So a line
// that Meta stamped before that moment and that came after it is of the next day.

import crypto from 'node:crypto';

import { wants } from './people.js';
import { addDays, formatHHMM, localDate, localDay, zonedToInstant } from './zoned.js';

const DAY = 24 * 60 * 60;
const WEEK = 7 * DAY; // whoever last wrote before that has nothing new
const NAMED = 20; // so many numbers in one list, and how many more there are

// The last second at which the clock of that zone showed this hour.
export function slotOf(now, hour, tz) {
  const at = (date) => Math.floor(zonedToInstant(date, hour * 60, tz) / 1000);
  const today = localDay(now * 1000, tz);
  return at(today) <= now ? at(today) : at(addDays(today, -1));
}

// What happened from the last count to `until`; when there was none, in the 24 hours before.
//   people   people.js's
//   fixed    the tool's own lines to a client, which are no answers
//   door, stops, chats   as the gateway tells them
//   handed   the chats handed over (handover.js), whose own mark still stands
//   last     the `next` of the last count: {from, at, n: {person: line}, stops}
// The last one can be long ago: over the Dynasty number nothing goes to an owner who has
// not written for a day. Then it is the last week, which is how long the questions are kept.
export function countDay({ people, fixed, door, stops, handed, last, until, tz }) {
  const before = last?.at > until - WEEK ? last : null;
  const from = before?.at ?? until - (last ? WEEK : DAY);
  const isNew = (p, l) => (before && p.id in before.n ? l.n > before.n[p.id] : l.at >= (before ? from - WEEK + DAY : from));
  const month = Math.floor(zonedToInstant({ ...localDay(until * 1000, tz), day: 1 }, 0, tz) / 1000);
  // The key of somebody without a number is their whole id: nothing of it is kept.
  const nameOf = (s) => crypto.createHash('sha256').update(`${s.key}:${s.since}`).digest('hex').slice(0, 32);
  const said = stops.filter((s) => s.stopped && s.since >= until - WEEK);
  const next = { from, at: until, n: {}, stops: said.map(nameOf) };
  let wrote = 0;
  let answered = 0;
  let sent = 0;
  for (const p of people.all()) {
    if (p.last < Math.min(from - WEEK, month) - DAY) continue; // an answer comes within a day of their line
    if (p.last >= until - WEEK) next.n[p.id] = p.n;
    const talk = people.talk(p.id);
    const failed = new Set(talk.filter((l) => l.type === 'failed').map((l) => l.of));
    const ours = talk.filter((l) => l.by === 'us' && !failed.has(l.id));
    sent += ours.filter((l) => l.at >= month).length;
    if (talk.some((l) => wants(l) && isNew(p, l))) wrote += 1;
    if (ours.some((l) => isNew(p, l) && l.type !== 'reaction' && !fixed.has(l.text))) answered += 1;
  }
  return {
    from: `${localDate(from * 1000, tz)} ${formatHHMM(from * 1000, tz)}`, next, wrote, answered, month: sent, door,
    office: handed.filter((c) => c.waits).map((c) => c.name),
    questions: handed.filter((c) => c.question && c.at >= from && c.at < until).map(({ name, matter }) => ({ name, matter })),
    stops: said.filter((s) => (before ? !before.stops.includes(nameOf(s)) : s.since >= from)).map((s) => s.ends),
  };
}

const fill = (text, values) => text.replace(/\{(\w+)\}/g, (_, name) => values[name]);
const listed = (names) => names.slice(0, NAMED).join(', ') + (names.length > NAMED ? ` +${names.length - NAMED}` : '');

// The message, or null when nothing goes out today.
//   matters: whether the questions stand in it word for word, or their number alone
//   training: the day of the no-training mark, when it is this month's turn
//   empty: whether a day on which nothing happened gets its one line
export function dayText(counted, words, { matters, training = null, empty = true }) {
  const { from, wrote, answered, office, questions, stops, month, door } = counted;
  if (door.opened_at === null) return null; // never opened: there is no such day yet
  const mark = words.mark[door.health?.mark];
  const quiet = !wrote && !answered && !office.length && !questions.length && !stops.length && !mark && !training;
  if (quiet && door.state === 'open') return empty ? fill(words.empty, { since: from }) : null;
  if (quiet && door.state === 'closed') return null; // the owner closed it and knows
  const lines = [fill(words.title, { since: from })];
  if (door.state !== 'open') lines.push(fill(words[door.state], { n: door.dropped }));
  lines.push(fill(words.people, { wrote, answered }));
  if (office.length) lines.push(fill(words.office, { list: listed(office) }));
  if (stops.length) lines.push(fill(words.stops, { list: listed(stops) }));
  if (questions.length) {
    if (matters) {
      lines.push(words.questions, ...questions.slice(0, NAMED).map((q) => `${q.name}: ${q.matter}`));
      if (questions.length > NAMED) lines.push(fill(words.more, { n: questions.length - NAMED }));
    } else lines.push(fill(words.questions_count, { n: questions.length }));
  }
  lines.push(fill(words.month, { n: month }));
  if (mark) lines.push(mark);
  if (training) lines.push(fill(words.training, { date: training }));
  return lines.join('\n');
}

export const monthOf = (at, tz) => localDate(at * 1000, tz).slice(0, 7);
