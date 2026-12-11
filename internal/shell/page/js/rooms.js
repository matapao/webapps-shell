// The rooms' client: what an app's page imports, as
// `import { connect } from "/.webapps/rooms.js"`, to meet its other pages
// live, on this computer, on other devices and on a public name alike. One
// socket a page; every message a CloudEvent in its JSON format; binary
// messages [channel][to or from][bytes]. It knows no app: what roles,
// messages and states mean is the app's.
const PROTOCOL = "webapps.rooms.v1";
const PATH = "/.webapps/rooms";
/** A failed request: the rooms' code for why, and their words. */
export class RoomsError extends Error {
    code;
    constructor(code, message) {
        super(message);
        this.code = code;
    }
}
let seq = 0;
const nextID = () => `${Date.now().toString(36)}-${(++seq).toString(36)}`;
/** The rooms of this page's app, on one socket. */
export class Rooms {
    #url;
    #ws = null;
    #pending = new Map();
    #handlers = new Map();
    #rejoin = null;
    #ended = false;
    #tries = 0;
    /** This page's place, once joined. */
    you = null;
    room = "";
    leader = 0;
    members = [];
    constructor(url) {
        this.#url = url;
    }
    /** Whether this page leads its room. */
    get leading() {
        return this.you !== null && this.leader === this.you.n;
    }
    /** Calls fn on each event of type; what it returns stops that. */
    on(type, fn) {
        let set = this.#handlers.get(type);
        if (!set)
            this.#handlers.set(type, (set = new Set()));
        set.add(fn);
        return () => set.delete(fn);
    }
    #emit(type, e) {
        for (const fn of this.#handlers.get(type) ?? [])
            fn(e);
    }
    /** Opens the socket: resolves once it is open. */
    start() {
        return new Promise((resolve, reject) => {
            const ws = new WebSocket(this.#url, PROTOCOL);
            ws.binaryType = "arraybuffer";
            let opened = false;
            ws.onopen = () => {
                opened = true;
                this.#tries = 0;
                this.#ws = ws;
                this.#emit("connection", { connected: true });
                resolve();
            };
            ws.onmessage = (ev) => this.#heard(ev.data);
            ws.onclose = (ev) => {
                if (!opened) {
                    reject(new RoomsError("unreachable", "the rooms can't be reached"));
                    return;
                }
                this.#lost(ev.code, ev.reason);
            };
        });
    }
    #heard(raw) {
        if (raw instanceof ArrayBuffer) {
            const b = new Uint8Array(raw);
            if (b.length >= 2)
                this.#emit("bytes", { channel: b[0] ?? 0, from: b[1] ?? 0, bytes: b.subarray(2) });
            return;
        }
        let e;
        try {
            e = JSON.parse(String(raw));
        }
        catch {
            return;
        }
        const waiting = e.inreplyto === undefined ? undefined : this.#pending.get(e.inreplyto);
        if (waiting && e.inreplyto !== undefined) {
            this.#pending.delete(e.inreplyto);
            if (e.type === "webapps.room.error") {
                const d = (e.data ?? {});
                waiting.reject(new RoomsError(d.code ?? "error", d.message ?? "refused"));
            }
            else {
                waiting.resolve(e.data);
            }
            return;
        }
        const d = (e.data ?? {});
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
                this.members = d["members"] ?? [];
                this.leader = Number(d["leader"] ?? 0);
                this.#emit("members", { members: this.members, leader: this.leader });
                break;
            case "webapps.room.leader":
                this.leader = Number(d["leader"] ?? 0);
                this.#emit("leader", { leader: this.leader });
                break;
            case "webapps.room.state":
                this.#emit("state", { from: e.from ?? 0, data: e.data });
                break;
            case "webapps.room.closed":
                this.#rejoin = null;
                this.#emit("closed", { reason: String(d["reason"] ?? "") });
                break;
        }
    }
    // The socket went: every request fails, and unless the room ended or the
    // page left, it connects again and takes its place back.
    #lost(code, reason) {
        this.#ws = null;
        for (const p of this.#pending.values())
            p.reject(new RoomsError("disconnected", reason || "the connection went"));
        this.#pending.clear();
        this.#emit("connection", { connected: false, code, reason });
        if (code === 4002) {
            this.#rejoin = null;
            this.#emit("closed", { reason: reason || "ended" });
        }
        if (this.#ended || code === 4001 || code === 1008)
            return;
        const wait = Math.min(10_000, 250 * 2 ** this.#tries++);
        setTimeout(() => {
            this.start()
                .then(async () => {
                const again = this.#rejoin;
                if (again)
                    await this.join(again).catch(() => this.#emit("closed", { reason: "expired" }));
            })
                .catch(() => this.#lost(1006, ""));
        }, wait);
    }
    #send(type, data, ext = {}) {
        const ws = this.#ws;
        if (!ws || ws.readyState !== WebSocket.OPEN)
            throw new RoomsError("disconnected", "not connected");
        const e = { specversion: "1.0", type, source: location.pathname, id: nextID(), ...ext };
        if (data !== undefined)
            e.data = data;
        ws.send(JSON.stringify(e));
        return e.id;
    }
    #ask(type, data) {
        return new Promise((resolve, reject) => {
            try {
                const id = this.#send(type, data);
                this.#pending.set(id, { resolve: (d) => resolve(d), reject });
            }
            catch (err) {
                reject(err);
            }
        });
    }
    /** Opens a room; join it (with its owner) to be in it. */
    open(o = {}) {
        return this.#ask("webapps.room.open", o);
    }
    /** Joins a room: one a socket. */
    async join(o) {
        const w = await this.#ask("webapps.room.join", o);
        this.you = w.you;
        this.room = w.room;
        this.leader = w.leader;
        this.members = w.members;
        // Coming back is as this member, whatever it first joined with.
        this.#rejoin = { room: w.room, resume: w.resume };
        return w;
    }
    /** A message to everyone else, the leader or one member, as JSON. */
    send(data, o = {}) {
        const ext = {};
        if (o.to !== undefined && o.to !== "all")
            ext.to = String(o.to);
        if (o.channel)
            ext.channel = o.channel;
        this.#send("webapps.room.send", data, ext);
    }
    /** Bytes to everyone else, the leader or one member, as they are. */
    sendBytes(bytes, o = {}) {
        const ws = this.#ws;
        if (!ws || ws.readyState !== WebSocket.OPEN)
            return;
        const frame = new Uint8Array(bytes.length + 2);
        frame[0] = o.channel ?? 0;
        frame[1] = o.to === "leader" ? 255 : typeof o.to === "number" ? o.to : 0;
        frame.set(bytes, 2);
        ws.send(frame);
    }
    /** This member's state: everyone hears it, and members() shows it. */
    state(data) {
        this.#send("webapps.room.state", data);
    }
    /** A link that joins the room once, as the role given: the opener's or the leader's to make. */
    async link(o = {}) {
        const { page, ...rest } = o;
        const l = await this.#ask("webapps.room.link", rest);
        const base = new URL(page ?? location.pathname + location.search, location.href);
        base.hash = `webapps.room=${encodeURIComponent(l.room)}&webapps.ticket=${encodeURIComponent(l.ticket)}`;
        return { ...l, url: base.href };
    }
    /** A QR code of a link of this app's own, as a PNG data URL. */
    async qr(text) {
        const d = await this.#ask("webapps.qr", { text });
        return d.qr;
    }
    /** The rooms' clock: its time in ms since the epoch, and the round trip it was read over. */
    async time() {
        const sent = performance.now();
        const d = await this.#ask("webapps.time");
        const rtt = performance.now() - sent;
        return { time: d.time + rtt / 2, rtt };
    }
    /** The app's listed rooms, newest first. */
    async list() {
        const d = await this.#ask("webapps.room.list");
        return d.rooms;
    }
    /** Sets a room's meta: its opener (with owner) or its leader. */
    async meta(meta, o = {}) {
        await this.#ask("webapps.room.meta", { ...o, meta });
    }
    /** Ends a room: its opener's. */
    async close(room, owner) {
        await this.#ask("webapps.room.close", { room, owner });
    }
    /** Leaves the room this page is in. */
    async leave() {
        this.#rejoin = null;
        this.you = null;
        this.room = "";
        await this.#ask("webapps.room.leave");
    }
    /** Closes the socket for good. */
    end() {
        this.#ended = true;
        this.#rejoin = null;
        this.#ws?.close(1000);
    }
}
/** Connects this page to its app's rooms. */
export async function connect() {
    const url = new URL(PATH, location.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    const r = new Rooms(url.href);
    await r.start();
    return r;
}
/** The room and ticket a link (Rooms.link) put in this page's address, taken out of it. */
export function joinFromLocation() {
    const h = new URLSearchParams(location.hash.slice(1));
    const room = h.get("webapps.room");
    const ticket = h.get("webapps.ticket");
    if (!room || !ticket)
        return null;
    h.delete("webapps.room");
    h.delete("webapps.ticket");
    const rest = h.toString();
    history.replaceState(history.state, "", location.pathname + location.search + (rest ? `#${rest}` : ""));
    return { room, ticket };
}
