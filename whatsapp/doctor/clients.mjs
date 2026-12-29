// clients.mjs — whether a clients' line (the pack whatsapp-clients) is in order,
// in plain words. One judge for two readers, so that they cannot differ:
//
//   node clients.mjs ROW        one row of `gc doctor`: exit 0 green, 1 yellow, 2 red
//   node clients.mjs status     every row, for `gc whatsapp status --line clients`,
//                               which hands it the answer of the line's process
//
// Red is a fault; yellow is what somebody has to do, or what cannot be known.
// Reads only, and opens no file: it asks gc for the city's configuration and
// the line's process for the rest; the row session needs both. Of that answer it
// prints what a row below names, and no row names a client, a number or a text.

import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';

const LOOK_SECONDS = 60 * 60; // the gateway looks at Meta every 15 minutes
const MARK_DAYS = 31; // the owner is asked about training once a month
const WAIT_SECONDS = 10 * 60;
const DAY_SECONDS = 24 * 60 * 60;

const ago = (seconds) => Math.max(0, Math.floor(Date.now() / 1000) - seconds);
const at = (seconds) => (Number.isFinite(seconds) ? `${new Date(seconds * 1000).toISOString().slice(0, 16).replace('T', ' ')}Z` : 'an unknown time');
const minutes = (since) => { const n = Math.floor(ago(since) / 60); return `${n} minute${n === 1 ? '' : 's'}`; };
const people = (n) => `${n} ${n === 1 ? 'person' : 'people'}`;
// Another program's words, on one line.
const plain = (words) => String(words).replace(/[\s\p{C}]+/gu, ' ').trim().slice(0, 300);
const same = (value, name) => String(value ?? '').trim() === name;

const ENROLLED = { ok: 'yes', 'not tried': 'yes (its gateway was not asked yet)', 'not enrolled': 'no' };
const GATEWAY = {
  not_enrolled: 'does not know this box: gc whatsapp enroll --line clients',
  not_ours: "is not a clients' gateway: the address in this line's settings is another number's",
  other_box: 'belongs to another box',
  no_answer: 'does not answer',
};

// The agent that the owner speaks with, by gc's own order (ExtMsgDefaultRouteAgent):
// the binding of their chat, the route of the Dynasty number's account, the route of
// every account. Or [why nobody can tell]. On the assistant's own number gc has no such
// chat; there it is mayor, whom the line's news go to (adapter/src/handover.js).
function whoseOwner(routes, said) {
  if (!said) return ['the service whatsapp-clients does not answer'];
  const { owner } = said;
  if (owner === null) return ["nobody has said where the owner's own chat is (gc whatsapp door owner)"];
  if (owner?.road === 'linked') return 'mayor';
  if (owner?.agent === undefined) return ["gc does not say whom the owner's own chat goes to"];
  const ours = (routes ?? []).filter((r) => same(String(r.Provider).toLowerCase(), 'whatsapp'));
  return owner.agent ?? ours.find((r) => same(r.AccountID, 'dynasty'))?.Agent ?? ours.findLast((r) => same(r.AccountID, ''))?.Agent
    ?? ["gc gives the owner's own chat to nobody ([[extmsg.default_route]])"];
}

// What a row says, as [level, words]; null when the answer does not tell.
const ofTheCity = {
  route({ ExtMsg }) {
    const route = ExtMsg.DefaultRoutes?.find((r) => same(String(r.Provider).toLowerCase(), 'whatsapp') && same(r.AccountID, 'clients'));
    if (!route) return [2, 'missing: the city needs [[extmsg.default_route]] provider = "whatsapp", account_id = "clients", agent = "clients"'];
    if (!same(route.Agent, 'clients')) return [2, `goes to ${plain(route.Agent)}, and it has to go to the session clients`];
    return [0, 'goes to the session clients'];
  },
  // A route finds a named session, and never an agent alone. And the mark that an
  // AI account does not train on what it reads is that of the owner's assistant.
  // said: the answer of the line's process, or null.
  session({ NamedSessions, Agents, ExtMsg, Workspace, AgentDefaults, Providers, SessionSleep }, said) {
    const leaf = (name) => String(name).split('.').at(-1);
    const sessionOf = (name) => NamedSessions?.find((s) => same(leaf(s.Name || s.Template), leaf(name)) && !s.Dir);
    const agentOf = (template) => Agents?.find((a) => same(a.Name, leaf(template)) && !a.Dir);
    const session = sessionOf('clients');
    if (!session) return [2, 'there is no session clients in this city ([[named_session]]), so nobody answers'];
    const agent = agentOf(session.Template);
    if (!agent) return [2, 'the session clients has no agent behind it, so nobody answers'];
    if (agent.Suspended) return [2, 'the agent of the session clients is suspended, so nobody answers'];
    // gc takes a wake for a session that slept by this policy, and does not start it.
    const sleep = agent.SleepAfterIdle || SessionSleep?.InteractiveFresh;
    if (sleep && sleep !== 'off') return [2, `clients sleeps by sleep_after_idle (${plain(sleep)}), and gc does not start it again for the next client: set it to "off" for this agent`];
    const unknown = (why) => [1, `clients is there, and nobody can say whether it runs on the account of the owner's assistant: ${why}`];
    const theirs = whoseOwner(ExtMsg.DefaultRoutes, said);
    if (Array.isArray(theirs)) return unknown(theirs[0]);
    const owners = agentOf(sessionOf(theirs)?.Template ?? theirs);
    if (!owners) return unknown(`the city has no agent ${plain(theirs)}`);
    const provider = (a) => a.Provider || AgentDefaults?.Provider || Workspace?.Provider || 'no provider';
    const upstream = (a) => a.Upstream || AgentDefaults?.Upstream;
    const account = (a) => plain(provider(a)) + (upstream(a) ? ` (${plain(upstream(a))})` : '');
    const model = (a) => plain(a.OptionDefaults?.model ?? Providers?.[provider(a)]?.OptionDefaults?.model ?? 'the provider\'s own');
    const assistant = `the owner's assistant (${plain(owners.Name)})`;
    const mend = 'give its agent the same [[patches.agent]]';
    if (account(owners) !== account(agent)) {
      return [2, `clients runs on ${account(agent)} and ${assistant} on ${account(owners)}: ${mend}, for the mark that an account does not train is the assistant's`];
    }
    if (model(owners) !== model(agent)) return [1, `clients runs on the model ${model(agent)} and ${assistant} on ${model(owners)}: ${mend}`];
    return [0, 'clients is there'];
  },
};

const ofTheLine = {
  gateway({ door, door_error: error }) {
    if (error) return [2, GATEWAY[error] ?? `answers with ${plain(error).replace(/^http_/, 'HTTP ')}`];
    if (!door?.state) return null;
    return [0, "answers, and is this line's own"];
  },
  door({ door }) {
    if (!door) return null;
    const { state, why, words, dropped } = door;
    const lost = dropped > 0 ? `; ${dropped} line${dropped === 1 ? ' was' : 's were'} not taken` : '';
    if (state === 'open') return [0, `open since ${at(door.opened_at)}`];
    if (state === 'held') return [2, `held since ${at(door.changed_at)}: ${plain(words ?? why).replace(/\.$/, '')}${lost}`];
    if (state !== 'closed') return null;
    if (why === 'owner') return [0, `closed by the owner since ${at(door.changed_at)}, so nobody is answered${lost}`];
    if (why === 'never_opened') return [1, `not opened yet: it waits for the owner's yes${lost}`];
    return [1, `closed since ${at(door.changed_at)}: ${plain(words ?? why).replace(/\.$/, '')}${lost}`];
  },
  // The gateway's own look at Meta, which holds the door when it finds a fault.
  meta({ door }) {
    const look = door?.health;
    if (!look) return null;
    const last = look.checked_at ?? door.joined_at; // both null before the sign-up
    if (last && ago(last) > LOOK_SECONDS) return [2, `not looked at since ${at(last)}: the check does not run, or Meta does not answer it`];
    if (!look.checked_at) return [1, 'not looked at yet: that begins with the sign-up'];
    const notice = look.last_notice_at === undefined ? null : look.last_notice_at ?? door.joined_at;
    const found = [
      look.fault && `the last look found a fault (${plain(look.fault)})`,
      look.card_missing && 'there is no card at Meta (WhatsApp Manager)',
      look.mark && look.mark !== 'GREEN' && `Meta's mark for the number is ${plain(look.mark)}`,
      notice && ago(notice) > DAY_SECONDS && `Meta has sent nothing since ${at(notice)} (a quiet day, or a line that Meta has cut off)`,
    ].filter(Boolean);
    if (found.length) return [1, found.join('; ')];
    return [0, `in order, looked at ${minutes(look.checked_at)} ago, ${look.mark ? `mark ${look.mark}` : 'no mark yet'}`];
  },
  // The AI account that answers must not train on what it reads (Meta's terms).
  training({ door }) {
    const seen = door?.no_training;
    if (seen === null) return [2, 'there is no mark that it does not train on what it reads'];
    const age = Math.floor(ago(Date.parse(seen) / 1000) / DAY_SECONDS);
    if (Number.isNaN(age)) return null;
    if (age > MARK_DAYS) return [1, `does not train, but that was seen on ${seen}: ask the owner again`];
    return [0, `does not train, seen on ${seen}`];
  },
  waiting({ waiting, door, owed, stuck }) {
    if (stuck) return [2, `not known in full: ${stuck} message${stuck === 1 ? '' : 's'} cannot be written down on this box (the service's log says why)`];
    if (!waiting) return null;
    const { count, since, spent, unwoken, missed } = waiting;
    const wrong = [
      owed?.count && `${people(owed.count)} ${owed.count === 1 ? 'has' : 'have'} waited more than 15 minutes for an answer`,
      spent && `the owner's figure of ${plain(door?.figures?.day)} answers a day is spent`,
      unwoken && "the session clients was not woken (the service's log says why)",
      missed && `${people(missed)} had no answer from the assistant within 24 hours (in the last 7 days)`,
    ].filter(Boolean);
    const who = count ? `${people(count)},${count === 1 ? '' : ' the longest'} for ${minutes(since)}` : `nobody${wrong.length ? ' now' : ''}`;
    return [wrong.length || (count && ago(since) > WAIT_SECONDS) ? 1 : 0, [who, ...wrong].join('; ')];
  },
};

function parsed(text) {
  try { return JSON.parse(text) ?? undefined; } catch { return undefined; }
}

function gc(...args) {
  const { stdout } = spawnSync(process.env.GC_BIN || 'gc', args, {
    cwd: process.env.GC_CITY_PATH || '.', encoding: 'utf8', timeout: 50000, maxBuffer: 64 * 1024 * 1024, stdio: ['ignore', 'pipe', 'ignore'],
  });
  return parsed(stdout);
}
const city = () => gc('config', 'show', '--json')?.config;
const line = () => gc('whatsapp', 'status', '--line', 'clients', '--json');

function judgeCity(row, config, said) {
  if (!config?.ExtMsg || config.Agents === undefined) return [1, 'not known: gc config show gave no answer that can be read'];
  return ofTheCity[row](config, said?.line === 'clients' ? said : null);
}

function judgeLine(row, said) {
  if (!said) return row === 'gateway' ? [2, 'not known: the service whatsapp-clients does not answer (gc service list, and its log)'] : [1, 'not known'];
  // What gc itself prints when it refuses the command is JSON too.
  if (said.line !== 'clients') return [1, `not known: gc whatsapp status gave no answer that can be read${said.error?.code ? ` (${plain(said.error.code)})` : ''}`];
  return ofTheLine[row](said) ?? [1, `not known: ${said.door_error ? 'the gateway gave no answer' : 'this gateway does not say'}`];
}

const LABELS = { route: 'Route', session: 'Session', gateway: 'Gateway', door: 'Door', meta: 'Meta', training: 'AI account', waiting: 'Waiting' };
const row = process.argv[2];
if (row === 'status') {
  const [config, said] = [city(), parsed(readFileSync(0, 'utf8'))];
  const auth = said?.health?.gateway_auth;
  const print = (label, words) => console.log(`${label}:`.padEnd(15) + words);
  print('Enrolled', ENROLLED[auth] ?? plain(auth ?? 'not known'));
  for (const [name, label] of Object.entries(LABELS)) print(label, (name in ofTheCity ? judgeCity(name, config, said) : judgeLine(name, said))[1]);
} else {
  const [level, words] = row in ofTheCity ? judgeCity(row, city(), row === 'session' ? line() : null) : row in ofTheLine ? judgeLine(row, line()) : [2, 'unknown doctor check'];
  console.log(words);
  process.exitCode = level;
}
