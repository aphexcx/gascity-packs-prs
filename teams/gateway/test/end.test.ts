/**
 * The operator ends a city's credential: POST /v1/admin/end-credentials {city_id}.
 */
import { env, SELF } from "cloudflare:test";
import { afterEach, describe, expect, it, vi } from "vitest";
import { HOLD_SECONDS } from "../src/gateway.js";
import { createWake } from "../src/wake-client.js";
import { ADMIN, HOUR, T0, fixtures, flakyDb, setup, type City, type Harness } from "./harness.js";

const PATH = "/v1/admin/end-credentials";
const end = (h: Harness, city_id: unknown, token: string | null = ADMIN) => h.call("POST", PATH, { token, json: { city_id } });
const revokedAt = async (city: Pick<City, "id">) =>
  (await env.DB.prepare("SELECT revoked_at FROM credentials WHERE city_id = ? ORDER BY token_sha256").bind(city.id).all<{ revoked_at: number | null }>()).results.map((r) => r.revoked_at);

const sockets: WebSocket[] = [];
afterEach(() => {
  for (const socket of sockets.splice(0)) socket.close(1000);
  vi.restoreAllMocks();
});

function harness(mode?: string) {
  const h = setup();
  h.deps.wake = createWake(env.CITY_WAKE, mode);
  return h;
}

async function open(city: City) {
  const response = await SELF.fetch(new Request("https://teams.test/v1/wake", { headers: { authorization: `Bearer ${city.token}`, upgrade: "websocket" } }));
  expect(response.status).toBe(101);
  const socket = response.webSocket!;
  socket.accept();
  sockets.push(socket);
  const closed = new Promise<number>((resolve) => socket.addEventListener("close", (event) => resolve(event.code), { once: true }));
  return { socket, closed };
}

/** The socket still answers: a pong comes back over it. */
async function answers(socket: WebSocket) {
  const answer = new Promise((resolve) => socket.addEventListener("message", (event) => resolve(event.data), { once: true }));
  socket.send("ping");
  expect(await answer).toBe("pong");
}

describe("the operator ends a city's credential", () => {
  it("from the answer on it is 401 on every city route, and another city of the same name lives on", async () => {
    const h = harness();
    const [city, other] = [await h.enrollCity(), await h.enrollCity()];
    expect(await end(h, city.id)).toMatchObject({ status: 200, body: { ended: 1, sockets_closed: true } });
    const calls: Array<[string, string, unknown]> = [
      ["GET", "/v1/inbox", undefined],
      ["POST", "/v1/inbox/ack", { ids: [1] }],
      ["GET", "/v1/addresses", undefined],
      ["PUT", "/v1/client-states", { sha256: [] }],
      ["GET", "/v1/status", undefined],
      ["GET", "/v1/wake", undefined],
    ];
    for (const [method, path, json] of calls) {
      expect(await h.call(method, path, { token: city.token, json })).toMatchObject({ status: 401, body: { error: "unauthorized" } });
    }
    expect((await h.inbox(other)).status).toBe(200);
    expect(await revokedAt(other)).toEqual([null]);
  });

  it("a second call ends none, says so, and leaves the time of the first", async () => {
    const h = harness();
    const city = await h.enrollCity();
    h.clock.now = T0 + 5;
    await end(h, city.id);
    h.clock.now = T0 + HOUR;
    expect(await end(h, city.id)).toMatchObject({ status: 200, body: { ended: 0, sockets_closed: true } });
    expect(await revokedAt(city)).toEqual([T0 + 5]);
  });

  it("ends each live credential of the city, and counts them", async () => {
    const h = harness();
    const city = await h.enrollCity();
    await env.DB.prepare("INSERT INTO credentials (token_sha256, city_id, created_at) VALUES (?, ?, ?)").bind(`second-of-${city.id}`, city.id, T0).run();
    expect((await end(h, city.id)).body.ended).toBe(2);
    expect(await revokedAt(city)).toEqual([T0, T0]);
  });

  it("takes an id alone: a name or an unknown id is 404, anything else 400, and nothing ends", async () => {
    const h = harness();
    const city = await h.enrollCity();
    for (const id of ["Invented City", "invented-box", `city_${"0".repeat(24)}`, "", "%", `${city.id} `]) {
      expect(await end(h, id)).toMatchObject({ status: 404, body: { error: "unknown_city" } });
    }
    for (const json of [{}, { city_id: null }, { city_id: [city.id] }, { name: "Invented City" }, []]) {
      expect(await h.call("POST", PATH, { token: ADMIN, json })).toMatchObject({ status: 400, body: { error: "bad_request" } });
    }
    expect((await h.call("GET", PATH, { token: ADMIN })).status).toBe(405);
    expect((await h.inbox(city)).status).toBe(200);
  });

  it("needs the admin token: a city cannot end itself or another", async () => {
    const h = harness();
    const city = await h.enrollCity();
    for (const token of [null, "wrong", city.token]) {
      expect(await end(h, city.id, token)).toMatchObject({ status: 401, body: { error: "unauthorized" } });
    }
    expect((await setup({ adminToken: "" }).call("POST", PATH, { token: "", json: { city_id: city.id } })).status).toBe(401);
    expect(await revokedAt(city)).toEqual([null]);
  });

  it("deletes nothing: the city, its addresses and its notifications stay, and Microsoft gets the answers it got before", async () => {
    const h = harness();
    const city = await h.enrollCity();
    await h.post(city, "notifications", fixtures.chatMessage());
    await end(h, city.id);
    expect(await h.rows(city.id)).toBe(1);
    expect(await h.validate(city.hook, "notifications", "still there")).toMatchObject({ status: 200, text: "still there" });
    expect((await h.post(city, "notifications", fixtures.chatMessage())).status).toBe(202);
    expect(await h.rows(city.id)).toBe(2);
    const row = (await h.call("GET", "/v1/admin/cities", { token: ADMIN })).body.cities.find((c: any) => c.id === city.id);
    expect(row).toMatchObject({ name: "Invented City", credentials: 0, held: 2, client_states: 3 });
    h.clock.now = T0 + HOLD_SECONDS;
    await h.gateway().maintain();
    expect(await h.rows(city.id)).toBe(0);
  });

  it("a box of the same name enrolls anew, with another city and other addresses", async () => {
    const h = harness();
    const old = await h.enrollCity();
    await end(h, old.id);
    const fresh = await h.enrollCity();
    expect([fresh.id, fresh.hook]).not.toContain(old.id);
    expect(fresh.hook).not.toBe(old.hook);
    await h.post(fresh, "notifications", fixtures.chatMessage());
    expect((await h.inbox(fresh)).body.notifications).toHaveLength(1);
    expect((await h.inbox(old)).status).toBe(401);
  });

  it("closes the city's open sockets with 4401 at once, and no other city's", async () => {
    const h = harness();
    const [city, other] = [await h.enrollCity(), await h.enrollCity()];
    const mine = [await open(city), await open(city)];
    const theirs = await open(other);
    expect((await end(h, city.id)).body).toEqual({ ended: 1, sockets_closed: true });
    expect(await Promise.all(mine.map((s) => s.closed))).toEqual([4401, 4401]);
    await answers(theirs.socket);
  });

  it("says when the sockets could not be closed; the credential is ended all the same, and a second call closes them", async () => {
    const h = harness();
    const city = await h.enrollCity();
    const { closed } = await open(city);
    const works = h.deps.wake!;
    h.deps.wake = {
      ...works,
      notify: async () => {
        throw new Error(`boom ${city.hook}`);
      },
    };
    expect(await end(h, city.id)).toMatchObject({ status: 200, body: { ended: 1, sockets_closed: false } });
    expect((await h.inbox(city)).status).toBe(401);
    h.deps.wake = works;
    expect((await end(h, city.id)).body).toEqual({ ended: 0, sockets_closed: true });
    expect(await closed).toBe(4401);
  });

  it("with WAKE=off it closes them too", async () => {
    const h = harness("off");
    const city = await h.enrollCity();
    const { closed } = await open(city);
    expect((await end(h, city.id)).body).toEqual({ ended: 1, sockets_closed: true });
    expect(await closed).toBe(4503);
  });

  it("without the held connection there is nothing to close", async () => {
    const h = setup();
    const city = await h.enrollCity();
    expect((await end(h, city.id)).body).toEqual({ ended: 1, sockets_closed: true });
  });

  it("a write that fails is 500 and ends nothing", async () => {
    const h = setup({ db: flakyDb("UPDATE credentials") });
    const city = await h.enrollCity();
    expect(await end(h, city.id)).toMatchObject({ status: 500, body: { error: "internal" } });
    expect((await h.inbox(city)).status).toBe(200);
  });

  it("the log says that credentials ended, and names no city, hook or credential", async () => {
    const h = harness();
    const city = await h.enrollCity();
    h.logs.length = 0;
    await end(h, city.id);
    await end(h, `city_${"0".repeat(24)}`);
    expect(h.logs).toEqual([{ event: "credentials_ended", count: 1 }]);
  });

  it("the deployed handler has the route, and its console line names nobody", async () => {
    const lines: unknown[] = [];
    vi.spyOn(console, "log").mockImplementation((line) => void lines.push(line));
    const city = await harness().enrollCity();
    const { closed } = await open(city);
    const request = new Request(`https://teams.test${PATH}`, { method: "POST", headers: { authorization: "Bearer test-admin-token-entry" }, body: JSON.stringify({ city_id: city.id }) });
    expect(await (await SELF.fetch(request)).json()).toEqual({ ended: 1, sockets_closed: true });
    expect(await closed).toBe(4401);
    expect(lines).toEqual(['{"event":"credentials_ended","count":1}']);
  });
});
