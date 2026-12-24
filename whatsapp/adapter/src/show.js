// show.js — gc whatsapp inbound show [<ref>...]: the messages the adapter gave
// up on, read from its files, so it also answers while the adapter is down.
// Alone it lists them, without their text. With a ref it prints that message
// and the reply command.

import fs from 'node:fs';
import path from 'node:path';

import { readDeadLetters } from './deadletter.js';
import { describe } from './given-up.js';
import { ref } from './inbound.js';
import { safePathComponent } from './media.js';
import { pmidOfRid, renderText } from './render.js';

const city = process.env.GC_CITY_PATH || process.env.GC_CITY || '';
const stateDir = process.env.WHATSAPP_STATE_DIR || (city && path.join(city, '.gc', 'whatsapp'));
const mediaDir = process.env.WHATSAPP_MEDIA_DIR || path.join(city, '.gc', 'whatsapp-media', 'inbound');
if (!stateDir) {
  console.error('gc whatsapp inbound show: GC_CITY_PATH is not set');
  process.exit(1);
}
const lines = readDeadLetters({ stateDir }).sort((a, b) => (a.at ?? 0) - (b.at ?? 0));
const when = (at) => (Number.isFinite(at) ? new Date(at).toISOString().slice(0, 19).replace('T', ' ') : '?');
const word = (m) => (m.lost ? 'never reached you' : 'may have reached you');

function savedFiles(line, id) {
  const dir = path.join(mediaDir, safePathComponent(line.conversation_id || 'unknown'));
  try { return fs.readdirSync(dir).filter((name) => name.startsWith(`${safePathComponent(id)}-`)).map((name) => path.join(dir, name)); } catch { return []; }
}

async function print(line) {
  const m = describe(line);
  const id = pmidOfRid(line.rid);
  const files = savedFiles(line, id);
  // The saved file is named above the words; the renderer adds only a caption.
  const { text } = await renderText(line.envelope, { hydrate: async () => ({}), describe: () => '' }, line.conversation_id);
  console.log(`${m.ref}: ${m.kind} from ${m.name}, sent ${m.sent}; ${word(m)}; given up ${when(line.at)} UTC (${line.reason})`);
  for (const file of files) console.log(`Saved file: ${file}`);
  console.log(`\n${text || (files.length ? '(no words with it)' : '(no words, and no saved file)')}\n`);
  console.log(`Reply: write the reply to a file, then run: gc whatsapp publish --to ${line.conversation_id} --reply-to ${id} --text-file <path>`);
}

const refs = process.argv.slice(2);
if (!refs.length) {
  if (!lines.length) console.log('no given-up messages');
  for (const line of lines) {
    const m = describe(line);
    console.log(`${m.ref}  ${m.kind} from ${m.name}, sent ${m.sent}; ${word(m)}; given up ${when(line.at)} UTC (${line.reason})`);
  }
}
for (const name of refs) {
  const line = lines.find((l) => ref(l.rid) === name);
  if (line) await print(line);
  else { console.error(`gc whatsapp inbound show: no given-up message ${name}`); process.exitCode = 1; }
}
