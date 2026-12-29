/**
 * How a customer's own number joins this gateway, and how it leaves (the clients' mode alone;
 * README.md, "The sign-up" and "The way out").
 *
 * The owner's browser brings a code from Meta's window. The gateway trades it for the customer's
 * key, seals the key under WRAP_KEY into its own store, asks Meta whether the number is that
 * customer's, subscribes our app, sets the account's and the number's address to itself and reads
 * all of it back. The sealed key is the only copy. No route gives it out, and it stands in no
 * answer, no log line and no error.
 *
 * Everything is one row (`signup`), and its `stage` says how far it has got. Each act looks at what
 * stands at Meta before it changes anything, so any of them may be run again after a fault. One runs
 * at a time (`alone`).
 */
import type { Deps } from "./gateway.js";
import { type GraphClient, GraphError, graphJson, sha256Hex } from "./meta.js";

/** How long an unused ticket is good. */
const TICKET_SECONDS = 3 * 86_400;
/** How long a "no" of Meta's about the number is asked again: a sign-up of this minute may not show yet. */
const DOUBT_SECONDS = 600;
/** Longer than any act at Meta: at most 12 calls after the trade, which has a turn of its own. */
const TURN_SECONDS = 120;
const CALL_TIMEOUT_MS = 8000;
/** The trade gets longer: a code whose answer we did not wait for is spent, and its key lost. */
const TRADE_TIMEOUT_MS = 20_000;
const MAX_ACCOUNTS = 5;
/** The one page that may call /v1/signup from a browser. */
const PAGE_ORIGIN = "https://dynasty.computer";

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const json = (data: unknown, status = 200) => Response.json(data, { status, headers: { "cache-control": "no-store" } });
const fail = (status: number, error: string, extra: Obj = {}) => json({ error, ...extra }, status);
const metaFailed = (e: GraphError) => fail(502, "meta_error", { meta_status: e.status, meta_code: e.code });

type Stage = "none" | "check" | "set" | "done" | "overrides_gone" | "unsubscribed" | "wiped";
/** The way out: each step, and the stage it leads to. */
const STEPS = { overrides: "overrides_gone", subscription: "unsubscribed", key: "wiped" } as const;
type Step = keyof typeof STEPS;
const WAY: Stage[] = ["none", "check", "set", "done", "overrides_gone", "unsubscribed", "wiped"];

interface Row {
  stage: Stage;
  ticket_sha256: string | null;
  ticket_expires_at: number | null;
  name: string | null;
  sealed: string | null;
  accounts: string | null;
  waba_id: string | null;
  phone_number_id: string | null;
  taken_at: number | null;
  joined_at: number | null;
  refused: "number" | null;
  not_taken: string;
  busy_until: number;
}

/** What the page is told (the shape it is built to). */
interface Told {
  state: "open" | "working" | "done" | "ended";
  /** The business the ticket was made for; beside every state but `ended`. */
  name?: string | null;
  error?: "code" | "number";
}

// ------------------------------------------------------------------ The seal

const LABEL = new TextEncoder().encode("whatsapp-gateway customer key v1");
const toBase64url = (bytes: Uint8Array) => btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
const fromBase64url = (s: string) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));
/** 32 bytes in base64url, as the set-up makes them. */
const isWrapKey = (s: string | undefined): s is string => /^[A-Za-z0-9_-]{43}$/.test(s ?? "");
const wrap = (key: string, use: "encrypt" | "decrypt") => crypto.subtle.importKey("raw", fromBase64url(key), "AES-GCM", false, [use]);

/** AES-256-GCM under the wrap key: twelve random bytes, then the sealed key. */
export async function sealKey(key: string, wrapKey: string): Promise<string> {
  const iv = crypto.getRandomValues(new Uint8Array(12));
  const sealed = await crypto.subtle.encrypt({ name: "AES-GCM", iv, additionalData: LABEL }, await wrap(wrapKey, "encrypt"), new TextEncoder().encode(key));
  return toBase64url(new Uint8Array([...iv, ...new Uint8Array(sealed)]));
}

/** The key again, or null: another wrap key, or not what was sealed. */
async function openKey(sealed: string, wrapKey: string | undefined): Promise<string | null> {
  if (!isWrapKey(wrapKey)) return null;
  try {
    const bytes = fromBase64url(sealed);
    const plain = await crypto.subtle.decrypt(
      { name: "AES-GCM", iv: bytes.slice(0, 12), additionalData: LABEL }, await wrap(wrapKey, "decrypt"), bytes.slice(12));
    return new TextDecoder().decode(plain);
  } catch {
    return null;
  }
}

// ------------------------------------------------------------------ What Meta says

type Refused = "key_refused" | "refused";
/**
 * Meta's codes for a trouble that passes, also when they come with a 400: a fault of its own, too many
 * calls, or an account, a number or a server in maintenance (131057, 2494100, 133004). (17, 32, 341,
 * 613 and 80008 are from memory; the others stand on Meta's page of error codes.)
 */
const PASSING = new Set([1, 2, 4, 17, 32, 341, 613, 80007, 80008, 130429, 131000, 131016, 131057, 133004, 2494100]);
/**
 * Whether an answer of Meta's is a refusal: of the key (401 or code 190), or of the act (any other 4xx
 * with a code). null is what says nothing about the matter, so that it is asked again: no answer, a
 * fault of theirs, too many calls, or an error without a code of Meta's.
 */
function refusal(e: GraphError): Refused | null {
  if (e.status === 401 || e.code === 190) return "key_refused";
  return e.status >= 400 && e.status < 500 && e.status !== 429 && e.code !== null && !PASSING.has(e.code) ? "refused" : null;
}

const isId = (v: unknown): v is string => typeof v === "string" && /^\d{1,32}$/.test(v);

/** A name the page can show as it stands: one line of 1 to 80 characters (an emoji is one), no space at either end. */
const isName = (v: unknown): v is string =>
  typeof v === "string" && v !== "" && [...v].length <= 80 && v === v.trim() && !/[\p{Cc}\p{Cs}\p{Zl}\p{Zp}]/u.test(v);

/** The body of POST /v1/signup, or null. The ids come from a browser: a hint, and never a path. */
function signUp(body: Obj): { code: string; number: string; accounts: string[] } | null {
  const { code, phone_number_id: number, account_ids: accounts } = body;
  if (typeof code !== "string" || code.length < 1 || code.length > 4096 || !isId(number)) return null;
  if (!Array.isArray(accounts) || accounts.length < 1 || accounts.length > MAX_ACCOUNTS || !accounts.every(isId)) return null;
  return { code, number, accounts };
}

type Points = "here" | "elsewhere" | "none";
interface Found {
  subscribed: boolean;
  account: Points;
  number: Points;
}
/** What Meta says of this line: our app is on the account, and each address points here. */
export type Look = Record<keyof Found, boolean>;

/** There is no finished sign-up: nothing goes out, and there is nothing to look at. */
export class NotSignedUp extends Error {
  override name = "NotSignedUp";
}

export function createSignup(deps: Deps) {
  const { db, config: cfg } = deps;
  const here = `${cfg.publicUrl}/meta/webhook`;

  const read = async (): Promise<Row> => (await db.prepare("SELECT * FROM signup").first<Row>())!;
  const changed = (r: D1Result) => r.meta.changes === 1;
  const client = (accessToken: string, phoneNumberId = "", timeoutMs = CALL_TIMEOUT_MS): GraphClient => ({
    base: cfg.graphBase ?? "https://graph.facebook.com", version: cfg.graphVersion, phoneNumberId, accessToken, fetch: deps.fetch, timeoutMs,
  });
  /** The client with the customer's key; null when the key cannot be opened. */
  async function withKey(r: Row): Promise<GraphClient | null> {
    const key = r.sealed && (await openKey(r.sealed, cfg.wrapKey));
    if (key) return client(key, r.phone_number_id ?? "");
    deps.log({ event: "signup_key_unreadable" });
    return null;
  }

  /** Runs one act at Meta, and none beside it; null when another has the turn. A Worker that died gives it up by the clock. */
  async function alone<T>(act: () => Promise<T>): Promise<{ value: T } | null> {
    const until = deps.now() + TURN_SECONDS;
    if (!changed(await db.prepare("UPDATE signup SET busy_until = ?1 WHERE one = 1 AND busy_until <= ?2").bind(until, deps.now()).run())) return null;
    try {
      return { value: await act() };
    } finally {
      await db.prepare("UPDATE signup SET busy_until = 0 WHERE one = 1 AND busy_until = ?1").bind(until).run();
    }
  }

  // ---------------------------------------------------------------- At Meta

  const points = (uri: unknown): Points => (!uri ? "none" : uri === here ? "here" : "elsewhere");

  /** Our app on the account. An answer that is no list says nothing, and is no "not there". */
  async function onAccount(g: GraphClient, waba: string): Promise<Omit<Found, "number">> {
    const { data } = await graphJson(g, "GET", `${waba}/subscribed_apps`);
    if (!Array.isArray(data)) throw new GraphError(200, null);
    const ours = data.find((a) => isObj(a) && isObj(a.whatsapp_business_api_data) && a.whatsapp_business_api_data.id === cfg.metaAppId);
    return { subscribed: Boolean(ours), account: points(ours?.override_callback_uri) };
  }

  async function onNumber(g: GraphClient): Promise<Points> {
    const about = await graphJson(g, "GET", `${g.phoneNumberId}?fields=webhook_configuration`);
    if (about.id !== g.phoneNumberId) throw new GraphError(200, null);
    return points(isObj(about.webhook_configuration) ? about.webhook_configuration.phone_number : null);
  }

  const lookAt = async (g: GraphClient, waba: string): Promise<Found> => ({ ...(await onAccount(g, waba)), number: await onNumber(g) });
  const stands = (l: Found) => l.subscribed && l.account === "here" && l.number === "here";

  /** Sets what is missing and reads it back: true when Meta says that all three stand. */
  async function put(g: GraphClient, waba: string): Promise<boolean> {
    const l = await lookAt(g, waba);
    if (stands(l)) return true;
    const address = { override_callback_uri: here, verify_token: cfg.metaVerifyToken };
    // One call subscribes and sets the account's address. Without the address it would take it away.
    if (!l.subscribed || l.account !== "here") await graphJson(g, "POST", `${waba}/subscribed_apps`, address);
    if (l.number !== "here") await graphJson(g, "POST", g.phoneNumberId, { webhook_configuration: address });
    return stands(await lookAt(g, waba));
  }

  /** The account, of those the browser named, that holds the number, if the number lives in the Business app; null when Meta says no. */
  async function holderOf(g: GraphClient, accounts: string[]): Promise<string | null> {
    for (const account of accounts) {
      try {
        const { data } = await graphJson(g, "GET", `${account}/phone_numbers?fields=id&limit=100`);
        if (!Array.isArray(data)) throw new GraphError(200, null);
        if (!data.some((n) => isObj(n) && n.id === g.phoneNumberId)) continue;
      } catch (e) {
        if (e instanceof GraphError && refusal(e) === "refused") continue; // not an account of this key's
        throw e;
      }
      const about = await graphJson(g, "GET", `${g.phoneNumberId}?fields=is_on_biz_app`);
      if (about.id !== g.phoneNumberId) throw new GraphError(200, null);
      return about.is_on_biz_app === true ? account : null;
    }
    return null;
  }

  // ---------------------------------------------------------------- The sign-up

  /** Whether this gateway could finish a sign-up. Asked before a ticket is made and before a code is spent. */
  const ready = () =>
    Boolean(cfg.metaAppId && cfg.metaAppSecret && cfg.metaVerifyToken) && isWrapKey(cfg.wrapKey) && /^https:\/\/[^/]+$/.test(cfg.publicUrl ?? "");

  /** A new ticket; an older one that was not used is void from here on. */
  async function mint({ name }: Obj): Promise<Response> {
    if (!isName(name)) return fail(400, "bad_request");
    if (!ready()) return fail(503, "not_configured");
    const ticket = toBase64url(crypto.getRandomValues(new Uint8Array(32)));
    const expires = deps.now() + TICKET_SECONDS;
    const made = await db
      .prepare("UPDATE signup SET ticket_sha256 = ?1, ticket_expires_at = ?2, name = ?3, refused = NULL WHERE one = 1 AND sealed IS NULL")
      .bind(await sha256Hex(ticket), expires, name)
      .run();
    if (!changed(made)) return fail(409, "signed_up");
    deps.log({ event: "signup_ticket_made" });
    return json({ ticket, expires_at: expires, name });
  }

  async function told(ticket: string | null): Promise<Told> {
    const r = await read();
    if (!ticket || (await sha256Hex(ticket)) !== r.ticket_sha256) return { state: "ended" };
    const { name } = r;
    if (r.sealed) return { state: r.stage === "done" ? "done" : "working", name };
    if ((r.ticket_expires_at ?? 0) <= deps.now()) return { state: "ended" };
    // Without a key only a trade has the turn: Meta is looking at a code right now.
    if (r.busy_until > deps.now()) return { state: "working", name };
    return { state: "open", name, ...(r.refused ? { error: r.refused } : {}) };
  }

  /**
   * Meta's code against the customer's key, and the key sealed into the store before anything else is
   * asked. The ticket is looked at again inside the turn, and once more by the write itself.
   */
  async function trade(ticket: string, { code, number, accounts }: NonNullable<ReturnType<typeof signUp>>): Promise<void> {
    const hash = await sha256Hex(ticket);
    const r = await read();
    if (r.sealed || r.ticket_sha256 !== hash) return;
    const query = new URLSearchParams({ client_id: cfg.metaAppId ?? "", client_secret: cfg.metaAppSecret, code });
    const { access_token: key } = await graphJson(client("", "", TRADE_TIMEOUT_MS), "GET", `oauth/access_token?${query}`);
    if (typeof key !== "string" || !key) throw new GraphError(200, null);
    const sealed = await sealKey(key, cfg.wrapKey ?? "");
    // The code is spent now, so a write that fails is tried again: this is the only copy.
    for (let left = 2; ; left -= 1) {
      try {
        const kept = await db
          .prepare(
            `UPDATE signup SET stage = 'check', sealed = ?1, accounts = ?2, phone_number_id = ?3, taken_at = ?4, refused = NULL, not_taken = '{}'
             WHERE one = 1 AND sealed IS NULL AND ticket_sha256 = ?5`,
          )
          .bind(sealed, JSON.stringify(accounts), number, deps.now(), hash)
          .run();
        deps.log({ event: changed(kept) ? "signup_key_taken" : "signup_key_dropped" });
        return;
      } catch (e) {
        if (left > 0) continue;
        deps.log({ event: "signup_key_lost" });
        throw e;
      }
    }
  }

  /** Goes on with a sign-up whose key is here, as far as Meta lets it. Nothing to do: nothing asked. */
  async function settle(): Promise<void> {
    if (!["check", "set"].includes((await read()).stage)) return;
    await alone(async () => {
      const r = await read();
      const g = ["check", "set"].includes(r.stage) ? await withKey(r) : null;
      if (!g) return;
      // Until Meta has said that the number is the customer's, nothing of ours stands there, and the
      // key may be given up. After that it stays: only with it can we set an address, or take it away.
      const giveUpAfterDoubt = async () => {
        if (deps.now() >= (r.taken_at ?? 0) + DOUBT_SECONDS) await giveUp();
      };
      try {
        let waba = r.waba_id;
        if (r.stage === "check") {
          try {
            waba = await holderOf(g, JSON.parse(r.accounts ?? "[]") as string[]);
          } catch (e) {
            if (e instanceof GraphError && refusal(e)) await giveUpAfterDoubt();
            throw e;
          }
          if (!waba) return await giveUpAfterDoubt();
          await db.prepare("UPDATE signup SET stage = 'set', waba_id = ?1, accounts = NULL WHERE one = 1 AND stage = 'check'").bind(waba).run();
        }
        if (!waba || !(await put(g, waba))) return deps.log({ event: "signup_waits", reason: "not_read_back" });
        await db.prepare("UPDATE signup SET stage = 'done', joined_at = ?1 WHERE one = 1 AND stage = 'set'").bind(deps.now()).run();
        deps.log({ event: "signup_done" });
      } catch (e) {
        if (!(e instanceof GraphError)) throw e;
        deps.log({ event: "signup_waits", meta_status: e.status, meta_code: e.code });
      }
    });
  }

  /** Meta's lasting no to the number or to the key: the key goes, and the ticket is good for another try. */
  async function giveUp(): Promise<void> {
    await db
      .prepare(
        `UPDATE signup SET stage = 'none', sealed = NULL, accounts = NULL, phone_number_id = NULL, taken_at = NULL, refused = 'number'
         WHERE one = 1 AND stage = 'check'`,
      )
      .run();
    deps.log({ event: "signup_number_refused" });
  }

  /** What the page asks: the state, after going on with a sign-up that is under way. */
  async function ask(ticket: string | null): Promise<Response> {
    const now = await told(ticket);
    if (now.state !== "working") return json(now);
    await settle();
    return json(await told(ticket));
  }

  async function take(ticket: string | null, body: () => Promise<Obj>): Promise<Response> {
    if (!ticket || (await told(ticket)).state !== "open") return ask(ticket);
    const given = signUp(await body());
    if (!given) return fail(400, "bad_request");
    if (!ready()) return fail(503, "not_configured");
    let refusedCode = false;
    try {
      await alone(() => trade(ticket, given));
    } catch (e) {
      if (!(e instanceof GraphError)) throw e;
      deps.log({ event: "signup_trade_failed", meta_status: e.status, meta_code: e.code });
      if (!refusal(e)) return metaFailed(e);
      refusedCode = true;
    }
    await settle();
    const after = await told(ticket);
    return json(refusedCode && after.state === "open" ? { ...after, error: "code" } : after);
  }

  /** Runs to its end also when the page has gone: a key Meta gave must not be lost with a closed window. */
  function kept(work: Promise<Response>): Promise<Response> {
    deps.waitUntil?.(work.catch(() => {}));
    return work;
  }

  // ---------------------------------------------------------------- The way out

  /** What a step that was not done answers: Meta's refusal, or a key that this gateway cannot open. */
  type NotTaken = { result: Refused; meta_status: number; meta_code: number | null } | { result: "key_unreadable" };
  type Outcome = { result: "gone" } | NotTaken;
  const notTaken = (r: Row) => JSON.parse(r.not_taken) as Partial<Record<Step, NotTaken>>;

  /** One change at Meta that Meta may refuse. Without an answer that says so it throws. */
  async function attempt(change: () => Promise<unknown>): Promise<Outcome> {
    try {
      await change();
      return { result: "gone" };
    } catch (e) {
      const result = e instanceof GraphError ? refusal(e) : null;
      if (!result) throw e;
      return { result, meta_status: (e as GraphError).status, meta_code: (e as GraphError).code };
    }
  }

  /** Each address away by itself: a refusal of the one does not keep the other. One that points elsewhere is not ours to take. */
  async function overridesOff(g: GraphClient, waba: string) {
    const number = await attempt(async () => {
      if ((await onNumber(g)) !== "here") return;
      await graphJson(g, "POST", g.phoneNumberId, { webhook_configuration: { override_callback_uri: "" } });
      if ((await onNumber(g)) === "here") throw new GraphError(200, null);
    });
    const account = await attempt(async () => {
      if ((await onAccount(g, waba)).account !== "here") return;
      await graphJson(g, "POST", `${waba}/subscribed_apps`); // without a body: the address goes, the subscription stays
      if ((await onAccount(g, waba)).account === "here") throw new GraphError(200, null);
    });
    return number.result === "gone" ? account : number;
  }

  const unsubscribe = (g: GraphClient, waba: string) =>
    attempt(async () => {
      if (!(await onAccount(g, waba)).subscribed) return;
      await graphJson(g, "DELETE", `${waba}/subscribed_apps`);
      if ((await onAccount(g, waba)).subscribed) throw new GraphError(200, null);
    });

  /**
   * One step of the way out. It asks for a held door, and for the steps before it. What Meta did not
   * take is kept, so that the step said again asks Meta again and is never called gone before it is.
   */
  async function leave(body: Obj): Promise<Response> {
    const step = body.step as Step;
    if (typeof step !== "string" || !Object.hasOwn(STEPS, step)) return fail(400, "bad_request");
    // Without our app's id Meta's list shows no app of ours, and the key would go while we are still on the account.
    if (!cfg.metaAppId) return fail(503, "not_configured");
    if ((await db.prepare("SELECT state FROM door").first<string>("state")) !== "held") return fail(409, "not_held");
    // Who leaves is not signed up by an old link on the way.
    await db.prepare("UPDATE signup SET ticket_sha256 = NULL, ticket_expires_at = NULL, name = NULL WHERE one = 1").run();
    const to = WAY.indexOf(STEPS[step]);
    try {
      const done = await alone(async () => {
        const r = await read();
        const at = WAY.indexOf(r.stage);
        if (r.stage === "none") return json({ step, result: "none" });
        const open = notTaken(r);
        if (at >= to && !(open[step] && r.sealed)) return json({ step, ...(open[step] ?? { result: "gone" }) });
        if (step !== "overrides" && at < to - 1) return fail(409, "out_of_order");
        if (step === "key") {
          await db
            .prepare(
              `UPDATE signup SET stage = 'wiped', sealed = NULL, accounts = NULL, waba_id = NULL, phone_number_id = NULL, taken_at = NULL,
                 joined_at = NULL, refused = NULL WHERE one = 1`,
            )
            .run();
          deps.log({ event: "line_left", step, result: "gone" });
          return json({ step, result: "gone" });
        }
        // Without an account nothing was ever set at Meta.
        const g = r.waba_id ? await withKey(r) : null;
        const act = step === "overrides" ? overridesOff : unsubscribe;
        const out: Outcome = g && r.waba_id ? await act(g, r.waba_id) : { result: r.waba_id ? "key_unreadable" : "gone" };
        const { [step]: _before, ...others } = open;
        const left = out.result === "gone" ? others : { ...others, [step]: out };
        await db
          .prepare("UPDATE signup SET stage = ?1, not_taken = ?2 WHERE one = 1 AND stage = ?3")
          .bind(at < to ? STEPS[step] : r.stage, JSON.stringify(left), r.stage)
          .run();
        deps.log({ event: "line_left", step, result: out.result });
        return json({ step, ...out });
      });
      return done?.value ?? fail(409, "busy");
    } catch (e) {
      if (!(e instanceof GraphError)) throw e;
      deps.log({ event: "line_leave_failed", step, meta_status: e.status, meta_code: e.code });
      return metaFailed(e);
    }
  }

  // ---------------------------------------------------------------- For the rest of the gateway

  /** The client and the account of a line whose sign-up is done, until the first step of the way out. */
  async function joined(): Promise<{ g: GraphClient; waba: string }> {
    const r = await read();
    const g = r.stage === "done" ? await withKey(r) : null;
    if (!g || !r.waba_id) throw new NotSignedUp();
    return { g, waba: r.waba_id };
  }

  return {
    mint,
    leave,
    ask: (ticket: string | null) => kept(ask(ticket)),
    take: (ticket: string | null, body: () => Promise<Obj>) => kept(take(ticket, body)),
    /** What every answer of /v1/signup carries, a refusal too: the one page's browser may read it. */
    forThePage(res: Response): Response {
      res.headers.set("access-control-allow-origin", PAGE_ORIGIN);
      return res;
    },
    preflight: () =>
      new Response(null, {
        status: 204,
        headers: { "access-control-allow-methods": "GET, POST", "access-control-allow-headers": "authorization, content-type", "cache-control": "no-store" },
      }),

    settle,
    /** The client every send goes out with. Throws NotSignedUp. */
    graph: async (): Promise<GraphClient> => ({ ...(await joined()).g, timeoutMs: undefined }),
    /** The number whose notices are taken: from the moment Meta said it is the customer's. */
    async numberId(): Promise<string | null> {
      const r = await read();
      return r.waba_id ? r.phone_number_id : null;
    },
    /**
     * For the admin's list. The last two are what Meta read back when the sign-up ended, until the way
     * out has taken them away: no new look.
     */
    async facts() {
      const r = await read();
      const open = notTaken(r);
      return {
        key: r.sealed ? "held" : r.stage === "wiped" ? "wiped" : "none",
        waba_id: r.waba_id,
        joined_at: r.joined_at,
        overrides: r.stage === "done" || open.overrides ? "set" : "none",
        subscribed: r.stage === "done" || r.stage === "overrides_gone" || Boolean(open.subscription),
      };
    },
    /** Whether Meta sends this line's notices here now. Throws GraphError, and NotSignedUp. */
    async look(): Promise<Look> {
      const { g, waba } = await joined();
      const { subscribed, account, number } = await lookAt(g, waba);
      return { subscribed, account: account === "here", number: number === "here" };
    },
    /** Puts back what is missing: true when all of it stands, false while another act runs. Throws GraphError, and NotSignedUp. */
    async mend(): Promise<boolean> {
      const done = await alone(async () => {
        const { g, waba } = await joined();
        return put(g, waba);
      });
      return done?.value ?? false;
    },
  };
}
