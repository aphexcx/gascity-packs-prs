// linked.js — the one program that the process of a clients' line runs and does not
// bring along: the linked road's tool (wa.py), at the path that the set-up named.
//
// That process is no session, so nothing that holds a session back holds this program
// back. The folders into which sessions write in their daily work are therefore refused,
// where it is named (`door owner`, `handover team`) and each time before it is run: the
// settings lie in a file, and what stands at a path can be another file by then.

import fs from 'node:fs';
import path from 'node:path';

// native: the name as the disk has it, also where a disk takes A for a.
const real = (at) => { try { return fs.realpathSync.native(at); } catch { return path.resolve(at); } };

// The file itself, after all links; or an error that says why it is not run. never: the
// folders below which it may not lie (clients.js loadConfig).
export function linkedTool(named, never = []) {
  let file;
  try {
    file = path.isAbsolute(String(named)) ? fs.realpathSync.native(named) : undefined;
    if (!file || !fs.statSync(file).isFile()) throw new Error('none');
  } catch { throw new Error('there is no such file'); }
  if (never.some((folder) => file.startsWith(real(folder) + path.sep))) throw new Error('this one lies in a folder into which a session writes, and no program is run from there');
  return file;
}
