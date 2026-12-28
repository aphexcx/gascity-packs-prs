// A stand-in for Gmail as the box's gws shows it: a made-up mailbox, and gws's
// answer to each read this pack makes. Anything else it is asked is an error,
// so a write, another mailbox or a field with a stranger's words fails a test.
// The shapes are those of gws 0.22.5 and of Google's reference pages.

import assert from 'node:assert/strict';

export const OWN = 'assistant@example.com';

export const mailbox = (more = {}) => ({ address: OWN, number: 1000, oldest: 0, mails: [], ...more });

/** A mail lands in the mailbox. */
export function arrive(box, { id, came, from = 'Ana Example <ana@example.org>', headers = {}, labels = ['INBOX', 'UNREAD'], payload = { mimeType: 'text/plain' }, type = 'messagesAdded' }) {
  box.number += 7;
  box.mails.push({ id, number: box.number, came, labels, type, payload, headers: { From: from, Subject: 'NEVER ASKED FOR', ...headers } });
}

const error = (code, reason, message = 'made up') => ({ code: 1, out: JSON.stringify({ error: { code, message, reason } }, null, 2) });
export const REFUSED = error(403, 'insufficientPermissions');
export const AWAY = error(503, 'backendError');
const good = value => ({ code: 0, out: JSON.stringify(value, null, 2) });
const PAGE = 500;

/** gws's answer to one call. */
export function answer(box, words) {
  const at = words.indexOf('--params');
  assert.equal(at, words.length - 2, `only --params: ${words}`);
  assert.deepEqual(words.slice(0, 2), ['gmail', 'users']);
  const method = words.slice(2, at).join('.'), { userId, fields, pageToken, ...params } = JSON.parse(words.at(-1));
  assert.equal(userId, 'me');
  const start = Number(pageToken ?? 0);
  const cut = (all, size = box.page ?? PAGE) => ({ some: all.slice(start, start + size), more: start + size < all.length ? { nextPageToken: String(start + size) } : {} });

  if (method === 'getProfile') return good({ emailAddress: box.address, historyId: String(box.number), messagesTotal: box.mails.length, threadsTotal: 1 });
  if (method === 'history.list') {
    assert.equal(fields, 'history(id,messagesAdded/message/id),historyId,nextPageToken');
    assert.deepEqual([params.historyTypes, params.labelId, params.maxResults], [['messageAdded'], 'INBOX', PAGE]);
    if (Number(params.startHistoryId) < box.oldest) return error(404, 'notFound');
    const { some, more } = cut(box.mails.filter(one => one.number > Number(params.startHistoryId) && one.number <= (box.shown ?? box.number) && one.type === 'messagesAdded' && one.labels.includes('INBOX')));
    return good({ ...(some.length > 0 ? { history: some.map(one => ({ id: String(one.number), messagesAdded: [{ message: { id: one.id } }] })) } : {}), historyId: String(box.shown ?? box.number), ...more });
  }
  if (method === 'messages.list') {
    assert.equal(fields, 'messages/id,nextPageToken');
    assert.equal(params.maxResults, PAGE);
    const after = Number(/^in:inbox after:(\d+)$/.exec(params.q)[1]) * 1000;
    const { some, more } = cut(box.mails.filter(one => one.came >= after && one.labels.includes('INBOX')).sort((a, b) => b.came - a.came));
    return good({ ...(some.length > 0 ? { messages: some.map(({ id }) => ({ id })) } : {}), ...more });
  }
  assert.equal(method, 'messages.get');
  const mail = box.mails.find(one => one.id === params.id);
  if (!mail || mail.gone) return error(404, 'notFound');
  if (params.format === 'metadata') {
    assert.equal(fields, 'labelIds,internalDate,payload/headers');
    assert.equal(params.metadataHeaders.some(name => /^(subject|to|cc)$/i.test(name)), false);
    const wanted = params.metadataHeaders.map(name => name.toLowerCase());
    return good({ labelIds: mail.labels, internalDate: String(mail.came), payload: { headers: Object.entries(mail.headers).filter(([name]) => wanted.includes(name.toLowerCase())).map(([name, value]) => ({ name, value })) } });
  }
  assert.deepEqual([params.format, fields], ['full', 'payload(mimeType,parts(mimeType,parts(mimeType,parts(mimeType))))']);
  return good({ payload: mail.payload });
}
