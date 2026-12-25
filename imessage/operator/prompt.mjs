import { createInterface } from 'node:readline/promises';
import { execFileSync } from 'node:child_process';
import path from 'node:path';
import { check, present, storage } from '../adapter/state.mjs';
import { macDoor } from '../adapter/door/settings.mjs';

export async function session(work) {
  const terminal = createInterface({ input: process.stdin, output: process.stdout });
  try {
    check(process.stdin.isTTY && process.stdout.isTTY && process.platform === 'darwin', 'terminal');
    const dir = path.join(process.env.GC_CITY_PATH, '.gc', 'imessage');
    const disk = storage(dir, { settingsOnly: true });
    const { reader, fault } = macDoor(dir, disk);
    if (fault()) console.error('The program refused to start:', fault());
    check(!fault(), 'program');
    const ask = async label => {
      const value = (await terminal.question(label + ' ')).trim();
      check(present(value), 'required');
      return value;
    };
    const confirm = async action => {
      check(await ask(action + ' Type yes to proceed.') === 'yes', 'stopped');
      disk.verify();
    };
    const gc = (...args) => execFileSync('gc', args, {
      stdio: ['ignore', 'pipe', 'pipe'], encoding: 'utf8', timeout: 60000,
    });
    await work({ disk, reader, ask, confirm, gc });
  } catch {
    console.error('Stopped. Check the private state and the last confirmed step. Do not resend.');
    process.exitCode = 1;
  } finally { terminal.close(); }
}

export function report(m) {
  console.log(JSON.stringify({ version: m.version, running: !!m.running, store: !!m.store,
    scripting: !!m.scripting, runner: m.runner, accountReadable: present(m.accountID), matchesPin: present(m.account) }));
}
