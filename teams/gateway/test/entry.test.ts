import { createExecutionContext, env, SELF, waitOnExecutionContext } from "cloudflare:test";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import worker from "../src/index.js";
import { sha256Hex } from "../src/secrets.js";
import { FIXTURE_STATES, fixtures } from "./harness.js";

const ADMIN = "test-admin-token-entry";
let lines: string[] = [];

beforeEach(() => {
  lines = [];
  vi.spyOn(console, "log").mockImplementation((...args: unknown[]) => {
    lines.push(args.map(String).join(" "));
  });
});
afterEach(() => vi.restoreAllMocks());

async function call(method: string, path: string, init: { token?: string; json?: unknown; body?: string } = {}) {
  const headers = new Headers();
  if (init.token) headers.set("authorization", `Bearer ${init.token}`);
  const body = init.json !== undefined ? JSON.stringify(init.json) : init.body;
  return SELF.fetch(new Request(`https://teams.test${path}`, { method, headers, body }));
}

async function enrolled() {
  const minted = await (await call("POST", "/v1/admin/enroll-codes", { token: ADMIN, json: { city_name: "Entry City" } })).json<any>();
  const city = await (await call("POST", "/v1/enroll", { json: { code: minted.code, name: "entry-box" } })).json<any>();
  const addresses = await (await call("GET", "/v1/addresses", { token: city.credential })).json<any>();
  const states = await Promise.all(Object.values(FIXTURE_STATES).map((s) => sha256Hex(s)));
  expect((await call("PUT", "/v1/client-states", { token: city.credential, json: { sha256: states } })).status).toBe(200);
  return { token: city.credential as string, ...addresses } as { token: string; notification_url: string; lifecycle_url: string };
}

describe("the Worker entry", () => {
  it("serves validation, a stored notification, the inbox and the ack through the deployed handler", async () => {
    const city = await enrolled();
    // The addresses use PUBLIC_URL from wrangler.toml.
    expect(city.notification_url).toMatch(/^https:\/\/teams\.dynasty\.computer\/graph\/[A-Za-z0-9_-]{43}\/notifications$/);
    const path = new URL(city.notification_url).pathname;
    const v = await call("POST", `${path}?validationToken=entry%20token%2B1`);
    expect(v.status).toBe(200);
    expect(await v.text()).toBe("entry token+1");

    const ctx = createExecutionContext();
    const posted = await worker.fetch(
      new Request(`https://teams.test${path}`, { method: "POST", body: JSON.stringify(fixtures.chatMessage()) }),
      env,
      ctx,
    );
    expect(posted.status).toBe(202);
    await waitOnExecutionContext(ctx);

    const box = await (await call("GET", "/v1/inbox", { token: city.token })).json<any>();
    expect(box.notifications.map((n: any) => n.payload)).toEqual([fixtures.chatMessage()]);
    const acked = await call("POST", "/v1/inbox/ack", { token: city.token, json: { ids: [box.notifications[0].id] } });
    expect(await acked.json()).toEqual({ ok: true });
  });

  it("runs the daily maintenance on the cron and logs counts only", async () => {
    await worker.scheduled({ cron: "23 4 * * *", scheduledTime: Date.now(), noRetry() {} } as ScheduledController, env, createExecutionContext());
    const line = lines.find((l) => l.includes('"maintenance"'));
    expect(line).toBeDefined();
    const event = JSON.parse(line!);
    expect(event).toMatchObject({ event: "maintenance", notifications_expired: expect.any(Number), enroll_codes_deleted: expect.any(Number) });
  });

  it("the entry's own console lines carry no hook, token or credential", async () => {
    const city = await enrolled();
    const path = new URL(city.notification_url).pathname;
    await call("POST", `${path}?validationToken=entry-secret-token`);
    await call("POST", path, { body: JSON.stringify(fixtures.lifecycle()) });
    await call("POST", path, { body: "not json" });
    await call("GET", "/v1/inbox", { token: "tgc_entry-unknown" });
    await worker.scheduled({ cron: "23 4 * * *", scheduledTime: Date.now(), noRetry() {} } as ScheduledController, env, createExecutionContext());
    expect(lines.length).toBeGreaterThan(3);
    const hook = path.split("/")[2]!;
    for (const line of lines) {
      for (const s of [hook, city.token, ADMIN, "entry-secret-token", "<secretClientState>", "tenant_guid"]) expect(line).not.toContain(s);
    }
  });
});
