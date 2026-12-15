import { session, report } from './prompt.mjs';
import { check, same, present } from '../adapter/state.mjs';

await session(async ({ confirm, reader, disk, ask, gc }) => {
  check(!disk.read('arm', true) && !disk.read('tripwire', true), 'existing arm or wire');
  await confirm('Confirm the switch and the founder-verified native account ID. Check the running process, schema and permission status before grants.');
  report(await reader.inspect());
  await confirm('Have the founder grant Full Disk Access and Automation, remove session automation and relaunch the permission holder. Check both grants and the account again.');
  const live = await reader.inspect();
  report(live);
  check(live.store && live.scripting && live.running && present(live.epoch)
    && same(live, disk.pin) && live.accountID === disk.pin.accountID, 'permission or account');
  await confirm('Start the configured private service. It will watch new rows continuously with sending disabled. Have the founder open a new direct chat after startup.');
  gc('service', 'restart', 'imessage');
  await confirm('After the founder opening arrives, verify the saved floor and count older dates above it without reading text.');
  const s = disk.read('state');
  check(s.floor && s.generation === live.generation && !s.sends.length && !s.rejected, 'floor');
  check(reader.countOlder({ after: s.floor, since: disk.minute, generation: s.generation }) === 0, 'boundary');
  const found = Object.values(s.chats).filter(c => c.open && c.kind === 'dm'
    && c.chat === (disk.policy.proofChat ?? s.proofChat) && disk.policy.founders.includes(c.members[0]));
  check(found.length === 1, 'founder');
  const word = await ask('Enter the private reference for the single watched founder reply.');
  await confirm('Recheck the account, permissions and process. Write the watched arm only. This step sends nothing.');
  const final = await reader.inspect();
  check(final.epoch === live.epoch && final.store && final.scripting && same(final, disk.pin)
    && !disk.read('tripwire', true), 'hold');
  disk.write('arm', { ...disk.pin, epoch: final.epoch, word, mode: 'watched' }, true);
  console.log('Armed for one witnessed founder reply.');
});
