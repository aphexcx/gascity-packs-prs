// The only file containing live locations or system automation. Never used by tests.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { check, fileBytes, hash, present } from '../state.mjs';
import { createDoor } from './reader.mjs';

// Resolve the running process by PID. No application-by-name lookup, launch,
// UI scripting, account fallback, or implicit request for a permission grant.
const automation = String.raw`
ObjC.import('AppKit');
ObjC.import('ApplicationServices');
ObjC.bindFunction('AEDeterminePermissionToAutomateTarget', ['int', ['void *', 'uint32', 'uint32', 'bool']]);
function run() {
  const input = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
  const args = JSON.parse(ObjC.unwrap($.NSString.alloc.initWithDataEncoding(input, $.NSUTF8StringEncoding)));
  const running = $.NSRunningApplication.runningApplicationsWithBundleIdentifier('com.apple.MobileSMS');
  if (running.count !== 1) return JSON.stringify({running:false, scripting:false});
  const process = running.objectAtIndex(0);
  const pid = process.processIdentifier;
  const epoch = String(pid) + '-' + String(process.launchDate.timeIntervalSince1970);
  const address = $.NSAppleEventDescriptor.descriptorWithProcessIdentifier(pid);
  const allowed = $.AEDeterminePermissionToAutomateTarget(address.aeDesc, 0x2a2a2a2a, 0x2a2a2a2a, false);
  if (allowed !== 0) return JSON.stringify({running:true, scripting:false});
  const app = Application(pid);
  const active = app.accounts().filter(a => a.enabled() && a.serviceType() === 'iMessage'
    && a.connectionStatus() === 'connected');
  if (active.length !== 1) return JSON.stringify({running:true, scripting:true, accountID:null});
  const accountID = active[0].id();
  if (args.op === 'inspect') return JSON.stringify({running:true, scripting:true, epoch, accountID});
  if (args.op !== 'send' || epoch !== args.epoch || !accountID || accountID !== args.accountID)
    throw Error('identity');
  const chat = app.chats.byId(args.guid);
  if (!chat.exists() || chat.id() !== args.guid || chat.account().id() !== accountID
      || chat.account().serviceType() !== 'iMessage') throw Error('chat');
  const handles = chat.participants().map(person => person.handle()).sort();
  if (JSON.stringify(handles) !== JSON.stringify(args.members) || process.terminated)
    throw Error('membership');
  app.send(args.filePath ? Path(args.filePath) : args.text, {to: chat});
  return JSON.stringify({submitted:true});
}
`;

function call(op, args = {}) {
  const data = execFileSync('/usr/bin/osascript', ['-l', 'JavaScript', '-e', automation], {
    input: JSON.stringify({ ...args, op }), encoding: 'utf8', timeout: 15000,
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  return JSON.parse(data);
}

export function platformBuild() {
  check(process.platform === 'darwin', 'Mac required');
  return execFileSync('/usr/bin/sw_vers', ['-buildVersion'], { encoding: 'utf8' }).trim();
}

export function macDoor(dir, disk) {
  const { pin, policy } = disk;
  const root = path.join(os.homedir(), 'Library', 'Messages');
  const script = {
    inspect() {
      disk.verify();
      const version = platformBuild();
      if (version !== policy.version) return { version };
      const live = call('inspect');
      // The mayor records the exact native account ID beside the login and line
      // on the founder's confirmation. A missing reading is never an approval.
      const confirmed = present(pin.accountID) && live.accountID === pin.accountID;
      return { ...live, version, account: confirmed ? pin.account : null, line: confirmed ? pin.line : null };
    },
    send(request) {
      disk.verify();
      const arm = disk.arm();
      check(arm.epoch === request.epoch && pin.accountID === request.accountID &&
        !disk.read('tripwire', true), 'disarmed');
      let filePath;
      if (request.file) {
        const bytes = fileBytes(request.file, policy);
        check(hash(bytes) === request.fileHash, 'file');
        const ext = policy.extensions?.[request.file.type];
        check(typeof ext === 'string' && /^[a-z0-9]{1,10}$/.test(ext), 'type');
        filePath = path.join(dir, 'out-' + hash(request.key) + '.' + ext);
        fs.writeFileSync(filePath, bytes, { mode: 0o600, flag: 'wx', flush: true });
      }
      const response = call('send', { epoch: request.epoch, accountID: request.accountID,
        members: request.members, guid: request.guid, text: request.text, filePath });
      check(response.submitted, 'refused');
    },
  };
  return createDoor({ dbFile: path.join(root, 'chat.db'), mediaRoot: path.join(root, 'Attachments'),
    pin, policy, script });
}
