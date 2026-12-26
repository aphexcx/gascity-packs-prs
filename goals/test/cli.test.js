import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { createHash, createPrivateKey, createPublicKey, verify } from 'node:crypto';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, renameSync, statSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { before, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

// The program as gc runs it: the real process, with a stand-in for gc on its
// path and a stand-in for the site loaded before it. Nothing leaves the
// machine, and the key is a test key made here.

const ROOT = fileURLToPath(new URL('..', import.meta.url));
const SITE = String.raw`
import child from 'node:child_process';
import { appendFileSync, readFileSync } from 'node:fs';
import { syncBuiltinESMExports } from 'node:module';
const at = process.env.STAND_IN;
const { spawn } = child;
child.spawn = (word, args, how) => { appendFileSync(at + '/spawns', JSON.stringify(how) + '\n'); return spawn(word, args, how); };
syncBuiltinESMExports();
const { timeout } = AbortSignal;
let limit = null;
AbortSignal.timeout = ms => { limit = ms; return timeout.call(AbortSignal, ms); };
globalThis.fetch = async (url, init) => {
  const { signal, body, ...rest } = init;
  appendFileSync(at + '/calls', JSON.stringify({ url, ...rest, body: Buffer.from(body ?? '').toString('utf8'), limit: signal instanceof AbortSignal ? limit : null }) + '\n');
  if (process.env.SITE_ANSWER === 'none') throw new TypeError('fetch failed');
  if (init.method === 'POST') return new Response('{"result":"kept"}');
  return new Response(process.env.SITE_ANSWER ?? readFileSync(at + '/goals', 'utf8'));
};
if (process.env.AT) { const now = Date.parse(process.env.AT); Date.now = () => now; }
`;
const GC = `#!/bin/sh
printf '%s\\n' "$@" >> "$STAND_IN/mails"
exit "\${GC_EXIT:-0}"
`;
const GOALS = { week: '2026-12-21', goals: [{ id: '0b7a3c52-9f1e-4d1a-8c55-1f0f6f3f2a10', words: 'Get paid sooner', figure: null, lines: [] }] };
const FRIDAY = '2026-12-25T15:00:00Z';
const SEED = '11'.repeat(32);
const PUBLIC = createPublicKey(createPrivateKey({ key: Buffer.from(`302e020100300506032b657004220420${SEED}`, 'hex'), format: 'der', type: 'pkcs8' }));
const hex = data => createHash('sha256').update(data).digest('hex');
// What a run finds by name beside its stand-in for gc. It never gets the path
// of whoever runs the tests: a real gc may be on it, and gc sends mail.
const TOOLS = ['sh', 'cat', 'dirname', 'sleep'].map(name => [name, process.env.PATH.split(':').map(dir => join(dir, name)).find(existsSync)]);

/** Opens the grant of a call as the site does: the signature first, then each claim against the call itself. */
function assertGrant(call, at) {
  const [payload, signature] = call.headers['X-City-Grant'].split('.').map(part => Buffer.from(part, 'base64url'));
  assert.equal(verify(null, payload, PUBLIC, signature), true, 'signed with the key of the box');
  const { jti } = JSON.parse(payload);
  assert.match(jti, /^[\w-]{22}$/);
  const iat = Date.parse(at) / 1000;
  const req = hex(`${call.method}\n${new URL(call.url).pathname}\n${hex(call.body)}`);
  assert.equal(payload.toString(), JSON.stringify({ aud: 'dynasty-goals.v1', city: 'test-box', iat, exp: iat + 120, jti, req }));
}

function box({ key = SEED, bin = 'gc' } = {}) {
  const home = realpathSync(mkdtempSync(join(tmpdir(), 'goals-')));
  for (const dir of ['bin', 'city', 'gc/keys']) mkdirSync(join(home, dir), { recursive: true });
  writeFileSync(join(home, 'site.mjs'), SITE);
  writeFileSync(join(home, 'bin', bin), GC);
  chmodSync(join(home, 'bin', bin), 0o755);
  for (const [name, path] of [['node', process.execPath], ...TOOLS]) symlinkSync(path, join(home, 'bin', name));
  writeFileSync(join(home, 'goals'), JSON.stringify(GOALS));
  if (key) writeFileSync(join(home, 'gc/keys/city.ed25519'), key, { mode: 0o600 });
  const state = join(home, 'city/.gc/runtime/packs/goals');
  const envOf = env => {
    const base = {
      PATH: join(home, 'bin'), HOME: home, GC_HOME: join(home, 'gc'), GC_CITY: join(home, 'city'),
      GC_PACK_STATE_DIR: state, STAND_IN: home, BOXBOXBOX_CITY_KID: 'test-box', NODE_OPTIONS: `--import=${join(home, 'site.mjs')}`, ...env,
    };
    for (const name of Object.keys(base)) if (base[name] === undefined) delete base[name];
    return base;
  };
  const start = (args, env = {}, input = '') => {
    const done = spawnSync('sh', args, { env: envOf(env), input, encoding: 'utf8', timeout: 30_000 });
    return { code: done.status, out: done.stdout, err: done.stderr };
  };
  const run = (args, env, input) => start([join(ROOT, 'bin/run.sh'), ...args], env, input);
  /** A shell's own lines, in which gc goals is this pack's program. */
  const shell = (lines, env) => start(['-c', `gc() { [ "$1" = goals ] || exit 9; shift; sh '${join(ROOT, 'bin/run.sh')}' "$@"; }\n${lines}`], env);
  const lines = name => (existsSync(join(home, name)) ? readFileSync(join(home, name), 'utf8').trim().split('\n') : []);
  return { home, state, start, run, shell, envOf, calls: () => lines('calls').map(line => JSON.parse(line)), mails: () => lines('mails'), spawns: () => lines('spawns').map(line => JSON.parse(line)) };
}

/** Each gc and each folder of keys that a run can reach, with the run's own folder as "own". */
function reached(one) {
  const found = one.start(['-c', `echo "\${GC_BIN:-gc}"; IFS=:
    for dir in $PATH "$HOME/.local/bin" "$HOME/go/bin"; do if [ -e "$dir/gc" ]; then echo "$dir/gc"; fi; done
    for dir in "$HOME/.gc" "$GC_HOME"; do if [ -e "$dir/keys" ]; then echo "$dir/keys"; fi; done`]);
  return found.out.replaceAll(one.home, 'own').trim().split('\n');
}
const OWN = ['gc', 'own/bin/gc', 'own/gc/keys'];

// No test runs while a run of the program could reach a real gc or a real key.
before(() => assert.deepEqual(reached(box()), OWN));

describe('the program', () => {
  it('reaches no gc and no key of whoever runs the tests', () => {
    const theirs = realpathSync(mkdtempSync(join(tmpdir(), 'goals-theirs-')));
    for (const dir of ['.local/bin', '.gc/keys']) mkdirSync(join(theirs, dir), { recursive: true });
    const gc = join(theirs, '.local/bin/gc');
    writeFileSync(gc, `#!/bin/sh\necho "$*" >> '${theirs}/ran'\n`);
    chmodSync(gc, 0o755);
    writeFileSync(join(theirs, '.gc/keys/city.ed25519'), SEED, { mode: 0o600 });
    const kept = { ...process.env };
    Object.assign(process.env, { PATH: `${join(theirs, '.local/bin')}:${kept.PATH}`, HOME: theirs, GC_BIN: gc, GC_HOME: join(theirs, '.gc') });
    try {
      assert.deepEqual(reached(box()), OWN);
      // A test that forgot its stand-in, and one that forgot its key.
      assert.match(box({ bin: 'another-gc' }).run(['remind'], { AT: FRIDAY }).err, /^goals: the mail to the mayor failed/);
      assert.match(box({ key: null }).run(['remind'], { AT: FRIDAY, GC_HOME: undefined }).err, /there is no city key/);
    } finally {
      for (const name of ['PATH', 'HOME', 'GC_BIN', 'GC_HOME']) {
        if (kept[name] === undefined) delete process.env[name];
        else process.env[name] = kept[name];
      }
    }
    assert.equal(existsSync(join(theirs, 'ran')), false, 'their gc ran');
  });

  it('shows the goals and writes a line, by one address, with a limit, no redirect followed, and only its own headers', () => {
    const one = box();
    // One moment for all: only the fresh word of each call tells two alike apart.
    assert.match(one.run(['list'], { AT: FRIDAY }).out, /1\. Get paid sooner/);
    const kept = one.run(['line', '--goal', '1'], { AT: FRIDAY }, 'Two calls are booked.\n');
    assert.deepEqual([kept.code, kept.out], [0, 'Kept on goal 1, "Get paid sooner". The owner\'s page shows it.\n'], kept.err);
    const calls = one.calls();
    assert.deepEqual(calls.map(call => call.method), ['GET', 'GET', 'POST']);
    for (const call of calls) {
      assert.equal(call.url, 'https://dynasty.computer/api/cities/test-box/goals');
      assert.equal(call.redirect, 'manual');
      assert.equal(call.limit, 20_000);
      assert.match(call.headers['X-City-Grant'], /^[\w-]+\.[\w-]{86}$/);
      assert.deepEqual(Object.keys(call.headers), call.method === 'POST' ? ['X-City-Grant', 'Content-Type'] : ['X-City-Grant']);
    }
    assert.equal(new Set(calls.map(call => call.headers['X-City-Grant'])).size, 3, 'each call is signed anew');
  });

  // With a grant that does not fit its call the site refuses every box.
  it('signs each call for what it is: this box, this second, two minutes, and the method, the address and the body that are sent', () => {
    const one = box();
    one.run(['remind'], { AT: FRIDAY });
    one.run(['list'], { AT: FRIDAY });
    one.run(['line', '--goal', '1'], { AT: FRIDAY }, 'Two calls are booked.\n');
    const calls = one.calls();
    assert.deepEqual(calls.map(call => [call.method, call.body]), [['GET', ''], ['GET', ''], ['GET', ''],
      ['POST', `{"goal":"${GOALS.goals[0].id}","words":"Two calls are booked.","now":null}`]]);
    for (const call of calls) assertGrant(call, FRIDAY);
  });

  it('does what the skill gives as an example, word for word', () => {
    const one = box();
    writeFileSync(join(one.home, 'goals'), JSON.stringify({ ...GOALS, goals: [{ ...GOALS.goals[0], figure: { unit: 'open invoices', start: '42', reach: '10' } }] }));
    const skill = readFileSync(join(ROOT, 'skills/goals/SKILL.md'), 'utf8');
    const done = [...skill.matchAll(/^```bash\n([^]*?)^```$/gm)].map(([, lines]) => one.shell(lines, { AT: FRIDAY }));
    assert.deepEqual(done.map(({ code, err }) => [code, err]), [[0, ''], [0, ''], [0, '']]);
    assert.match(done[0].out, /1\. Get paid sooner/);
    assert.match(done[1].out, /^Kept on goal 1/);
    assert.match(done[2].out, /^Kept: Asia\/Tokyo/);
    const { words, now } = JSON.parse(one.calls().at(-1).body);
    assert.deepEqual([words.startsWith('11 were paid after a reminder.'), now], [true, '31']);
  });

  // A pipe whose writer is slower than this program's own start.
  it('waits for a line that comes late', () => {
    const one = box();
    one.run(['list']);
    const done = one.shell("(sleep 2; echo 'Two calls are booked.') | gc goals line --goal 1");
    assert.deepEqual([done.code, done.err], [0, '']);
    assert.match(one.calls().at(-1).body, /Two calls are booked/);
  });

  // gc runs the order with no terminal: input that never comes must hold nothing.
  it('never waits for input in the pass', async () => {
    const one = box();
    const child = spawn('sh', [join(ROOT, 'bin/run.sh'), 'remind'], { env: one.envOf({ AT: FRIDAY }), stdio: ['pipe', 'ignore', 'ignore'], timeout: 30_000 });
    assert.equal(await new Promise(done => { child.once('exit', done); }), 0, 'it ends while its input is still open');
    child.stdin.destroy();
    assert.equal(one.mails().filter(word => word === 'send').length, 1);
  });

  it("mails the city's own mayor once, asks for a turn, and hands gc a word against a second copy", () => {
    const one = box();
    const first = one.run(['remind'], { AT: FRIDAY });
    assert.deepEqual([first.code, first.out], [0, "goals: told the mayor that 1 goal waits for this week's line\n"], first.err);
    assert.equal(one.run(['remind'], { AT: FRIDAY }).out, '');
    const mails = one.mails();
    // Without --from gc would name "human" as the sender, and no person wrote it.
    assert.deepEqual(mails.slice(0, 8), ['mail', 'send', 'mayor', '--from', 'controller', '--notify', '--dedup', 'goals-test-box-2026-12-21']);
    assert.deepEqual([mails[8], mails[10]], ['-s', '-m']);
    assert.equal(mails.filter(word => word === 'send').length, 1);
    assert.deepEqual(one.spawns(), [{ stdio: 'ignore', timeout: 120_000, killSignal: 'SIGKILL' }]);
  });

  it('uses the gc that runs it when gc names itself', () => {
    const one = box({ bin: 'another-gc' });
    assert.match(one.run(['remind'], { AT: FRIDAY, GC_BIN: join(one.home, 'bin/another-gc') }).out, /told the mayor/);
  });

  it('ends a failed pass with a reason and a status, once, and is quiet after', () => {
    const one = box();
    const failed = one.run(['remind'], { AT: FRIDAY, GC_EXIT: '1' });
    assert.deepEqual([failed.code, failed.out], [1, '']);
    assert.match(failed.err, /^goals: the mail to the mayor failed/);
    assert.deepEqual(one.run(['remind'], { AT: FRIDAY, GC_EXIT: '1' }), { code: 0, out: '', err: '' });
    assert.match(box().run(['remind'], { AT: FRIDAY, GC_BIN: '/no/such/gc' }).err, /^goals: the mail to the mayor failed/);
    const down = box();
    assert.match(down.run(['remind'], { SITE_ANSWER: 'none' }).err, /^goals: .*Try again later/);
    assert.deepEqual(down.run(['remind'], { SITE_ANSWER: 'none' }), { code: 0, out: '', err: '' });
  });

  it('keeps the list, the pass and the zone in files of their own, for its own user alone', () => {
    const one = box();
    one.run(['remind'], { AT: FRIDAY });
    const pass = readFileSync(join(one.state, 'pass.json'), 'utf8');
    one.run(['list']);
    one.run(['zone', 'Asia/Tokyo']);
    assert.equal(readFileSync(join(one.state, 'pass.json'), 'utf8'), pass);
    assert.equal(statSync(one.state).mode & 0o777, 0o700);
    for (const name of ['pass.json', 'shown.json', 'zone']) assert.equal(statSync(join(one.state, name)).mode & 0o777, 0o600, name);
  });

  it("keeps the owner's zone, says what time it is there, and holds the pass to it", () => {
    const one = box();
    assert.match(one.run(['zone']).out, /No time zone is kept/);
    const set = one.run(['zone', 'Asia/Tokyo'], { AT: FRIDAY });
    assert.deepEqual([set.code, set.out], [0, 'Kept: Asia/Tokyo, where it is Saturday 00:00 now.\n'], set.err);
    assert.match(one.run(['zone'], { AT: FRIDAY }).out, /^Asia\/Tokyo, where it is Saturday 00:00 now\.\n$/);
    assert.equal(one.run(['remind'], { AT: FRIDAY }).out, '', 'it is night there');
    assert.match(one.run(['remind'], { AT: '2026-12-25T23:00:00Z' }).out, /told the mayor/);
    const wrong = one.run(['zone', 'EST']);
    assert.equal(wrong.code, 1);
    assert.match(wrong.err, /Area\/City.*is not changed/);
    assert.match(one.run(['zone']).out, /^Asia\/Tokyo/);
    assert.equal(one.run(['zone', 'Asia/Tokyo', 'x']).code, 1);
    writeFileSync(join(one.state, 'zone'), 'no zone at all');
    assert.match(one.run(['zone']).out, /No time zone is kept/, 'a broken file is no zone, and stops nothing');
  });

  it("finds the box's id for the assistant's own command where the pass left it, and the pass never does", () => {
    const one = box();
    const session = { BOXBOXBOX_CITY_KID: undefined };
    // Before the first pass the box has an id, and only the session does not know it yet.
    const early = one.run(['list'], session);
    assert.deepEqual([early.code, early.out, one.calls()], [1, '', []]);
    assert.match(early.err, /^The hourly pass has not left this box's id yet\. Run this again two minutes after/);
    one.run(['remind'], { AT: FRIDAY });
    assert.match(one.run(['list'], session).out, /Get paid sooner/);
    const asked = one.calls().length;
    const pass = one.run(['remind'], session);
    assert.match(pass.err, /^goals: This box has no id/);
    assert.equal(one.calls().length, asked);
  });

  it('says in words that there is no key, and never prints one', () => {
    const none = box({ key: null });
    assert.match(none.run(['list']).err, /there is no city key/);
    const bad = box({ key: 'a-secret-that-is-no-key' });
    const done = bad.run(['list']);
    assert.equal(done.code, 1);
    assert.doesNotMatch(done.out + done.err, /a-secret/);
    assert.match(box({ key: 'x'.repeat(65_537) }).run(['list']).err, /cannot be read/);
    assert.deepEqual([none.calls(), bad.calls()], [[], []]);
  });

  it("finds the key in gc's own folder when nothing names another", () => {
    const one = box();
    renameSync(join(one.home, 'gc'), join(one.home, '.gc'));
    assert.match(one.run(['list'], { GC_HOME: undefined }).out, /Get paid sooner/);
  });

  it('takes no answer that is longer than any list of goals', () => {
    const long = JSON.stringify({ ...GOALS, goals: [{ ...GOALS.goals[0], words: 'x'.repeat(65_536) }] });
    const one = box();
    writeFileSync(join(one.home, 'goals'), long);
    assert.match(one.run(['list']).err, /Try again later/);
  });

  it('stops at once without a folder for its state', () => {
    const one = box();
    const done = one.run(['list'], { GC_PACK_STATE_DIR: undefined });
    assert.equal(done.code, 1);
    assert.match(done.err, /GC_PACK_STATE_DIR/);
    assert.deepEqual(one.calls(), []);
  });
});
