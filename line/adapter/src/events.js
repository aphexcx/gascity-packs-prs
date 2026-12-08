// events.js — LINE's webhook body, read after the signature check.
//
// The body is {destination, events[]} (Messaging API reference, Webhooks,
// read 2026-12-08). One body can hold events from different people, and an
// empty events array is LINE's connection check. LINE adds properties and
// event types without notice ("non-breaking feature additions"), so nothing
// here fails on a field it does not know.

export function parseWebhook(rawBody) {
  let body;
  try { body = JSON.parse(Buffer.isBuffer(rawBody) ? rawBody.toString('utf8') : String(rawBody)); } catch {
    throw new Error('webhook body is not JSON');
  }
  if (!body || typeof body !== 'object' || Array.isArray(body) || !Array.isArray(body.events)) {
    throw new Error('webhook body has no events array');
  }
  return {
    destination: typeof body.destination === 'string' ? body.destination : '',
    events: body.events.filter((event) => event && typeof event === 'object' && !Array.isArray(event)),
  };
}

// The conversation an event belongs to: the user for a one-to-one chat, the
// group for a group chat, the room for a multi-person chat. gc knows two
// kinds, dm and room.
export function conversationOf(event) {
  const source = event?.source;
  if (!source || typeof source !== 'object') return null;
  const pick = (id, kind) => (typeof id === 'string' && id ? { id, kind, source: source.type } : null);
  if (source.type === 'user') return pick(source.userId, 'dm');
  if (source.type === 'group') return pick(source.groupId, 'room');
  if (source.type === 'room') return pick(source.roomId, 'room');
  return null;
}

// The person who caused the event; '' when LINE gives none (in a group, a
// member who has not consented to share a profile).
export function senderOf(event) {
  const id = event?.source?.userId;
  return typeof id === 'string' ? id : '';
}

// The id an event is known by across redeliveries.
export function eventIdOf(event) {
  return typeof event?.webhookEventId === 'string' ? event.webhookEventId : '';
}

// Whether a text message names this account (mention.mentionees[].isSelf).
export function namesAccount(event) {
  const mentionees = event?.message?.mention?.mentionees;
  return Array.isArray(mentionees) && mentionees.some((m) => m?.isSelf === true);
}
