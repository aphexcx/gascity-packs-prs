// linked.js — the one program that the process of a clients' line runs and does not
// bring along: the linked road's tool (wa.py), at the path that the set-up named.
//
// That process is no session, so nothing that holds a session back holds this program
// back. A path that a session could have written the program to is therefore refused,
// where it is named (`door owner`, `handover team`) and each time before it is run: the
// settings lie in a file, and what stands at a path can be another file by then.

import fs from 'node:fs';
import path from 'node:path';

const real = (at) => { try { return fs.realpathSync(at); } catch { return path.resolve(at); } };

// The file itself, after all links; or an error that says why it is not run. never: the
// folders below which it may not lie (clients.js loadConfig).
export function linkedTool(named, never = []) {
  let file;
  try {
    file = path.isAbsolute(String(named)) ? fs.realpathSync(named) : undefined;
    if (!file || !fs.statSync(file).isFile()) throw new Error('none');
  } catch { throw new Error('there is no such file'); }
  if (never.some((folder) => file.startsWith(real(folder) + path.sep))) throw new Error('this one lies in a folder into which a session writes, and no program is run from there');
  return file;
}
