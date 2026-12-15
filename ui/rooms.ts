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

let seq = 0;
const nextID = (): string => `${Date.now().toString(36)}-${(++seq).toString(36)}`;

/** The rooms of this page's app, on one socket. */
export class Rooms {
  #url: string;
  #WS: WebSocketClass;
  #source = "/apps/" + location.pathname.split("/")[2] + "/rooms";
  #ws: WebSocket | null = null;
  #pending = new Map<string, Pending>();
  #handlers = new Map<keyof Events, Set<(e: never) => void>>();
  #rejoin: JoinOptions | null = null;
  #ended = false;
  #reconnect = 0;
  #tries = 0;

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
      const ws = new this.#WS(this.#url, PROTOCOL);
      this.#ws = ws;
      ws.binaryType = "arraybuffer";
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

  #heard(raw: unknown): void {
    if (this.#ended) return;
    if (raw instanceof ArrayBuffer) {
      const b = new Uint8Array(raw);
      if (b.length >= 3)
        this.#emit("bytes", {
          channel: b[0] ?? 0,
          from: b[1] ?? 0,
          droppable: ((b[2] ?? 0) & 1) === 1,
          bytes: b.subarray(3),
        });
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
  open(o: OpenOptions = {}): Promise<Opened> {
    return this.#ask("webapps.room.open", o);
  }

  /** Joins a room: one a socket. */
  async join(o: JoinOptions): Promise<Welcome> {
    const w = await this.#ask<Welcome>("webapps.room.join", o);
    if (this.#ended) throw new RoomsError("closed", "the room closed");
    this.you = w.you;
    this.room = w.room;
    this.leader = w.leader;
    this.members = w.members;
    // Coming back is as this member, whatever it first joined with.
    this.#rejoin = { room: w.room, resume: w.resume };
    return w;
  }

  /** A message to everyone else, the leader or one member, as JSON. */
  send(data: unknown, o: Address = {}): void {
    const { to, channel } = address(o);
    const ext: Partial<Envelope> = {};
    if (to !== "all") ext.to = String(to);
    if (channel) ext.channel = channel;
    this.#send("webapps.room.send", data, ext);
  }

  /**
   * Bytes to everyone else, the leader or one member, as they are. Droppable
   * ones (a stream's, which the next replaces) are left out for a reader
   * already behind, and not sent while this socket is: it says whether it sent.
   */
  sendBytes(bytes: Uint8Array, o: Address & { droppable?: boolean } = {}): boolean {
    const { to, channel } = address(o);
    const ws = this.#ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) return false;
    if (o.droppable && ws.bufferedAmount > BEHIND) return false;
    const frame = new Uint8Array(bytes.length + 3);
    frame[0] = channel;
    frame[1] = to === "leader" ? 255 : to === "all" ? 0 : to;
    frame[2] = o.droppable ? 1 : 0;
    frame.set(bytes, 3);
    ws.send(frame);
    return true;
  }

  /** The bytes this socket has yet to send. */
  get buffered(): number {
    return this.#ws?.bufferedAmount ?? 0;
  }

  /** This member's state: everyone hears it, and members() shows it. */
  state(data: unknown): void {
    this.#send("webapps.room.state", data);
  }

  /** A link that joins the room once, as the role given: the opener's or the leader's to make. */
  async link(o: LinkOptions = {}): Promise<Link> {
    const { page, ...rest } = o;
    const l = await this.#ask<{ room: string; ticket: string; until: string }>("webapps.room.link", rest);
    const base = new URL(page ?? location.pathname + location.search, location.href);
    base.hash = `webapps.room=${encodeURIComponent(l.room)}&webapps.ticket=${encodeURIComponent(l.ticket)}`;
    return { ...l, url: base.href };
  }

  /** A QR code of a link of this app's own, as a PNG data URL. */
  async qr(text: string): Promise<string> {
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
    if (this.room === room) this.#clearRoom();
  }

  /** Leaves the room this page is in. */
  async leave(): Promise<void> {
    await this.#ask("webapps.room.leave");
    this.#clearRoom();
  }

  #clearRoom(): void {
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
    this.#clearRoom();
    this.#ws?.close(1000);
  }
}

/** Connects this page to its app's rooms: by the page's WebSocket, or WS. */
export async function connect(o: { WebSocket?: WebSocketClass } = {}): Promise<Rooms> {
  const url = new URL(PATH, location.href);
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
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
  h.delete("webapps.room");
  h.delete("webapps.ticket");
  const rest = h.toString();
  history.replaceState(history.state, "", location.pathname + location.search + (rest ? `#${rest}` : ""));
  return { room, ticket };
}
