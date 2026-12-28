import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
import { check, hash } from '../state.mjs';

// One short process for each request: JSON in on standard input, JSON out.
// Nothing private is an argument, where another local process could read it.
export function program({ file, sha256, store }) {
  // The operator records the digest of the build in the private policy.
  function fault() {
    if (!/^[0-9a-f]{64}$/.test(sha256 ?? '')) return 'program-unpinned';
    try {
      const st = fs.lstatSync(file);
      const own = st.isFile() && st.uid === process.getuid() && !(st.mode & 0o022);
      return own && hash(fs.readFileSync(file)) === sha256 ? undefined : 'program-changed';
    } catch { return 'program-missing'; }
  }
  return {
    fault,
    call(request) {
      const wrong = fault();
      check(!wrong, wrong);
      // The program bounds its own script at 15 seconds. It must end by itself first.
      return JSON.parse(execFileSync(file, [], {
        input: JSON.stringify({ ...request, store }), encoding: 'utf8', timeout: 30000,
        maxBuffer: 64 * 1024 * 1024, stdio: ['pipe', 'pipe', 'ignore'],
      }));
    },
  };
}
