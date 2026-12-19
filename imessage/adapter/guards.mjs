import { check, present } from './state.mjs';

export const hour = 3600000;
export const week = 7 * 24 * hour;
export function membersOf(row) {
  const m = row?.members;
  if (!Array.isArray(m) || !m.length || !m.every(present) ||
      (row.kind === 'dm' ? m.length !== 1 : row.kind !== 'group')) return null;
  return [...new Set(m)].sort();
}
export function calendar(zone) {
  const format = new Intl.DateTimeFormat('en-CA', {
    timeZone: zone, year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', hourCycle: 'h23',
  });
  return ms => {
    const parts = Object.fromEntries(format.formatToParts(ms).map(p => [p.type, p.value]));
    return { day: [parts.year, parts.month, parts.day].join('-'), hour: Number(parts.hour) };
  };
}
export function usage(sends, now, local) {
  const today = sends.filter(x => local(x.at).day === local(now).day);
  const recent = sends.filter(x => x.at > now - hour);
  const perChat = new Map();
  for (const x of recent) perChat.set(x.chat, (perChat.get(x.chat) ?? 0) + 1);
  return {
    day: today.length,
    firstDay: today.filter(x => x.first).length,
    firstWeek: sends.filter(x => x.first && x.at > now - week).length,
    unsureDay: today.filter(x => x.wasUnsure).length,
    gapMs: sends.length ? now - sends.at(-1).at : null,
    perChat,
  };
}

// A word is a private attestation by the operator, never a boolean supplied by a chat.
export function authorize(chat, intent, request, policy, sends, now, local) {
  check(chat?.open, 'closed');
  check(chat.members?.length, 'membership');
  const inside = chat.members.every(member => policy.company.includes(member));
  intent.first = chat.kind === 'dm' && !chat.answered;
  if (!inside || chat.askFirst || intent.first) check(present(intent.word), 'word required');
  if (intent.word !== undefined) {
    check(present(intent.word) && intent.word === intent.word.trim()
      && !sends.some(x => x.word === intent.word), 'word used');
  }
  const counts = usage(sends, now, local);
  if (intent.first) {
    check(!sends.some(x => x.chat === intent.chat && x.first), 'awaiting answer');
    check(!request.file, 'first file');
    check(!/(?:[a-z][a-z\d+.-]*:|www\.|[\p{L}\d-]+\.[\p{L}\d-]{2,}|\/\/)/iu.test(request.text.normalize('NFKC')), 'first link');
    const h = local(now).hour;
    if (h < policy.from || h >= policy.until) return 'hours';
    if (counts.firstDay >= policy.firstDay) return 'firstDay';
    if (counts.firstWeek >= policy.firstWeek) return 'firstWeek';
  }
  if (counts.day >= policy.day) return 'day';
  if (counts.perChat.get(intent.chat) >= policy.chatHour) return 'chatHour';
  if (counts.gapMs !== null && counts.gapMs < policy.gapMs) return 'gapMs';
  check(!sends.some(x => x.chat !== intent.chat && x.at > now - hour && x.hash === intent.hash), 'broadcast');
  check(chat.service === 'iMessage', 'service');
}
