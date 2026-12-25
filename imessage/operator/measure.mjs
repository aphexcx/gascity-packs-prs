import { session, report } from './prompt.mjs';
import { platformBuild } from '../adapter/door/settings.mjs';

await session(async ({ confirm, reader, disk }) => {
  console.log('Platform build', platformBuild());
  await confirm('Confirm the dedicated account switch. Check the running account, no-prompt permission and store schema without reading messages or sending.');
  const meta = await reader.inspect();
  report(meta);
  const state = disk.read('state', true);
  if (!meta.store || !state?.floor || state.generation !== meta.generation) {
    console.log('Count deferred until the installed reader holds a floor and the store grant.');
    return;
  }
  await confirm('Count only rows above the saved floor dated before the pinned minute. No message bodies.');
  const count = reader.countOlder({ after: state.floor, since: disk.minute,
    chatFloor: state.chatFloor, generation: state.generation });
  console.log('Earlier rows', count);
  if (count) process.exitCode = 1;
});
