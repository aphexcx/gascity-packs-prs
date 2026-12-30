import fs from 'node:fs';
import { session } from './prompt.mjs';
import { check, hash, same } from '../adapter/state.mjs';
import { calendar } from '../adapter/guards.mjs';

await session(async ({ ask, confirm, disk, reader, gc }) => {
  const mode = await ask('Choose direct for the first day or group for a later day.');
  check(['direct', 'group'].includes(mode), 'mode');
  const state = disk.read('state');
  const arm = disk.arm();
  const group = mode === 'group';
  const chat = group ? await ask('Enter the founder-created test group ID.') : disk.policy.proofChat ?? state.proofChat;
  const c = state.chats[hash('chat:' + chat)];
  check(c?.open && c.members.length && c.members.every(h => disk.policy.company.includes(h)), 'inside only');
  if (group) {
    const local = calendar(disk.policy.zone);
    check(c.kind === 'group' && arm.mode === 'normal' && state.sends.length === 1 &&
      state.sends[0].watched && ['sent', 'delivered'].includes(state.sends[0].state) &&
      local(state.sends[0].at).day !== local(Date.now()).day, 'later day');
    await confirm('Confirm direct delivery passed on an earlier day and every test group member belongs to the company.');
  } else {
    check(c.kind === 'dm' && disk.policy.founders.includes(c.members[0]) &&
      !state.sends.length && arm.mode === 'watched', 'first only');
  }
  const word = await ask('Enter today’s exact founder approval reference.');
  const key = await ask('Enter a fresh caller key and keep it for investigation.');
  const body = await ask('Enter a private file containing the approved unique plain text.');
  const digest = hash(fs.readFileSync(body));
  check(group || word === arm.word, 'word');
  await confirm('Recheck the active account and the exact bound target without sending.');
  const meta = await reader.inspect();
  const target = reader.target(chat, { after: state.floor, since: state.floorAt, floorNanos: state.floorNanos,
    generation: state.generation, chatFloor: state.chatFloor });
  check(meta.running && meta.scripting && same(meta, disk.pin) && target.accountID === meta.accountID &&
    JSON.stringify(target.members) === JSON.stringify(c.members), 'binding');
  await confirm('Send exactly one approved text through the guarded publish verb now. Do not retry on uncertainty.');
  gc('imessage', 'publish', '--chat', chat, '--key', key, '--body-file', body, '--word-ref', word);
  const entry = disk.read('state').sends.find(x => x.key === key);
  check(entry?.hash === digest && entry.chat === chat && ['sent', 'delivered'].includes(entry.state), 'receipt');
  await confirm('Read back fresh outgoing rows for this chat and require exactly one matching receipt.');
  const rows = await reader.receipts({ chat, after: entry.after, since: entry.at,
    generation: state.generation, chatFloor: state.chatFloor });
  const matches = rows.filter(r => r.mine && hash(r.text) === digest);
  const [r] = matches;
  check(matches.length === 1 && r.guid === entry.id && !r.error && same(r, disk.pin) &&
    r.service === 'iMessage' && (r.sent || r.delivered), 'receipt');
  console.log('One matching sent row. Delivery flag', r.delivered);
  for (let i = 0; i < c.members.length; i++) {
    await confirm('Confirm recipient ' + (i + 1) + ' saw exactly one copy from the expected line on their phone.');
  }
  console.log('Watched delivery passed. End the sitting. No automatic follow-up.');
});
