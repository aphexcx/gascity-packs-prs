// lineapi.js — the calls this adapter makes to LINE's Messaging API, as the
// reference documents them (developers.line.biz/en/reference/messaging-api/,
// read 2026-12-08):
//
//   POST /oauth2/v3/token             a stateless channel access token (15 minutes)
//                                     from the channel id and the channel secret
//   POST /v2/bot/message/reply        {replyToken, messages[<=5]}; not counted
//   POST /v2/bot/message/push         {to, messages[<=5]} + X-Line-Retry-Key; counted
//   POST /v2/bot/chat/markAsRead      {markAsReadToken}
//   POST /v2/bot/chat/loading/start   {chatId, loadingSeconds}; one-to-one only
//   GET  /v2/bot/profile/{userId}                      a friend's display name
//   GET  /v2/bot/group/{groupId}/member/{userId}       a group member's display name
//   GET  /v2/bot/room/{roomId}/member/{userId}         a room member's display name
//   GET  /v2/bot/group/{groupId}/summary               the group's name
//   GET  https://api-data.line.me/v2/bot/message/{id}/content   a file a person sent
//
// The box holds two values, the channel id and the channel secret, and mints
// its own short tokens from them: nothing long-lived is copied by hand and
// nothing needs renewing. A token set in the env (LINE_CHANNEL_ACCESS_TOKEN)
// is used as it is instead.

import { requestJSON } from './http.js';

export const LINE_API = 'https://api.line.me';
export const LINE_DATA_API = 'https://api-data.line.me';
const TOKEN_MARGIN_MS = 60 * 1000;

const LOOPBACK = new Set(['127.0.0.1', 'localhost', '[::1]']);

// The real hosts, or a stand-in on this machine. Never anything else: an
// address from the env must not be able to send the channel secret elsewhere.
export function checkedBase(value, real) {
  if (!value || value === real) return real;
  let url;
  try { url = new URL(value); } catch { throw new Error('a LINE API base must be a URL'); }
  if (url.protocol === 'http:' && LOOPBACK.has(url.hostname)) return value.replace(/\/+$/, '');
  throw new Error('a LINE API base other than LINE\'s own may only be http on loopback (tests)');
}

// LINE's two readings of 429 with this message text: the month's messages
// are spent, or another delivery has them reserved for the moment.
export function isMonthlyLimit(err) {
  return err?.status === 429 && /monthly limit/i.test(String(err?.json?.message ?? ''));
}

export function isInvalidReplyToken(err) {
  return err?.status === 400 && /invalid reply token/i.test(String(err?.json?.message ?? ''));
}

export function createLineClient({ channelId, channelSecret, accessToken = '', apiBase, dataBase, timeoutMs = 15000, contentTimeoutMs = 120000, clock = () => Date.now(), fetchImpl, signal } = {}) {
  const api = checkedBase(apiBase, LINE_API);
  const data = checkedBase(dataBase, LINE_DATA_API);
  let minted = null; // {token, until}
  let minting = null;

  async function token() {
    if (accessToken) return accessToken;
    if (minted && clock() < minted.until) return minted.token;
    minting ??= (async () => {
      try {
        const answer = await requestJSON(`${api}/oauth2/v3/token`, {
          method: 'POST',
          form: { grant_type: 'client_credentials', client_id: channelId, client_secret: channelSecret },
          timeoutMs, fetchImpl, signal,
        });
        if (typeof answer.access_token !== 'string' || !answer.access_token) throw new Error('LINE issued no access token');
        minted = { token: answer.access_token, until: clock() + Math.max(0, Number(answer.expires_in) * 1000 - TOKEN_MARGIN_MS) };
        return minted.token;
      } finally { minting = null; }
    })();
    return minting;
  }

  async function call(base, path, { method = 'GET', body, headers = {}, expect, deadline = timeoutMs } = {}) {
    const attempt = async () => requestJSON(`${base}${path}`, {
      method, body, expect, timeoutMs: deadline, fetchImpl, signal,
      headers: { ...headers, Authorization: `Bearer ${await token()}` },
    });
    try { return await attempt(); } catch (err) {
      // A minted token LINE no longer takes: mint once more, then let it stand.
      if (err.status !== 401 || accessToken || !minted) throw err;
      minted = null;
      return attempt();
    }
  }

  const id = encodeURIComponent;
  return {
    reply: ({ replyToken, messages }) => call(api, '/v2/bot/message/reply', { method: 'POST', body: { replyToken, messages } }),
    push: ({ to, messages, retryKey }) => call(api, '/v2/bot/message/push', { method: 'POST', body: { to, messages }, headers: retryKey ? { 'X-Line-Retry-Key': retryKey } : {} }),
    markAsRead: (markAsReadToken) => call(api, '/v2/bot/chat/markAsRead', { method: 'POST', body: { markAsReadToken } }),
    loading: (chatId, loadingSeconds = 60) => call(api, '/v2/bot/chat/loading/start', { method: 'POST', body: { chatId, loadingSeconds } }),
    profile: (userId) => call(api, `/v2/bot/profile/${id(userId)}`),
    memberProfile: (source, chatId, userId) => call(api, `/v2/bot/${source === 'room' ? 'room' : 'group'}/${id(chatId)}/member/${id(userId)}`),
    groupSummary: (groupId) => call(api, `/v2/bot/group/${id(groupId)}/summary`),
    content: (messageId) => call(data, `/v2/bot/message/${id(messageId)}/content`, { expect: 'bytes', deadline: contentTimeoutMs }),
  };
}
