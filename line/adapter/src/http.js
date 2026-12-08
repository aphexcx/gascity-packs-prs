// http.js — one request helper with a deadline, and the two classes of
// failure every caller branches on (the WhatsApp pack's http.js, cut to what
// this adapter uses).
//
// An HTTP ANSWER (any status) means the server saw the request and decided.
// NO ANSWER (a timeout, a reset, a body that never finished) means the caller
// cannot know whether the request was acted on. A push repeats safely under
// its retry key; a reply has no such key, so no answer there is left in doubt
// and never repeated by the adapter itself (outbound.js).

// A failure in the connect phase means the request never left.
const CONNECT_CODES = new Set(['ECONNREFUSED', 'ENOENT', 'ENOTFOUND', 'EAI_AGAIN', 'EHOSTUNREACH', 'ENETUNREACH', 'UND_ERR_CONNECT_TIMEOUT']);

// Never log a query string or a path's id.
export function redactURL(url) {
  try { return new URL(url).origin; } catch { return '<url>'; }
}

export async function requestJSON(url, {
  method = 'GET',
  headers = {},
  body,
  form,
  timeoutMs = 15000,
  signal,
  fetchImpl,
  expect = 'json',
} = {}) {
  const doFetch = fetchImpl ?? globalThis.fetch;
  const controller = new AbortController();
  const cancel = () => controller.abort(signal.reason);
  if (signal?.aborted) cancel();
  else signal?.addEventListener('abort', cancel, { once: true });
  const timer = setTimeout(() => controller.abort(new Error(`deadline ${timeoutMs}ms`)), timeoutMs);
  timer.unref?.();
  try {
    let resp;
    try {
      const init = { method, headers: { ...headers }, signal: controller.signal, redirect: 'error' };
      if (body !== undefined) {
        init.headers['Content-Type'] = 'application/json';
        init.body = JSON.stringify(body);
      } else if (form !== undefined) {
        init.headers['Content-Type'] = 'application/x-www-form-urlencoded';
        init.body = new URLSearchParams(form).toString();
      }
      resp = await doFetch(url, init);
    } catch (err) {
      const code = err?.cause?.code ?? err?.code;
      throw Object.assign(new Error(`no answer from ${redactURL(url)}: ${code ?? err?.message ?? err}`), { noAnswer: true, notSent: CONNECT_CODES.has(code), cause: err });
    }
    let payload;
    try {
      payload = expect === 'bytes' ? Buffer.from(await resp.arrayBuffer()) : await resp.text();
    } catch (err) {
      throw Object.assign(new Error(`answer from ${redactURL(url)} cut off (${resp.status})`), { noAnswer: true, cause: err });
    }
    if (!resp.ok) {
      const text = expect === 'bytes' ? payload.toString('utf8') : payload;
      let json;
      try { json = JSON.parse(text); } catch { json = undefined; }
      // The body stays on err.json, never in the message: a message is logged.
      throw Object.assign(new Error(`HTTP ${resp.status} from ${redactURL(url)}`), { status: resp.status, json, headers: resp.headers });
    }
    if (expect === 'bytes') return { bytes: payload, contentType: resp.headers.get('content-type') || '' };
    if (!payload) return {};
    try { return JSON.parse(payload); } catch {
      throw Object.assign(new Error(`non-JSON answer from ${redactURL(url)} (${resp.status})`), { status: resp.status, malformed: true });
    }
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', cancel);
  }
}
