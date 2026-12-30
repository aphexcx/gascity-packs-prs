// A box's two calls about its owner's goals, on the wire: the address, the six
// claims and the grant, and the city key in each form a box may hold it. The
// grant has the form of a box's other signed reports under a purpose word of
// its own, so neither can pass as the other. Pure but for node:crypto: no
// file, no clock, no socket. test/box-cases.json is the site's own file of
// signed cases, byte for byte.

import { createHash, createPrivateKey, createPublicKey, randomBytes, sign } from 'node:crypto';

export const SITE = 'https://dynasty.computer';
/** The purpose word. */
export const AUD = 'dynasty-goals.v1';
/** A box's id on the site's registry. */
export const BOX = /^[a-z0-9][a-z0-9-]{0,39}$/;
/** The seconds a grant lives. */
const LIFE = 120;

const hex = data => createHash('sha256').update(data).digest('hex');
const b64u = bytes => Buffer.from(bytes).toString('base64url');
const pathOf = box => `/api/cities/${box}/goals`;

/** 16 fresh random bytes, new for every call. */
export const freshJti = () => b64u(randomBytes(16));

/** The six claims in the contract's order, with no spaces. */
export const payloadOf = (box, method, body, iat, jti) =>
  JSON.stringify({ aud: AUD, city: box, iat, exp: iat + LIFE, jti, req: hex(`${method}\n${pathOf(box)}\n${hex(body)}`) });

export const grantOf = (key, payload) => `${b64u(Buffer.from(payload))}.${b64u(sign(null, Buffer.from(payload), key))}`;

/** The address and the grant of one call, signed now. */
export const callOf = (key, box, method, body, now, jti) =>
  ({ url: `${SITE}${pathOf(box)}`, grant: grantOf(key, payloadOf(box, method, body, Math.floor(now / 1000), jti)) });

const PKCS8_ED25519 = Buffer.from('302e020100300506032b657004220420', 'hex');

function fromSeed(seed) {
  const der = Buffer.concat([PKCS8_ED25519, seed]);
  try {
    return createPrivateKey({ key: der, format: 'der', type: 'pkcs8' });
  } finally {
    der.fill(0);
  }
}

/**
 * The city key from its file's bytes: PEM; else a 32-byte seed or a 64-byte
 * key (the seed, then the public key) as hex, base64, unpadded URL-safe base64
 * or raw bytes, the first that fits. A 64-byte key whose second half is not
 * its seed's public key is refused, since the site holds that half. Gives a
 * reason in words when no form fits, and never a byte of the file. Every
 * decoded copy is zeroed before it returns.
 */
export function keyFrom(file) {
  const latin = file.toString('latin1');
  if (/^-----BEGIN /m.test(latin)) {
    try {
      const key = createPrivateKey({ key: file, format: 'pem' });
      return key.asymmetricKeyType === 'ed25519' ? key : "the city key's PEM is not an Ed25519 key";
    } catch {
      return "the city key's PEM cannot be read";
    }
  }
  const forms = [];
  const text = /[^\x20-\x7e\t\n\v\f\r]/.test(latin) ? '' : latin.replace(/[\r\n]/g, '').trim();
  if (/^(?:[0-9A-Fa-f]{2})+$/.test(text)) forms.push(Buffer.from(text, 'hex'));
  if (text !== '' && text.length % 4 === 0 && /^[A-Za-z0-9+/]*={0,2}$/.test(text)) forms.push(Buffer.from(text, 'base64'));
  if (text.length % 4 !== 1 && /^[A-Za-z0-9_-]+$/.test(text)) forms.push(Buffer.from(text, 'base64url'));
  forms.push(Buffer.from(file));
  try {
    for (const form of forms) {
      if (form.length !== 32 && form.length !== 64) continue;
      const key = fromSeed(form.subarray(0, 32));
      const pub = createPublicKey(key).export({ format: 'der', type: 'spki' }).subarray(-32);
      if (form.length === 64 && !pub.equals(form.subarray(32))) return "the city key's second half is not its seed's public key";
      return key;
    }
    return 'the city key is in no form this command reads (PEM, or a 32-byte seed or 64-byte key as hex, base64, URL-safe base64 or raw bytes)';
  } finally {
    for (const form of forms) form.fill(0);
  }
}
