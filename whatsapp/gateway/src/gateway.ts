/**
 * The gateway: the one place that holds the Dynasty number's Meta keys. It receives Meta's webhook,
 * verifies the signature, routes each owner's message to the city its phone is bound to, holds each
 * delivery until that city acknowledges it by id, and sends each city's replies with the 24-hour
 * window enforced. The contract (v1) is README.md's "The contract"; the bead spec is the record.
 *
 * Durability: the Worker keeps nothing between requests. Meta is answered 200 only after every D1
 * write for the payload has committed in one batch (a failure answers 500 and Meta redelivers), and
 * the UNIQUE (wamid, status) index makes any redelivery one row, of the city that first received
 * it. Routing is decided INSIDE that transaction (INSERT ... SELECT ... FROM phones), never from a
 * read taken before it, so a bind that lands between the read and the write cannot misroute a
 * message.
 *
 * Owners: Meta names a WhatsApp user by a wa_id (a phone number) and a user_id (a business-scoped
 * user id); since early April 2026 every message carries the user_id. An owner row is keyed by its
 * conversation_id, set once at the bind and never changed. A message routes by its user_id alone,
 * never by its number, and every send goes to a user_id: the design of record,
 * whatsapp/docs/design-bsuid-pairing-and-spans.md (README.md, "Business-scoped user ids").
 *
 * A customer's own number: with LINE_MODE = "clients" the same gateway, with a store of its own,
 * takes people nobody invited and holds back every answer the door's rules forbid (src/clients.ts;
 * README.md, "The clients' mode"). Without it `clients` below is null and nothing of that runs.
 *
 * Logs: fixed event names and counts only. Never a body, a phone number, a user id, a username, a
 * profile name, a code, a token or a secret, and never an error's message (a parse error can quote
 * its input).
 */
import { env } from "cloudflare:workers";
import {
  BSUID,
  GraphError,
  graphMarkRead,
  graphMedia,
  graphSend,
  type GraphClient,
  type InboundMessage,
  type InboundStatus,
  MAX_TEXT_CHARS,
  parseWebhook,
  sameSecret,
  type SendRequest,
  sendBody,
  sha256Hex,
  verifySignature,
} from "./meta.js";
import { clientsMode, doorChange, isLine, isWithheld, type Refusal } from "./clients.js";
import { forgetPeople, NOT_OF_THE_KEPT } from "./forget.js";
import { createSignup, NotSignedUp } from "./signup.js";
import { stopChange } from "./stops.js";
import { day, healthCheck, type SignedUp } from "./health.js";
import { movesWindow, windowClosesAt, windowOpen } from "./window.js";
import { isMediaKind, upload, validFilename } from "./uploads.js";

const DAY = 86_400;
const DEFAULT_LATE_SECONDS = 300;
const FUTURE_SKEW_SECONDS = 5;

// Both reads use the same range on deliveries_received. An ack changes neither clock.
const lagWindow = `FROM deliveries
  WHERE received_at > ?1 - 3600 AND received_at <= ?1 AND kind IN ('message', 'joined')`;
const lagFields = `COUNT(*) FILTER (WHERE received_at - sent_at > ?2) AS late_count,
  COALESCE(MAX(received_at - sent_at) FILTER (WHERE received_at - sent_at > ?2), 0) AS worst_lag_seconds,
  COALESCE(MAX(received_at) FILTER (WHERE received_at - sent_at > ?2), 0) AS last_late_at,
  COUNT(*) FILTER (WHERE sent_at IS NULL OR sent_at > received_at + ?3) AS missing_or_future_count`;

function lagParams(now: number) {
  const seconds = Number((env as { LATE_SECONDS?: string }).LATE_SECONDS);
  const threshold = Number.isSafeInteger(seconds) && seconds > 0 ? seconds : DEFAULT_LATE_SECONDS;
  return [now, threshold, FUTURE_SKEW_SECONDS];
}

/** Meta's bodies are stored whole; D1 holds a value up to 2 MB. */
export const MAX_BODY_BYTES = 1_900_000;
/** Held deliveries per city before Meta is told to retry later (503). */
export const MAX_PENDING = 5000;
/** How long a delivery's body is held without an ack. */
export const HOLD_SECONDS = 7 * DAY;
/** How long a body-less row stays to dedup a late Meta redelivery (Meta retries up to 7 days). */
export const TOMBSTONE_SECONDS = 8 * DAY;
/**
 * How long a notice's link, an unbind's record and a mark naming no binding are kept, from their
 * stamp: no message they may decide (one Meta stamped at or before it) passes the stale filter
 * later than this.
 */
export const EVIDENCE_SECONDS = TOMBSTONE_SECONDS;
/** How long a counted wrong code's wamid is kept: as long as Meta may redeliver it. */
const CODE_WAMIDS_KEEP_SECONDS = TOMBSTONE_SECONDS;
/** Meta keeps a webhook media id for 7 days. */
export const MEDIA_SECONDS = 7 * DAY;
export const INVITE_SECONDS = DAY;
export const ENROLL_SECONDS = 3 * DAY;
/** An unknown sender hears the canned line at most once per this; one Meta refused was not heard (own_lines). */
export const CANNED_EVERY_SECONDS = 7 * DAY;
/** A stranger whose canned line Meta refused has heard nothing: it is tried again, at most once per this. */
const REFUSED_AGAIN_SECONDS = 3600;
/**
 * Invite-code texts a stranger may send per day, the 24 hours from the first. A fifth that does
 * not bind locks the user id for the rest of the day: no code binds, a right one included.
 */
export const MAX_CODE_ATTEMPTS = 5;
/** A locked user id's codes are told so at most once per this; its other texts hear nothing. */
export const LOCKED_LINE_EVERY_SECONDS = 3600;
/**
 * A send claim with no wamid this old reads as outcome unknown, never in flight: the Worker that
 * held it died somewhere between the claim and the record, maybe after Meta took the message.
 */
export const SEND_CLAIM_STALE_SECONDS = 60;
const SENDS_KEEP_SECONDS = 30 * DAY;
const SPENT_CODES_KEEP_SECONDS = 7 * DAY;
const ENROLL_CODES_KEEP_SECONDS = 30 * DAY;
/** A status no send claimed within this is the gateway's own (its lines to a user id) or lost. */
const ORPHAN_SECONDS = DAY;
/** The gateway's own texts (the welcome, the canned line, a code's answer) must not hold Meta's answer long. */
const TELL_TIMEOUT_MS = 8000;
/** The answer to a counted code text that did not join its sender while another try is left. */
const WRONG_CODE_LINE =
  "That code didn't work. Press Get my code on your page once more and send the six digits it shows. A new code replaces the old one, and each lasts a day.";
/** The answer when none is left: to the fifth, and to a code sent while the user id is locked. */
const TOO_MANY_CODES_LINE =
  "That was too many tries from this phone. Codes work again 24 hours after your first try. Until then, please ask the person who set this up for you.";
/**
 * Statements per D1 batch. A payload that needs more is written in several batches, in order,
 * and a batch boundary never falls inside one message's statements (its bind, its code, its
 * joined row and its delivery commit together). A failure after an early batch committed answers
 * 500; Meta's redelivery finds those messages' rows already there, each one row.
 */
const MAX_BATCH_STATEMENTS = 400;
const MAX_JSON_BYTES = 256 * 1024;
const MAX_ACK_IDS = 500;
const META_OUTSIDE_WINDOW = 131047;

export type LogEvent = Record<string, string | number | boolean | null>;

export interface GatewayConfig {
  metaAccessToken: string;
  metaAppSecret: string;
  metaVerifyToken: string;
  metaPhoneNumberId: string;
  adminToken: string;
  graphVersion: string;
  displayName: string;
  /** "clients": a customer's own number (src/clients.ts). Not set, or empty: the Dynasty number's mode. */
  lineMode?: string;
  /** A customer's own number alone (src/signup.ts): our app's id, the key that seals the customer's, this gateway's address. */
  metaAppId?: string;
  wrapKey?: string;
  publicUrl?: string;
  /** The commit a clients' gateway runs, as its deployer names it: how one version is told from the next. */
  lineCommit?: string;
  graphBase?: string;
}

export interface Deps {
  db: D1Database;
  config: GatewayConfig;
  /** Epoch seconds. */
  now(): number;
  fetch: typeof fetch;
  log(event: LogEvent): void;
  wake?: import("./wake-client.js").Wake;
  /** The Worker's own: work that goes on when the caller has gone. */
  waitUntil?(work: Promise<unknown>): void;
  /** For the tests of the check: a stand-in for the sign-up of a clients' line. */
  line?: SignedUp;
}

class HttpError extends Error {
  readonly status: number;
  readonly code: string;
  readonly extra: Record<string, unknown>;
  constructor(status: number, code: string, extra: Record<string, unknown> = {}) {
    super(code);
    this.status = status;
    this.code = code;
    this.extra = extra;
  }
}

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const json = (data: unknown, status = 200) =>
  Response.json(data, { status, headers: { "cache-control": "no-store" } });
const fail = (status: number, error: string, extra: Record<string, unknown> = {}) => json({ error, ...extra }, status);
const errorName = (e: unknown) => (e instanceof Error ? e.name : typeof e);
const changes = (r: D1Result | undefined) => r?.meta.changes ?? 0;
const decoder = new TextDecoder();

const CROCKFORD = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
const ENROLL_CODE = /^[0-9A-HJKMNP-TV-Z]{16}$/;
/**
 * A text that is an invite code and nothing else: six digits, with at most one space, no-break
 * space or dash between the third and the fourth (the page shows a code in two halves, and people
 * copy it as it stands), and around them white space and the invisible direction marks a copy can
 * bring along (U+061C, U+200E, U+200F, U+202A to U+202E, U+2066 to U+2069). The dashes are the
 * hyphen-minus and U+2010 to U+2014; the no-break spaces are U+00A0 and U+202F.
 */
const INVITE_TEXT =
  /^[\s\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]*(\d{3})[ \u00a0\u202f\u2010-\u2014-]?(\d{3})[\s\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]*$/;

function randomBytes(n: number): Uint8Array {
  return crypto.getRandomValues(new Uint8Array(n));
}

function base64url(bytes: Uint8Array): string {
  return btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

/** 16 Crockford base32 characters (80 bits), stored bare, shown as XXXX-XXXX-XXXX-XXXX. */
function newEnrollCode(): string {
  return [...randomBytes(16)].map((b) => CROCKFORD[b & 31]).join("");
}

function showEnrollCode(code: string): string {
  return code.match(/.{4}/g)?.join("-") ?? code;
}

/** A uniform 6-digit code (rejection sampling, no modulo bias). */
function newInviteCode(): string {
  const limit = Math.floor(0x1_0000_0000 / 1_000_000) * 1_000_000;
  for (;;) {
    const n = crypto.getRandomValues(new Uint32Array(1))[0] ?? limit;
    if (n < limit) return String(n % 1_000_000).padStart(6, "0");
  }
}

function inviteCodeIn(m: InboundMessage): string | null {
  if (m.type !== "text" || m.text === null) return null;
  const halves = INVITE_TEXT.exec(m.text);
  return halves ? `${halves[1]}${halves[2]}` : null;
}

function cleanName(v: unknown): string | null {
  if (typeof v !== "string") return null;
  const s = v.trim();
  // biome-ignore lint/suspicious/noControlCharactersInRegex: a name carries no control characters
  return s.length >= 1 && s.length <= 100 && !/[\u0000-\u001f\u007f]/.test(s) ? s : null;
}

function boundedString(v: unknown, min: number, max: number): string | null {
  return typeof v === "string" && v.length >= min && v.length <= max ? v : null;
}

function bearer(request: Request): string | null {
  return /^Bearer +(\S+)\s*$/i.exec(request.headers.get("authorization") ?? "")?.[1] ?? null;
}

function intParam(url: URL, name: string, fallback: number, min: number, max: number): number {
  const raw = url.searchParams.get(name);
  if (raw === null) return fallback;
  if (!/^\d{1,16}$/.test(raw)) throw new HttpError(400, "bad_request");
  const n = Number(raw);
  if (!Number.isSafeInteger(n) || n < min || n > max) throw new HttpError(400, "bad_request");
  return n;
}

/**
 * The request body, read as a stream and abandoned the moment it passes max bytes (null), so an
 * unauthenticated sender cannot make the isolate buffer more than the cap, declared length or not.
 */
async function readCapped(request: Request, max: number): Promise<Uint8Array | null> {
  if (Number(request.headers.get("content-length") ?? "0") > max) return null;
  if (!request.body) return new Uint8Array(0);
  const reader = request.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    total += value.byteLength;
    if (total > max) {
      await reader.cancel();
      return null;
    }
    chunks.push(value);
  }
  const out = new Uint8Array(total);
  let offset = 0;
  for (const c of chunks) {
    out.set(c, offset);
    offset += c.byteLength;
  }
  return out;
}

async function readJson(request: Request): Promise<Obj> {
  const buf = await readCapped(request, MAX_JSON_BYTES);
  if (!buf) throw new HttpError(413, "too_large");
  let v: unknown;
  try {
    v = JSON.parse(decoder.decode(buf));
  } catch {
    throw new HttpError(400, "bad_request");
  }
  if (!isObj(v)) throw new HttpError(400, "bad_request");
  return v;
}

/** A send's `to`: a user_id exactly as given, or a phone number's digits (a leading + dropped). */
function parseTo(v: unknown): string {
  if (typeof v !== "string") throw new HttpError(400, "bad_request");
  if (BSUID.test(v)) return v;
  const s = v.replace(/^\+/, "");
  if (!/^\d{6,20}$/.test(s)) throw new HttpError(400, "bad_request");
  return s;
}

/**
 * The ids a message names its sender by. A number-change notice is routed by its previous user_id
 * alone: never by a contacts entry the parse matched by its old number, which can be the number's
 * next holder (the codex self-review r2, finding 1).
 */
function senderOf(m: InboundMessage): { wa: string | null; user: string | null } {
  return { wa: m.from, user: m.change ? m.change.previousUserId : m.fromUserId };
}

/*
 * Who a message is from: the design of record (whatsapp/docs/design-bsuid-pairing-and-spans.md,
 * section 2). Every decision below reads its sender's user_id and Meta's stamp of the message,
 * never a phone number. A message naming no user_id (and a notice naming no previous_user_id)
 * reaches no city and binds nothing: a number can change hands without the gateway seeing it, and
 * the pairing that would say so may still be in flight.
 *
 * A binding (a phones row) answers to its current user_id and to each user_id a chain of notice
 * links ends at it from (links: old id -> new id, at the notice's stamp). It answers to an id from
 * its invite text (bound_stamp) or that id's last unbind, whichever is later, until the notice
 * that replaces the id. One id, one binding: a chain stops at the first id a binding answers to
 * now, a link to an id another binding answers to is never recorded, and a code binds only an id
 * no binding answers to.
 *
 * walkFrom(id) is that chain: each id from the given one along the links, with `until`, the stamp
 * of the notice that replaced the given id (NULL while it is current), stopping at the first id
 * that is some binding's current user_id. Every fragment below joins it to phones. It has no
 * depth limit: an id has at most one link out (links' key), so the chain is a path, and UNION's
 * set semantics end it should Meta ever link back into it. A depth limit would read a long chain
 * as unowned and let a code bind its first id a second time (the codex self-review r1, finding 3).
 */
const walkFrom = (id: string) =>
  `WITH RECURSIVE walk(id, until) AS (
     SELECT ${id}, NULL
     UNION
     SELECT l.new_id, COALESCE(walk.until, l.stamp) FROM walk JOIN links l ON l.old_id = walk.id
     WHERE NOT EXISTS (SELECT 1 FROM phones h WHERE h.user_id = walk.id))`;
/** The binding the user id answers to now, at any stamp: the one it is, or its chain ends at. */
const holder = (id: string) => `(${walkFrom(id)} SELECT p.conversation_id FROM walk JOIN phones p ON p.user_id = walk.id LIMIT 1)`;
/**
 * The unbind floor of a user id: the gateway's clock at the last unbind of any id linked to it,
 * in either direction (its link component), or NULL. One fragment, read by every decision that
 * asks whether the owner behind an id was unbound: the route, the stranger test and the re-key.
 * An unbind records the ids its binding answered to; a notice that lands after it, linking an
 * earlier or a later id to one of them, joins that id to the record's component, so what the
 * owner wrote under any of its ids before the unbind reaches no city and binds nothing (point 2;
 * the codex self-review r1 finding 1 and r2 findings 2 and 3). Two people share a component only
 * if Meta reissues a retired user id; the floor then fails closed for both.
 */
const floorOf = (id: string) =>
  `(WITH RECURSIVE comp(id) AS (
      SELECT ${id}
      UNION
      SELECT CASE WHEN l.old_id = comp.id THEN l.new_id ELSE l.old_id END FROM comp JOIN links l ON l.old_id = comp.id OR l.new_id = comp.id)
    SELECT MAX(u.unbound_at) FROM comp JOIN unbinds u ON u.user_id = comp.id)`;
/** The last id the links from a user id lead to, itself when there are none (a clients' line alone asks it). */
const newestId = (id: string) =>
  `(${walkFrom(id)} SELECT walk.id FROM walk WHERE NOT EXISTS (SELECT 1 FROM links l WHERE l.old_id = walk.id) LIMIT 1)`;
/**
 * The binding a message routes to: the one answering to its user id at Meta's stamp, or NULL. The
 * stamp is at or after the binding's invite text and after the id's last unbind, and at or before
 * the notice that replaced the id (when one did).
 */
const route = (id: string, stamp: string) =>
  `(${walkFrom(id)} SELECT p.conversation_id FROM walk JOIN phones p ON p.user_id = walk.id
     WHERE (walk.until IS NULL OR ${stamp} <= walk.until) AND ${stamp} >= COALESCE(p.bound_stamp, 0)
       AND ${stamp} > COALESCE(${floorOf(id)}, -1)
     LIMIT 1)`;
/**
 * A stranger: a user id no binding answers to, writing after the id's last unbind. Its live code
 * binds, a code that does not is answered, and any other text hears the canned line. A message
 * under a known id that no span holds (stamped before the binding's invite text, or after the
 * notice that replaced the id, or at or before the id's unbind) is no stranger's: it reaches no
 * city, binds nothing, hears nothing and is counted.
 */
const stranger = (id: string, stamp: string) =>
  `(${id} IS NOT NULL AND ${holder(id)} IS NULL AND ${stamp} > COALESCE(${floorOf(id)}, -1))`;
/**
 * The re-key, for the binding whose current user id is ?1: along the links from it, to the newest
 * id no other binding answers to, the one with no further link to follow. A link is reached when
 * its old id becomes a binding's, by the notice that links to it or by a bind under it, and both
 * run this one statement (point 2). No depth limit, as walkFrom; a chain that loops has no end,
 * and the binding keeps its id. It follows only a link Meta stamped after the unbind floor of the
 * binding's id: a notice from before an unbind is the unbound owner's, never the binding's that
 * holds the id now (the codex self-review r2, finding 3).
 */
const REKEY = `UPDATE phones SET user_id = COALESCE((
     WITH RECURSIVE fwd(id) AS (
       SELECT ?1
       UNION
       SELECT l.new_id FROM fwd JOIN links l ON l.old_id = fwd.id
       WHERE l.stamp > COALESCE(${floorOf("?1")}, -1) AND NOT EXISTS (SELECT 1 FROM phones o WHERE o.user_id = l.new_id AND o.user_id <> ?1))
     SELECT f.id FROM fwd f
     WHERE NOT EXISTS (SELECT 1 FROM links l WHERE l.old_id = f.id AND l.stamp > COALESCE(${floorOf("?1")}, -1)
                         AND NOT EXISTS (SELECT 1 FROM phones o WHERE o.user_id = l.new_id AND o.user_id <> ?1))
     LIMIT 1), ?1)
   WHERE user_id = ?1`;
/** The number a binding shows (the admin view, a delivery omitting it): its id's newest mark. */
const shownNumber = (row: string) =>
  `(CASE WHEN ${row}.user_id IS NULL THEN ${row}.wa_id
         ELSE (SELECT k.number FROM marks k WHERE k.user_id = ${row}.user_id ORDER BY k.stamp DESC, k.number LIMIT 1) END)`;

interface OwnerRow {
  conversation_id: string;
  user_id: string | null;
  city_id: string;
}

function parseSend(body: Obj): SendRequest {
  let context: { message_id: string } | undefined;
  if ((body.type === "text" || isMediaKind(body.type)) && body.context !== undefined) {
    if (!isObj(body.context) || Object.keys(body.context).length !== 1) throw new HttpError(400, "bad_request");
    const messageId = boundedString(body.context.message_id, 1, 256);
    if (!messageId) throw new HttpError(400, "bad_request");
    context = { message_id: messageId };
  }
  if (isMediaKind(body.type)) {
    const m = isObj(body.media) ? body.media : {};
    const mediaId = boundedString(m.id, 1, 128);
    if (!mediaId || (m.caption !== undefined && (body.type === "audio" || typeof m.caption !== "string" || [...m.caption].length > 1024))
      || (m.filename !== undefined && (body.type !== "document" || !validFilename(m.filename)))) throw new HttpError(400, "bad_request");
    return { type: body.type, mediaId, ...(context ? { context } : {}), ...(m.caption !== undefined ? { caption: m.caption as string } : {}),
      ...(m.filename !== undefined ? { filename: m.filename as string } : {}) };
  }
  switch (body.type) {
    case "text": {
      const text = typeof body.text === "string" ? body.text : null;
      if (!text) throw new HttpError(400, "bad_request");
      if ([...text].length > MAX_TEXT_CHARS) throw new HttpError(400, "text_too_long");
      return { type: "text", text, ...(context ? { context } : {}) };
    }
    case "reaction": {
      const r = isObj(body.reaction) ? body.reaction : null;
      const messageId = boundedString(r?.message_id, 1, 256);
      const emoji = boundedString(r?.emoji, 0, 32);
      if (!messageId || emoji === null) throw new HttpError(400, "bad_request");
      return { type: "reaction", messageId, emoji };
    }
    case "template": {
      const t = isObj(body.template) ? body.template : null;
      const name = typeof t?.name === "string" && /^[a-z0-9_]{1,512}$/.test(t.name) ? t.name : null;
      const language =
        typeof t?.language === "string" && /^[A-Za-z]{2,3}(_[A-Za-z0-9]{2,4})?$/.test(t.language) ? t.language : null;
      const params = Array.isArray(t?.params) ? t.params : null;
      if (!name || !language || !params || params.length > 20) throw new HttpError(400, "bad_request");
      if (!params.every((p) => boundedString(p, 1, 1024) !== null)) throw new HttpError(400, "bad_request");
      return { type: "template", name, language, params: params as string[] };
    }
    default:
      throw new HttpError(400, "bad_request");
  }
}

/** What a stranger's text may be answered with, by the statements that decide it: one answer a text. */
type Reply =
  /** `index`'s one changed row means "send this stranger the canned line now". */
  | { kind: "canned"; id: string; index: number }
  /**
   * A code text. `bind`'s one changed row means it bound an owner, told at id. Else `attempt`
   * returns which of the day's attempts it was and whether it is told that codes are locked
   * (Attempt), or no row when it counted none: a redelivery, or no stranger's text.
   */
  | { kind: "code"; id: string; wamid: string; attempt: number; bind: number };

interface Attempt {
  code_attempts: number;
  /** 1 when this text is the one told that codes are locked, 0 when it is not. */
  told_locked: number;
}

interface Plan {
  statements: D1PreparedStatement[];
  /** The index where each group starts: one message's (or one status's) statements, never split. */
  groupStarts: number[];
  /** What may be answered, in the order the texts are planned. */
  replies: Reply[];
  /** Statement indexes whose one changed row means "a message that reached no city and is no stranger's, counted". */
  unrouted: number[];
  /** Number-change notices naming no previous user id: they link nothing, and the owner needs a new invite. */
  noPreviousId: number;
  /** Statuses no send has claimed yet (read before the write): kept apart for adoption. */
  orphanedStatuses: number;
  /** Messages Meta stamped longer ago than any dedup row lives: dropped and counted. */
  stale: number;
  overCap: boolean;
}

export function createGateway(deps: Deps) {
  const { db, config: cfg } = deps;
  const log = (e: LogEvent) => deps.log(e);
  const clients = cfg.lineMode === "clients" ? clientsMode(db, { holder, newestId, stranger }) : null;
  /**
   * A LINE_MODE that is no mode answers 503: a slip of the pen must not run a customer's number as the
   * Dynasty number. A false or 0 without quotes in wrangler.toml is such a slip, and comes as it is.
   */
  const noSuchMode = !clients && cfg.lineMode !== undefined && cfg.lineMode !== "";
  /** On a customer's own number the key and the number come from its sign-up, never from the settings. */
  const signup = clients ? createSignup(deps) : null;
  const health = signup && healthCheck(deps, deps.line ?? signup);

  async function graph(): Promise<GraphClient> {
    if (signup) return signup.graph();
    if (!cfg.metaAccessToken || !cfg.metaPhoneNumberId) throw new HttpError(503, "not_configured");
    return {
      base: cfg.graphBase ?? "https://graph.facebook.com",
      version: cfg.graphVersion,
      phoneNumberId: cfg.metaPhoneNumberId,
      accessToken: cfg.metaAccessToken,
      fetch: deps.fetch,
    };
  }

  async function bump(name: string, by = 1): Promise<void> {
    try {
      await db
        .prepare("INSERT INTO stats (name, value) VALUES (?1, ?2) ON CONFLICT (name) DO UPDATE SET value = value + excluded.value")
        .bind(name, by)
        .run();
    } catch (e) {
      log({ event: "stats_write_failed", stat: name, error: errorName(e) });
    }
  }

  const bumpStatement = (name: string, by: number) =>
    db
      .prepare("INSERT INTO stats (name, value) VALUES (?1, ?2) ON CONFLICT (name) DO UPDATE SET value = value + excluded.value")
      .bind(name, by);

  async function cityOf(request: Request): Promise<string> {
    const token = bearer(request);
    if (!token) throw new HttpError(401, "unauthorized");
    const row = await db
      .prepare("SELECT city_id FROM credentials WHERE token_sha256 = ? AND revoked_at IS NULL")
      .bind(await sha256Hex(token))
      .first<{ city_id: string }>();
    if (!row) throw new HttpError(401, "unauthorized");
    return row.city_id;
  }

  async function requireAdmin(request: Request): Promise<void> {
    const token = bearer(request);
    if (!token || !(await sameSecret(token, cfg.adminToken))) throw new HttpError(401, "unauthorized");
  }

  // ---------------------------------------------------------------- Meta side

  async function handshake(_request: Request, url: URL): Promise<Response> {
    const mode = url.searchParams.get("hub.mode");
    const token = url.searchParams.get("hub.verify_token") ?? "";
    if (mode !== "subscribe" || !(await sameSecret(token, cfg.metaVerifyToken))) {
      log({ event: "handshake_refused" });
      return fail(403, "forbidden");
    }
    log({ event: "handshake" });
    return new Response(url.searchParams.get("hub.challenge") ?? "", {
      status: 200,
      headers: { "content-type": "text/plain; charset=utf-8", "cache-control": "no-store" },
    });
  }

  async function webhook(request: Request): Promise<Response> {
    const phoneNumberId = signup ? await signup.numberId() : cfg.metaPhoneNumberId;
    if (!cfg.metaAppSecret || !phoneNumberId) {
      log({ event: "webhook_refused", reason: "not_configured" });
      return fail(503, "not_configured");
    }
    const raw = await readCapped(request, clients?.maxNotice ?? MAX_BODY_BYTES);
    if (!raw) {
      log({ event: "webhook_refused", reason: "too_large" });
      return fail(413, "too_large");
    }
    if (!(await verifySignature(raw, request.headers.get("x-hub-signature-256"), cfg.metaAppSecret))) {
      log({ event: "webhook_refused", reason: "signature" });
      return fail(401, "bad_signature");
    }
    let payload: unknown;
    try {
      payload = JSON.parse(decoder.decode(raw));
    } catch {
      log({ event: "webhook_refused", reason: "bad_json" });
      return fail(400, "bad_request");
    }
    const batch = parseWebhook(payload, phoneNumberId, clients?.appFields);
    const now = deps.now();
    const app = clients?.fromTheApp(batch.app, now);
    const plan = await planWebhook(batch.messages, batch.statuses, now, app?.statements);
    if (plan.overCap) {
      log({ event: "webhook_deferred", reason: "pending_cap" });
      return fail(503, "pending_cap");
    }
    plan.groupStarts.push(plan.statements.length);
    plan.statements.push(
      db
        .prepare("INSERT INTO stats (name, value) VALUES ('last_webhook_at', ?1) ON CONFLICT (name) DO UPDATE SET value = excluded.value")
        .bind(now),
    );
    for (const [name, n] of [
      ["dropped_wrong_number", batch.wrongNumber],
      ["ignored_changes", batch.ignored],
      ["orphaned_statuses", plan.orphanedStatuses],
      ["stale_messages", plan.stale],
      ["notices_without_previous_id", plan.noPreviousId],
      ...(app?.counters ?? []),
    ] as const) {
      if (n > 0) plan.statements.push(bumpStatement(name, n));
    }
    // Write in batches cut only at group boundaries. On a failure the batches already committed
    // stand (each message's rows are whole), their texts are still answered below, and Meta gets
    // 500: its redelivery finds those rows and writes only the rest.
    const results: D1Result[] = [];
    let failed = false;
    for (const [from, to] of batchRanges(plan)) {
      try {
        results.push(...(await db.batch(plan.statements.slice(from, to))));
      } catch (e) {
        log({ event: "webhook_store_failed", error: errorName(e), committed_statements: results.length });
        failed = true;
        break;
      }
    }
    const committed = (index: number) => index < results.length && changes(results[index]) === 1;
    if (deps.wake) await (await import("./wake-client.js")).wakeDeliveries(deps,
      [...batch.messages.map((message) => message.wamid), ...batch.statuses.map((status) => status.wamid)]);
    // Best effort from here: a failed send is counted, never a 5xx to Meta.
    let bound = 0;
    let welcomed = 0;
    let canned = 0;
    let codeAnswers = 0;
    for (const r of plan.replies) {
      if (r.kind === "canned") {
        if (!committed(r.index)) continue;
        const line = `This is ${cfg.displayName} Computer. To connect, send the six-digit code from your page: press Get my code there.`;
        if (await tell(r.id, line, "canned", now)) canned += 1;
      } else if (committed(r.bind)) {
        bound += 1;
        // The welcome goes to the binding's current user id, read after the commit (a link waiting
        // from the bound id may have re-keyed it). A read that fails costs it the city's name, never
        // the payload's other answers: no redelivery would send them.
        const owner = await db
          .prepare("SELECT c.name, p.user_id FROM phones p JOIN cities c ON c.id = p.city_id WHERE p.bound_wamid = ?")
          .bind(r.wamid)
          .first<{ name: string; user_id: string | null }>()
          .catch((e: unknown) => {
            log({ event: "welcome_read_failed", error: errorName(e) });
            return null;
          });
        const whose = owner ? `${owner.name}'s` : "your";
        if (await tell(owner?.user_id ?? r.id, `You're connected to ${whose} AI super employee. Say hi.`, "welcome", now)) welcomed += 1;
      } else {
        const tried = (results[r.attempt]?.results as Attempt[] | undefined)?.[0];
        if (!tried || (tried.code_attempts >= MAX_CODE_ATTEMPTS && !tried.told_locked)) continue;
        if (await tell(r.id, tried.told_locked ? TOO_MANY_CODES_LINE : WRONG_CODE_LINE, "code_answer", now)) codeAnswers += 1;
      }
    }
    if (failed) return fail(500, "store_failed");
    log({
      event: "webhook",
      messages: batch.messages.length,
      statuses: batch.statuses.length,
      wrong_number: batch.wrongNumber,
      ignored: batch.ignored,
      orphaned_statuses: plan.orphanedStatuses,
      stale: plan.stale,
      bound,
      unrouted: plan.unrouted.filter(committed).length,
      welcomed,
      canned,
      code_answers: codeAnswers,
      ...(app ? { office_lines: app.lines } : {}),
    });
    return json({ ok: true });
  }

  /** [from, to) statement ranges of at most MAX_BATCH_STATEMENTS, cut only where a group starts. */
  function batchRanges(plan: Plan): Array<[number, number]> {
    const ranges: Array<[number, number]> = [];
    const ends = [...plan.groupStarts.slice(1), plan.statements.length];
    let from = 0;
    let to = 0;
    for (const end of ends) {
      if (end - from > MAX_BATCH_STATEMENTS && to > from) {
        ranges.push([from, to]);
        from = to;
      }
      to = end;
    }
    if (to > from) ranges.push([from, to]);
    return ranges;
  }

  /**
   * One gateway-authored text (the welcome, the canned line, a code's answer) to a user id, in
   * `recipient`, at the webhook's clock `at`. Never throws. A line Meta took is kept by its id, for
   * Meta may still report it failed; one it refused is kept as refused, at the time Meta's answer came.
   * No answer, a 5xx and a 2xx without an id are no refusal: the line may have gone out, and nothing
   * is kept.
   */
  async function tell(id: string, text: string, kind: "welcome" | "canned" | "code_answer", at: number): Promise<boolean> {
    let line: { id: string; refusedAt: number | null; code: number | null };
    try {
      const wamid = await graphSend({ ...(await graph()), timeoutMs: TELL_TIMEOUT_MS }, sendBody(id, { type: "text", text }));
      line = { id: wamid, refusedAt: null, code: null };
    } catch (e) {
      const answeredAt = deps.now();
      log({
        event: `${kind}_failed`,
        meta_status: e instanceof GraphError ? e.status : null,
        meta_code: e instanceof GraphError ? e.code : null,
      });
      await bump(`${kind}_failed`);
      if (!(e instanceof GraphError) || e.status < 400 || e.status >= 500) return false;
      line = { id: `refused.${crypto.randomUUID()}`, refusedAt: answeredAt, code: e.code };
    }
    try {
      await db.batch([
        db
          .prepare("INSERT INTO own_lines (id, canned_for, at, refused_at, code) VALUES (?1, ?2, ?3, ?4, ?5)")
          .bind(line.id, kind === "canned" ? id : null, at, line.refusedAt, line.code),
        ownLineFailed(line.id),
      ]);
    } catch (e) {
      log({ event: "own_line_record_failed", error: errorName(e) });
    }
    return line.refusedAt === null;
  }

  /**
   * Marks a line of the gateway's own as refused, by its id, once Meta has reported it failed. Run when
   * the line is recorded and when the report comes, whichever is last: it does nothing until both are
   * there, and nothing the second time. A city's send has no row in own_lines.
   */
  const ownLineFailed = (id: string): D1PreparedStatement =>
    db
      .prepare(
        `UPDATE own_lines SET refused_at = s.received_at,
           code = IIF(json_type(s.body, '$.errors[0].code') = 'integer', json_extract(s.body, '$.errors[0].code'), NULL)
         FROM orphan_statuses s
         WHERE own_lines.id = ?1 AND own_lines.refused_at IS NULL AND s.wamid = ?1 AND s.status = 'failed'`,
      )
      .bind(id);

  /** `first`: statements of their own that go before every message's (a clients' line: the office's lines). */
  async function planWebhook(messages: InboundMessage[], statuses: InboundStatus[], now: number, first: D1PreparedStatement[] = []): Promise<Plan> {
    const plan: Plan = {
      statements: [...first],
      groupStarts: first.map((_, i) => i),
      replies: [],
      unrouted: [],
      noPreviousId: 0,
      orphanedStatuses: 0,
      stale: 0,
      overCap: false,
    };
    if (!messages.length && !statuses.length) return plan; // nothing for a box: its cap holds nothing back
    // Meta retries a delivery for up to 7 days, and a body-less row dedups a wamid for 8 days from
    // its receipt (never earlier than Meta's stamp). A message stamped longer ago than that could
    // be a copy whose dedup row is gone, so it is dropped and counted, never delivered again.
    const fresh = messages.filter((m) => m.timestamp === null || m.timestamp > now - TOMBSTONE_SECONDS);
    plan.stale = messages.length - fresh.length;
    // A payload's number-change notices are planned first: a message in the same payload under the
    // id a notice brings routes by the link the notice records, whatever order Meta listed them in.
    messages = [...fresh.filter((m) => m.change), ...fresh.filter((m) => !m.change)];
    const each = async <T>(sql: string, values: string[], ...extra: unknown[]): Promise<T[]> =>
      values.length
        ? (await db.prepare(sql).bind(JSON.stringify(values), ...extra).all<T>()).results
        : [];

    // Reads taken before the write, for the 5,000 cap and the stranger paths only: the bindings
    // whose current user_id a message names. The write itself routes from the tables as they
    // stand inside its own transaction, through the links as well.
    const ids = messages.map(senderOf);
    const userIds = [...new Set(ids.map((s) => s.user).filter((v): v is string => v !== null))];
    const rows = (
      await each<OwnerRow>("SELECT conversation_id, user_id, city_id FROM phones WHERE user_id IN (SELECT value FROM json_each(?1))", userIds)
    );
    const owners = ids.map((s) => rows.find((r) => s.user !== null && r.user_id === s.user));
    const codes = [
      ...new Set(messages.filter((_, i) => !owners[i]).map(inviteCodeIn).filter((c): c is string => c !== null)),
    ];
    const codeCities = await each<{ city_id: string }>(
      "SELECT city_id FROM invite_codes WHERE code IN (SELECT value FROM json_each(?1)) AND used_at IS NULL",
      codes,
    );
    const statusCities = new Map(
      (
        await each<{ wamid: string; city_id: string }>(
          "SELECT wamid, city_id FROM sends WHERE wamid IN (SELECT value FROM json_each(?1))",
          [...new Set(statuses.map((s) => s.wamid))],
        )
      ).map((r) => [r.wamid, r.city_id]),
    );
    const box = await clients?.box();
    const cities = [
      ...new Set([
        ...(box ? [box] : []),
        ...owners.flatMap((o) => (o ? [o.city_id] : [])),
        ...codeCities.map((r) => r.city_id),
        ...statusCities.values(),
      ]),
    ];
    const held = await each<{ n: number }>(
      "SELECT COUNT(*) AS n FROM deliveries WHERE body IS NOT NULL AND city_id IN (SELECT value FROM json_each(?1)) GROUP BY city_id",
      cities,
    );
    if (held.some((r) => r.n >= MAX_PENDING)) {
      plan.overCap = true;
      return plan;
    }

    const push = (s: D1PreparedStatement) => plan.statements.push(s) - 1;
    // A status no send has recorded yet (Meta's "sent" can beat the send's own write) is kept apart for
    // that send to adopt; every other goes to its city, below the messages. These go before the
    // messages: Meta's report that the canned line failed can come in one payload with that person's
    // next text, and the text is answered only once the report is in.
    for (const s of statuses) {
      plan.groupStarts.push(plan.statements.length);
      if (!statusCities.has(s.wamid)) plan.orphanedStatuses += 1;
      push(
        db
          .prepare(
            `INSERT OR IGNORE INTO orphan_statuses (wamid, status, received_at, recipient_id, recipient_user_id, username, body)
             SELECT ?2, ?3, ?1, ?4, ?5, ?7, ?6 WHERE NOT EXISTS (SELECT 1 FROM sends WHERE wamid = ?2)`,
          )
          .bind(now, s.wamid, s.status, s.recipientId, s.recipientUserId, JSON.stringify(s.raw), s.username),
      );
      if (!clients && s.status === "failed") push(ownLineFailed(s.wamid));
    }
    for (const [i, m] of messages.entries()) {
      const { wa, user } = ids[i] ?? { wa: null, user: null };
      if (wa === null && user === null && !m.change) continue; // parseWebhook yields only a notice naming no id
      plan.groupStarts.push(plan.statements.length);
      // The window's clock and the invite's expiry read Meta's stamp clamped to the gateway's
      // clock (at); who held an id reads Meta's own stamps (stamp), all on one clock.
      const at = Math.min(m.timestamp ?? now, now);
      // (On a clients' line a message Meta did not stamp counts as older than any opening.)
      const stamp = m.timestamp ?? (clients ? 0 : now);
      const onlyTaken = (param: string) => clients?.onlyTaken(param) ?? "";
      const body = JSON.stringify(m.raw);
      const owned = owners[i] !== undefined;
      // Only a user id binds, hears one of the gateway's own lines, or counts a code attempt:
      // every send goes to a user id (design note, section 2, point 3).
      // On a clients' line nobody is invited: six digits are a line like any other.
      const code = owned || user === null || clients ? null : inviteCodeIn(m);
      if (wa !== null && m.fromUserId !== null && !m.change) {
        // Meta pairs this number with this user id at the stamp: the number's high-water mark
        // moves to it, unless Meta stamped the message below the mark (a late retry). The mark
        // decides only which binding shows the number, never a route (point 4), so it moves
        // whoever sent the message: an owner, a stranger, a code text.
        push(
          db
            .prepare(
              `INSERT INTO marks (number, user_id, stamp) VALUES (?1, ?2, ?3)
               ON CONFLICT (number) DO UPDATE SET user_id = excluded.user_id, stamp = excluded.stamp WHERE excluded.stamp >= marks.stamp`,
            )
            .bind(wa, m.fromUserId, stamp),
        );
      }
      if (code !== null && user !== null) {
        // A stranger's code attempt: counted per day, then the bind, conditional on a code that was
        // live when Meta stamped the text and on the attempt count, never on this read. Both run
        // once per wamid, which is recorded after them: a redelivery of a text already decided is no
        // second attempt and binds nothing, so what its sender was told stands. A stranger is keyed
        // by its user id. Which attempt it was is returned, for its answer when it binds nothing:
        // decided here, in the transaction, as the bind is. last_code_wamid is the code text last
        // told that codes are locked (the day's fifth, then at most one an hour); the time it was
        // told is its own row's in code_attempt_wamids.
        const attempt = push(
          db
            .prepare(
              `INSERT INTO unknown_senders (sender_key, code_attempts, attempts_since)
               SELECT ?1, 1, ?2 WHERE ${stranger("?1", "?5")} AND NOT EXISTS (SELECT 1 FROM code_attempt_wamids WHERE wamid = ?4)
               ON CONFLICT (sender_key) DO UPDATE SET
                 code_attempts = CASE WHEN attempts_since <= ?3 THEN 1 ELSE code_attempts + 1 END,
                 attempts_since = CASE WHEN attempts_since <= ?3 THEN ?2 ELSE attempts_since END,
                 last_code_wamid = CASE
                   WHEN attempts_since <= ?3 OR code_attempts + 1 < ?6 THEN NULL
                   WHEN EXISTS (SELECT 1 FROM code_attempt_wamids w
                                WHERE w.wamid = unknown_senders.last_code_wamid AND w.counted_at > ?7) THEN last_code_wamid
                   ELSE ?4 END
               RETURNING code_attempts, last_code_wamid IS ?4 AS told_locked`,
            )
            .bind(user, now, now - DAY, m.wamid, stamp, MAX_CODE_ATTEMPTS, now - LOCKED_LINE_EVERY_SECONDS),
        );
        // The bind: only a stranger's user id, one no binding answers to now (by its own id or a
        // chain of links, so a previous id of a standing binding never binds a second one) and
        // Meta stamped after the id's last unbind (a text the owner sent while bound elsewhere is
        // that binding's, never a new one's: the design note's T8). The number beside it never
        // matters: a phone number Meta pairs with a new user id is no claim on it (no adoption,
        // point 5). The row holds no number (the mark shows one), and its conversation_id is the
        // user id, never the number (gp-g02t; README rule 1): a number names its owner only while
        // that owner is bound and no one else shows it, so a key taken from one would outlive the
        // owner and be handed to whoever binds on that number next. It answers to the id from this
        // text's stamp. The rows below find it by the wamid that bound it.
        const bind = push(
          db
            .prepare(
              `INSERT INTO phones (conversation_id, wa_id, user_id, username, city_id, profile_name, bound_at, bound_wamid, last_inbound_at, bound_stamp)
               SELECT ?2, NULL, ?2, ?3, i.city_id, ?4, ?5, ?6, ?7, ?10
               FROM invite_codes i
               WHERE i.code = ?8 AND i.used_at IS NULL AND i.expires_at > ?7
                 AND COALESCE((SELECT code_attempts FROM unknown_senders WHERE sender_key = ?2), 0) <= ?9
                 AND NOT EXISTS (SELECT 1 FROM code_attempt_wamids WHERE wamid = ?6)
                 AND NOT EXISTS (SELECT 1 FROM phones p WHERE p.conversation_id = ?2)
                 AND ${stranger("?2", "?10")}
               ON CONFLICT DO NOTHING`,
            )
            .bind(wa, user, m.username, m.profileName, now, m.wamid, at, code, MAX_CODE_ATTEMPTS, stamp),
        );
        push(db.prepare("INSERT OR IGNORE INTO code_attempt_wamids (wamid, counted_at) VALUES (?1, ?2)").bind(m.wamid, now));
        push(
          db
            .prepare(
              `UPDATE invite_codes SET used_at = ?1
               WHERE code = ?2 AND used_at IS NULL AND EXISTS (SELECT 1 FROM phones WHERE bound_wamid = ?3)`,
            )
            .bind(now, code, m.wamid),
        );
        // The box finds the invite's own settings (consent, hours, zone) by the code in the joined
        // text, so it is handed the bare six digits, however the person wrote them.
        const joinedBody = JSON.stringify({ ...m.raw, text: { ...(isObj(m.raw.text) ? m.raw.text : {}), body: code } });
        push(
          db
            .prepare(
              `INSERT OR IGNORE INTO deliveries
                 (city_id, received_at, kind, wamid, status, wa_id, user_id, username, conversation_id, profile_name, body, sent_at)
               SELECT city_id, ?1, 'joined', ?2, '', ?3, ?4, ?5, conversation_id, ?6, ?7, ?8 FROM phones WHERE bound_wamid = ?2`,
            )
            .bind(now, m.wamid, wa, user, m.username, m.profileName, joinedBody, m.timestamp),
        );
        // A link already waiting from the bound id (its notice landed before this text) is reached
        // now: the new binding is re-keyed along it, as a notice's own landing would.
        push(db.prepare(REKEY).bind(user));
        plan.replies.push({ kind: "code", id: user, wamid: m.wamid, attempt, bind });
      }
      // Stored under a key of its own (deliveries.status): Meta does not say whether the full message
      // follows under the same wamid, and it must not be taken for a second copy of the notice.
      const withheld = clients !== null && isWithheld(m.raw);
      const line = isLine(m.type) || (!owned && withheld);
      if (clients && line) {
        // A person's line. A stranger's makes them known to the one box when the door takes it, and
        // every statement below then treats them as it does an owner; a link already waiting from
        // their id is reached now, as after a code's bind.
        if (user !== null && !owned) {
          push(clients.takeIn(user, m.wamid, stamp, at, now));
          push(db.prepare(REKEY).bind(user));
        }
        push(clients.countDropped(m.wamid, stamp));
      }
      if (clients && user !== null && !m.change) {
        for (const s of clients.bringMarks(user)) push(s);
        if (line) for (const s of clients.clientWrote(user, at, now)) push(s);
      }
      // The message itself, routed to the binding answering to its user id when Meta stamped it,
      // as the tables stand inside this transaction (point 1). After a bind by this very text its
      // wamid is already the joined row's, so this is one row. A wamid any city already holds is
      // that city's: a retry after the phone moved cities is no new row. A number the message
      // omits is the one the binding shows (its mark).
      push(
        db
          .prepare(
            `INSERT OR IGNORE INTO deliveries
               (city_id, received_at, kind, wamid, status, wa_id, user_id, username, conversation_id, profile_name, body, sent_at)
             SELECT p.city_id, ?1, 'message', ?2, '${withheld ? "withheld" : ""}', COALESCE(?3, ${shownNumber("p")}), COALESCE(?4, p.user_id), ?5, p.conversation_id, ?6, ?7, ?9
             FROM phones p WHERE p.conversation_id = ${route("?4", "?8")}${onlyTaken("?8")}`,
          )
          .bind(now, m.wamid, wa, user, m.username, m.profileName, body, stamp, m.timestamp),
      );
      // A message that reaches no city and is no stranger's hears nothing and is counted, in the
      // stats and on the payload's log line: one naming no user id, a known id's message no span
      // holds (stamped before its binding's invite text, after the notice that replaced the id, or
      // at or before the id's unbind), and a notice no binding answers to (point 7: counted, never
      // held or refused).
      plan.unrouted.push(push(
        db
          .prepare(
            `INSERT INTO stats (name, value) SELECT 'unrouted_messages', 1
             WHERE ${route("?1", "?2")} IS NULL AND (?3 OR NOT ${stranger("?1", "?2")})${onlyTaken("?2")}
             ON CONFLICT (name) DO UPDATE SET value = value + 1`,
          )
          .bind(user, stamp, m.change || clients ? 1 : 0),
      ));
      if (m.mediaId) {
        // The media goes to the city that holds the message's wamid, from when it first did: never
        // to a city that holds the phone only since (a retry after the phone moved cities).
        push(
          db
            .prepare(
              `INSERT OR IGNORE INTO media (city_id, media_id, received_at)
               SELECT city_id, ?1, received_at FROM deliveries WHERE wamid = ?2 AND status = ''`,
            )
            .bind(m.mediaId, m.wamid),
        );
      }
      // The routed binding's window moves on any of its messages, under its current id or a
      // previous one, never back. Its names follow a message under its current id only: a retry
      // under a previous id is older than them. No id is ever filled or taken: a row's user id
      // changes only by a notice's link (point 5, no adoption).
      push(
        db
          .prepare(
            `UPDATE phones SET
               last_inbound_at = CASE WHEN ?3 THEN MAX(COALESCE(last_inbound_at, 0), ?4) ELSE last_inbound_at END,
               profile_name = CASE WHEN user_id = ?5 THEN COALESCE(?1, profile_name) ELSE profile_name END,
               username = CASE WHEN user_id = ?5 THEN COALESCE(?2, username) ELSE username END
             WHERE conversation_id = ${route("?5", "?6")}${onlyTaken("?6")}`,
          )
          .bind(clients ? null : m.profileName, clients ? null : m.username, (clients ? isLine : movesWindow)(m.type) ? 1 : 0, at, user, stamp),
      );
      if (m.change) {
        // A number change (point 2). The notice becomes a link from its previous user id to its
        // new one, whatever order Meta delivers notices in: one link per old id, so a replay
        // changes nothing, and never a link to an id another binding answers to (one id, one
        // binding). A notice naming no previous user id links nothing: the owner is re-invited,
        // and the count tells the operator so.
        const { previousUserId, userId, waId } = m.change;
        if (previousUserId !== null && userId !== null) {
          push(
            db
              .prepare(
                `INSERT OR IGNORE INTO links (old_id, new_id, stamp)
                 SELECT ?1, ?2, ?3 WHERE ?1 <> ?2 AND ${holder("?2")} IS NULL`,
              )
              .bind(previousUserId, userId, stamp),
          );
          // A link a binding reaches re-keys it: from its current id, along the links, to the
          // newest id no other binding answers to. A link waiting for its old id's own notice is
          // reached when that one lands, by this same statement.
          push(db.prepare(REKEY).bind(previousUserId));
        }
        if (clients && userId !== null) for (const s of clients.moveMarks(previousUserId, userId, wa, stamp)) push(s);
        // The mark: the new number shows the new id from the notice's stamp, the old number shows
        // nobody, each unless Meta already paired it later (point 4).
        if (waId !== null && userId !== null) {
          push(
            db
              .prepare(
                `INSERT INTO marks (number, user_id, stamp) VALUES (?1, ?2, ?3)
                 ON CONFLICT (number) DO UPDATE SET user_id = excluded.user_id, stamp = excluded.stamp WHERE excluded.stamp >= marks.stamp`,
              )
              .bind(waId, userId, stamp),
          );
        }
        if (wa !== null && wa !== waId) {
          push(
            db
              .prepare(
                `INSERT INTO marks (number, user_id, stamp) VALUES (?1, NULL, ?2)
                 ON CONFLICT (number) DO UPDATE SET user_id = NULL, stamp = excluded.stamp WHERE excluded.stamp >= marks.stamp`,
              )
              .bind(wa, stamp),
          );
        }
        if (previousUserId === null) plan.noPreviousId += 1;
      }
      // A stop word counts whatever the door did with the line.
      if (clients) for (const s of await clients.stops.heard(m, at)) push(s);
      if (!clients && !owned && !m.change && user !== null && code === null) {
        // A stranger hears the canned line at its user id at most once per 7 days, claimed before
        // it is sent. A claim whose own line Meta refused holds only REFUSED_AGAIN_SECONDS. A code
        // text has an answer of its own, so it neither hears the canned line nor claims it; nor does
        // any text of a locked user id, which the line would ask for a code that cannot bind. A
        // number change is Meta's notice, not the user writing: never answered. A message naming no
        // user id hears nothing: the gateway sends only to user ids.
        const cannedIndex = push(
          db
            .prepare(
              `INSERT INTO unknown_senders (sender_key, last_replied_at)
               SELECT ?1, ?2 WHERE ${stranger("?1", "?4")}
               ON CONFLICT (sender_key) DO UPDATE SET last_replied_at = excluded.last_replied_at
               WHERE (unknown_senders.last_replied_at IS NULL OR unknown_senders.last_replied_at <= ?3
                      OR (unknown_senders.last_replied_at <= ?7 AND EXISTS (SELECT 1 FROM own_lines o
                            WHERE o.canned_for = unknown_senders.sender_key AND o.at = unknown_senders.last_replied_at
                              AND o.refused_at IS NOT NULL)))
                 AND NOT (unknown_senders.code_attempts >= ?5 AND unknown_senders.attempts_since > ?6)`,
            )
            .bind(user, now, now - CANNED_EVERY_SECONDS, stamp, MAX_CODE_ATTEMPTS, now - DAY, now - REFUSED_AGAIN_SECONDS),
        );
        plan.replies.push({ kind: "canned", id: user, index: cannedIndex });
      }
    }
    for (const s of statuses) {
      plan.groupStarts.push(plan.statements.length);
      // Routed to the city whose send recorded this wamid; one kept apart above reaches the city once,
      // with that send's own record. The delivery's conversation_id is the owner the send went to (a v1
      // send recorded none and went to the wa_id that is its owner's key).
      push(
        db
          .prepare(
            `INSERT OR IGNORE INTO deliveries
               (city_id, received_at, kind, wamid, status, wa_id, user_id, username, conversation_id, profile_name, body)
             SELECT city_id, ?1, 'status', ?2, ?3, ?4, ?5, ?7, COALESCE(conversation_id, ?4, ?5), NULL, ?6
             FROM sends WHERE wamid = ?2 LIMIT 1`,
          )
          .bind(now, s.wamid, s.status, s.recipientId, s.recipientUserId, JSON.stringify(s.raw), s.username),
      );
    }
    return plan;
  }

  // ---------------------------------------------------------------- City side

  async function enroll(request: Request): Promise<Response> {
    const body = await readJson(request);
    const name = cleanName(body.name);
    if (typeof body.code !== "string" || !name) throw new HttpError(400, "bad_request");
    const code = body.code.toUpperCase().replace(/[\s-]/g, "");
    if (!ENROLL_CODE.test(code)) throw new HttpError(403, "forbidden");
    const now = deps.now();
    const cityId = `city_${[...randomBytes(12)].map((b) => b.toString(16).padStart(2, "0")).join("")}`;
    const credential = `wgc_${base64url(randomBytes(32))}`;
    const results = await db.batch([
      db
        .prepare(
          `INSERT INTO cities (id, name, box_name, created_at)
           SELECT ?1, city_name, ?2, ?3 FROM enroll_codes WHERE code = ?4 AND used_at IS NULL AND expires_at > ?3`,
        )
        .bind(cityId, name, now, code),
      db
        .prepare(
          `UPDATE enroll_codes SET used_at = ?1, city_id = ?2
           WHERE code = ?3 AND used_at IS NULL AND EXISTS (SELECT 1 FROM cities WHERE id = ?2)`,
        )
        .bind(now, cityId, code),
      db
        .prepare("INSERT INTO credentials (token_sha256, city_id, created_at) SELECT ?1, id, ?2 FROM cities WHERE id = ?3")
        .bind(await sha256Hex(credential), now, cityId),
    ]);
    if (changes(results[0]) !== 1) {
      log({ event: "enroll_refused" });
      throw new HttpError(403, "forbidden");
    }
    log({ event: "city_enrolled" });
    return json({ city_id: cityId, credential });
  }

  async function invites(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    for (let attempt = 0; attempt < 8; attempt++) {
      const now = deps.now();
      const code = newInviteCode();
      const results = await db.batch([
        db.prepare("DELETE FROM invite_codes WHERE city_id = ? AND used_at IS NULL").bind(cityId),
        db
          .prepare("INSERT OR IGNORE INTO invite_codes (code, city_id, created_at, expires_at) VALUES (?1, ?2, ?3, ?4)")
          .bind(code, cityId, now, now + INVITE_SECONDS),
      ]);
      if (changes(results[1]) === 1) {
        log({ event: "invite_minted" });
        return json({ code, expires_at: now + INVITE_SECONDS });
      }
    }
    log({ event: "invite_failed" });
    throw new HttpError(503, "no_code");
  }

  async function inbox(request: Request, url: URL): Promise<Response> {
    const cityId = await cityOf(request);
    if (deps.wake?.enabled === false) await (await import("./wake-client.js")).closeCity(deps, cityId);
    const after = intParam(url, "after", 0, 0, Number.MAX_SAFE_INTEGER);
    const limit = intParam(url, "limit", 100, 1, 200);
    const { results } = await db
      .prepare(
        // A row the v1 Worker wrote (between migration 0002 and this code's deploy) has no
        // conversation_id; its wa_id is its owner's key.
        `SELECT id, received_at, kind, wa_id, user_id, username, COALESCE(conversation_id, wa_id) AS conversation_id, profile_name, body
         FROM deliveries WHERE city_id = ?1 AND body IS NOT NULL AND id > ?2 ORDER BY id LIMIT ?3`,
      )
      .bind(cityId, after, limit)
      .all<{
        id: number;
        received_at: number;
        kind: string;
        wa_id: string | null;
        user_id: string | null;
        username: string | null;
        conversation_id: string | null;
        profile_name: string | null;
        body: string;
      }>();
    const deliveries = results.map((r) => ({
      id: r.id,
      received_at: r.received_at,
      kind: r.kind,
      wa_id: r.wa_id,
      user_id: r.user_id,
      username: r.username,
      conversation_id: r.conversation_id,
      profile_name: r.profile_name,
      message: JSON.parse(r.body) as unknown,
    }));
    return json({ deliveries, cursor: deliveries.at(-1)?.id ?? after });
  }

  async function ack(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    const body = await readJson(request);
    const ids = body.ids;
    if (
      !Array.isArray(ids) ||
      ids.length < 1 ||
      ids.length > MAX_ACK_IDS ||
      !ids.every((i) => typeof i === "number" && Number.isSafeInteger(i) && i > 0)
    ) {
      throw new HttpError(400, "bad_request");
    }
    // Exactly the listed rows of THIS city lose their bodies; an id already acknowledged, already
    // past the hold, deleted, or another city's is a no-op. The body-less row keeps the wamid so a
    // late Meta redelivery is still one row.
    const r = await db
      .prepare(
        `UPDATE deliveries SET body = NULL, wa_id = NULL, user_id = NULL, username = NULL, conversation_id = NULL,
           profile_name = NULL, acked_at = ?1
         WHERE city_id = ?2 AND body IS NOT NULL AND id IN (SELECT value FROM json_each(?3))`,
      )
      .bind(deps.now(), cityId, JSON.stringify(ids))
      .run();
    log({ event: "ack", listed: ids.length, acknowledged: changes(r) });
    return json({ ok: true });
  }

  async function knowsMessage(cityId: string, messageId: string, now: number): Promise<boolean> {
    const known = await db.prepare(
      `SELECT 1 AS one FROM deliveries WHERE city_id = ?1 AND wamid = ?2
         AND kind IN ('message', 'joined') AND received_at > ?3
       UNION ALL SELECT 1 AS one FROM sends WHERE city_id = ?1 AND wamid = ?2 AND created_at > ?4 LIMIT 1`,
    ).bind(cityId, messageId, now - TOMBSTONE_SECONDS, now - SENDS_KEEP_SECONDS).first();
    return Boolean(known);
  }

  /** The owners of this city (on a clients' line: the people) that a `to` names, at most two. */
  async function namedBy(to: string, cityId: string) {
    const { results } = await db
      .prepare(
        `SELECT conversation_id, user_id, last_inbound_at FROM phones p
         WHERE city_id = ?2 AND (conversation_id = ?1 OR user_id = ?1
           OR EXISTS (SELECT 1 FROM marks k WHERE k.number = ?1 AND k.user_id = p.user_id)) LIMIT 2`,
      )
      .bind(to, cityId)
      .all<{ conversation_id: string; user_id: string | null; last_inbound_at: number | null }>();
    return results;
  }

  /** On a clients' line, the answer to what the door's rules forbid: 403 for nobody known, 422 for the rest. */
  function forbiddenBy(what: "send" | "read", { code, extra }: { code: Refusal; extra: Record<string, unknown> }): HttpError {
    log({ event: `${what}_refused`, reason: code });
    return new HttpError(code === "not_bound" ? 403 : 422, code, extra);
  }

  async function send(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    const body = await readJson(request);
    const to = parseTo(body.to);
    const key = boundedString(body.idempotency_key, 1, 200);
    if (!key) throw new HttpError(400, "bad_request");
    const requestedAttempt = boundedString(request.headers.get("x-gc-send-attempt"), 1, 100);
    const activityAttempt = requestedAttempt && /^[A-Za-z0-9_-]+$/.test(requestedAttempt) ? requestedAttempt : null;
    let req = parseSend(body);
    const askedQuote = "context" in req && Boolean(req.context);
    let quoted: "true" | "false" | "unknown" | undefined = askedQuote ? "true" : undefined;
    let quoteReason: "unknown_message" | "meta_refused" | undefined;
    const now = deps.now();
    // `to` names THIS city's owners by their conversation_id (the id the box files one under), by
    // their current user_id, or by a number one shows: the number whose newest pairing (its mark)
    // is with the owner's current user_id. The rows are every owner it names.
    const named = await namedBy(to, cityId);
    if (clients && req.type === "template") throw forbiddenBy("send", clients.refusal("no_template"));
    if (clients && named.length === 0) throw forbiddenBy("send", clients.refusal("not_bound"));
    if (named.length === 0) {
      log({ event: "send_refused", reason: "not_bound" });
      throw new HttpError(403, "not_bound");
    }
    // The key first: a repeat answers the first answer, whatever the window says now. A key whose
    // first call may have reached Meta without an answer saying so never makes a second call.
    const prior = await db
      .prepare("SELECT wamid, state, created_at, activity_attempt_id FROM sends WHERE city_id = ? AND idempotency_key = ?")
      .bind(cityId, key)
      .first<{ wamid: string | null; state: string; created_at: number; activity_attempt_id: string | null }>();
    if (prior) return repeatAnswer(prior, now, askedQuote);
    // A `to` naming two owners (one's conversation_id, kept from a phone number it no longer
    // holds, and the number another shows now: a recycled number) is refused, and nothing is
    // sent: the box may mean either, and a guess hands one owner's message to the other. A box
    // may resend to the owner's current id; the pack's adapter sends to user ids from GET
    // /v1/window and never names a number (gp-g02t). (gp-0g2s; the mayor's rule R1.)
    // The box files an owner under its conversation_id, so the answer names the owner `to` keys by
    // its current user_id (null when it has none), and the box can resend at once; GET /v1/window
    // shows the same id. Both rows are this city's own owners; the answer carries neither the
    // number nor the other owner. (gp-w376; the Fable read r1 MINOR 2.)
    if (named.length > 1) {
      log({ event: "send_refused", reason: "ambiguous_recipient" });
      const keyed = named.find((o) => o.conversation_id === to);
      throw new HttpError(409, "ambiguous_recipient", {
        hint: "send to the owner's current id",
        owner_user_id: keyed?.user_id ?? null,
      });
    }
    const owner = named[0]!;
    // Every send goes to the owner's current user id, in Meta's `recipient`, whatever `to` named
    // it by (design note, section 2, point 3): a number can change hands without the gateway
    // seeing it, a user id cannot. An owner with none (one PR 73 bound by its number alone, which
    // the mayor unbinds and re-invites at the deploy) has no address.
    const address = owner.user_id;
    if (!address) {
      log({ event: "send_refused", reason: "not_bound" });
      throw new HttpError(403, "not_bound");
    }
    // On a clients' line every rule of the door, the 24 hours among them; the claim below asks again.
    const forbidden = await clients?.refused(owner.conversation_id, now);
    if (forbidden) throw forbiddenBy("send", forbidden);
    if (req.type !== "template" && !windowOpen(owner.last_inbound_at, now)) {
      log({ event: "send_refused", reason: "window_closed", type: req.type });
      throw new HttpError(422, "window_closed");
    }
    if (req.type === "reaction" && !await knowsMessage(cityId, req.messageId, now)) {
      throw new HttpError(422, "unknown_message");
    }
    if ("context" in req && req.context && !await knowsMessage(cityId, req.context.message_id, now)) {
      const { context: _context, ...plain } = req;
      req = plain;
      quoted = "false";
      quoteReason = "unknown_message";
    }
    if ("mediaId" in req) {
      const grant = await db.prepare("SELECT meta_id FROM uploads WHERE city_id = ? AND media_id = ? AND kind = ? AND state = 'ready' AND expires_at > ?")
        .bind(cityId, req.mediaId, req.type, now).first<{ meta_id: string }>();
      if (!grant) throw new HttpError(404, "media_not_found");
      req = { ...req, mediaId: grant.meta_id };
    }
    const client = await graph();
    const claim = await db
      .prepare(
        `INSERT INTO sends (city_id, idempotency_key, wamid, state, type, created_at, conversation_id, activity_attempt_id)
         ${clients?.claim ?? "VALUES (?1, ?2, NULL, 'claimed', ?3, ?4, ?5, ?6)"}
         ON CONFLICT (city_id, idempotency_key) DO NOTHING`,
      )
      .bind(cityId, key, req.type, now, owner.conversation_id, activityAttempt)
      .run();
    if (changes(claim) !== 1) {
      const raced = await db
        .prepare("SELECT wamid, state, created_at, activity_attempt_id FROM sends WHERE city_id = ? AND idempotency_key = ?")
        .bind(cityId, key)
        .first<{ wamid: string | null; state: string; created_at: number; activity_attempt_id: string | null }>();
      if (raced) return repeatAnswer(raced, now, askedQuote);
      const byNow = await clients?.refused(owner.conversation_id, now);
      if (byNow) throw forbiddenBy("send", byNow);
      throw new HttpError(409, "in_flight");
    }
    let wamid: string;
    try {
      try {
        wamid = await graphSend(client, sendBody(address, req));
      } catch (e) {
        if (!(e instanceof GraphError) || !("context" in req && req.context)
          || e.status < 400 || e.status >= 500 || e.status === 429 || e.code === META_OUTSIDE_WINDOW) throw e;
        // A definite refusal sent nothing. Retry plain once within this claim;
        // ambiguous outcomes never enter this branch. On a clients' line Meta's first answer can
        // have taken seconds: with the door shut or the chat the office's by now, its refusal stands.
        // (The rules on how much would count this very claim.)
        await clients?.nothingSent(owner.conversation_id).run();
        const byNow = await clients?.refused(owner.conversation_id, now);
        if (byNow && clients?.outOfTheChat(byNow.code)) throw e;
        const { context: _context, ...plain } = req;
        quoted = "false";
        quoteReason = "meta_refused";
        wamid = await graphSend(client, sendBody(address, plain));
      }
    } catch (e) {
      if (!(e instanceof GraphError)) throw e;
      log({ event: "send_failed", type: req.type, meta_status: e.status, meta_code: e.code });
      if (e.status >= 400 && e.status < 500) {
        // Meta answered and refused: nothing was sent, so the key is free for a retry.
        await db
          .prepare(`DELETE FROM sends WHERE city_id = ? AND idempotency_key = ? AND state = 'claimed' AND created_at ${clients ? ">=" : "="} ?`)
          .bind(cityId, key, now)
          .run();
        if (e.code === META_OUTSIDE_WINDOW) throw new HttpError(422, "window_closed");
        throw new HttpError(502, "meta_error", { meta_status: e.status, meta_code: e.code });
      }
      // No answer, a 5xx, or a 2xx without an id: Meta may have sent it. The key stays spent.
      await db
        .prepare("UPDATE sends SET state = 'unknown' WHERE city_id = ? AND idempotency_key = ? AND state = 'claimed'")
        .bind(cityId, key)
        .run();
      throw new HttpError(502, "outcome_unknown", { meta_status: e.status, meta_code: e.code });
    }
    try {
      // Record the wamid and adopt any status Meta delivered before this record existed.
      await db.batch([
        db
          .prepare("UPDATE sends SET wamid = ?1, state = 'sent' WHERE city_id = ?2 AND idempotency_key = ?3")
          .bind(wamid, cityId, key),
        db
          .prepare(
            `INSERT OR IGNORE INTO deliveries
               (city_id, received_at, kind, wamid, status, wa_id, user_id, username, conversation_id, profile_name, body)
             SELECT ?1, received_at, 'status', wamid, status, recipient_id, recipient_user_id, username, ?3, NULL, body
             FROM orphan_statuses WHERE wamid = ?2
             ORDER BY received_at, rowid`,
          )
          .bind(cityId, wamid, owner.conversation_id),
        db.prepare("DELETE FROM orphan_statuses WHERE wamid = ?").bind(wamid),
        ...(clients ? [clients.notTheOffices(wamid)] : []),
      ]);
      if (deps.wake) await (await import("./wake-client.js")).wakeDeliveries(deps, [wamid]);
    } catch (e) {
      // Meta took it; the answer stands. A repeat of the key reads outcome_unknown, never a resend.
      log({ event: "send_record_failed", type: req.type, error: errorName(e) });
    }
    log({ event: "send", type: req.type });
    return sendAnswer(wamid, false, activityAttempt, quoted, quoteReason);
  }

  function sendAnswer(messageId: string, replayed: boolean, activityAttempt: string | null,
    quoted?: "true" | "false" | "unknown", quoteReason?: string): Response {
    const answer = json({ message_id: messageId });
    // Keep the frozen response body identical on replay. This optional header
    // distinguishes old words from a fresh send after send-key retention ends.
    answer.headers.set("x-gc-replayed", String(replayed));
    if (activityAttempt) answer.headers.set("x-gc-send-attempt", activityAttempt);
    if (quoted) answer.headers.set("x-gc-quoted", quoted);
    if (quoteReason) answer.headers.set("x-gc-quote-reason", quoteReason);
    return answer;
  }

  /** What a repeated idempotency key answers: the first message_id, or why there is none. */
  function repeatAnswer(prior: { wamid: string | null; state: string; created_at: number; activity_attempt_id: string | null }, now: number, askedQuote = false): Response {
    if (prior.wamid) return sendAnswer(prior.wamid, true, prior.activity_attempt_id, askedQuote ? "unknown" : undefined);
    if (prior.state === "claimed" && prior.created_at > now - SEND_CLAIM_STALE_SECONDS) {
      throw new HttpError(409, "in_flight");
    }
    throw new HttpError(409, "outcome_unknown");
  }

  async function read(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    const body = await readJson(request);
    const messageId = boundedString(body.message_id, 1, 256);
    if (!messageId) throw new HttpError(400, "bad_request");
    if (clients) {
      // It shows "typing" and takes the chat's unread mark away. So the box says whose chat it is,
      // and the rules on who may be answered hold; those on how much and how late are a send's.
      const [person] = await namedBy(parseTo(body.to), cityId);
      const forbidden = person ? await clients.refused(person.conversation_id, deps.now()) : clients.refusal("not_bound");
      if (forbidden && clients.outOfTheChat(forbidden.code)) throw forbiddenBy("read", forbidden);
      // A message in another chat than the one it names. After the ack no row says whose it was.
      const another = await db
        .prepare("SELECT 1 AS one FROM deliveries WHERE wamid = ? AND conversation_id <> ? LIMIT 1")
        .bind(messageId, person?.conversation_id ?? "")
        .first();
      if (another) throw new HttpError(404, "not_found");
    }
    const known = await db
      .prepare("SELECT 1 AS one FROM deliveries WHERE city_id = ? AND wamid = ? AND kind IN ('message', 'joined') LIMIT 1")
      .bind(cityId, messageId)
      .first();
    if (!known) throw new HttpError(404, "not_found");
    try {
      await graphMarkRead(await graph(), messageId);
    } catch (e) {
      if (!(e instanceof GraphError)) throw e;
      log({ event: "read_failed", meta_status: e.status, meta_code: e.code });
      throw new HttpError(502, "meta_error", { meta_status: e.status, meta_code: e.code });
    }
    return json({ ok: true });
  }

  async function windows(request: Request): Promise<Response> {
    const cityId = await cityOf(request);
    if (clients) {
      const people = await clients.windows(cityId, deps.now());
      return json({ windows: people.map((p) => ({ ...p, window_closes_at: windowClosesAt(p.last_inbound_at) })) });
    }
    const { results } = await db
      .prepare("SELECT conversation_id, user_id, last_inbound_at FROM phones WHERE city_id = ? ORDER BY bound_at, conversation_id")
      .bind(cityId)
      .all<{ conversation_id: string; user_id: string | null; last_inbound_at: number | null }>();
    return json({
      windows: results.map((r) => ({
        conversation_id: r.conversation_id,
        user_id: r.user_id,
        last_inbound_at: r.last_inbound_at,
        window_closes_at: windowClosesAt(r.last_inbound_at),
      })),
    });
  }

  async function media(request: Request, mediaId: string): Promise<Response> {
    const cityId = await cityOf(request);
    if (!/^[A-Za-z0-9_.-]{1,128}$/.test(mediaId)) throw new HttpError(404, "not_found");
    const known = await db
      .prepare("SELECT 1 AS one FROM media WHERE city_id = ? AND media_id = ? AND received_at > ?")
      .bind(cityId, mediaId, deps.now() - MEDIA_SECONDS)
      .first();
    if (!known) throw new HttpError(404, "not_found");
    try {
      return await graphMedia(await graph(), mediaId);
    } catch (e) {
      if (!(e instanceof GraphError)) throw e;
      log({ event: "media_failed", meta_status: e.status, meta_code: e.code });
      if (e.status >= 400 && e.status < 500) throw new HttpError(404, "not_found");
      throw new HttpError(502, "meta_error", { meta_status: e.status, meta_code: e.code });
    }
  }

  async function healthz(): Promise<Response> {
    const row = await db
      .prepare(
        `SELECT (SELECT COUNT(*) FROM deliveries WHERE body IS NOT NULL) AS pending_total,
                (SELECT value FROM stats WHERE name = 'last_webhook_at') AS last_webhook_at,
                (SELECT COUNT(*) FROM own_lines WHERE refused_at > ?1 - ${DAY}) AS own_lines_refused,
                (SELECT code FROM own_lines WHERE refused_at IS NOT NULL ORDER BY refused_at DESC, rowid DESC LIMIT 1) AS last_refused_code,
                (SELECT MAX(refused_at) FROM own_lines WHERE refused_at IS NOT NULL) AS last_refused_at,
                ${lagFields} ${lagWindow}`,
      )
      .bind(...lagParams(deps.now()))
      .first();
    return json({ ok: true, ...row });
  }

  // ---------------------------------------------------------------- A clients' line, for its box

  type Line = NonNullable<typeof clients>;

  /** The door and the chats answer to one box, the first that opened the door. */
  async function theBox(request: Request, line: Line): Promise<string> {
    const cityId = await cityOf(request);
    if (((await line.box()) ?? cityId) !== cityId) throw new HttpError(403, "other_box");
    return cityId;
  }

  async function door(request: Request, line: Line): Promise<Response> {
    const cityId = await theBox(request, line);
    if (request.method === "POST") {
      const change = doorChange(await readJson(request));
      if (!change) throw new HttpError(400, "bad_request");
      if (!(await line.setDoor(cityId, change, deps.now()))) throw new HttpError(409, "door_held");
      log({ event: "door_changed", state: change.state });
    }
    const stands: Record<string, unknown> = await line.door(deps.now());
    return json({ ...stands, joined_at: (await signup?.facts())?.joined_at ?? null, ...(await health?.forTheBox(stands.why)) });
  }

  async function chats(request: Request, line: Line): Promise<Response> {
    await theBox(request, line);
    const now = deps.now();
    if (request.method === "GET") return json({ chats: await line.officeChats(now) });
    const body = await readJson(request);
    const to = parseTo(body.to);
    const { whose, since = now, keep = false } = body;
    if (whose !== "office" && whose !== "assistant") throw new HttpError(400, "bad_request");
    if (typeof keep !== "boolean" || (keep && whose !== "office")) throw new HttpError(400, "bad_request");
    if (typeof since !== "number" || !Number.isSafeInteger(since) || since < 0 || since > now) throw new HttpError(400, "bad_request");
    await db.batch(line.markedByBox(to, keep ? "kept" : whose, since));
    log({ event: "chat_marked", whose });
    return json(await line.chatOf(to, now));
  }

  async function stops(request: Request, line: Line): Promise<Response> {
    await theBox(request, line);
    if (request.method === "GET") return json({ stops: await line.stops.all() });
    const body = await readJson(request);
    const change = stopChange(body, body.to === undefined ? null : parseTo(body.to), deps.now());
    if (!change) throw new HttpError(400, "bad_request");
    log({ event: "stop_changed", stop: change.stop });
    return json(await line.stops.change(change));
  }

  // ---------------------------------------------------------------- Operator side

  type Health = NonNullable<typeof health>;

  const lineNow = async (line: Health) => json({ ...(await line.forUs()), commit: cfg.lineCommit || null });

  async function adminLine(request: Request, line: Health): Promise<Response> {
    await requireAdmin(request);
    if (request.method === "POST") {
      const { no_training, ...more } = await readJson(request);
      const seen = day(no_training);
      if (!seen || Object.keys(more).length) throw new HttpError(400, "bad_request");
      await line.keepNoTraining(seen);
      log({ event: "no_training_marked" });
    }
    return lineNow(line);
  }

  /** Our switch on a clients' line: 'held' closes the door for its box too, 'closed' lets go of it. */
  async function adminDoor(request: Request, line: Health): Promise<Response> {
    await requireAdmin(request);
    const { state, ...more } = await readJson(request);
    if ((state !== "held" && state !== "closed") || Object.keys(more).length) throw new HttpError(400, "bad_request");
    await (state === "held" ? line.hold() : line.letGo());
    return lineNow(line);
  }

  async function mintEnrollCode(request: Request): Promise<Response> {
    await requireAdmin(request);
    const body = await readJson(request);
    const cityName = cleanName(body.city_name);
    if (!cityName) throw new HttpError(400, "bad_request");
    const now = deps.now();
    const code = newEnrollCode();
    await db
      .prepare("INSERT INTO enroll_codes (code, city_name, created_at, expires_at) VALUES (?, ?, ?, ?)")
      .bind(code, cityName, now, now + ENROLL_SECONDS)
      .run();
    log({ event: "enroll_code_minted" });
    return json({ code: showEnrollCode(code), expires_at: now + ENROLL_SECONDS });
  }

  async function listCities(request: Request): Promise<Response> {
    await requireAdmin(request);
    const [cities, phones, stats] = await db.batch([
      db.prepare(
        `WITH lag AS (SELECT city_id, ${lagFields} ${lagWindow} GROUP BY city_id)
         SELECT c.id, c.name, c.box_name, c.created_at,
           COALESCE(late_count, 0) AS late_count,
           COALESCE(worst_lag_seconds, 0) AS worst_lag_seconds,
           COALESCE(last_late_at, 0) AS last_late_at,
           COALESCE(missing_or_future_count, 0) AS missing_or_future_count,
           (SELECT COUNT(*) FROM phones p WHERE p.city_id = c.id) AS phones,
           (SELECT COUNT(*) FROM deliveries d WHERE d.city_id = c.id AND d.body IS NOT NULL) AS held,
           (SELECT COUNT(*) FROM credentials k WHERE k.city_id = c.id AND k.revoked_at IS NULL) AS credentials
         FROM cities c LEFT JOIN lag ON lag.city_id = c.id ORDER BY c.created_at, c.id`,
      ).bind(...lagParams(deps.now())),
      // Only the last four digits of a phone number ever leave D1 on this route: the number the
      // owner shows (its user id's newest mark). An owner that shows none shows as "id", never
      // any part of its user_id.
      db.prepare(
        `SELECT city_id, CASE WHEN n IS NULL THEN 'id' ELSE substr(n, -4) END AS last4
         FROM (SELECT p.city_id, p.bound_at, p.conversation_id, ${shownNumber("p")} AS n FROM phones p)
         ORDER BY bound_at, conversation_id`,
      ),
      db.prepare("SELECT name, value FROM stats ORDER BY name"),
    ]);
    const last4 = new Map<string, string[]>();
    for (const p of (phones?.results ?? []) as Array<{ city_id: string; last4: string }>) {
      last4.set(p.city_id, [...(last4.get(p.city_id) ?? []), p.last4]);
    }
    return json({
      cities: ((cities?.results ?? []) as Array<Record<string, unknown> & { id: string }>).map((c) => ({
        ...c,
        phones_last4: last4.get(c.id) ?? [],
      })),
      counters: Object.fromEntries(((stats?.results ?? []) as Array<{ name: string; value: number }>).map((s) => [s.name, s.value])),
    });
  }

  /**
   * The operator's unbind (README, "Unbind an owner"): every binding `id` names (its
   * conversation_id, its current user_id, or the number a binding PR 73 made holds) is deleted,
   * and every user id it answered to in the last 8 days, its current one and each its links
   * reached, is recorded first, in the same batch. A message Meta stamped at or before that is the
   * unbound binding's: it reaches no city and binds nothing, so no later binding takes what the
   * owner wrote before the unbind (the design note's T8).
   */
  async function unbindOwner(request: Request): Promise<Response> {
    await requireAdmin(request);
    const body = await readJson(request);
    const id = boundedString(body.id, 1, 256);
    if (!id) throw new HttpError(400, "bad_request");
    const now = deps.now();
    const [, gone] = await db.batch([
      db
        .prepare(
          `INSERT OR IGNORE INTO unbinds (user_id, unbound_at)
           WITH RECURSIVE answered(id) AS (
             SELECT user_id FROM phones WHERE (conversation_id = ?1 OR user_id = ?1 OR wa_id = ?1) AND user_id IS NOT NULL
             UNION
             SELECT l.old_id FROM answered JOIN links l ON l.new_id = answered.id)
           SELECT id, ?2 FROM answered`,
        )
        .bind(id, now),
      db.prepare("DELETE FROM phones WHERE conversation_id = ?1 OR user_id = ?1 OR wa_id = ?1").bind(id),
    ]);
    log({ event: "owner_unbound", bindings: changes(gone) });
    return json({ unbound: changes(gone) });
  }

  // ---------------------------------------------------------------- Router

  type Handler = (request: Request, url: URL) => Promise<Response>;
  const routes: Record<string, Partial<Record<string, Handler>>> = {
    "/healthz": { GET: () => healthz() },
    "/meta/webhook": { GET: handshake, POST: (r) => webhook(r) },
    "/v1/enroll": { POST: (r) => enroll(r) },
    ...(clients
      ? {
          "/v1/door": { GET: (r: Request) => door(r, clients), POST: (r: Request) => door(r, clients) },
          "/v1/chats": { GET: (r: Request) => chats(r, clients), POST: (r: Request) => chats(r, clients) },
          "/v1/stops": { GET: (r: Request) => stops(r, clients), POST: (r: Request) => stops(r, clients) },
        }
      : { "/v1/invites": { POST: (r: Request) => invites(r) } }),
    ...(health && {
      "/v1/admin/line": { GET: (r: Request) => adminLine(r, health), POST: (r: Request) => adminLine(r, health) },
      "/v1/admin/door": { POST: (r: Request) => adminDoor(r, health) },
    }),
    "/v1/inbox": { GET: inbox },
    "/v1/wake": { GET: async (r) => {
      if (!deps.wake || deps.wake.enabled === false) return fail(404, "not_found");
      const city = await cityOf(r);
      if (r.headers.get("upgrade")?.toLowerCase() !== "websocket") return fail(426, "upgrade_required");
      return deps.wake.open(city, await sha256Hex(bearer(r)!));
    } },
    "/v1/inbox/ack": { POST: (r) => ack(r) },
    "/v1/send": { POST: (r) => send(r) },
    "/v1/uploads": { POST: async (r) => upload(r, await cityOf(r), db, deps.now(), graph) },
    "/v1/read": { POST: (r) => read(r) },
    "/v1/window": { GET: (r) => windows(r) },
    "/v1/admin/enroll-codes": { POST: (r) => mintEnrollCode(r) },
    "/v1/admin/cities": { GET: (r) => listCities(r) },
    "/v1/admin/unbind": { POST: (r) => unbindOwner(r) },
    ...(signup
      ? {
          "/v1/signup": {
            OPTIONS: async () => signup.preflight(),
            GET: (r: Request) => signup.ask(bearer(r)),
            POST: (r: Request) => signup.take(bearer(r), () => readJson(r)),
          },
          "/v1/admin/signup-tickets": { POST: async (r: Request) => (await requireAdmin(r), signup.mint(await readJson(r))) },
          "/v1/admin/leave": { POST: async (r: Request) => (await requireAdmin(r), signup.leave(await readJson(r))) },
        }
      : {}),
  };
  const MEDIA_PREFIX = "/v1/media/";

  async function handle(request: Request): Promise<Response> {
    const res = await answer(request);
    return signup && new URL(request.url).pathname === "/v1/signup" ? signup.forThePage(res) : res;
  }

  async function answer(request: Request): Promise<Response> {
    const url = new URL(request.url);
    const path = url.pathname;
    const isMedia = path.startsWith(MEDIA_PREFIX);
    const route = isMedia ? "/v1/media/:id" : path;
    try {
      if (noSuchMode && path !== "/healthz") return fail(503, "not_configured");
      if (isMedia) {
        if (request.method !== "GET") return fail(405, "method_not_allowed");
        return await media(request, path.slice(MEDIA_PREFIX.length));
      }
      // Own properties only: a path or a method named like an Object.prototype key is not a route.
      const methods = Object.hasOwn(routes, path) ? routes[path] : undefined;
      if (!methods) return fail(404, "not_found");
      const handler = Object.hasOwn(methods, request.method) ? methods[request.method] : undefined;
      if (!handler) return fail(405, "method_not_allowed");
      return await handler(request, url);
    } catch (e) {
      if (e instanceof HttpError) return fail(e.status, e.code, e.extra);
      if (e instanceof NotSignedUp) return fail(503, "not_configured");
      log({ event: "internal_error", route: Object.hasOwn(routes, route) || isMedia ? route : "unknown", error: errorName(e) });
      return fail(500, "internal");
    }
  }

  /**
   * The daily cron: bodies past the hold, body-less rows past the dedup day, aged codes and keys,
   * counted code wamids Meta can no longer redeliver, and the evidence no message Meta may still
   * deliver can need (8 days from its stamp): notice links, unbind records, and marks that name no
   * binding (a mark naming a binding's current id is the number it shows, kept while it is).
   */
  async function maintain(): Promise<Record<string, number>> {
    const now = deps.now();
    await db.prepare("DELETE FROM uploads WHERE expires_at <= ?").bind(now).run();
    // A link past its 8 days may still join an id to an unbind whose own 8 days run later (a
    // notice that landed after the unbind; the codex self-review r3, finding 1). Before it goes,
    // its component's floor is written on both its ids, so the record outlives the link exactly as
    // long as the unbind's own record does.
    const { results: expiring } = await db
      .prepare("SELECT old_id, new_id FROM links WHERE stamp <= ?")
      .bind(now - EVIDENCE_SECONDS)
      .all<{ old_id: string; new_id: string }>();
    const carry = expiring.flatMap((l) =>
      [l.old_id, l.new_id].map((id) =>
        db
          .prepare(`INSERT OR IGNORE INTO unbinds (user_id, unbound_at) SELECT ?1, f FROM (SELECT ${floorOf("?1")} AS f) WHERE f IS NOT NULL`)
          .bind(id),
      ),
    );
    if (carry.length) await db.batch(carry);
    const results = await db.batch([
      db
        .prepare(
          `UPDATE deliveries SET body = NULL, wa_id = NULL, user_id = NULL, username = NULL, conversation_id = NULL, profile_name = NULL
           WHERE body IS NOT NULL AND received_at <= ?`,
        )
        .bind(now - HOLD_SECONDS),
      db.prepare("DELETE FROM deliveries WHERE received_at <= ?").bind(now - TOMBSTONE_SECONDS),
      db.prepare("DELETE FROM media WHERE received_at <= ?").bind(now - MEDIA_SECONDS),
      db
        .prepare("DELETE FROM unknown_senders WHERE COALESCE(last_replied_at, 0) <= ? AND attempts_since <= ?")
        .bind(now - CANNED_EVERY_SECONDS, now - DAY),
      db.prepare("DELETE FROM invite_codes WHERE expires_at <= ?").bind(now - SPENT_CODES_KEEP_SECONDS),
      db.prepare("DELETE FROM enroll_codes WHERE expires_at <= ?").bind(now - ENROLL_CODES_KEEP_SECONDS),
      db.prepare("DELETE FROM sends WHERE created_at <= ?").bind(now - SENDS_KEEP_SECONDS),
      db.prepare("DELETE FROM orphan_statuses WHERE received_at <= ?").bind(now - ORPHAN_SECONDS),
      // A body-less row keeps no id: one the v1 Worker acknowledged after migration 0002 kept the
      // conversation_id the migration wrote.
      db.prepare(
        `UPDATE deliveries SET wa_id = NULL, user_id = NULL, username = NULL, conversation_id = NULL, profile_name = NULL
         WHERE body IS NULL AND COALESCE(wa_id, user_id, username, conversation_id, profile_name) IS NOT NULL`,
      ),
      db.prepare("DELETE FROM code_attempt_wamids WHERE counted_at <= ?").bind(now - CODE_WAMIDS_KEEP_SECONDS),
      db.prepare("DELETE FROM links WHERE stamp <= ?").bind(now - EVIDENCE_SECONDS),
      db.prepare("DELETE FROM unbinds WHERE unbound_at <= ?").bind(now - EVIDENCE_SECONDS),
      db
        .prepare(
          `DELETE FROM marks WHERE stamp <= ?1
             AND (user_id IS NULL OR NOT EXISTS (SELECT 1 FROM phones p WHERE p.user_id = marks.user_id))${clients ? clients.andNotMarked + NOT_OF_THE_KEPT : ""}`,
        )
        .bind(now - EVIDENCE_SECONDS),
      db.prepare("DELETE FROM own_lines WHERE at <= ?").bind(now - TOMBSTONE_SECONDS),
      ...(clients?.clean(now) ?? []),
    ]);
    const [bodies, rows, mediaRows, strangers, invitesGone, enrollGone, sendsGone, orphansGone, idsLeft, codeWamidsGone, linksGone, unbindsGone, marksGone, ownLinesGone] =
      results.map(changes);
    return {
      bodies_expired: bodies ?? 0,
      rows_deleted: rows ?? 0,
      media_deleted: mediaRows ?? 0,
      strangers_deleted: strangers ?? 0,
      invite_codes_deleted: invitesGone ?? 0,
      enroll_codes_deleted: enrollGone ?? 0,
      sends_deleted: sendsGone ?? 0,
      orphan_statuses_deleted: orphansGone ?? 0,
      stray_ids_cleared: idsLeft ?? 0,
      code_wamids_deleted: codeWamidsGone ?? 0,
      links_deleted: linksGone ?? 0,
      unbinds_deleted: unbindsGone ?? 0,
      marks_deleted: marksGone ?? 0,
      own_lines_deleted: ownLinesGone ?? 0,
      ...(clients ? await forgetPeople(db, now) : {}),
    };
  }

  /** A clients' line's own check, for the timed job (health.ts); null on the Dynasty number. */
  const check = async () => (health ? health.check() : null);

  return { handle, maintain, check, line: signup };
}
