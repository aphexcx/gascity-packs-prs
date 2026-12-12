import { env, runInDurableObject, SELF } from "cloudflare:test";
import { afterEach, describe, expect, it } from "vitest";
import worker from "../src/index.js";
import { createWake } from "../src/wake-client.js";
import { fixtures, setup, type City } from "./harness.js";

const sockets: WebSocket[] = [];
const frames: unknown[] = [];
afterEach(() => {
  for (const socket of sockets.splice(0)) socket.close(1000);
  for (const frame of frames.splice(0)) expect(["wake", "pong"]).toContain(frame);
});

function request(token?: string, upgrade = true) {
  const headers = new Headers();
  if (token) headers.set("authorization", `Bearer ${token}`);
  if (upgrade) headers.set("upgrade", "websocket");
  return new Request("https://teams.test/v1/wake", { headers });
}

function receive(socket: WebSocket): Promise<MessageEvent> {
  return new Promise((resolve) => socket.addEventListener("message", resolve, { once: true }));
}

function harness(mode?: string) {
  const h = setup();
  h.deps.wake = createWake(env.CITY_WAKE, mode);
  return h;
}

async function open(city: City) {
  const response = await SELF.fetch(request(city.token));
  expect(response.status).toBe(101);
  const socket = response.webSocket!;
  socket.accept();
  sockets.push(socket);
  const received: unknown[] = [];
  socket.addEventListener("message", (event) => {
    frames.push(event.data);
    received.push(event.data);
  });
  return { socket, received };
}

async function barrier(socket: WebSocket) {
  // The auto-response follows all earlier frames; a pong is a deterministic silence barrier.
  const answer = receive(socket);
  socket.send("ping");
  expect((await answer).data).toBe("pong");
}

describe("the wake (whatsapp/gateway's CityWake, copied)", () => {
  it.each(["missing", "unknown", "revoked"])("refuses a %s bearer before the upgrade", async (kind) => {
    const h = setup();
    const city = await h.enrollCity();
    if (kind === "revoked") await h.revoke(city.id);
    const res = await SELF.fetch(request(kind === "missing" ? undefined : kind === "unknown" ? "tgc_invented-unknown" : city.token));
    expect(res.status).toBe(401);
    expect(await res.json()).toEqual({ error: "unauthorized" });
    expect(res.webSocket).toBeNull();
  });

  it("needs the upgrade from a live bearer, and keeps method routing", async () => {
    const city = await setup().enrollCity();
    const res = await SELF.fetch(request(city.token, false));
    expect(res.status).toBe(426);
    expect(await res.json()).toEqual({ error: "upgrade_required" });
    const post = new Request(request(city.token, false), { method: "POST" });
    expect((await worker.fetch(post, env, { waitUntil() {}, passThroughOnException() {} } as any)).status).toBe(405);
  });

  it("holds a hibernating socket that answers ping with no storage and no alarm", async () => {
    const city = await setup().enrollCity();
    const { socket } = await open(city);
    await barrier(socket);
    const namespace = env.CITY_WAKE;
    await runInDurableObject(namespace.get(namespace.idFromName(city.id)), async (_instance, state) => {
      expect(state.getWebSockets()).toHaveLength(1);
      expect(await state.storage.list()).toEqual(new Map());
      expect(await state.storage.getAlarm()).toBeNull();
    });
  });

  it.each(["notifications", "lifecycle"] as const)("wakes the city after a stored POST to its %s address, after the answer", async (kind) => {
    const h = harness();
    const city = await h.enrollCity();
    const { socket, received } = await open(city);
    const woken = receive(socket);
    const r = await h.post(city, kind, kind === "lifecycle" ? fixtures.lifecycle() : fixtures.chatMessage());
    expect(r.status).toBe(202);
    expect(h.deferred).toHaveLength(1);
    await Promise.all(h.deferred);
    expect((await woken).data).toBe("wake");
    await barrier(socket);
    expect(received).toEqual(["wake", "pong"]);
  });

  it("does not wake for a dropped POST, nor another city", async () => {
    const h = harness();
    const city = await h.enrollCity(["the-box-state"]);
    const other = await h.enrollCity();
    const mine = await open(city);
    const theirs = await open(other);
    await h.post(city, "notifications", fixtures.chatMessage()); // dropped by rule A
    await h.post(other, "notifications", fixtures.chatMessage());
    await Promise.all(h.deferred);
    await barrier(mine.socket);
    await barrier(theirs.socket);
    expect(mine.received).toEqual(["pong"]);
    expect(theirs.received).toEqual(["wake", "pong"]);
  });

  it("closes a revoked credential's socket with 4401 at the next wake", async () => {
    const h = harness();
    const city = await h.enrollCity();
    const { socket } = await open(city);
    const closed = new Promise<CloseEvent>((resolve) => socket.addEventListener("close", resolve, { once: true }));
    await h.revoke(city.id);
    await h.post(city, "notifications", fixtures.chatMessage());
    await Promise.all(h.deferred);
    expect((await closed).code).toBe(4401);
  });

  it("with WAKE=off the route is 404, and an inbox read closes the city's sockets with 4503", async () => {
    const city = await setup().enrollCity();
    const { socket } = await open(city);
    const closed = new Promise<CloseEvent>((resolve) => socket.addEventListener("close", resolve, { once: true }));
    const off = harness(" OFF ");
    expect((await off.call("GET", "/v1/wake", { token: city.token, headers: { upgrade: "websocket" } })).status).toBe(404);
    expect((await off.inbox(city)).status).toBe(200);
    expect((await closed).code).toBe(4503);
  });

  it("a wake that fails is counted, logged without detail, and never changes the stored row", async () => {
    const h = setup();
    const city = await h.enrollCity();
    h.deps.wake = {
      enabled: true,
      open: async () => new Response(null, { status: 500 }),
      notify: async () => {
        throw new Error(`boom ${city.hook}`);
      },
    };
    expect((await h.post(city, "notifications", fixtures.chatMessage())).status).toBe(202);
    await Promise.all(h.deferred);
    expect(h.logs).toContainEqual({ event: "wake_failed", count: 1 });
    expect(JSON.stringify(h.logs)).not.toContain(city.hook);
    expect(await h.rows(city.id)).toBe(1);
  });
});
