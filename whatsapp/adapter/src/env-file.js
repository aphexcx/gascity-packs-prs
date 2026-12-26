// env-file.js — named keys of the adapter's env file, for the doctor and the
// commands that run beside the adapter. The file is selected as run.sh selects
// it. It holds the gateway credential: only the keys asked for are kept, and
// nothing in it is run.

import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

function envFile(env) {
  // Execute only the pack's resolver, never the selected env file.
  return execFileSync('sh', [fileURLToPath(new URL('../env-file.sh', import.meta.url))], { encoding: 'utf8', env });
}

// Literal assignments only: an expansion or a command is reported, never run.
export function readEnvFile(names, env = process.env) {
  const file = envFile(env);
  let text;
  try { text = readFileSync(file, 'utf8'); } catch { return { missingFile: file }; }
  const values = Object.fromEntries(names.map((name) => [name, env[name] || '']));
  const dynamic = new Set();
  for (const line of text.split('\n')) {
    const match = line.match(/^\s*(?:export\s+)?([A-Z_]+)=(.*)$/);
    if (!match || !names.includes(match[1])) continue;
    const [, name, raw] = match;
    const literal = raw.trim().match(/^(?:'([^']*)'|"([^"$`\\]*)"|((?!~)[^\s'"$`\\;|&<>#()]*))\s*(?:#.*)?$/);
    if (!literal) { dynamic.add(name); continue; }
    dynamic.delete(name);
    values[name] = literal[1] ?? literal[2] ?? literal[3];
  }
  return { file, values, dynamic };
}
