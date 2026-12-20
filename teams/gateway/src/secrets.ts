/**
 * The two hash helpers, copied from whatsapp/gateway/src/meta.ts at 9aed2533 (lines 109-146):
 * a credential and a clientState are compared by their sha256, and the operator's bearer by
 * digests in constant time. Nothing here logs.
 */
const encoder = new TextEncoder();

function toHex(bytes: Uint8Array): string {
  let out = "";
  for (const b of bytes) out += b.toString(16).padStart(2, "0");
  return out;
}

/** Equality in time that depends only on the length, which is never secret here. */
function timingSafeEqual(a: Uint8Array, b: Uint8Array): boolean {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= (a[i] ?? 0) ^ (b[i] ?? 0);
  return diff === 0;
}

async function sha256(data: Uint8Array): Promise<Uint8Array> {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", data));
}

/** The sha256 of the text's UTF-8 bytes, as lowercase hex. */
export async function sha256Hex(text: string): Promise<string> {
  return toHex(await sha256(encoder.encode(text)));
}

/**
 * A presented secret against the configured one, compared as SHA-256 digests in constant time, so
 * neither the length nor a prefix of the secret leaks. An unset secret never matches.
 */
export async function sameSecret(given: string, expected: string): Promise<boolean> {
  if (!expected || !given) return false;
  const [a, b] = await Promise.all([sha256(encoder.encode(given)), sha256(encoder.encode(expected))]);
  return timingSafeEqual(a, b);
}
