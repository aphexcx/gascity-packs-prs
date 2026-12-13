/**
 * The test harness: a gateway on the real D1 (miniflare's SQLite in workerd) with a test clock, a
 * log sink and a recorder for the work the Worker defers past its answer (the wake). A test plays
 * Graph by posting Microsoft's own example payloads (fixtures/) to a city's address. Each test
 * makes its own cities, so tests never share a row they assert on.
 */
import { env } from "cloudflare:test";
import { createGateway, type Deps, type Limits, type LogEvent } from "../src/gateway.js";
import { sha256Hex } from "../src/secrets.js";
import chatMessageFixture from "./fixtures/chat-message-created.json";
import lifecycleFixture from "./fixtures/lifecycle.json";
import messageBasicFixture from "./fixtures/message-basic.json";

export const ADMIN = "test-admin-token-harness";
export const PUBLIC_URL = "https://teams.test";
export const T0 = 1_800_000_000;
export const HOUR = 3600;
export const DAY = 86_400;

/**
 * Microsoft's examples, as the page printed them, except that the page's sample GUIDs are invented ids
 * here: no GUID may sit in the pack (tests/test_teams_docs.py). Each call returns a fresh copy.
 */
export const fixtures = {
  chatMessage: () => structuredClone(chatMessageFixture) as any,
  lifecycle: () => structuredClone(lifecycleFixture) as any,
  messageBasic: () => structuredClone(messageBasicFixture) as any,
};
/** The clientState each fixture carries (the page's placeholder text). */
export const FIXTURE_STATES = {
  chatMessage: "<<--SpecifiedClientState-->>",
  lifecycle: "<secretClientState>",
  messageBasic: "secretClientValue",
};

let counter = 0;
export function uniq(): string {
  counter += 1;
  return `${counter}${crypto.randomUUID().replaceAll("-", "").slice(0, 10)}`;
}

export type Kind = "notifications" | "lifecycle";

export interface City {
  id: string;
  token: string;
  hook: string;
  notificationUrl: string;
  lifecycleUrl: string;
}

export interface Answer {
  status: number;
  headers: Headers;
  text: string;
  body: any;
}

async function answer(res: Response): Promise<Answer> {
  const text = await res.text();
  let body: unknown = null;
  try {
    body = JSON.parse(text);
  } catch {
    body = null;
  }
  return { status: res.status, headers: res.headers, text, body };
}

export interface SetupOptions {
  db?: D1Database;
  limits?: Partial<Limits>;
  publicUrl?: string;
  adminToken?: string;
}

export function setup(opts: SetupOptions = {}) {
  const clock = { now: T0 };
  const logs: LogEvent[] = [];
  const deferred: Promise<unknown>[] = [];
  const db = opts.db ?? env.DB;
  const deps: Deps = {
    db,
    config: {
      adminToken: opts.adminToken ?? ADMIN,
      publicUrl: opts.publicUrl ?? PUBLIC_URL,
      limits: opts.limits,
    },
    now: () => clock.now,
    log: (e) => logs.push(e),
    defer: (p) => {
      deferred.push(p);
    },
  };
  const gateway = () => createGateway(deps);

  async function call(
    method: string,
    path: string,
    init: { token?: string | null; json?: unknown; body?: BodyInit | null; headers?: Record<string, string> } = {},
  ): Promise<Answer> {
    const headers = new Headers(init.headers ?? {});
    if (init.token) headers.set("authorization", `Bearer ${init.token}`);
    let body: BodyInit | null | undefined = init.body;
    if (init.json !== undefined) {
      headers.set("content-type", "application/json");
      body = JSON.stringify(init.json);
    }
    const url = path.startsWith("https://") ? path : `${PUBLIC_URL}${path}`;
    return answer(await gateway().handle(new Request(url, { method, headers, body })));
  }

  async function mintCode(cityName = "Invented City"): Promise<string> {
    const r = await call("POST", "/v1/admin/enroll-codes", { token: ADMIN, json: { city_name: cityName } });
    if (r.status !== 200) throw new Error(`mint ${r.status} ${r.text}`);
    return r.body.code as string;
  }

  async function enroll(code: string, name = "invented-box"): Promise<Answer> {
    return call("POST", "/v1/enroll", { json: { code, name } });
  }

  /**
   * A fresh enrolled city with its addresses read back. Unless told otherwise, it registers the
   * clientState of every fixture, the way a box registers its own before it subscribes.
   */
  async function enrollCity(states: string[] = Object.values(FIXTURE_STATES)): Promise<City> {
    const r = await enroll(await mintCode());
    if (r.status !== 200) throw new Error(`enroll ${r.status} ${r.text}`);
    const token = r.body.credential as string;
    const a = await call("GET", "/v1/addresses", { token });
    if (a.status !== 200) throw new Error(`addresses ${a.status} ${a.text}`);
    const hook = new URL(a.body.notification_url).pathname.split("/")[2]!;
    if (states.length) await registerStates({ token } as City, states);
    return { id: r.body.city_id, token, hook, notificationUrl: a.body.notification_url, lifecycleUrl: a.body.lifecycle_url };
  }

  async function registerStates(city: Pick<City, "token">, states: string[]): Promise<Answer> {
    const sha256 = await Promise.all(states.map((s) => sha256Hex(s)));
    return call("PUT", "/v1/client-states", { token: city.token, json: { sha256 } });
  }

  /** Graph's POST of a payload to one of a city's addresses. */
  async function post(city: Pick<City, "hook">, kind: Kind, payload: unknown, init: { raw?: BodyInit; headers?: Record<string, string> } = {}): Promise<Answer> {
    const headers = { "content-type": "application/json; charset=utf-8", ...(init.headers ?? {}) };
    const body = init.raw ?? JSON.stringify(payload);
    return call("POST", `/graph/${city.hook}/${kind}`, { body, headers });
  }

  /** Graph's validation request to one of a city's addresses: the token URL-encoded in the query. */
  async function validate(hook: string, kind: Kind, token: string): Promise<Answer> {
    return call("POST", `/graph/${hook}/${kind}?validationToken=${encodeURIComponent(token)}`, {
      headers: { "content-type": "text/plain; charset=utf-8" },
    });
  }

  async function inbox(city: Pick<City, "token">, query = ""): Promise<Answer> {
    return call("GET", `/v1/inbox${query}`, { token: city.token });
  }

  async function ack(city: Pick<City, "token">, ids: unknown): Promise<Answer> {
    return call("POST", "/v1/inbox/ack", { token: city.token, json: { ids } });
  }

  async function status(city: Pick<City, "token">): Promise<Answer> {
    return call("GET", "/v1/status", { token: city.token });
  }

  async function rows(cityId: string): Promise<number> {
    return (await db.prepare("SELECT COUNT(*) AS n FROM notifications WHERE city_id = ?").bind(cityId).first<number>("n")) ?? 0;
  }

  async function revoke(cityId: string): Promise<void> {
    await db.prepare("UPDATE credentials SET revoked_at = ? WHERE city_id = ?").bind(clock.now, cityId).run();
  }

  return {
    clock,
    logs,
    deferred,
    deps,
    db,
    gateway,
    call,
    mintCode,
    enroll,
    enrollCity,
    registerStates,
    post,
    validate,
    inbox,
    ack,
    status,
    rows,
    revoke,
  };
}

export type Harness = ReturnType<typeof setup>;

/** A D1 that fails every statement whose SQL contains `needle`, and passes the rest through. */
export function flakyDb(needle: string, db: D1Database = env.DB): D1Database {
  const wrap = (stmt: D1PreparedStatement, sql: string): D1PreparedStatement => {
    const fails = sql.includes(needle);
    return new Proxy(stmt, {
      get(target, prop, receiver) {
        if (prop === "bind") return (...args: unknown[]) => wrap(target.bind(...args), sql);
        if (fails && (prop === "run" || prop === "all" || prop === "first" || prop === "raw")) {
          return async () => {
            throw new Error("D1_ERROR: injected failure");
          };
        }
        if (prop === "__sql") return sql;
        if (prop === "__target") return target;
        const v = Reflect.get(target, prop, receiver);
        return typeof v === "function" ? v.bind(target) : v;
      },
    });
  };
  return new Proxy(db, {
    get(target, prop, receiver) {
      if (prop === "prepare") return (sql: string) => wrap(target.prepare(sql), sql);
      if (prop === "batch") {
        return async (stmts: D1PreparedStatement[]) => {
          if (stmts.some((s) => String((s as any).__sql ?? "").includes(needle))) throw new Error("D1_ERROR: injected failure");
          return target.batch(stmts.map((s) => (s as any).__target ?? s));
        };
      }
      const v = Reflect.get(target, prop, receiver);
      return typeof v === "function" ? v.bind(target) : v;
    },
  });
}
