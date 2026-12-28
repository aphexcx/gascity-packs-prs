// given-up.js — one mail to the box's own assistant about the messages the
// adapter gave up on, so that it can answer late instead of never. Nothing
// goes to the owner.
//
// A message is told once. The mail waits until no other was given up for a
// minute, five minutes at the most, so ten at once are one mail. What has
// been told, and the mail under way, stand in <state dir>/given-up-mail.json;
// a mail whose end nobody saw goes again with the same messages under the same
// --dedup key, and gc keeps one. A record that cannot be read counts as empty:
// a second mail is better than none. Lines from before this rule carry no
// last_step, and are not mailed.

import { execFile } from 'node:child_process';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { promisify } from 'node:util';

import { ref } from './inbound.js';
import { DEFAULT_MARGIN_MS, lastFour, WINDOW_MS, writeFileAtomic } from './ledger.js';
import { inboundAtMs } from './render.js';

const QUIET_MS = 60 * 1000;
const LATEST_MS = 5 * 60 * 1000;
const RETRY_MS = 60 * 1000;
const NAME_CHARS = 60;
const LINES = 20;
const TYPES = { text: 'text', image: 'picture', audio: 'voice note', video: 'video', document: 'document', sticker: 'sticker', location: 'location', reaction: 'reaction' };
const exec = promisify(execFile);

export function utc(ms) {
  const at = new Date(ms);
  return Number.isNaN(at.getTime()) ? 'at an unknown time' : `${at.toISOString().slice(0, 19).replace('T', ' ')} UTC`;
}

// What one line is, for the mail and the command. It never throws: one line
// that cannot be read must not keep the others from being told. notice is set
// for what no owner wrote. The chat sets the name: one line, and short.
// oldAt: at that time the owner's 24-hour reply window was over, unless they
// had written since.
export function describe(line) {
  const envelope = line.envelope ?? {};
  const name = String(envelope.profile_name ?? '').replace(/[\s\p{C}]+/gu, ' ').trim().slice(0, NAME_CHARS) || `...${lastFour(line.conversation_id)}`;
  const notice = envelope.kind === 'status' ? `notice: a message to ${name} was not delivered` : envelope.kind === 'joined' ? `notice: ${name} joined` : '';
  const kind = TYPES[envelope.message?.type] ?? 'message';
  let sentAt = NaN;
  try { sentAt = inboundAtMs(envelope); } catch { /* a time no calendar holds */ }
  return {
    ref: ref(line.rid), name, notice, kind, sent: utc(sentAt), lost: line.reached === 'no',
    oldAt: (now) => !(now - sentAt < WINDOW_MS - DEFAULT_MARGIN_MS),
  };
}

export function compose(lines) {
  const all = lines.map((line) => ({ ...describe(line), givenUpAt: line.at }));
  const owners = all.filter((m) => !m.notice);
  const notices = all.filter((m) => m.notice);
  const lost = owners.filter((m) => m.lost);
  const perhaps = owners.filter((m) => !m.lost);
  const more = (list) => (list.length > LINES ? [`and ${list.length - LINES} more: gc whatsapp inbound show`] : []);
  const body = ['The WhatsApp adapter has stopped trying to give you what is listed below. The owner has not been told.'];
  if (lost.length) {
    body.push('', 'YOU HAVE NOT SEEN THESE. Read each with its command, then answer late.',
      ...lost.slice(0, LINES).map((m) => `- from ${m.name}, sent ${m.sent}, ${m.kind}: gc whatsapp inbound show ${m.ref}`), ...more(lost));
  }
  if (perhaps.length) body.push('', `PERHAPS SEEN ALREADY, so look before you answer, and never answer twice: gc whatsapp inbound show ${perhaps.slice(0, LINES).map((m) => m.ref).join(' ')}`, ...more(perhaps));
  if (owners.some((m) => m.oldAt(m.givenUpAt))) {
    body.push('', 'A reply to a message that is a day old is refused with window_closed unless the owner has written since. The command says what to do then.');
  }
  if (notices.length) {
    body.push('', 'NOTICES, not messages from an owner: there is no reply to give. Read each with its command.',
      ...notices.slice(0, LINES).map((m) => `- ${m.notice}, ${m.sent}${m.lost ? '' : ' (perhaps seen already)'}: gc whatsapp inbound show ${m.ref}`), ...more(notices));
  }
  const headline = (list, one, many) => {
    const never = list.filter((m) => m.lost).length;
    const n = never || list.length;
    return `${n} ${n === 1 ? one : many} ${never ? 'never reached you' : 'may not have reached you'}`;
  };
  return {
    subject: `whatsapp adapter: ${owners.length ? headline(owners, 'message from an owner', 'messages from an owner') : headline(notices, 'notice', 'notices')}`,
    body: `${body.join('\n')}\n`,
  };
}

export function createGivenUpMail({ stateDir, deadLetters, agent = 'mayor', gcBin = 'gc', clock = Date.now, log = () => {}, send } = {}) {
  const file = path.join(stateDir, 'given-up-mail.json');
  let state;
  try { state = JSON.parse(fs.readFileSync(file, 'utf8')); } catch (err) { if (err.code !== 'ENOENT') log(`given-up mail: ${file} cannot be read (${err.message})`); }
  if (!Array.isArray(state?.told) || !(state.batch === null || Array.isArray(state.batch))) state = { told: [], batch: null };
  const save = (next) => { writeFileAtomic(file, JSON.stringify(next)); state = next; };
  send ??= ({ subject, body, key }) => exec(gcBin || 'gc', ['mail', 'send', agent, '--notify', '--dedup', key, '-s', subject, '-m', body], { timeout: 30000, maxBuffer: 65536 });

  let sending = false;
  let nextTryAt = 0;
  async function poll() {
    const now = clock();
    if (sending || now < nextTryAt) return;
    sending = true;
    try {
      if (!state.batch) {
        const told = new Set(state.told);
        const fresh = deadLetters.entries().filter((line) => line.last_step && !told.has(line.rid));
        if (!fresh.length) return;
        const at = fresh.map((line) => line.at);
        if (now - Math.max(...at) < QUIET_MS && now - Math.min(...at) < LATEST_MS) return;
        save({ ...state, batch: fresh.map((line) => line.rid) });
      }
      const { batch } = state;
      const key = `whatsapp-given-up:${createHash('sha256').update(batch.join('\n')).digest('hex').slice(0, 32)}`;
      await send({ ...compose(batch.map((rid) => deadLetters.get(rid)).filter(Boolean)), key });
      save({ told: [...state.told, ...batch], batch: null });
      log(`given-up mail: ${agent} told of ${batch.length} message(s)`);
    } catch (err) {
      nextTryAt = clock() + RETRY_MS;
      log(`given-up mail: not sent, or not marked as sent (${err.code ?? 'error'}); again in a minute`);
    } finally {
      sending = false;
    }
  }
  return { poll };
}
