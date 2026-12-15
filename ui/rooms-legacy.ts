// rooms.legacy.js: the rooms' client (rooms.ts) for browsers too old to import
// rooms.js: iOS 9 to 10.3's Safari, Chrome 38 to 60, Firefox 45 to 59. A
// classic script, which sets window.webappsRooms to rooms.ts's exports:
//
//   <script src="/.webapps/rooms.legacy.js"></script>
//   <script>webappsRooms.connect().then(function (rooms) { … });</script>
//
// It brings what those browsers lack: the few newer calls the client makes
// (legacy-standins.ts), UTF-8 where there is no TextEncoder, and AES-GCM where
// there is no Web Crypto, so they can join a sealed room by its link too. The AES-GCM is noble-ciphers (audited by Cure53
// in 2024). It is JavaScript, so it isn't proof against timing attacks the way
// a browser's own is; it is used only where the browser has none of its own.
import "./legacy-standins.ts"; // first: the AES-GCM below calls them
import { gcm } from "@noble/ciphers/aes.js";
import * as rooms from "./rooms.ts";

type Key = { raw: Uint8Array };

const bytesOf = (b: BufferSource): Uint8Array =>
  b instanceof ArrayBuffer ? new Uint8Array(b) : new Uint8Array(b.buffer, b.byteOffset, b.byteLength);
/** A copy in an ArrayBuffer of its own, as Web Crypto returns. */
const own = (u: Uint8Array): ArrayBuffer => {
  const c = new Uint8Array(u.length);
  c.set(u);
  return c.buffer;
};
const aesGcm = (alg: AesGcmParams, key: CryptoKey) =>
  gcm(
    (key as unknown as Key).raw,
    bytesOf(alg.iv),
    alg.additionalData === undefined ? undefined : bytesOf(alg.additionalData),
  );

/** AES-256-GCM in Web Crypto's shape, for raw keys: all the client asks of it. */
export const subtle = {
  importKey: (_format: string, raw: BufferSource) =>
    Promise.resolve({ raw: new Uint8Array(bytesOf(raw)) } as unknown as CryptoKey),
  encrypt: (alg: AesGcmParams, key: CryptoKey, data: BufferSource) =>
    new Promise<ArrayBuffer>((resolve) => resolve(own(aesGcm(alg, key).encrypt(bytesOf(data))))),
  decrypt: (alg: AesGcmParams, key: CryptoKey, data: BufferSource) =>
    new Promise<ArrayBuffer>((resolve) => resolve(own(aesGcm(alg, key).decrypt(bytesOf(data))))),
} as unknown as NonNullable<rooms.StandIns["subtle"]>;

/** UTF-8, as TextEncoder writes it: a lone surrogate becomes U+FFFD. */
export function encodeUtf8(text: string): Uint8Array<ArrayBuffer> {
  const out: number[] = [];
  for (let i = 0; i < text.length; i++) {
    let c = text.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff && i + 1 < text.length) {
      const d = text.charCodeAt(i + 1);
      if (d >= 0xdc00 && d <= 0xdfff) {
        c = 0x10000 + ((c - 0xd800) << 10) + (d - 0xdc00);
        i++;
      } else c = 0xfffd;
    } else if (c >= 0xd800 && c <= 0xdfff) c = 0xfffd;
    if (c < 0x80) out.push(c);
    else if (c < 0x800) out.push(0xc0 | (c >> 6), 0x80 | (c & 63));
    else if (c < 0x10000) out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
    else out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 63), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
  }
  return new Uint8Array(out);
}

/** UTF-8 back to text, as TextDecoder reads it: each malformed sequence becomes U+FFFD. */
export function decodeUtf8(b: Uint8Array): string {
  const units: number[] = [];
  let text = "";
  const flush = () => {
    text += String.fromCharCode.apply(null, units);
    units.length = 0;
  };
  for (let i = 0; i < b.length; ) {
    const c = b[i]!;
    let need = 0;
    let cp = 0;
    let min = 0;
    if (c < 0x80) {
      cp = c;
    } else if (c >= 0xc2 && c <= 0xdf) {
      need = 1;
      cp = c & 0x1f;
      min = 0x80;
    } else if (c >= 0xe0 && c <= 0xef) {
      need = 2;
      cp = c & 0x0f;
      min = 0x800;
    } else if (c >= 0xf0 && c <= 0xf4) {
      need = 3;
      cp = c & 0x07;
      min = 0x10000;
    } else {
      units.push(0xfffd);
      i++;
      continue;
    }
    let j = 1;
    for (; j <= need; j++) {
      const n = b[i + j];
      if (n === undefined || (n & 0xc0) !== 0x80) break;
      // The second byte's range, as the encoding's rules narrow it.
      if (j === 1) {
        if (c === 0xe0 && n < 0xa0) break;
        if (c === 0xed && n > 0x9f) break;
        if (c === 0xf0 && n < 0x90) break;
        if (c === 0xf4 && n > 0x8f) break;
      }
      cp = (cp << 6) | (n & 0x3f);
    }
    if (j <= need || cp < min) {
      units.push(0xfffd);
      i += Math.max(1, j);
      continue;
    }
    i += need + 1;
    if (cp >= 0x10000) {
      cp -= 0x10000;
      units.push(0xd800 + (cp >> 10), 0xdc00 + (cp & 0x3ff));
    } else units.push(cp);
    if (units.length > 4096) flush();
  }
  flush();
  return text;
}

rooms.useStandIns({ subtle, encode: encodeUtf8, decode: decodeUtf8 });
(window as unknown as { webappsRooms: typeof rooms }).webappsRooms = rooms;
