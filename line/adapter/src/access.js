// access.js — who may reach the mayor on this account.
//
// Anyone on LINE who learns an official account's id can add it and write to
// it, so the account's friends are not the city's owners. An OWNER is a LINE
// user bound by a six-digit invite code the mayor mints (`gc line invite`),
// sent once in the one-to-one chat. A GROUP is admitted when an owner writes
// in it; before that the adapter says nothing there and passes nothing on.
// A stranger gets one fixed line a day and reaches nobody.
//
// The list lives in <state>/access.json (0600): the owners' LINE user ids,
// the groups' ids, and the live invite codes.

import { randomInt } from 'node:crypto';
import path from 'node:path';

import { readJSON, writeFileAtomic } from './state.js';

export const INVITE_TTL_MS = 24 * 60 * 60 * 1000;
export const STRANGER_NOTICE_MS = 24 * 60 * 60 * 1000;

// A code as typed on a Japanese keyboard: full-width digits and spaces count.
export function normalizeCode(text) {
  return String(text ?? '').normalize('NFKC').replace(/\s+/g, '');
}

export function createAccess({ stateDir, clock = () => Date.now(), pickCode = () => String(randomInt(0, 1000000)).padStart(6, '0') } = {}) {
  const file = path.join(stateDir, 'access.json');
  const state = { owners: {}, groups: {}, invites: {}, ...readJSON(file, {}) };
  const strangers = new Map();
  const save = () => writeFileAtomic(file, JSON.stringify(state));

  function liveInvite(code) {
    const invite = state.invites[code];
    return Boolean(invite) && clock() < invite.expires_at;
  }

  return {
    isOwner: (userId) => Object.hasOwn(state.owners, userId),
    isGroup: (id) => Object.hasOwn(state.groups, id),
    owners: () => Object.keys(state.owners),
    groups: () => Object.keys(state.groups),
    knows: (conversationId) => Object.hasOwn(state.owners, conversationId) || Object.hasOwn(state.groups, conversationId),
    addOwner(userId, how = 'operator') {
      if (!Object.hasOwn(state.owners, userId)) { state.owners[userId] = { since: clock(), how }; save(); }
    },
    addGroup(id, by = '') {
      if (!Object.hasOwn(state.groups, id)) { state.groups[id] = { since: clock(), by }; save(); }
    },
    removeGroup(id) {
      if (Object.hasOwn(state.groups, id)) { delete state.groups[id]; save(); }
    },
    createInvite() {
      const now = clock();
      for (const [code, invite] of Object.entries(state.invites)) if (now >= invite.expires_at) delete state.invites[code];
      let code;
      do { code = pickCode(); } while (Object.hasOwn(state.invites, code));
      state.invites[code] = { created_at: now, expires_at: now + INVITE_TTL_MS };
      save();
      return { code, expires_at: new Date(now + INVITE_TTL_MS).toISOString() };
    },
    // Binds userId when text is a live code. A code is spent by its first use.
    redeem(userId, text) {
      const code = normalizeCode(text);
      if (!/^\d{6}$/.test(code) || !liveInvite(code)) return false;
      delete state.invites[code];
      state.owners[userId] = { since: clock(), how: 'invite' };
      save();
      return true;
    },
    // True at most once a day per stranger: the one fixed line is due.
    strangerNoticeDue(userId) {
      const now = clock();
      const last = strangers.get(userId);
      if (last !== undefined && now - last < STRANGER_NOTICE_MS) return false;
      strangers.set(userId, now);
      if (strangers.size > 5000) strangers.delete(strangers.keys().next().value);
      return true;
    },
    summary: () => ({ owners: Object.keys(state.owners).length, groups: Object.keys(state.groups).length, invites: Object.keys(state.invites).filter(liveInvite).length }),
  };
}
