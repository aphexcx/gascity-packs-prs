// clients-status.js — what GET /status of a clients' line tells beyond its own
// files, for the doctor and `gc whatsapp status --line clients`
// (../../doctor/clients.mjs judges it):
//
//   door        the gateway's answer to GET /v1/door as it stands, or null
//   door_error  null, or why there is no door: not_enrolled, other_box, not_ours
//               (a gateway in the Dynasty number's mode has no door), http_<status>,
//               no_answer
//   waiting     {count, since} of the people who wait for an answer, since when
//               the first of them does; null when nobody can say
//
// A count and a time, and nothing of a client.

const ERRORS = { 401: 'not_enrolled', 403: 'other_box', 404: 'not_ours' };

async function theDoor(gateway) {
  try {
    return { door: await gateway.door(), door_error: null };
  } catch (err) {
    return { door: null, door_error: ERRORS[err.status] ?? (err.status ? `http_${err.status}` : 'no_answer') };
  }
}

async function whoWaits(people) {
  try {
    const waits = (await people()).json.people.filter((p) => p.state === 'waits').map((p) => p.since);
    return { count: waits.length, since: waits.length ? Math.min(...waits) : null };
  } catch {
    return null;
  }
}

// routes: the line's own, whose GET /status this one stands in front of.
export function statusRoutes({ gateway }, routes) {
  const { 'GET /status': files, 'GET /people': people } = routes;
  return {
    'GET /status': async () => {
      const [door, waiting] = await Promise.all([theDoor(gateway), whoWaits(people)]);
      const { json } = await files(); // last, so that it tells what the two have just learned
      return { status: 200, json: { ...json, ...door, waiting } };
    },
  };
}
