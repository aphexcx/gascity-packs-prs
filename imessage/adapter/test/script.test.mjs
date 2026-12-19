import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

// Interpret only the constant JS expression, in a VM with synthetic native objects.
// No system interpreter is invoked and no source from the upstream tool is run.
const source = fs.readFileSync(new URL('../door/settings.mjs', import.meta.url), 'utf8');
const code = source.split('const automation = String.raw' + String.fromCharCode(96))[1]
  .split(String.fromCharCode(96))[0];

function runtime() {
  const sent = [];
  const account = { id: () => 'test-native', enabled: () => true,
    serviceType: () => 'iMessage', connectionStatus: () => 'connected' };
  const chat = { id: () => 'new-guid', exists: () => true, account: () => account,
    participants: () => [{ handle: () => 'member-test' }] };
  const args = { op: 'send', guid: chat.id(), accountID: account.id(), text: 'stand-in',
    epoch: '42-100', members: ['member-test'] };
  const process = { launchDate: { timeIntervalSince1970: 100 }, processIdentifier: 42 };
  const running = { count: 1, objectAtIndex: () => process };
  const native = {
    NSFileHandle: { fileHandleWithStandardInput: {} },
    NSString: { alloc: { initWithDataEncoding: () => JSON.stringify(args) } },
    NSRunningApplication: { runningApplicationsWithBundleIdentifier: () => running },
    NSAppleEventDescriptor: { descriptorWithProcessIdentifier: () => ({ aeDesc: 'fixture' }) },
    AEDeterminePermissionToAutomateTarget: (addr, event, id, prompt) => {
      assert.equal(prompt, false);
      return 0;
    },
  };
  const app = { accounts: () => [account], chats: { byId: id => {
    assert.equal(id, 'new-guid');
    return chat;
  } }, send: (text, { to }) => sent.push([text, to]) };
  const execute = () => JSON.parse(vm.runInNewContext(code + '\nrun()', {
    $: native, ObjC: { import() {}, bindFunction() {}, unwrap: x => x },
    Application: pid => { assert.equal(pid, 42); return app; },
  }, { timeout: 1000 }));
  return { app, account, chat, args, native, sent, running, process, execute };
}

test('scripting selects the exact running process, chat and account once', () => {
  const f = runtime();
  f.execute();
  assert.deepEqual(f.sent, [['stand-in', f.chat]]);
});

test('a missing process or permission causes no application lookup or prompt', () => {
  for (const missing of ['process', 'permission']) {
    const f = runtime();
    if (missing === 'process') f.running.count = 0;
    else f.native.AEDeterminePermissionToAutomateTarget = () => -1;
    f.app.accounts = () => assert.fail('contacted app');
    assert.equal(f.execute().scripting, false);
    assert.equal(f.sent.length, 0);
  }
});

test('no buddy recovery or send on ambiguous account, stale target, membership or process', () => {
  for (const change of [
    f => { f.app.accounts = () => [f.account, f.account]; },
    f => { f.chat.exists = () => false; },
    f => { f.chat.account = () => ({ id: () => 'wrong' }); },
    f => { f.process.terminated = true; },
    f => { f.args.epoch = 'old'; },
    f => { f.args.members = ['other']; },
    f => { f.account.serviceType = () => 'SMS'; },
  ]) {
    const f = runtime();
    change(f);
    try { assert.equal(f.execute().submitted, undefined); }
    catch (e) { assert.match(e.message, /identity|chat|membership/); }
    assert.equal(f.sent.length, 0);
  }
});
