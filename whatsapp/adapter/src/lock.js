// lock.js — one adapter at a time on one state folder.
//
// When the pack's version changes, gc starts the new adapter before it ends
// the old one. Without a lock, two adapters then share one linked WhatsApp
// session and one journal for a second or more.
//
// The lock is the kernel's, on the open file (flock(2)). node has no call for
// it, so a small program that the system has takes it on the file handed to
// it as descriptor 3. The lock hangs on the open file, not on that program:
// it stays when the program ends, and goes when this process ends, however it
// ends. No other child gets the file, since node opens it close-on-exec; a
// child that outlives the adapter therefore does not keep the lock.

import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

const RETRY_MS = 1000;
// Under the 5 s that gc gives a service to answer its first health check.
const PROGRAM_TIMEOUT_MS = 3000;
// taken: the exit code by which the program says that another holds the lock.
const PROGRAM = process.platform === 'darwin'
  ? { name: 'lockf', args: ['-s', '-t', '0', '3'], taken: 75 }
  : { name: 'flock', args: ['-n', '3'], taken: 1 };

// True: this process has the lock. False: another has it. Anything else is an
// error: there is no lock to be had here.
function tryLock(fd) {
  return new Promise((resolve, reject) => {
    const child = spawn(PROGRAM.name, PROGRAM.args, { stdio: ['ignore', 'ignore', 'ignore', fd], timeout: PROGRAM_TIMEOUT_MS });
    child.on('error', reject);
    child.on('exit', (code, signal) => {
      if (code === 0) resolve(true);
      else if (code === PROGRAM.taken) resolve(false);
      else reject(new Error(`${PROGRAM.name} ended with ${code ?? signal}`));
    });
  });
}

// Resolves when this adapter may start. onWait is called once, when another
// adapter holds the lock. A lock that cannot be had never keeps WhatsApp down:
// one line in the log, and the adapter starts as it did before there was one.
export async function waitForLock({ stateDir, log, onWait }) {
  const file = path.join(stateDir, 'adapter.lock');
  try {
    fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
    // Open for as long as node lives, unless there is no lock to be had. A plain
    // descriptor, because node closes a FileHandle that nothing refers to any
    // more, and the lock would go with it.
    const fd = fs.openSync(file, 'a', 0o600);
    if (await tryLock(fd).catch((err) => { fs.closeSync(fd); throw err; })) return;
    log(`another adapter holds ${file}; waiting for it to end`);
    onWait();
    // There is a lock here, so a try that fails is one to repeat, not a reason
    // to start beside the other adapter.
    do await sleep(RETRY_MS); while (!(await tryLock(fd).catch(() => false)));
    log('the adapter before me has ended; starting');
  } catch (err) {
    log(`starting without the lock on ${file} (${err.message}): a second adapter would not wait for this one`);
  }
}
