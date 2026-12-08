// media.js — files a person sends, saved on the box.
//
// An image, video, audio or file message carries no bytes: they are fetched
// by message id from LINE's content endpoint, and LINE deletes them "after a
// certain period" it does not state (Messaging API reference, Get content,
// read 2026-12-08). So the file is fetched when the message arrives and kept
// at <mediaDir>/<conversation id>/<message id>-<name> (0700/0600).
//
// save NEVER rejects: a file over the cap, a refused fetch or a full disk
// returns a one-line note for the reminder, and the message still reaches
// the mayor. An unsent message's file is removed (LINE asks that an unsent
// message not be kept).

import fs from 'node:fs';
import path from 'node:path';

import { safeName, writeFileAtomic } from './state.js';

const EXTENSIONS = {
  'image/jpeg': '.jpg', 'image/png': '.png', 'image/gif': '.gif', 'image/webp': '.webp',
  'video/mp4': '.mp4', 'audio/mp4': '.m4a', 'audio/x-m4a': '.m4a', 'audio/mpeg': '.mp3', 'audio/aac': '.aac',
  'application/pdf': '.pdf', 'text/plain': '.txt', 'text/csv': '.csv',
};

// A file name a person chose, kept readable (Japanese included) and unable
// to leave its directory.
function cleanName(name) {
  const base = String(name ?? '').normalize('NFC').replace(/[\u0000-\u001f\u007f/\\:]/g, '_').replace(/^\.+/, '_').trim();
  return Array.from(base).slice(0, 80).join('');
}

export function createMedia({ mediaDir, line, maxBytes = 25 * 1024 * 1024, log = () => {} } = {}) {
  const dirOf = (conversationId) => path.join(mediaDir, safeName(conversationId));
  const prefixOf = (messageId) => `${safeName(messageId)}-`;

  return {
    async save({ conversationId, message }) {
      const kind = message?.type;
      if (!['image', 'video', 'audio', 'file'].includes(kind)) return null;
      if (message.contentProvider?.type === 'external') return { note: 'the file is held outside LINE' };
      if (Number(message.fileSize) > maxBytes) return { note: `larger than the ${maxBytes}-byte limit` };
      let fetched;
      try { fetched = await line.content(message.id); } catch (err) {
        log(`media: fetch failed (${err.status ?? 'no answer'})`);
        return { note: err.status === 410 ? 'the sender took it back' : 'LINE did not hand over the file' };
      }
      if (fetched.bytes.length > maxBytes) return { note: `larger than the ${maxBytes}-byte limit` };
      const type = fetched.contentType.split(';')[0].trim().toLowerCase();
      const name = cleanName(message.fileName) || `${kind}${EXTENSIONS[type] ?? ''}`;
      const file = path.join(dirOf(conversationId), `${prefixOf(message.id)}${name}`);
      try { writeFileAtomic(file, fetched.bytes); } catch (err) {
        log(`media: save failed (${err.code ?? 'error'})`);
        return { note: 'the box could not save the file' };
      }
      return { path: file, bytes: fetched.bytes.length };
    },
    // Removes whatever was saved for one message. Nothing else is touched.
    remove({ conversationId, messageId }) {
      const dir = dirOf(conversationId);
      let names;
      try { names = fs.readdirSync(dir); } catch { return 0; }
      let removed = 0;
      for (const name of names) {
        if (!name.startsWith(prefixOf(messageId))) continue;
        try { fs.unlinkSync(path.join(dir, name)); removed += 1; } catch { /* gone already */ }
      }
      return removed;
    },
  };
}
