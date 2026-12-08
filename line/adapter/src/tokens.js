// tokens.js — the tokens LINE hands over with each message.
//
// THE REPLY TOKEN sends a reply that is not counted against the account's
// monthly messages. LINE: usable once, "within one minute after receiving
// the webhook", and "don't rely on the time limit" (Messaging API reference,
// Reply token, read 2026-12-08). The adapter keeps each for 50 seconds from
// the moment it took the webhook, gives the newest first, and gives each
// once. A redelivered event's token is dead 20 minutes after the event, so
// an event older than that brings none. Reply tokens live in memory only: a
// restart outlives none of them.
//
// THE QUOTE TOKEN makes an answer quote the message it is about. It never
// expires and can be used again, so it is kept on disk with the message's
// conversation (quote-tokens.json, the newest 2,000 messages). Only text,
// sticker, image and video messages bring one.

import path from 'node:path';

import { readJSON, writeFileAtomic } from './state.js';

export const REPLY_WINDOW_MS = 50000;
export const REDELIVERY_TOKEN_MAX_AGE_MS = 20 * 60 * 1000;
export const MESSAGES_KEPT = 2000;
export const CONVERSATIONS_WITH_TOKENS = 5000;

export function createTokens({ stateDir, clock = () => Date.now(), replyWindowMs = REPLY_WINDOW_MS, log = () => {} } = {}) {
  const file = path.join(stateDir, 'quote-tokens.json');
  const messages = new Map(Object.entries(readJSON(file, {})));
  const reply = new Map(); // conversation id -> [{token, at}], oldest first

  function save() {
    while (messages.size > MESSAGES_KEPT) messages.delete(messages.keys().next().value);
    try { writeFileAtomic(file, JSON.stringify(Object.fromEntries(messages))); }
    catch (err) { log(`quote tokens not saved (${err.code ?? err.message}); answers after a restart may not quote`); }
  }

  return {
    replyWindowMs,
    noteInbound({ conversationId, messageId, replyToken, quoteToken, eventAt }) {
      const now = clock();
      if (messageId && !messages.has(messageId)) {
        messages.set(messageId, { conversationId, quoteToken: quoteToken || '' });
        save();
      }
      if (replyToken && now - Number(eventAt ?? now) < REDELIVERY_TOKEN_MAX_AGE_MS) {
        // Lapsed tokens are dropped here, and the map is capped, so tokens of
        // conversations nobody answers do not pile up.
        const list = (reply.get(conversationId) ?? []).filter((item) => now - item.at < replyWindowMs);
        list.push({ token: replyToken, at: now });
        reply.delete(conversationId);
        reply.set(conversationId, list);
        if (reply.size > CONVERSATIONS_WITH_TOKENS) reply.delete(reply.keys().next().value);
      }
    },
    // The newest live token of the conversation, or null. Given once.
    takeReplyToken(conversationId) {
      const now = clock();
      const live = (reply.get(conversationId) ?? []).filter((item) => now - item.at < replyWindowMs);
      const item = live.pop();
      if (live.length) reply.set(conversationId, live); else reply.delete(conversationId);
      return item ? item.token : null;
    },
    // The oldest live token of the conversation, or null. Given once.
    takeOldestReplyToken(conversationId) {
      const now = clock();
      const live = (reply.get(conversationId) ?? []).filter((item) => now - item.at < replyWindowMs);
      const item = live.shift();
      if (live.length) reply.set(conversationId, live); else reply.delete(conversationId);
      return item ? item.token : null;
    },
    // How many tokens are live, and the age of the oldest.
    replyTokenState(conversationId) {
      const now = clock();
      const live = (reply.get(conversationId) ?? []).filter((item) => now - item.at < replyWindowMs);
      return { count: live.length, oldestAgeMs: live.length ? now - live[0].at : null };
    },
    // {conversationId, quoteToken} of a message this adapter took in, or null.
    messageOf(messageId) {
      const found = messages.get(String(messageId));
      return found ? { conversationId: found.conversationId, quoteToken: found.quoteToken } : null;
    },
    forget(messageId) {
      if (messages.delete(String(messageId))) save();
    },
  };
}
