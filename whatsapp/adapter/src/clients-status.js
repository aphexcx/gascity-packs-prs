// clients-status.js — what GET /status of a clients' line tells beyond its own
// files, for the doctor and `gc whatsapp status --line clients`
// (../../doctor/clients.mjs judges it):
//
//   door        the gateway's answer to GET /v1/door as it stands, or null
//   door_error  null, or why there is no door: not_enrolled, other_box, not_ours
//               (a gateway in the Dynasty number's mode has no door), http_<status>,
//               no_answer
//   waiting     null when nobody can say; else
//     count, since  how many have a line that no read has shown, in a chat that is
//                   the assistant's, and since when the first of them waits
//     spent         how many of them get no answer because the day's figure is spent
//     unwoken       how many of them wait and no wake for the session has landed since
//     missed        how many of the last 7 days wrote more than 24 hours ago, were not
//                   read, and nobody else had their chat; nobody can answer them here
//                   any more
//   owed        {count, since}: who is owed an answer for more than 15 minutes, in
//               the hours the owner named; there once line.owed counts them
//   owner       which road the owner's own chat is on and which agent gc gives it
//               to (owner.js assistant); null when nobody has said where it is
//
// Counts, times and an agent's name, and nothing of a client.

const MINUTE = 60;
const DAY = 24 * 60 * MINUTE;
const ERRORS = { 401: 'not_enrolled', 403: 'other_box', 404: 'not_ours' };
// The gateway's refusals that hold a line back and leave the chat the assistant's.
const HELD_BACK = new Set(['window_closed', 'lines_spent', 'day_spent']);
// A wake goes a minute after somebody began to wait, five minutes after the one
// before it, and lands when the session has started (wake.js).
const WAKE = 7 * MINUTE;

async function theDoor(gateway) {
  const began = Date.now();
  try {
    // A kept connection that the other side has closed shows at its next use, and
    // at once: then asked once more. A gateway that hangs is not asked twice.
    const door = await gateway.door().catch((err) => { if (err.noAnswer && Date.now() - began < 1000) return gateway.door(); throw err; });
    return { door, door_error: null };
  } catch (err) {
    return { door: null, door_error: ERRORS[err.status] ?? (err.status ? `http_${err.status}` : 'no_answer') };
  }
}

function whoWaits(list, everybody, wake, now) {
  const waits = list.filter((p) => p.state === 'waits' || (p.unread && HELD_BACK.has(p.refused)));
  return {
    count: waits.length,
    since: waits.length ? Math.min(...waits.map((p) => p.since)) : null,
    spent: waits.filter((p) => p.refused === 'day_spent').length,
    unwoken: waits.filter((p) => p.state === 'waits' && p.since < now - WAKE && wake?.last < p.since).length,
    // `word` is the gateway's last one on them (people.js). There is none when the
    // line did not run in their 24 hours: then nobody read them here either.
    missed: everybody.filter((p) => p.unread && p.last <= now - DAY && p.last > now - 7 * DAY && (p.word == null || HELD_BACK.has(p.word))).length,
  };
}

// routes: the line's own, whose GET /status this one stands in front of.
export function statusRoutes(line, routes) {
  const { 'GET /status': files, 'GET /people': people } = routes;
  return {
    'GET /status': async () => {
      const [door, owner] = await Promise.all([theDoor(line.gateway), line.door?.assistant()]);
      const list = door.door_error === 'no_answer' ? null : await people().then(({ json }) => json.people, () => null);
      const { json } = await files(); // last, so that it tells what the two have just learned
      const waiting = list && whoWaits(list, line.people.all(), json.wake, Math.floor(line.clock() / 1000));
      return { status: 200, json: { ...json, ...door, waiting, ...(line.owed && { owed: line.owed() }), ...(line.door && { owner }) } };
    },
  };
}
