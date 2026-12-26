// show.js — gc whatsapp inbound show [<ref>...]: the messages the adapter gave
// up on, read from its files, so it also answers while the adapter is down.
// Alone it lists them, without their text. With a ref it prints that message,
// each line of it after "> ", and the reply command.

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { readDeadLetters } from './deadletter.js';
import { readEnvFile } from './env-file.js';
import { describe, utc } from './given-up.js';
import { ref } from './inbound.js';
import { plainName, safePathComponent } from './media.js';
import { MEDIA_TYPES, pmidOfRid, renderText } from './render.js';

const city = process.env.GC_CITY_PATH || process.env.GC_CITY || '';
const stateDir = process.env.WHATSAPP_STATE_DIR || (city && path.join(city, '.gc', 'whatsapp'));
if (!stateDir) {
  console.error('gc whatsapp inbound show: GC_CITY_PATH is not set');
  process.exit(1);
}
const lines = readDeadLetters({ stateDir }).sort((a, b) => (a.at ?? 0) - (b.at ?? 0));

function summary(line, m) {
  return `${m.notice || `${m.kind} from ${m.name}`}, sent ${m.sent}; ${m.lost ? 'never reached you' : 'may have reached you'}; given up ${utc(line.at)} (${line.reason})`;
}

// The folder as the adapter gets it: from its env file first, a relative one
// from the adapter's own folder, where run.sh starts it.
function mediaFolder() {
  const { values = process.env, dynamic } = readEnvFile(['WHATSAPP_MEDIA_DIR'], city ? { ...process.env, GC_CITY_PATH: city } : process.env);
  if (dynamic?.size) return undefined;
  return path.resolve(fileURLToPath(new URL('..', import.meta.url)), values.WHATSAPP_MEDIA_DIR || path.resolve(city, '.gc', 'whatsapp-media', 'inbound'));
}

// The file's name is the sender's. An adapter from before plainName saved some
// under a name that cannot be printed: those are named by how they begin.
function savedFiles(line, id) {
  const prefix = `${safePathComponent(id)}-`;
  const folder = mediaFolder();
  if (!folder) return [`not looked up: WHATSAPP_MEDIA_DIR in the adapter's env file is a shell expression, and this command runs none. Look in that folder for a name that begins with ${prefix}`];
  const dir = path.join(folder, safePathComponent(line.conversation_id || 'unknown'));
  const shown = (name) => (plainName(name) === name ? path.join(dir, name)
    : `${path.join(dir, plainName(name))} (its name on disk holds signs that are not printed here: open it as ${path.join(dir, prefix)}*)`);
  try { return fs.readdirSync(dir).filter((name) => name.startsWith(prefix)).map(shown); } catch { return []; }
}

// The sender's words, never to be taken for a line of this command: each line
// marked, and no control byte or sign that turns the reading direction.
function quoted(text) {
  return text.split(/\r\n|[\n\r\v\f\u0085\u2028\u2029]/).map((l) => `> ${l.replace(/[\p{Cc}\p{Bidi_Control}]/gu, ' ')}`).join('\n');
}

async function print(line) {
  const m = describe(line);
  const id = pmidOfRid(line.rid);
  const files = !m.notice && MEDIA_TYPES.has(line.envelope?.message?.type) ? savedFiles(line, id) : [];
  // The saved file is named above the words; the renderer adds only a caption.
  const { text } = await renderText(line.envelope ?? {}, { hydrate: async () => ({}), describe: () => '' }, line.conversation_id);
  console.log(`${m.ref}: ${summary(line, m)}`);
  for (const file of files) console.log(`Saved file: ${file}`);
  console.log(`\n${text ? quoted(text) : files.length ? '(no words with it)' : '(no words, and no saved file)'}\n`);
  if (m.notice) {
    console.log('This is a notice, not a message from an owner: there is no reply to give.');
    return;
  }
  console.log(`Reply: write the reply to a file, then run: gc whatsapp publish --to ${line.conversation_id} --reply-to ${id} --text-file <path>`);
  if (m.oldAt(Date.now())) {
    console.log('If that is refused with window_closed, the owner has not written for 24 hours. Say it on Slack, wait for them to write, or, '
      + `only for an actual update, run: gc whatsapp publish --update --to ${line.conversation_id} --text "<one or two plain sentences>"`);
  }
}

const refs = process.argv.slice(2);
if (!refs.length) {
  if (!lines.length) console.log('no given-up messages');
  for (const line of lines) {
    const m = describe(line);
    console.log(`${m.ref}  ${summary(line, m)}`);
  }
}
for (const name of refs) {
  const line = lines.find((l) => ref(l.rid) === name);
  if (line) await print(line);
  else { console.error(`gc whatsapp inbound show: no given-up message ${name}`); process.exitCode = 1; }
}
