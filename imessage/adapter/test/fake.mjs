import fs from 'node:fs';
import path from 'node:path';

export function fixture(t, overrides = {}) {
  const dir = fs.mkdtempSync(path.join('/tmp', 'line-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  let clock = Date.parse('2042-03-04T12:00:00Z');
  const now = () => clock;
  const write = (file, value) => fs.writeFileSync(path.join(dir, file + '.json'),
    JSON.stringify(value), { mode: 0o600 });
  const read = file => JSON.parse(fs.readFileSync(path.join(dir, file + '.json')));
  const pin = { account: 'test-account', line: 'line-0000', minute: '2042-03-04T11:00:00Z' };
  const policy = {
    founders: ['fixture-founder'], company: ['fixture-founder', 'member-test'],
    opening: 'fixture-allow', zone: 'UTC', version: 'test-build',
    day: 9, chatHour: 5, gapMs: 1234, firstDay: 2, firstWeek: 4, from: 4, until: 18,
    unsureDay: 2, proofDelayMs: 8000, staleMs: 50000,
    types: ['text/plain'], maxBytes: 256, proofChat: 'direct',
    contacts: { other: 'external-test', third: 'third-test', internal: 'member-test' },
    ...overrides,
  };
  const arm = { ...pin, epoch: 'boot-app', word: 'arm-test', mode: 'normal' };
  write('policy', policy);
  write('pin', pin);
  write('arm', arm);
  const meta = { generation: 'test-store', newest: 100, running: true,
    store: true, scripting: true, version: policy.version, epoch: arm.epoch,
    account: pin.account, line: pin.line };
  const queries = [], sent = [], posts = [], alerts = [], rows = [], history = [];
  const targets = new Map();
  const row = (patch = {}) => {
    const id = ++meta.newest;
    const result = { id, guid: 'id-' + id, chat: 'direct', kind: 'dm', name: 'fixture place',
      service: 'iMessage', ...pin, at: now(), event: 'message', sender: policy.founders[0],
      members: [policy.founders[0]], text: policy.opening, ...patch };
    rows.push(result);
    targets.set(result.chat, result);
    return result;
  };
  const reader = {
    inspect: () => ({ ...meta }),
    watch(q) {
      queries.push(['watch', q]);
      return { rows: rows.splice(0) };
    },
    history(q) { queries.push(['history', q]); return history.filter(r => r.chat === q.chat); },
    target(chat) { return targets.get(chat) ?? { ...pin, chat, kind: 'dm',
      service: 'iMessage', members: [policy.contacts[chat]] }; },
    receipts(q) { queries.push(['receipts', q]); return rows.filter(r => r.mine && r.id > q.after); },
  };
  const sender = async request => {
    sent.push({ request, saved: read('state') });
    row({ ...request, mine: true, sent: true, delivered: true, text: request.text ?? '',
      fileHash: request.fileHash });
  };
  const gc = {
    async post(turn) {
      posts.push({ turn, saved: read('state') });
      return { delivery: { status: 'delivered' } };
    },
    async receipt() { return { delivery: { status: 'delivered' } }; },
    async notify(data) { alerts.push(data); },
  };
  const options = { dir, reader, sender, gc, now, platform: 'darwin', city: 'fixture' };
  return { ...options, options, policy, pin, arm, write, read, meta, queries, sent, posts, alerts,
    row, rows, history, targets, tick(ms = 2000) { clock += ms; } };
}
