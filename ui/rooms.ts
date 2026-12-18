// The rooms' client: what an app's page imports, as
// `import { connect } from "/.webapps/rooms.js"`, to meet its other pages
// live, on this computer, on other devices and on a public name alike. One
// socket a page; every message a CloudEvent in its JSON format; binary
// messages [channel][to or from][flags][bytes], flags 1 droppable. It knows no app: what roles,
// messages and states mean is the app's.

const PROTOCOL = "webapps.rooms.v1";
const PATH = "/.webapps/rooms";
/** Bytes waiting to go, past which a droppable message isn't sent. */
const BEHIND = 16 << 10;
// Hold at most one connection's burst while waiting for encryption (indre/group).
const MAX_WRITES = 2048;
const MAX_QUEUED = 16 << 20;

/** Who a message is for: everyone else, the leader, or a member's number. */
export type To = "all" | "leader" | number;

interface Address {
  to?: To;
  channel?: number;
}

// Validate before narrowing to a byte. Zero broadcasts and 255 selects the leader.
function address({ to = "all", channel = 0 }: Address): Required<Address> {
  if (to !== "all" && to !== "leader" && (!Number.isInteger(to) || to < 1 || to > 253))
    throw new RoomsError("invalid", "to must be all, leader or a member number from 1 to 253");
  if (!Number.isInteger(channel) || channel < 0 || channel > 255)
    throw new RoomsError("invalid", "channel must be an integer from 0 to 255");
  return { to, channel };
}

export interface Member {
  n: number;
  name: string;
  role?: string;
  observer?: boolean;
  connected: boolean;
  state?: unknown;
}

export interface OpenOptions {
  participants?: number;
  observers?: number;
  /** A short code people can type to join. */
  code?: boolean;
  /**
   * Seal the room: its messages, states and bytes are encrypted with a key of
   * its own, which travels only in its links' fragments, so neither the
   * gateway, the hub nor the shell reads them. Off unless asked for: every
   * member needs the key, so an app that makes links of its own carries it
   * in their fragment (Opened.key, Rooms.key) and joins with it
   * (JoinOptions.key). Needs a page that can seal (canSeal()); a typed code
   * can't carry a key.
   */
  sealed?: boolean;
  /** Shown in list(). */
  listed?: boolean;
  /** Anyone with the room's id joins. */
  open?: boolean;
  meta?: unknown;
  /** Seconds a member who went keeps its place. */
  grace?: number;
}

export interface Opened {
  room: string;
  /** The opener's secret: it closes the room, makes its links, sets its meta. */
  owner: string;
  invite: string;
  code: string;
  /** A sealed room's key (base64url), for the fragment of a link of the app's own: never a query, never a server. */
  key?: string;
}

export interface JoinOptions {
  room?: string;
  owner?: string;
  invite?: string;
  ticket?: string;
  code?: string;
  resume?: string;
  name?: string;
  role?: string;
  observer?: boolean;
  /** A sealed room's key, from its link's fragment: kept on this page, never sent. */
  key?: string;
}

export interface Welcome {
  room: string;
  code: string;
  meta: unknown;
  leader: number;
  resume: string;
  you: Member;
  members: Member[];
}

export interface LinkOptions {
  room?: string;
  owner?: string;
  role?: string;
  name?: string;
  observer?: boolean;
  /** Seconds the link lasts. */
  ttl?: number;
  /** The page it opens: this page by default. */
  page?: string;
}

export interface Link {
  room: string;
  ticket: string;
  until: string;
  /** The page with the room and ticket in its fragment (joinFromLocation reads them). */
  url: string;
}

export interface Listed {
  room: string;
  meta?: unknown;
  players: number;
  watchers: number;
  participants: number;
  observers: number;
  open?: boolean;
  created: string;
}

export interface Message {
  from: number;
  to: string;
  channel: number;
  data: unknown;
  type: string;
  id: string;
}

export interface Bytes {
  from: number;
  channel: number;
  bytes: Uint8Array;
  /** Sent droppable: a reader behind may not have had the ones before. */
  droppable: boolean;
}

/** A WebSocket class: the page's own, or one in its place (a network simulator). */
export type WebSocketClass = new (url: string, protocols?: string | string[]) => WebSocket;

/** A failed request: the rooms' code for why, and their words. */
export class RoomsError extends Error {
  readonly code: string;
  constructor(code: string, message: string) {
    super(message);
    this.code = code;
  }
}

interface Envelope {
  specversion: string;
  type: string;
  source: string;
  id: string;
  data?: unknown;
  to?: string;
  from?: number;
  channel?: number;
  inreplyto?: string;
}

interface Pending {
  expected: string;
  resolve: (data: unknown) => void;
  reject: (err: Error) => void;
}

const replies: Record<string, string> = {
  "webapps.room.open": "webapps.room.opened",
  "webapps.room.join": "webapps.room.welcome",
  "webapps.room.link": "webapps.room.linked",
  "webapps.room.list": "webapps.room.rooms",
  "webapps.time": "webapps.time",
  "webapps.qr": "webapps.qrcode",
};

type Events = {
  message: Message;
  bytes: Bytes;
  members: { members: Member[]; leader: number };
  leader: { leader: number };
  state: { from: number; data: unknown };
  closed: { reason: string };
  /** The socket is up, or went: its close code and reason (4001: this member connected again elsewhere). */
  connection: { connected: boolean; code?: number; reason?: string };
};

// Sealed rooms. The key is AES-256-GCM: 32 random bytes, in a link's fragment
// as base64url. Each message is {sealed: base64url(iv || ciphertext)}, bytes
// iv || ciphertext, both bound to the room's id.
interface Seal {
  room: string;
  text: string;
  key: CryptoKey;
}
interface Write {
  plain: Uint8Array<ArrayBuffer>;
  size: number;
  send: (data: Uint8Array<ArrayBuffer>) => void;
}

// Pages can read several links before their sockets open. The one-use ticket
// and its room select a key even if the page copies only those two fields.
const carried = new Map<string, string>();
const linkID = (room: string, ticket: string): string => JSON.stringify([room, ticket]);

/**
 * What a browser too old for this module lacks, given by the client's build
 * for those browsers (rooms.legacy.js): AES-GCM where there is no Web Crypto,
 * and UTF-8 where there is no TextEncoder. Each is used only where the page's
 * own is missing; this module never sets them.
 */
export interface StandIns {
  subtle?: Pick<SubtleCrypto, "importKey" | "encrypt" | "decrypt">;
  encode?: (text: string) => Uint8Array<ArrayBuffer>;
  decode?: (bytes: Uint8Array) => string;
}
let standIns: StandIns = {};
export function useStandIns(s: StandIns): void {
  standIns = s;
}
const subtle = (): StandIns["subtle"] | undefined =>
  (typeof crypto !== "undefined" ? crypto.subtle : undefined) ?? standIns.subtle;
const encode = (text: string): Uint8Array<ArrayBuffer> =>
  typeof TextEncoder !== "undefined" ? new TextEncoder().encode(text) : standIns.encode!(text);
const decode = (bytes: Uint8Array): string =>
  typeof TextDecoder !== "undefined" ? new TextDecoder().decode(bytes) : standIns.decode!(bytes);
const sealable = (): boolean =>
  typeof crypto !== "undefined" &&
  typeof crypto.getRandomValues === "function" &&
  !!subtle() &&
  (typeof TextEncoder !== "undefined" || !!standIns.encode) &&
  (typeof TextDecoder !== "undefined" || !!standIns.decode) &&
  typeof location !== "undefined" &&
  location.protocol === "https:";
const toB64 = (b: Uint8Array): string => {
  let t = "";
  for (let i = 0; i < b.length; i++) t += String.fromCharCode(b[i] ?? 0);
  return btoa(t).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
};
const fromB64 = (t: string): Uint8Array<ArrayBuffer> => {
  const s = atob(t.replace(/-/g, "+").replace(/_/g, "/"));
  const b = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) b[i] = s.charCodeAt(i);
  return b;
};
const isSealed = (v: unknown): v is { sealed: string } =>
  typeof v === "object" && v !== null && typeof (v as { sealed?: unknown }).sealed === "string";

async function roomSeal(room: string, text: string): Promise<Seal> {
  if (!sealable()) throw new RoomsError("unsupported", "This page can't seal a room.");
  if (!room || !/^[A-Za-z0-9_-]{43}$/.test(text)) throw new RoomsError("invalid", "Invalid sealed room link.");
  // The algorithm as an object: Chrome before 41 takes no bare name.
  const key = await subtle()!.importKey("raw", fromB64(text), { name: "AES-GCM" }, false, ["encrypt", "decrypt"]);
  return { room, text, key };
}

async function decrypt(seal: Seal, bytes: Uint8Array<ArrayBuffer>): Promise<Uint8Array<ArrayBuffer>> {
  return new Uint8Array(await subtle()!.decrypt(
    { name: "AES-GCM", iv: bytes.subarray(0, 12), additionalData: encode(seal.room) },
    seal.key,
    bytes.subarray(12),
  ));
}

// Undefined cannot be a JSON payload. Drop unauthenticated data, including a
// member's saved state, without losing the room's other members or its leader.
async function unseal(seal: Seal, value: unknown): Promise<unknown> {
  if (!isSealed(value)) return;
  try {
    return JSON.parse(decode(await decrypt(seal, fromB64(value.sealed)))) as unknown;
  } catch {
    return;
  }
}

async function readStates(seal: Seal, members: Member[]): Promise<void> {
  for (const m of members) {
    if (m.state === undefined) continue;
    const state = await unseal(seal, m.state);
    if (state === undefined) delete m.state;
    else m.state = state;
  }
}

let seq = 0;
const nextID = (): string => `${Date.now().toString(36)}-${(++seq).toString(36)}`;

// A WebSocket bypasses the browser's encrypted channel. A page served by
// the worker uses fetch in both directions and cannot fall back on reconnect.
function controlled(): boolean {
  if (typeof navigator === "undefined" || typeof location === "undefined") return false;
  const worker = navigator.serviceWorker?.controller?.scriptURL;
  return !!worker && worker.startsWith(location.origin + "/") && /^\/sw-[\w-]{43}\.js$/.test(worker.slice(location.origin.length));
}
const wrapped = controlled() || (typeof location !== "undefined" && location.protocol === "https:" &&
  /^a[a-z2-7]{26}\./.test(location.hostname));

// Share through Home so a device can prove access even before opening
// the app for the first time. Only the root path reaches the page host.
async function homeLink(page: URL, fields: string): Promise<string> {
  const root = /^\/apps\/[a-z0-9-]+\//.exec(location.pathname)?.[0];
  if (!controlled() || page.origin !== location.origin || page.username || page.password ||
      !root || !page.pathname.startsWith(root)) throw new RoomsError("invalid", "Open this link from the same app.");
  const address = await fetch("/.webapps/home", { credentials: "omit", redirect: "error", cache: "no-store", mode: "same-origin" });
  const home = new URL(await address.text());
  if (!address.ok || home.protocol !== "https:" || !/^h[a-z2-7]{26}\./.test(home.hostname) ||
      home.host.slice(27) !== location.host.slice(27)) throw new RoomsError("unavailable", "Open WebApps again.");
  page.hash = "";
  return home.origin + "/#webapps.open=" + encodeURIComponent(page.href) + "&" + fields;
}

/** Route an app's own invitation through the receiving device's Home.
 * Local and public players keep their original URL and join protocol. */
export async function pageLink(href: string): Promise<string> {
  if (!wrapped) return href;
  const page = new URL(href, location.href);
  const fragment = page.hash.slice(1);
  const params = new URLSearchParams(fragment);
  if (!fragment || params.has("token") || params.has("launch")) throw new RoomsError("invalid", "Expected an app invitation.");
  return homeLink(page, "webapps.fragment=" + encodeURIComponent(fragment));
}

const FRAME_LIMIT = 5 << 20;

// The streaming GET starts with a random capability. Every POST carries it
// and the next batch number. Both directions frame messages with a kind
// byte and a four-byte big-endian size, independent of network chunking.
class RoomStream {
  readyState: number = WebSocket.CONNECTING;
  bufferedAmount = 0;
  onopen?: () => void;
  onclose?: (e: CloseEvent) => void;
  onmessage?: (e: MessageEvent) => void;
  #abort = new AbortController();
  #key = new Uint8Array(16);
  #next = 0;
  #writes: Uint8Array[] = [];
  #sending = false;

  constructor(url: string) {
    if (url !== "wss://" + location.host + PATH)
      throw new RoomsError("unsupported", "Only this app's rooms are available.");
    void this.#read().catch(() => this.close(1006));
  }

  #request(init: RequestInit): Promise<Response> {
    if (!controlled()) throw new RoomsError("disconnected", "The secure connection ended.");
    return fetch(PATH, { ...init, signal: this.#abort.signal, mode: "same-origin", credentials: "omit",
      redirect: "error", cache: "no-store" });
  }

  async #read(): Promise<void> {
    const res = await this.#request({ headers: { Accept: "application/octet-stream" } });
    if (res.status !== 200 || !res.body || res.headers.get("Content-Type") !== "application/octet-stream")
      return this.close(1006);
    const reader = res.body.getReader();
    let chunk: Uint8Array = new Uint8Array();
    const take = async (n: number): Promise<Uint8Array<ArrayBuffer>> => {
      const out = new Uint8Array(n);
      for (let i = 0; i < n;) {
        if (!chunk.length) {
          const part = await reader.read();
          if (part.done) throw new Error("stream ended");
          chunk = part.value;
        }
        const count = Math.min(n - i, chunk.length);
        out.set(chunk.subarray(0, count), i);
        chunk = chunk.subarray(count);
        i += count;
      }
      return out;
    };
    try {
      while (!this.#abort.signal.aborted) {
        const head = await take(5);
        const kind = head[0], length = new DataView(head.buffer).getUint32(1);
        if (length > FRAME_LIMIT) return this.close(1009);
        const body = await take(length);
        if (this.#abort.signal.aborted) return;
        if (this.readyState === WebSocket.CONNECTING) {
          if (kind !== 0 || length !== this.#key.length) return this.close(1002);
          this.#key = body;
          this.readyState = WebSocket.OPEN;
          this.onopen?.();
        } else if (kind === 1 || kind === 2) {
          this.onmessage?.(new MessageEvent("message", { data: kind === 1 ? decode(body) : body.buffer }));
        } else if (kind === 3 && length >= 2) {
          return this.close(new DataView(body.buffer).getUint16(0), decode(body.subarray(2)));
        } else if (kind === 4 && !length) {
          this.#queue(kind, body);
        } else {
          return this.close(1002);
        }
      }
    } finally {
      await reader.cancel();
    }
  }

  send(data: string | Uint8Array): void {
    if (typeof data === "string") this.#queue(1, encode(data));
    else this.#queue(2, data);
  }

  #queue(kind: number, body: Uint8Array): void {
    const size = body.length + 5;
    if (body.length > FRAME_LIMIT || this.#writes.length >= MAX_WRITES || this.bufferedAmount + size > MAX_QUEUED)
      throw new RoomsError("unavailable", "Too many room messages are waiting.");
    const frame = new Uint8Array(size);
    frame[0] = kind;
    new DataView(frame.buffer).setUint32(1, body.length);
    frame.set(body, 5);
    this.#writes.push(frame);
    this.bufferedAmount += size;
    if (!this.#sending) {
      this.#sending = true;
      void Promise.resolve().then(() => this.#send()).catch(() => this.close(1006));
    }
  }

  async #send(): Promise<void> {
    while (this.#writes.length) {
      let size = 0, count = 0;
      for (const frame of this.#writes) {
        if (count === 128 || size + frame.length > 8 << 20) break;
        size += frame.length;
        count++;
      }
      const body = new Uint8Array(20 + size);
      body.set(this.#key);
      new DataView(body.buffer).setUint32(16, this.#next++);
      let pos = 20;
      for (const frame of this.#writes.splice(0, count)) {
        body.set(frame, pos);
        pos += frame.length;
      }
      const r = await this.#request({ method: "POST", headers: { "Content-Type": "application/octet-stream" }, body });
      if (r.status !== 204) return this.close(1006);
      if (this.#abort.signal.aborted) return;
      this.bufferedAmount -= size;
    }
    this.#sending = false;
  }

  close(code: number, reason = ""): void {
    if (this.#abort.signal.aborted) return;
    this.readyState = WebSocket.CLOSED;
    this.#abort.abort();
    this.#writes.length = 0;
    this.bufferedAmount = 0;
    this.onclose?.(new CloseEvent("close", { code, reason }));
  }
}

/** The rooms of this page's app, on one socket. */
export class Rooms {
  #url: string;
  #WS: WebSocketClass;
  // A public home has its own server namespace, separate from every app it frames.
  #source = "/apps/" + (location.pathname === "/" ? "home:" + location.host : location.pathname.split("/")[2]) + "/rooms";
  #ws: WebSocket | RoomStream | null = null;
  #pending = new Map<string, Pending>();
  #handlers = new Map<keyof Events, Set<(e: never) => void>>();
  #rejoin: JoinOptions | null = null;
  #ended = false;
  #reconnect = 0;
  #tries = 0;
  #opened = new Map<string, Seal>(); // the opener can issue tickets before joining
  #active: Seal | null = null;
  #joining = false;
  #out: Write[] = [];
  #queued = 0;
  #in: Promise<unknown> = Promise.resolve(); // what is heard while sealed, in order

  /** This page's place, once joined. */
  you: Member | null = null;
  room = "";
  leader = 0;
  members: Member[] = [];

  constructor(url: string, WS: WebSocketClass = WebSocket) {
    this.#url = url;
    this.#WS = WS;
  }

  /** Whether this page leads its room. */
  get leading(): boolean {
    return this.you !== null && this.leader === this.you.n;
  }

  /** Calls fn on each event of type; what it returns stops that. */
  on<K extends keyof Events>(type: K, fn: (e: Events[K]) => void): () => void {
    let set = this.#handlers.get(type);
    if (!set) this.#handlers.set(type, (set = new Set()));
    set.add(fn);
    return () => set.delete(fn);
  }

  #emit<K extends keyof Events>(type: K, e: Events[K]): void {
    for (const fn of this.#handlers.get(type) ?? []) {
      try {
        (fn as (e: Events[K]) => void)(e);
      } catch (err) {
        // Report listener errors without interrupting other listeners or socket cleanup.
        setTimeout(() => { throw err; }, 0);
      }
    }
  }

  /** Opens the socket: resolves once it is open. */
  start(): Promise<void> {
    if (this.#ended || this.#ws) return Promise.reject(new RoomsError("unavailable", "this socket can't be started"));
    return new Promise((resolve, reject) => {
      const ws = wrapped ? new RoomStream(this.#url) : new this.#WS(this.#url, PROTOCOL);
      this.#ws = ws;
      if (!(ws instanceof RoomStream)) ws.binaryType = "arraybuffer";
      let opened = false;
      ws.onopen = () => {
        if (this.#ended) return;
        opened = true;
        this.#tries = 0;
        this.#emit("connection", { connected: true });
        resolve();
      };
      ws.onmessage = (ev: MessageEvent) => this.#heard(ev.data);
      ws.onclose = (ev: CloseEvent) => {
        this.#ws = null;
        if (!opened) {
          reject(new RoomsError("unreachable", "the rooms can't be reached"));
          return;
        }
        this.#lost(ev.code, ev.reason);
      };
    });
  }

  // Leaving a room or losing a socket releases even writes behind a stalled
  // encryption. A reconnect keeps the key, never the writes.
  #resetWrites(seal: Seal | null): void {
    this.#active = seal;
    this.#out.length = 0;
    this.#queued = 0;
  }

  #encrypt(seal: Seal, plain: Uint8Array, send: Write["send"], binary = false): boolean {
    const ws = this.#ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) throw new RoomsError("disconnected", "not connected");
    const sealed = plain.length + 12 + 16; // IV and authentication tag
    const size = binary ? 3 + sealed : Math.ceil(sealed * 4 / 3);
    if (this.#out.length >= MAX_WRITES || this.#queued + size > MAX_QUEUED) return false;
    this.#queued += size;
    this.#out.push({ size, plain: new Uint8Array(plain), send });
    if (this.#out.length === 1) void this.#flush(ws, seal);
    return true;
  }

  async #flush(ws: WebSocket | RoomStream, seal: Seal): Promise<void> {
    while (this.#out.length) {
      const write = this.#out[0]!;
      try {
        const iv = crypto.getRandomValues(new Uint8Array(12));
        const ct = new Uint8Array(await subtle()!.encrypt(
          { name: "AES-GCM", iv, additionalData: encode(seal.room) }, seal.key, write.plain,
        ));
        if (write !== this.#out[0]) return;
        const out = new Uint8Array(12 + ct.length);
        out.set(iv);
        out.set(ct, 12);
        if (ws.readyState === WebSocket.OPEN) write.send(out);
      } catch {
        // Skip this write. Never send the plaintext or stall later writes.
      }
      if (write !== this.#out[0]) return;
      this.#out.shift();
      this.#queued -= write.size;
    }
  }

  /** Whether this room's messages are sealed on this page. */
  get sealed(): boolean {
    return this.#active !== null;
  }

  #heard(raw: unknown): void {
    if (this.#ended) return;
    const seal = this.#active;
    if (raw instanceof ArrayBuffer) {
      if (this.#joining && !this.room) return;
      const b: Uint8Array<ArrayBuffer> = new Uint8Array(raw);
      if (b.length < 3) return;
      const head = { channel: b[0] ?? 0, from: b[1] ?? 0, droppable: ((b[2] ?? 0) & 1) === 1 };
      if (!seal) {
        this.#emit("bytes", { ...head, bytes: b.subarray(3) });
        return;
      }
      this.#in = this.#in.then(async () => {
        const bytes = await decrypt(seal, b.subarray(3));
        if (seal === this.#active) this.#emit("bytes", { ...head, bytes });
      }).catch(() => undefined);
      return;
    }
    let e: Envelope;
    try {
      e = JSON.parse(String(raw)) as Envelope;
    } catch {
      return;
    }
    const waiting = e.inreplyto === undefined ? undefined : this.#pending.get(e.inreplyto);
    if (waiting && e.inreplyto !== undefined && e.source === this.#source
        && (e.type === waiting.expected || e.type === "webapps.room.error")) {
      this.#pending.delete(e.inreplyto);
      if (e.type === "webapps.room.error") {
        const d = (e.data ?? {}) as { code?: string; message?: string };
        waiting.reject(new RoomsError(d.code ?? "error", d.message ?? "refused"));
      } else {
        waiting.resolve(e.data);
      }
      return;
    }
    if (this.#joining && !this.room) return;
    if (seal) {
      this.#in = this.#in.then(() => this.#dispatch(e, seal)).catch(() => undefined);
      return;
    }
    void this.#dispatch(e, null);
  }

  async #dispatch(e: Envelope, seal: Seal | null): Promise<void> {
    if (seal) {
      if (e.type === "webapps.room.message" || e.type === "webapps.room.state") {
        const data = await unseal(seal, e.data);
        if (data === undefined) return;
        e.data = data;
      } else if (e.type === "webapps.room.members") {
        const d = (e.data ?? {}) as { members?: Member[] };
        await readStates(seal, d.members ?? []);
      }
      if (seal !== this.#active) return;
    }
    const d = (e.data ?? {}) as Record<string, unknown>;
    switch (e.type) {
      case "webapps.room.message":
        this.#emit("message", {
          from: e.from ?? 0,
          to: e.to ?? "all",
          channel: e.channel ?? 0,
          data: e.data,
          type: e.type,
          id: e.id,
        });
        break;
      case "webapps.room.members":
        this.members = (d["members"] as Member[] | undefined) ?? [];
        this.leader = Number(d["leader"] ?? 0);
        if (this.you) this.you = this.members.find((m) => m.n === this.you?.n) ?? this.you;
        this.#emit("members", { members: this.members, leader: this.leader });
        break;
      case "webapps.room.leader":
        this.leader = Number(d["leader"] ?? 0);
        this.#emit("leader", { leader: this.leader });
        break;
      case "webapps.room.state": {
        const member = this.members.find((m) => m.n === e.from);
        if (member) member.state = e.data;
        if (this.you && this.you.n === e.from) this.you.state = e.data;
        this.#emit("state", { from: e.from ?? 0, data: e.data });
        break;
      }
      case "webapps.room.closed":
        this.#closed(String(d["reason"] ?? ""));
        break;
    }
  }

  #closed(reason: string): void {
    if (this.#ended) return;
    this.end();
    this.#emit("closed", { reason });
  }

  // The socket went: every request fails, and unless the room ended or the
  // page left, it connects again and takes its place back.
  #lost(code: number, reason: string): void {
    this.#ws = null;
    // An old socket's pending decryptions must never deliver controls into
    // the resumed session. Keep the key, but give the next socket a new identity.
    this.#resetWrites(this.#active && { ...this.#active });
    for (const p of this.#pending.values()) p.reject(new RoomsError("disconnected", reason || "the connection went"));
    this.#pending.clear();
    if (code === 4001 || code === 4002 || code === 1008) this.#clearRoom();
    this.#emit("connection", { connected: false, code, reason });
    if (code === 4002) this.#closed(reason || "ended");
    if (this.#ended || code === 4001 || code === 1008) return;
    const wait = Math.min(10_000, 250 * 2 ** this.#tries++);
    this.#reconnect = setTimeout(() => {
      if (this.#ended || this.#ws) return;
      this.start()
        .then(async () => {
          const again = this.#rejoin;
          if (again) await this.join(again).catch(() => {
            if (this.#ws) this.#closed("expired");
          });
        })
        .catch(() => this.#lost(1006, ""));
    }, wait);
  }

  #send(type: string, data?: unknown, ext: Partial<Envelope> = {}): string {
    const ws = this.#ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) throw new RoomsError("disconnected", "not connected");
    const e: Envelope = { specversion: "1.0", type, source: location.pathname, id: nextID(), ...ext };
    if (data !== undefined) e.data = data;
    ws.send(JSON.stringify(e));
    return e.id;
  }

  #ask<T>(type: string, data?: unknown): Promise<T> {
    return new Promise((resolve, reject) => {
      try {
        const id = this.#send(type, data);
        this.#pending.set(id, { expected: replies[type] ?? "webapps.room.ok", resolve: (d) => resolve(d as T), reject });
      } catch (err) {
        reject(err as Error);
      }
    });
  }

  /** Opens a room; join it (with its owner) to be in it. */
  async open(o: OpenOptions = {}): Promise<Opened> {
    const { sealed, ...rest } = o;
    if (sealed && (o.code || !sealable()))
      throw new RoomsError("unsupported", o.code ? "A room with a typed code can't be sealed." : "This page can't seal a room.");
    const opened = await this.#ask<Opened>("webapps.room.open", rest);
    const seal = sealed ? await roomSeal(opened.room, toB64(crypto.getRandomValues(new Uint8Array(32)))) : null;
    if (this.#ended) throw new RoomsError("closed", "the room closed");
    if (seal) this.#opened.set(opened.room, seal);
    else this.#opened.delete(opened.room);
    if (!this.room && !this.#joining) this.#resetWrites(seal);
    return seal ? { ...opened, key: seal.text } : opened;
  }

  /** This room's key while it is sealed on this page ("" if not): for a link of the app's own, in its fragment. */
  get key(): string {
    return this.#active?.text ?? "";
  }

  #sealFor(room: string): Seal | null {
    return this.#active?.room === room ? this.#active : this.#opened.get(room) ?? null;
  }

  /** Joins a room: one a socket. */
  async join(o: JoinOptions): Promise<Welcome> {
    if (this.#joining) throw new RoomsError("unavailable", "a join is in progress");
    const { key, ...ask } = o; // the key stays here
    const link = o.room && o.ticket ? linkID(o.room, o.ticket) : "";
    const text = key ?? carried.get(link);
    const ws = this.#ws;
    this.#joining = true;
    try {
      const room = o.room ?? "";
      const seal = text === undefined ? this.#sealFor(room) : await roomSeal(room, text);
      if (seal && o.code) throw new RoomsError("unsupported", "A room with a typed code can't be sealed.");
      if (this.#ended || ws !== this.#ws) throw new RoomsError("closed", "the room closed");
      const w = await this.#ask<Welcome>("webapps.room.join", ask);
      if (this.#ended || ws !== this.#ws) throw new RoomsError("closed", "the room closed");
      if (seal && w.room !== seal.room) {
        this.end();
        throw new RoomsError("invalid", "the sealed room does not match the link");
      }
      carried.delete(link);
      this.#resetWrites(seal);
      this.#opened.delete(w.room);
      this.room = w.room;
      // Coming back is as this member, whatever it first joined with.
      this.#rejoin = { room: w.room, resume: w.resume };
      if (seal) {
        this.#in = readStates(seal, [w.you, ...w.members]);
        await this.#in;
        if (seal !== this.#active || ws !== this.#ws) throw new RoomsError("closed", "the room closed");
      }
      this.you = w.you;
      this.leader = w.leader;
      this.members = w.members;
      return w;
    } finally {
      this.#joining = false;
    }
  }

  #publish(type: string, data: unknown, ext: Partial<Envelope> = {}): void {
    if (this.#joining) throw new RoomsError("unavailable", "a join is in progress");
    if (!this.#active) {
      this.#send(type, data, ext);
      return;
    }
    if (!this.#encrypt(this.#active, encode(JSON.stringify(data)), bytes => this.#send(type, { sealed: toB64(bytes) }, ext)))
      throw new RoomsError("unavailable", "too many messages waiting for encryption");
  }

  /** A message to everyone else, the leader or one member, as JSON. */
  send(data: unknown, o: Address = {}): void {
    const { to, channel } = address(o);
    const ext: Partial<Envelope> = {};
    if (to !== "all") ext.to = String(to);
    if (channel) ext.channel = channel;
    this.#publish("webapps.room.send", data, ext);
  }

  /**
   * Bytes to everyone else, the leader or one member, as they are. Droppable
   * ones (a stream's, which the next replaces) are left out for a reader
   * already behind, and not sent while this socket is: it says whether it sent.
   */
  sendBytes(bytes: Uint8Array, o: Address & { droppable?: boolean } = {}): boolean {
    const { to, channel } = address(o);
    const ws = this.#ws;
    if (this.#joining || !ws || ws.readyState !== WebSocket.OPEN) return false;
    if (o.droppable && this.buffered > BEHIND) return false;
    const head = [channel, to === "leader" ? 255 : to === "all" ? 0 : to, o.droppable ? 1 : 0];
    const frameOf = (body: Uint8Array): Uint8Array<ArrayBuffer> => {
      const frame = new Uint8Array(body.length + 3);
      frame.set(head);
      frame.set(body, 3);
      return frame;
    };
    if (this.#active) return this.#encrypt(this.#active, bytes, data => ws.send(frameOf(data)), true);
    ws.send(frameOf(bytes));
    return true;
  }

  /** Bytes waiting on the socket, including payloads still being encrypted. */
  get buffered(): number {
    return (this.#ws?.bufferedAmount ?? 0) + this.#queued;
  }

  /** This member's state: everyone hears it, and members() shows it. */
  state(data: unknown): void {
    this.#publish("webapps.room.state", data);
  }

  /** A link that joins the room once, as the role given: the opener's or the leader's to make. */
  async link(o: LinkOptions = {}): Promise<Link> {
    const { page, ...rest } = o;
    const room = o.owner ? o.room ?? "" : this.room;
    const seal = this.#sealFor(room);
    const base = new URL(page ?? location.pathname + location.search, location.href);
    if (seal && base.origin !== location.origin)
      throw new RoomsError("invalid", "A sealed link must open this app's own page.");
    const l = await this.#ask<{ room: string; ticket: string; until: string }>("webapps.room.link", rest);
    if (l.room !== room || seal !== this.#sealFor(room))
      throw new RoomsError("invalid", "the room changed while making this link");
    base.hash =
      `webapps.room=${encodeURIComponent(l.room)}&webapps.ticket=${encodeURIComponent(l.ticket)}` +
      (seal ? `&webapps.key=${seal.text}` : "");
    return { ...l, url: wrapped ? await homeLink(base, base.hash.slice(1)) : base.href };
  }

  /** A QR code of a link of this app's own, as a PNG data URL. */
  async qr(text: string): Promise<string> {
    // QR rendering is a server call. A sealed link must be drawn on the page.
    const url = new URL(text, location.href);
    const keyed = [url.hash, url.search].some(part => {
      const fields = new URLSearchParams(part.slice(1));
      return fields.has("webapps.fragment") || fields.has("webapps.key") || fields.has("join.key") || /^[A-Za-z0-9_-]{43}$/.test(fields.get("key") ?? "");
    });
    const includesKey = (key: string): boolean => key !== "" && text.indexOf(key) !== -1;
    if (keyed || includesKey(this.key) || Array.from(this.#opened.values()).some(s => includesKey(s.text)))
      throw new RoomsError("unsupported", "Draw a sealed link's QR code on the page.");
    const d = await this.#ask<{ qr: string }>("webapps.qr", { text });
    return d.qr;
  }

  /** The rooms' clock: its time in ms since the epoch, and the round trip it was read over. */
  async time(): Promise<{ time: number; rtt: number }> {
    const sent = performance.now();
    const d = await this.#ask<{ time: number }>("webapps.time");
    const rtt = performance.now() - sent;
    return { time: d.time + rtt / 2, rtt };
  }

  /** The app's listed rooms, newest first. */
  async list(): Promise<Listed[]> {
    const d = await this.#ask<{ rooms: Listed[] }>("webapps.room.list");
    return d.rooms;
  }

  /** Sets a room's meta: its opener (with owner) or its leader. */
  async meta(meta: unknown, o: { room?: string; owner?: string } = {}): Promise<void> {
    await this.#ask("webapps.room.meta", { ...o, meta });
  }

  /** Ends a room: its opener's. */
  async close(room: string, owner: string): Promise<void> {
    await this.#ask("webapps.room.close", { room, owner });
    this.#opened.delete(room);
    if (this.room === room || this.#active?.room === room) this.#clearRoom();
  }

  /** Leaves the room this page is in. */
  async leave(): Promise<void> {
    await this.#ask("webapps.room.leave");
    this.#clearRoom();
  }

  #clearRoom(): void {
    this.#resetWrites(null);
    this.#rejoin = null;
    this.you = null;
    this.room = "";
    this.members = [];
    this.leader = 0;
  }

  /** Closes the socket for good. */
  end(): void {
    if (this.#ended) return;
    this.#ended = true;
    clearTimeout(this.#reconnect);
    this.#opened.clear();
    this.#clearRoom();
    this.#ws?.close(1000);
  }
}

/** Whether this page can seal a room: a secure page (https) with Web Crypto, or the old phones' stand-ins. */
export function canSeal(): boolean {
  return sealable();
}

/** Connect to this app's rooms with the same transport security as the page. */
export async function connect(o: { WebSocket?: WebSocketClass } = {}): Promise<Rooms> {
  if (location.protocol !== "http:" && location.protocol !== "https:")
    throw new RoomsError("unsupported", "rooms need an HTTP or HTTPS page");
  const url = new URL(PATH, location.origin);
  url.protocol = location.protocol === "https:" ? "wss:" : "ws:";
  const r = new Rooms(url.href, o.WebSocket);
  await r.start();
  return r;
}

/** The room and ticket a link (Rooms.link) put in this page's address, taken out of it. */
export function joinFromLocation(): { room: string; ticket: string } | null {
  const h = new URLSearchParams(location.hash.slice(1));
  const room = h.get("webapps.room");
  const ticket = h.get("webapps.ticket");
  if (!room || !ticket) return null;
  const key = h.get("webapps.key");
  if (key !== null) carried.set(linkID(room, ticket), key);
  h.delete("webapps.room");
  h.delete("webapps.ticket");
  h.delete("webapps.key");
  const rest = h.toString();
  history.replaceState(history.state, "", location.pathname + location.search + (rest ? `#${rest}` : ""));
  return { room, ticket };
}
