// render.js — one LINE webhook event to gc's ExternalInboundMessage, the
// reminder gc pastes into the mayor's session: who sent it, in which
// conversation, and the message.
//
// The conversation is the user's id for a one-to-one chat and the group's or
// room's id for a chat of several people; in those the actor is the member
// who spoke, and the first line says whether the message names the account,
// since LINE sends the adapter every message of a group it has joined.
//
// Text is passed through as it came. Nothing here trims, folds or re-encodes
// the words of a message.

import { conversationOf, namesAccount, senderOf } from './events.js';
import { conversationRef } from './gc.js';
import { lastFour } from './state.js';

export const ridFor = (pmid) => `line:${pmid}`;

function oneLine(value) {
  return String(value ?? '').replace(/\s+/g, ' ').trim();
}

// The id gc keeps one transcript record under. A message keeps LINE's message
// id; an unsend and an edit get ids of their own, so neither collides with
// the record of the message it is about.
export function providerMessageId(event) {
  if (event.type === 'message') return String(event.message?.id ?? '');
  if (event.type === 'unsend') return `${event.unsend?.messageId ?? ''}:unsend`;
  if (event.type === 'edit') return `${event.message?.id ?? ''}:edit:${event.webhookEventId ?? ''}`;
  return `${event.type}:${event.webhookEventId ?? ''}`;
}

function savedNote(saved) {
  if (saved?.path) return `saved at ${saved.path}`;
  return saved?.note ? `not saved: ${oneLine(saved.note)}` : 'not saved';
}

function messageText(message, saved) {
  switch (message?.type) {
    case 'text':
      return String(message.text ?? '');
    case 'sticker': {
      const words = Array.isArray(message.keywords) ? message.keywords.map(oneLine).filter(Boolean).join(', ') : '';
      return words ? `[sticker: ${words}]` : '[sticker]';
    }
    case 'location': {
      const parts = [`${message.latitude}, ${message.longitude}`];
      if (message.title) parts.push(oneLine(message.title));
      if (message.address) parts.push(oneLine(message.address));
      return `[location ${parts.join(', ')}]`;
    }
    case 'file':
      return `[file ${oneLine(message.fileName) || 'unnamed'}, ${Number(message.fileSize) || 0} bytes; ${savedNote(saved)}]`;
    case 'image':
    case 'video':
    case 'audio':
      return `[${message.type}; ${savedNote(saved)}]`;
    default:
      return `[unsupported LINE message: ${oneLine(message?.type) || 'unknown'}]`;
  }
}

export function renderText(event, { saved, notice } = {}) {
  if (notice) return notice;
  if (event.type === 'unsend') {
    return `[unsent ${event.unsend?.messageId ?? ''}: the sender took this message back; do not use it or quote it again]`;
  }
  if (event.type === 'edit') {
    return `[edited ${event.message?.id ?? ''}: the sender changed this message; the new text follows]\n${messageText(event.message, saved)}`;
  }
  return messageText(event.message, saved);
}

function groupLine(event, groupName) {
  const name = oneLine(groupName);
  const where = name ? `group ${JSON.stringify(name)}` : 'group';
  return `[${where}; this message ${namesAccount(event) ? 'names you' : 'does not name you'}]`;
}

// displayName and groupName come from LINE's profile reads when they answer;
// saved is the media store's result for a message with a file; notice
// replaces the text for a line the adapter writes itself (an owner joined).
export function renderMessage(event, { city, accountId, displayName, groupName, saved, notice } = {}) {
  const conversation = conversationOf(event);
  if (!conversation) throw new Error('event has no conversation');
  const sender = senderOf(event);
  const body = renderText(event, { saved, notice });
  const text = conversation.kind === 'room' ? `${groupLine(event, groupName)}\n${body}` : body;
  const actorId = sender || conversation.id;
  const message = {
    provider_message_id: providerMessageId(event),
    conversation: conversationRef(city, accountId, conversation.id, conversation.kind),
    actor: {
      id: actorId,
      display_name: oneLine(displayName) || (sender ? `LINE user …${lastFour(sender)}` : 'A group member'),
      is_bot: false,
    },
    text,
    dedup_key: ridFor(providerMessageId(event)),
    received_at: new Date(Number(event.timestamp) || 0).toISOString(),
  };
  const quoted = event.message?.quotedMessageId;
  if (typeof quoted === 'string' && quoted) message.reply_to_message_id = quoted;
  return message;
}
