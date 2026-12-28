import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, statSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { before, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { arrive, mailbox, OWN } from './stand-ins/gmail.js';

// The program as gc runs it: the real process, with a stand-in for gws and one
// for gc on a path of its own. Nothing leaves the machine: neither the real gws
// nor the real gc is in reach, and no test starts when that does not hold.

const ROOT = fileURLToPath(new URL('..', import.meta.url));
const GWS = `#!/usr/bin/env node
import { appendFileSync, existsSync, readFileSync } from 'node:fs';
import { answer } from '${new URL('./stand-ins/gmail.js', import.meta.url).href}';
const at = process.env.STAND_IN, words = process.argv.slice(2);
appendFileSync(at + '/asked', JSON.stringify({ words, token: process.env.GOOGLE_WORKSPACE_CLI_TOKEN ?? null, pid: process.pid }) + '\\n');
if (existsSync(at + '/gws-hangs')) await new Promise(done => setTimeout(done, 8_000));
const { code, out } = answer(JSON.parse(readFileSync(at + '/mailbox', 'utf8')), words);
process.stderr.write('Using keyring backend: made up\\n');
process.stdout.write(out);
process.exitCode = code;
`;
// What gc 1.x prints for the three calls, as measured in a made-up city.
const GC = `#!/usr/bin/env node
import { appendFileSync, existsSync, readFileSync, writeFileSync } from 'node:fs';
const at = process.env.STAND_IN, words = process.argv.slice(2);
appendFileSync(at + '/gc', JSON.stringify(words) + '\\n');
const rows = existsSync(at + '/store') ? JSON.parse(readFileSync(at + '/store', 'utf8')) : [];
const how = process.env.GC_HOW ?? '';
if (words[0] === 'mail') {
  const key = words[words.indexOf('--dedup') + 1];
  if (how === 'fails') process.exit(1);
  rows.push({ id: 'ma-1', status: 'open', key, labels: ['thread:x'] });
  writeFileSync(at + '/store', JSON.stringify(rows));
  if (how === 'cut') process.kill(process.ppid, 'SIGKILL');
  const asked = how === '' ? { notified: true, notify: 'asked' } : how === 'four' ? { notify: 'failed' } : {};
  console.log(JSON.stringify({ schema_version: '1', ok: true, command: 'mail.send', id: 'ma-1', count: 1, ...asked }));
  process.exitCode = how === 'four' ? 4 : 0;
} else if (words[0] === 'bd') {
  process.stderr.write('gc bd: answering from the city store\\n');
  const key = words[words.indexOf('--metadata-field') + 1].replace('mail.dedup_key=', '');
  console.log(JSON.stringify(rows.filter(row => row.key === key)));
} else process.exitCode = how === 'no-nudge' ? 1 : 0;
`;
// What a run finds by name beside the stand-ins. It never gets the path of
// whoever runs the tests: a real gc sends mail, and a real gws opens a mailbox.
const TOOLS = ['sh', 'env', 'dirname'].map(name => [name, process.env.PATH.split(':').map(dir => join(dir, name)).find(existsSync)]);

function box({ gws = 'gws', gc = 'gc' } = {}) {
  const home = realpathSync(mkdtempSync(join(tmpdir(), 'gmail-watch-')));
  mkdirSync(join(home, 'bin'));
  writeFileSync(join(home, 'bin/package.json'), '{"type":"module"}');
  for (const [name, text] of [[gws, GWS], [gc, GC]]) {
    writeFileSync(join(home, 'bin', name), text);
    chmodSync(join(home, 'bin', name), 0o755);
  }
  for (const [name, path] of [['node', process.execPath], ...TOOLS]) symlinkSync(path, join(home, 'bin', name));
  const state = join(home, 'city/.gc/runtime/packs/gmail-watch'), gmail = mailbox();
  const keep = () => writeFileSync(join(home, 'mailbox'), JSON.stringify(gmail));
  keep();
  const envOf = more => {
    const base = { PATH: join(home, 'bin'), HOME: home, GC_PACK_STATE_DIR: state, STAND_IN: home, ...more };
    for (const name of Object.keys(base)) if (base[name] === undefined) delete base[name];
    return base;
  };
  const start = (args, env = {}) => {
    const done = spawnSync(join(home, 'bin/sh'), args, { env: envOf(env), encoding: 'utf8', timeout: 30_000 });
    return { code: done.status, out: done.stdout, err: done.stderr };
  };
  const run = (args, env) => start([join(ROOT, 'bin/run.sh'), ...args], env);
  const lines = name => (existsSync(join(home, name)) ? readFileSync(join(home, name), 'utf8').trim().split('\n').map(line => JSON.parse(line)) : []);
  return {
    home, state, start, run, envOf, arrive: mail => { arrive(gmail, { came: Date.now(), ...mail }); keep(); },
    asked: () => lines('asked'), gc: () => lines('gc'), on: env => run(['on', '--address', OWN], env),
  };
}

/** Each gc and gws that a run can reach, with the run's own folder as "own". */
const reached = one => one.start(['-c', `echo "\${GC_BIN:-gc}"; IFS=:
  for dir in $PATH "$HOME/.local/bin" "$HOME/go/bin"; do for name in gc gws; do if [ -e "$dir/$name" ]; then echo "$dir/$name"; fi; done; done`])
  .out.replaceAll(one.home, 'own').trim().split('\n');
const OWN_TOOLS = ['gc', 'own/bin/gc', 'own/bin/gws'];

before(() => assert.deepEqual(reached(box()), OWN_TOOLS));

describe('the program', () => {
  it('reaches no gc and no gws of whoever runs the tests', () => {
    const theirs = realpathSync(mkdtempSync(join(tmpdir(), 'gmail-watch-theirs-')));
    for (const name of ['gc', 'gws']) {
      writeFileSync(join(theirs, name), `#!/bin/sh\necho "$*" >> '${theirs}/ran'\n`);
      chmodSync(join(theirs, name), 0o755);
    }
    const kept = { ...process.env };
    Object.assign(process.env, { PATH: `${theirs}:${kept.PATH}`, HOME: theirs, GC_BIN: join(theirs, 'gc') });
    try {
      assert.deepEqual(reached(box()), OWN_TOOLS);
      // A test that forgot its stand-in for gws.
      assert.match(box({ gws: 'another-gws' }).on().err, /the gws command is not on this box/);
    } finally {
      for (const name of ['PATH', 'HOME', 'GC_BIN']) {
        if (kept[name] === undefined) delete process.env[name];
        else process.env[name] = kept[name];
      }
    }
    assert.equal(existsSync(join(theirs, 'ran')), false, 'their program ran');
  });

  it('asks nothing until it is on, then tells the mayor of new mail with one mail that asks for a turn', () => {
    const one = box();
    assert.deepEqual(one.run(['pass']), { code: 0, out: '', err: '' });
    assert.match(one.run(['status']).out, /^The Gmail watch is off\. No yes or no/);
    assert.deepEqual([one.asked(), one.gc(), existsSync(one.state)], [[], [], false]);
    assert.match(one.on().out, /^The Gmail watch is on for assistant@example\.com\. /);
    one.arrive({ id: '18f00000000000aa' });
    assert.deepEqual(one.run(['pass']), { code: 0, out: 'gmail-watch: told the mayor: New mail in your Gmail inbox: 1\n', err: '' });
    assert.deepEqual(one.run(['pass']), { code: 0, out: '', err: '' });
    const [mail, ...more] = one.gc();
    assert.deepEqual(more, []);
    // Without --from gc would name "human" as the sender, and no person wrote it.
    assert.deepEqual(mail.slice(0, 7), ['mail', 'send', 'mayor', '--from', 'controller', '--notify', '--dedup']);
    assert.match(mail[7], /^gmail-watch-\d+-\d+$/);
    assert.deepEqual([mail[8], mail[9], mail[10], mail[12]], ['-s', 'New mail in your Gmail inbox: 1', '-m', '--json']);
    assert.match(mail[11], /\n18f00000000000aa\n/);
    assert.match(one.run(['status']).out, /told you of 1 new mail since then/);
  });

  it("asks as the box's own user: no other mailbox, and no token that the session holds", () => {
    const one = box(), env = { GOOGLE_WORKSPACE_CLI_TOKEN: 'for-somebody-else' };
    one.on(env);
    one.arrive({ id: '18f00000000000aa' });
    one.run(['pass'], env);
    assert.ok(one.asked().length >= 5);
    for (const { words, token } of one.asked()) {
      assert.deepEqual([token, words.includes('--subject')], [null, false]);
      assert.match(words.slice(0, -2).join(' '), /^gmail users (getProfile|history list|messages (list|get))$/, 'reads alone');
    }
  });

  it('does not send a mail again that was stored when the box stopped', () => {
    const one = box();
    one.on();
    one.arrive({ id: '18f00000000000aa' });
    assert.equal(one.run(['pass'], { GC_HOW: 'cut' }).code, null, 'the pass was ended in the middle of its send');
    assert.match(one.run(['pass']).out, /told the mayor/);
    assert.deepEqual(one.run(['pass']), { code: 0, out: '', err: '' });
    assert.deepEqual(one.gc().map(words => `gc ${words.slice(0, 2).join(' ')}`), ['gc mail send', 'gc bd list', 'gc session nudge']);
    assert.deepEqual(one.gc()[2], ['session', 'nudge', 'mayor', '--delivery', 'queue', '[mail] New mail in your Gmail inbox: 1']);
  });

  for (const [name, row] of [['read', { labels: ['read', 'thread:x'] }], ['archived', { status: 'closed' }]]) {
    it(`does not even ask for a turn when that mail was ${name} meanwhile`, () => {
      const one = box();
      one.on();
      one.arrive({ id: '18f00000000000aa' });
      one.run(['pass'], { GC_HOW: 'cut' });
      const store = join(one.home, 'store'), [stored] = JSON.parse(readFileSync(store, 'utf8'));
      writeFileSync(store, JSON.stringify([{ ...stored, ...row }]));
      assert.match(one.run(['pass']).out, /told the mayor/);
      assert.deepEqual(one.run(['pass']), { code: 0, out: '', err: '' });
      assert.deepEqual(one.gc().map(words => words[0]), ['mail', 'bd']);
    });
  }

  for (const [how, name] of [['quiet','ends well without a word of the turn'], ['four', 'ends with 4']]) {
    it(`asks for the turn alone when gc stored the mail and ${name}`, () => {
      const one = box();
      one.on();
      one.arrive({ id: '18f00000000000aa' });
      const first = one.run(['pass'], { GC_HOW: how });
      assert.deepEqual([first.code, first.out], [1, '']);
      assert.match(first.err, /^gmail-watch: the mail to the mayor did not go, or asked for no turn/);
      assert.deepEqual(one.run(['pass'], { GC_HOW: 'no-nudge' }), { code: 0, out: '', err: '' });
      assert.match(one.run(['pass']).out, /told the mayor/);
      assert.deepEqual(one.gc().map(words => words[0]), ['mail', 'bd', 'session', 'bd', 'session']);
    });
  }

  it('sends a mail again that gc did not store', () => {
    const one = box();
    one.on();
    one.arrive({ id: '18f00000000000aa' });
    assert.equal(one.run(['pass'], { GC_HOW: 'fails' }).code, 1);
    assert.match(one.run(['pass']).out, /told the mayor/);
    const sends = one.gc().filter(words => words[0] === 'mail');
    assert.deepEqual(sends[0], sends[1], 'the same mail with the same key');
  });

  it('uses the gc that runs it when gc names itself', () => {
    const one = box({ gc: 'another-gc' });
    one.on();
    one.arrive({ id: '18f00000000000aa' });
    assert.match(one.run(['pass'], { GC_BIN: join(one.home, 'bin/another-gc') }).out, /told the mayor/);
  });

  it('ends a failed look with a reason and a status, once, and is quiet after', () => {
    const one = box();
    one.on();
    writeFileSync(join(one.home, 'mailbox'), 'null');
    assert.deepEqual(one.run(['pass']), { code: 1, out: '', err: 'gmail-watch: Gmail did not answer as expected\n' });
    assert.deepEqual(one.run(['pass']), { code: 0, out: '', err: '' });
    assert.match(one.run(['status']).out, /It cannot look now: Gmail did not answer as expected\./);
  });

  it('keeps two files of its own, for its own user alone', () => {
    const one = box();
    one.on();
    one.run(['pass']);
    assert.equal(statSync(one.state).mode & 0o777, 0o700);
    for (const name of ['switch.json', 'pass.json']) assert.equal(statSync(join(one.state, name)).mode & 0o777, 0o600, name);
  });

  it('does nothing when a file of its own cannot be read, and throws nothing away', () => {
    const one = box();
    one.on();
    one.arrive({ id: '18f00000000000aa' });
    const path = join(one.state, 'pass.json'), before = readFileSync(path, 'utf8'), asked = one.asked().length;
    writeFileSync(path, ' '.repeat((1 << 20) + 1));
    const done = one.run(['pass']);
    assert.deepEqual([done.code, done.err], [1, `gmail-watch: ${path} cannot be read\n`]);
    assert.deepEqual([one.asked().length, one.gc()], [asked, []]);
    writeFileSync(path, before);
    assert.match(one.run(['pass']).out, /told the mayor/);
  });

  it('stops at once without a folder for its state', () => {
    const one = box();
    const done = one.run(['status'], { GC_PACK_STATE_DIR: undefined });
    assert.equal(done.code, 1);
    assert.match(done.err, /GC_PACK_STATE_DIR/);
  });

  it('ends a gws that does not answer in 45 seconds', () => {
    const one = box();
    one.on();
    writeFileSync(join(one.home, 'gws-hangs'), '');
    // The program's own limit alone comes sooner here, and is written down.
    writeFileSync(join(one.home, 'sooner.mjs'), `import { appendFileSync } from 'node:fs';
      if (process.argv[1].endsWith('cli.js')) {
        const later = globalThis.setTimeout;
        globalThis.setTimeout = (what, ms, ...rest) => { appendFileSync(process.env.STAND_IN + '/limits', ms + ' '); return later(what, ms / 15, ...rest); };
      }`);
    const done = one.run(['pass'], { NODE_OPTIONS: `--import=${join(one.home, 'sooner.mjs')}` });
    assert.deepEqual([done.code, done.err], [1, 'gmail-watch: Gmail did not answer as expected\n']);
    assert.equal(readFileSync(join(one.home, 'limits'), 'utf8'), '45000 ');
    assert.throws(() => process.kill(one.asked().at(-1).pid, 0), { code: 'ESRCH' }, 'it does not run on');
  });

  // gc ends an order at its limit: what the pass had started must not hold it.
  it('leaves nothing waiting when it is ended while Gmail does not answer', async () => {
    const one = box();
    one.on();
    writeFileSync(join(one.home, 'gws-hangs'), '');
    const before = one.asked().length;
    const child = spawn(join(one.home, 'bin/sh'), [join(ROOT, 'bin/run.sh'), 'pass'], { env: one.envOf({}), stdio: 'ignore' });
    const ended = new Promise(done => { child.once('exit', (code, signal) => done(signal)); });
    while (one.asked().length === before) await new Promise(done => { setTimeout(done, 50); });
    child.kill('SIGKILL');
    assert.equal(await ended, 'SIGKILL');
    assert.deepEqual(one.gc(), []);
  });
});
