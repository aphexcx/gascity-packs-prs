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
//     missed        how many of the last 7 days waited until their 24 hours were
//                   over; nobody can answer them here any more
//   owed        {count, since}: who is owed an answer for more than 15 minutes, in
//               the hours the owner named; there once line.owed counts them
//
// Counts and a time, and nothing of a client.

const HOUR = 60 * 60;
const DAY = 24 * HOUR;
const ERRORS = { 401: 'not_enrolled', 403: 'other_box', 404: 'not_ours' };
// The gateway's refusals that hold a line back and leave the chat the assistant's.
const HELD_BACK = new Set(['window_closed', 'lines_spent', 'day_spent']);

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

async function whoWaits(ask, everybody, now) {
  let list;
  try { list = (await ask()).json.people; } catch { return null; }
  const waits = list.filter((p) => p.state === 'waits' || (p.unread && HELD_BACK.has(p.refused)));
  // Who waits is told of again at least once an hour (wake.js), and who said stop
  // or was answered by the office is not: so the last wake for a person says
  // whether they still waited when their 24 hours ended.
  const missed = everybody.filter((p) => p.unread && p.last <= now - DAY && p.last > now - 7 * DAY && p.told?.at > p.last + DAY - 2 * HOUR);
  return {
    count: waits.length,
    since: waits.length ? Math.min(...waits.map((p) => p.since)) : null,
    spent: waits.filter((p) => p.refused === 'day_spent').length,
    missed: missed.length,
  };
}

// routes: the line's own, whose GET /status this one stands in front of.
export function statusRoutes(line, routes) {
  const { gateway, clock, people } = line;
  const { 'GET /status': files, 'GET /people': ask } = routes;
  return {
    'GET /status': async () => {
      const [door, waiting] = await Promise.all([theDoor(gateway), whoWaits(ask, people.all(), Math.floor(clock() / 1000))]);
      const { json } = await files(); // last, so that it tells what the two have just learned
      return { status: 200, json: { ...json, ...door, waiting, ...(line.owed && { owed: line.owed() }) } };
    },
  };
}
