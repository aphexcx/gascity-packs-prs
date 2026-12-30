// The only file containing live locations. A test uses it only in a made-up home.
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { check } from '../state.mjs';
import { program } from './program.mjs';
import { createDoor } from './reader.mjs';

export function platformBuild() {
  check(process.platform === 'darwin', 'Mac required');
  return execFileSync('/usr/bin/sw_vers', ['-buildVersion'], { encoding: 'utf8' }).trim();
}

export function macDoor(dir, disk) {
  const root = path.join(os.homedir(), 'Library', 'Messages');
  return createDoor({
    program: program({ file: path.join(dir, 'imsg-line'), sha256: disk.policy.program,
      store: path.join(root, 'chat.db') }),
    build: platformBuild, disk, dir, mediaRoot: path.join(root, 'Attachments'),
  });
}
