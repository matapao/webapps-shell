// The rooms' client: what an app's page imports, as
// `import { connect } from "/.webapps/rooms.js"`, to meet its other pages
// live, on this computer, on other devices and on a public name alike. One
// socket a page; every message a CloudEvent in its JSON format; binary
// messages [channel][to or from][flags][bytes], flags 1 droppable. It knows no app: what roles,
// messages and states mean is the app's.
var __classPrivateFieldGet = (this && this.__classPrivateFieldGet) || function (receiver, state, kind, f) {
    if (kind === "a" && !f) throw new TypeError("Private accessor was defined without a getter");
    if (typeof state === "function" ? receiver !== state || !f : !state.has(receiver)) throw new TypeError("Cannot read private member from an object whose class did not declare it");
    return kind === "m" ? f : kind === "a" ? f.call(receiver) : f ? f.value : state.get(receiver);
};
var __classPrivateFieldSet = (this && this.__classPrivateFieldSet) || function (receiver, state, value, kind, f) {
    if (kind === "m") throw new TypeError("Private method is not writable");
    if (kind === "a" && !f) throw new TypeError("Private accessor was defined without a setter");
    if (typeof state === "function" ? receiver !== state || !f : !state.has(receiver)) throw new TypeError("Cannot write private member to an object whose class did not declare it");
    return (kind === "a" ? f.call(receiver, value) : f ? f.value = value : state.set(receiver, value)), value;
};
var __rest = (this && this.__rest) || function (s, e) {
    var t = {};
    for (var p in s) if (Object.prototype.hasOwnProperty.call(s, p) && e.indexOf(p) < 0)
        t[p] = s[p];
    if (s != null && typeof Object.getOwnPropertySymbols === "function")
        for (var i = 0, p = Object.getOwnPropertySymbols(s); i < p.length; i++) {
            if (e.indexOf(p[i]) < 0 && Object.prototype.propertyIsEnumerable.call(s, p[i]))
                t[p[i]] = s[p[i]];
        }
    return t;
};
var _RoomStream_instances, _RoomStream_abort, _RoomStream_key, _RoomStream_next, _RoomStream_writes, _RoomStream_sending, _RoomStream_request, _RoomStream_read, _RoomStream_queue, _RoomStream_send, _Rooms_instances, _Rooms_url, _Rooms_WS, _Rooms_source, _Rooms_ws, _Rooms_pending, _Rooms_handlers, _Rooms_rejoin, _Rooms_ended, _Rooms_reconnect, _Rooms_tries, _Rooms_opened, _Rooms_active, _Rooms_joining, _Rooms_out, _Rooms_queued, _Rooms_in, _Rooms_emit, _Rooms_resetWrites, _Rooms_encrypt, _Rooms_flush, _Rooms_heard, _Rooms_dispatch, _Rooms_closed, _Rooms_lost, _Rooms_send, _Rooms_ask, _Rooms_sealFor, _Rooms_publish, _Rooms_clearRoom;
const PROTOCOL = "webapps.rooms.v1";
const PATH = "/.webapps/rooms";
/** Bytes waiting to go, past which a droppable message isn't sent. */
const BEHIND = 16 << 10;
// Hold at most one connection's burst while waiting for encryption (indre/group).
const MAX_WRITES = 2048;
const MAX_QUEUED = 16 << 20;
// Validate before narrowing to a byte. Zero broadcasts and 255 selects the leader.
function address({ to = "all", channel = 0 }) {
    if (to !== "all" && to !== "leader" && (!Number.isInteger(to) || to < 1 || to > 253))
        throw new RoomsError("invalid", "to must be all, leader or a member number from 1 to 253");
    if (!Number.isInteger(channel) || channel < 0 || channel > 255)
        throw new RoomsError("invalid", "channel must be an integer from 0 to 255");
    return { to, channel };
}
/** A failed request: the rooms' code for why, and their words. */
export class RoomsError extends Error {
    constructor(code, message) {
        super(message);
        this.code = code;
    }
}
const replies = {
    "webapps.room.open": "webapps.room.opened",
    "webapps.room.join": "webapps.room.welcome",
    "webapps.room.link": "webapps.room.linked",
    "webapps.room.list": "webapps.room.rooms",
    "webapps.time": "webapps.time",
    "webapps.qr": "webapps.qrcode",
};
// Pages can read several links before their sockets open. The one-use ticket
// and its room select a key even if the page copies only those two fields.
const carried = new Map();
const linkID = (room, ticket) => JSON.stringify([room, ticket]);
let standIns = {};
export function useStandIns(s) {
    standIns = s;
}
const subtle = () => { var _a; return (_a = (typeof crypto !== "undefined" ? crypto.subtle : undefined)) !== null && _a !== void 0 ? _a : standIns.subtle; };
const encode = (text) => typeof TextEncoder !== "undefined" ? new TextEncoder().encode(text) : standIns.encode(text);
const decode = (bytes) => typeof TextDecoder !== "undefined" ? new TextDecoder().decode(bytes) : standIns.decode(bytes);
const sealable = () => typeof crypto !== "undefined" &&
    typeof crypto.getRandomValues === "function" &&
    !!subtle() &&
    (typeof TextEncoder !== "undefined" || !!standIns.encode) &&
    (typeof TextDecoder !== "undefined" || !!standIns.decode) &&
    typeof location !== "undefined" &&
    location.protocol === "https:";
const toB64 = (b) => {
    var _a;
    let t = "";
    for (let i = 0; i < b.length; i++)
        t += String.fromCharCode((_a = b[i]) !== null && _a !== void 0 ? _a : 0);
    return btoa(t).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
};
const fromB64 = (t) => {
    const s = atob(t.replace(/-/g, "+").replace(/_/g, "/"));
    const b = new Uint8Array(s.length);
    for (let i = 0; i < s.length; i++)
        b[i] = s.charCodeAt(i);
    return b;
};
const isSealed = (v) => typeof v === "object" && v !== null && typeof v.sealed === "string";
async function roomSeal(room, text) {
    if (!sealable())
        throw new RoomsError("unsupported", "This page can't seal a room.");
    if (!room || !/^[A-Za-z0-9_-]{43}$/.test(text))
        throw new RoomsError("invalid", "Invalid sealed room link.");
    // The algorithm as an object: Chrome before 41 takes no bare name.
    const key = await subtle().importKey("raw", fromB64(text), { name: "AES-GCM" }, false, ["encrypt", "decrypt"]);
    return { room, text, key };
}
async function decrypt(seal, bytes) {
    return new Uint8Array(await subtle().decrypt({ name: "AES-GCM", iv: bytes.subarray(0, 12), additionalData: encode(seal.room) }, seal.key, bytes.subarray(12)));
}
// Undefined cannot be a JSON payload. Drop unauthenticated data, including a
// member's saved state, without losing the room's other members or its leader.
async function unseal(seal, value) {
    if (!isSealed(value))
        return;
    try {
        return JSON.parse(decode(await decrypt(seal, fromB64(value.sealed))));
    }
    catch (_a) {
        return;
    }
}
async function readStates(seal, members) {
    for (const m of members) {
        if (m.state === undefined)
            continue;
        const state = await unseal(seal, m.state);
        if (state === undefined)
            delete m.state;
        else
            m.state = state;
    }
}
let seq = 0;
const nextID = () => `${Date.now().toString(36)}-${(++seq).toString(36)}`;
// A WebSocket bypasses the browser's encrypted channel. A page served by
// the worker uses fetch in both directions and cannot fall back on reconnect.
function controlled() {
    var _a, _b;
    if (typeof navigator === "undefined" || typeof location === "undefined")
        return false;
    const worker = (_b = (_a = navigator.serviceWorker) === null || _a === void 0 ? void 0 : _a.controller) === null || _b === void 0 ? void 0 : _b.scriptURL;
    return !!worker && worker.startsWith(location.origin + "/") && /^\/sw-[\w-]{43}\.js$/.test(worker.slice(location.origin.length));
}
const wrapped = controlled() || (typeof location !== "undefined" && location.protocol === "https:" &&
    /^a[a-z2-7]{26}\./.test(location.hostname));
// Share through Home so a device can prove access even before opening
// the app for the first time. Only the root path reaches the page host.
async function homeLink(page, fields) {
    var _a;
    const root = (_a = /^\/apps\/[a-z0-9-]+\//.exec(location.pathname)) === null || _a === void 0 ? void 0 : _a[0];
    if (!controlled() || page.origin !== location.origin || page.username || page.password ||
        !root || !page.pathname.startsWith(root))
        throw new RoomsError("invalid", "Open this link from the same app.");
    const address = await fetch("/.webapps/home", { credentials: "omit", redirect: "error", cache: "no-store", mode: "same-origin" });
    const home = new URL(await address.text());
    if (!address.ok || home.protocol !== "https:" || !/^h[a-z2-7]{26}\./.test(home.hostname) ||
        home.host.slice(27) !== location.host.slice(27))
        throw new RoomsError("unavailable", "Open WebApps again.");
    page.hash = "";
    return home.origin + "/#webapps.open=" + encodeURIComponent(page.href) + "&" + fields;
}
/** Route an app's own invitation through the receiving device's Home.
 * Local and public players keep their original URL and join protocol. */
export async function pageLink(href) {
    if (!wrapped)
        return href;
    const page = new URL(href, location.href);
    const fragment = page.hash.slice(1);
    const params = new URLSearchParams(fragment);
    if (!fragment || params.has("token") || params.has("launch"))
        throw new RoomsError("invalid", "Expected an app invitation.");
    return homeLink(page, "webapps.fragment=" + encodeURIComponent(fragment));
}
const FRAME_LIMIT = 5 << 20;
// The streaming GET starts with a random capability. Every POST carries it
// and the next batch number. Both directions frame messages with a kind
// byte and a four-byte big-endian size, independent of network chunking.
class RoomStream {
    constructor(url) {
        _RoomStream_instances.add(this);
        this.readyState = WebSocket.CONNECTING;
        this.bufferedAmount = 0;
        _RoomStream_abort.set(this, new AbortController());
        _RoomStream_key.set(this, new Uint8Array(16));
        _RoomStream_next.set(this, 0);
        _RoomStream_writes.set(this, []);
        _RoomStream_sending.set(this, false);
        if (url !== "wss://" + location.host + PATH)
            throw new RoomsError("unsupported", "Only this app's rooms are available.");
        void __classPrivateFieldGet(this, _RoomStream_instances, "m", _RoomStream_read).call(this).catch(() => this.close(1006));
    }
    send(data) {
        if (typeof data === "string")
            __classPrivateFieldGet(this, _RoomStream_instances, "m", _RoomStream_queue).call(this, 1, encode(data));
        else
            __classPrivateFieldGet(this, _RoomStream_instances, "m", _RoomStream_queue).call(this, 2, data);
    }
    close(code, reason = "") {
        var _a;
        if (__classPrivateFieldGet(this, _RoomStream_abort, "f").signal.aborted)
            return;
        this.readyState = WebSocket.CLOSED;
        __classPrivateFieldGet(this, _RoomStream_abort, "f").abort();
        __classPrivateFieldGet(this, _RoomStream_writes, "f").length = 0;
        this.bufferedAmount = 0;
        (_a = this.onclose) === null || _a === void 0 ? void 0 : _a.call(this, new CloseEvent("close", { code, reason }));
    }
}
_RoomStream_abort = new WeakMap(), _RoomStream_key = new WeakMap(), _RoomStream_next = new WeakMap(), _RoomStream_writes = new WeakMap(), _RoomStream_sending = new WeakMap(), _RoomStream_instances = new WeakSet(), _RoomStream_request = function _RoomStream_request(init) {
    if (!controlled())
        throw new RoomsError("disconnected", "The secure connection ended.");
    return fetch(PATH, Object.assign(Object.assign({}, init), { signal: __classPrivateFieldGet(this, _RoomStream_abort, "f").signal, mode: "same-origin", credentials: "omit", redirect: "error", cache: "no-store" }));
}, _RoomStream_read = async function _RoomStream_read() {
    var _a, _b;
    const res = await __classPrivateFieldGet(this, _RoomStream_instances, "m", _RoomStream_request).call(this, { headers: { Accept: "application/octet-stream" } });
    if (res.status !== 200 || !res.body || res.headers.get("Content-Type") !== "application/octet-stream")
        return this.close(1006);
    const reader = res.body.getReader();
    let chunk = new Uint8Array();
    const take = async (n) => {
        const out = new Uint8Array(n);
        for (let i = 0; i < n;) {
            if (!chunk.length) {
                const part = await reader.read();
                if (part.done)
                    throw new Error("stream ended");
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
        while (!__classPrivateFieldGet(this, _RoomStream_abort, "f").signal.aborted) {
            const head = await take(5);
            const kind = head[0], length = new DataView(head.buffer).getUint32(1);
            if (length > FRAME_LIMIT)
                return this.close(1009);
            const body = await take(length);
            if (__classPrivateFieldGet(this, _RoomStream_abort, "f").signal.aborted)
                return;
            if (this.readyState === WebSocket.CONNECTING) {
                if (kind !== 0 || length !== __classPrivateFieldGet(this, _RoomStream_key, "f").length)
                    return this.close(1002);
                __classPrivateFieldSet(this, _RoomStream_key, body, "f");
                this.readyState = WebSocket.OPEN;
                (_a = this.onopen) === null || _a === void 0 ? void 0 : _a.call(this);
            }
            else if (kind === 1 || kind === 2) {
                (_b = this.onmessage) === null || _b === void 0 ? void 0 : _b.call(this, new MessageEvent("message", { data: kind === 1 ? decode(body) : body.buffer }));
            }
            else if (kind === 3 && length >= 2) {
                return this.close(new DataView(body.buffer).getUint16(0), decode(body.subarray(2)));
            }
            else if (kind === 4 && !length) {
                __classPrivateFieldGet(this, _RoomStream_instances, "m", _RoomStream_queue).call(this, kind, body);
            }
            else {
                return this.close(1002);
            }
        }
    }
    finally {
        await reader.cancel();
    }
}, _RoomStream_queue = function _RoomStream_queue(kind, body) {
    const size = body.length + 5;
    if (body.length > FRAME_LIMIT || __classPrivateFieldGet(this, _RoomStream_writes, "f").length >= MAX_WRITES || this.bufferedAmount + size > MAX_QUEUED)
        throw new RoomsError("unavailable", "Too many room messages are waiting.");
    const frame = new Uint8Array(size);
    frame[0] = kind;
    new DataView(frame.buffer).setUint32(1, body.length);
    frame.set(body, 5);
    __classPrivateFieldGet(this, _RoomStream_writes, "f").push(frame);
    this.bufferedAmount += size;
    if (!__classPrivateFieldGet(this, _RoomStream_sending, "f")) {
        __classPrivateFieldSet(this, _RoomStream_sending, true, "f");
        void Promise.resolve().then(() => __classPrivateFieldGet(this, _RoomStream_instances, "m", _RoomStream_send).call(this)).catch(() => this.close(1006));
    }
}, _RoomStream_send = async function _RoomStream_send() {
    var _a, _b;
    while (__classPrivateFieldGet(this, _RoomStream_writes, "f").length) {
        let size = 0, count = 0;
        for (const frame of __classPrivateFieldGet(this, _RoomStream_writes, "f")) {
            if (count === 128 || size + frame.length > 8 << 20)
                break;
            size += frame.length;
            count++;
        }
        const body = new Uint8Array(20 + size);
        body.set(__classPrivateFieldGet(this, _RoomStream_key, "f"));
        new DataView(body.buffer).setUint32(16, (__classPrivateFieldSet(this, _RoomStream_next, (_b = __classPrivateFieldGet(this, _RoomStream_next, "f"), _a = _b++, _b), "f"), _a));
        let pos = 20;
        for (const frame of __classPrivateFieldGet(this, _RoomStream_writes, "f").splice(0, count)) {
            body.set(frame, pos);
            pos += frame.length;
        }
        const r = await __classPrivateFieldGet(this, _RoomStream_instances, "m", _RoomStream_request).call(this, { method: "POST", headers: { "Content-Type": "application/octet-stream" }, body });
        if (r.status !== 204)
            return this.close(1006);
        if (__classPrivateFieldGet(this, _RoomStream_abort, "f").signal.aborted)
            return;
        this.bufferedAmount -= size;
    }
    __classPrivateFieldSet(this, _RoomStream_sending, false, "f");
};
/** The rooms of this page's app, on one socket. */
export class Rooms {
    constructor(url, WS = WebSocket) {
        _Rooms_instances.add(this);
        _Rooms_url.set(this, void 0);
        _Rooms_WS.set(this, void 0);
        // A public home has its own server namespace, separate from every app it frames.
        _Rooms_source.set(this, "/apps/" + (location.pathname === "/" ? "home:" + location.host : location.pathname.split("/")[2]) + "/rooms");
        _Rooms_ws.set(this, null);
        _Rooms_pending.set(this, new Map());
        _Rooms_handlers.set(this, new Map());
        _Rooms_rejoin.set(this, null);
        _Rooms_ended.set(this, false);
        _Rooms_reconnect.set(this, 0);
        _Rooms_tries.set(this, 0);
        _Rooms_opened.set(this, new Map()); // the opener can issue tickets before joining
        _Rooms_active.set(this, null);
        _Rooms_joining.set(this, false);
        _Rooms_out.set(this, []);
        _Rooms_queued.set(this, 0);
        _Rooms_in.set(this, Promise.resolve()); // what is heard while sealed, in order
        /** This page's place, once joined. */
        this.you = null;
        this.room = "";
        this.leader = 0;
        this.members = [];
        __classPrivateFieldSet(this, _Rooms_url, url, "f");
        __classPrivateFieldSet(this, _Rooms_WS, WS, "f");
    }
    /** Whether this page leads its room. */
    get leading() {
        return this.you !== null && this.leader === this.you.n;
    }
    /** Calls fn on each event of type; what it returns stops that. */
    on(type, fn) {
        let set = __classPrivateFieldGet(this, _Rooms_handlers, "f").get(type);
        if (!set)
            __classPrivateFieldGet(this, _Rooms_handlers, "f").set(type, (set = new Set()));
        set.add(fn);
        return () => set.delete(fn);
    }
    /** Opens the socket: resolves once it is open. */
    start() {
        if (__classPrivateFieldGet(this, _Rooms_ended, "f") || __classPrivateFieldGet(this, _Rooms_ws, "f"))
            return Promise.reject(new RoomsError("unavailable", "this socket can't be started"));
        return new Promise((resolve, reject) => {
            const ws = wrapped ? new RoomStream(__classPrivateFieldGet(this, _Rooms_url, "f")) : new (__classPrivateFieldGet(this, _Rooms_WS, "f"))(__classPrivateFieldGet(this, _Rooms_url, "f"), PROTOCOL);
            __classPrivateFieldSet(this, _Rooms_ws, ws, "f");
            if (!(ws instanceof RoomStream))
                ws.binaryType = "arraybuffer";
            let opened = false;
            ws.onopen = () => {
                if (__classPrivateFieldGet(this, _Rooms_ended, "f"))
                    return;
                opened = true;
                __classPrivateFieldSet(this, _Rooms_tries, 0, "f");
                __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "connection", { connected: true });
                resolve();
            };
            ws.onmessage = (ev) => __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_heard).call(this, ev.data);
            ws.onclose = (ev) => {
                __classPrivateFieldSet(this, _Rooms_ws, null, "f");
                if (!opened) {
                    reject(new RoomsError("unreachable", "the rooms can't be reached"));
                    return;
                }
                __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_lost).call(this, ev.code, ev.reason);
            };
        });
    }
    /** Whether this room's messages are sealed on this page. */
    get sealed() {
        return __classPrivateFieldGet(this, _Rooms_active, "f") !== null;
    }
    /** Opens a room; join it (with its owner) to be in it. */
    async open(o = {}) {
        const { sealed } = o, rest = __rest(o, ["sealed"]);
        if (sealed && (o.code || !sealable()))
            throw new RoomsError("unsupported", o.code ? "A room with a typed code can't be sealed." : "This page can't seal a room.");
        const opened = await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.open", rest);
        const seal = sealed ? await roomSeal(opened.room, toB64(crypto.getRandomValues(new Uint8Array(32)))) : null;
        if (__classPrivateFieldGet(this, _Rooms_ended, "f"))
            throw new RoomsError("closed", "the room closed");
        if (seal)
            __classPrivateFieldGet(this, _Rooms_opened, "f").set(opened.room, seal);
        else
            __classPrivateFieldGet(this, _Rooms_opened, "f").delete(opened.room);
        if (!this.room && !__classPrivateFieldGet(this, _Rooms_joining, "f"))
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_resetWrites).call(this, seal);
        return seal ? Object.assign(Object.assign({}, opened), { key: seal.text }) : opened;
    }
    /** This room's key while it is sealed on this page ("" if not): for a link of the app's own, in its fragment. */
    get key() {
        var _a;
        var _b;
        return (_b = (_a = __classPrivateFieldGet(this, _Rooms_active, "f")) === null || _a === void 0 ? void 0 : _a.text) !== null && _b !== void 0 ? _b : "";
    }
    /** Joins a room: one a socket. */
    async join(o) {
        var _a;
        if (__classPrivateFieldGet(this, _Rooms_joining, "f"))
            throw new RoomsError("unavailable", "a join is in progress");
        const { key } = o, ask = __rest(o, ["key"]); // the key stays here
        const link = o.room && o.ticket ? linkID(o.room, o.ticket) : "";
        const text = key !== null && key !== void 0 ? key : carried.get(link);
        const ws = __classPrivateFieldGet(this, _Rooms_ws, "f");
        __classPrivateFieldSet(this, _Rooms_joining, true, "f");
        try {
            const room = (_a = o.room) !== null && _a !== void 0 ? _a : "";
            const seal = text === undefined ? __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_sealFor).call(this, room) : await roomSeal(room, text);
            if (seal && o.code)
                throw new RoomsError("unsupported", "A room with a typed code can't be sealed.");
            if (__classPrivateFieldGet(this, _Rooms_ended, "f") || ws !== __classPrivateFieldGet(this, _Rooms_ws, "f"))
                throw new RoomsError("closed", "the room closed");
            const w = await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.join", ask);
            if (__classPrivateFieldGet(this, _Rooms_ended, "f") || ws !== __classPrivateFieldGet(this, _Rooms_ws, "f"))
                throw new RoomsError("closed", "the room closed");
            if (seal && w.room !== seal.room) {
                this.end();
                throw new RoomsError("invalid", "the sealed room does not match the link");
            }
            carried.delete(link);
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_resetWrites).call(this, seal);
            __classPrivateFieldGet(this, _Rooms_opened, "f").delete(w.room);
            this.room = w.room;
            // Coming back is as this member, whatever it first joined with.
            __classPrivateFieldSet(this, _Rooms_rejoin, { room: w.room, resume: w.resume }, "f");
            if (seal) {
                __classPrivateFieldSet(this, _Rooms_in, readStates(seal, [w.you, ...w.members]), "f");
                await __classPrivateFieldGet(this, _Rooms_in, "f");
                if (seal !== __classPrivateFieldGet(this, _Rooms_active, "f") || ws !== __classPrivateFieldGet(this, _Rooms_ws, "f"))
                    throw new RoomsError("closed", "the room closed");
            }
            this.you = w.you;
            this.leader = w.leader;
            this.members = w.members;
            return w;
        }
        finally {
            __classPrivateFieldSet(this, _Rooms_joining, false, "f");
        }
    }
    /** A message to everyone else, the leader or one member, as JSON. */
    send(data, o = {}) {
        const { to, channel } = address(o);
        const ext = {};
        if (to !== "all")
            ext.to = String(to);
        if (channel)
            ext.channel = channel;
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_publish).call(this, "webapps.room.send", data, ext);
    }
    /**
     * Bytes to everyone else, the leader or one member, as they are. Droppable
     * ones (a stream's, which the next replaces) are left out for a reader
     * already behind, and not sent while this socket is: it says whether it sent.
     */
    sendBytes(bytes, o = {}) {
        const { to, channel } = address(o);
        const ws = __classPrivateFieldGet(this, _Rooms_ws, "f");
        if (__classPrivateFieldGet(this, _Rooms_joining, "f") || !ws || ws.readyState !== WebSocket.OPEN)
            return false;
        if (o.droppable && this.buffered > BEHIND)
            return false;
        const head = [channel, to === "leader" ? 255 : to === "all" ? 0 : to, o.droppable ? 1 : 0];
        const frameOf = (body) => {
            const frame = new Uint8Array(body.length + 3);
            frame.set(head);
            frame.set(body, 3);
            return frame;
        };
        if (__classPrivateFieldGet(this, _Rooms_active, "f"))
            return __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_encrypt).call(this, __classPrivateFieldGet(this, _Rooms_active, "f"), bytes, data => ws.send(frameOf(data)), true);
        ws.send(frameOf(bytes));
        return true;
    }
    /** Bytes waiting on the socket, including payloads still being encrypted. */
    get buffered() {
        var _a;
        var _b;
        return ((_b = (_a = __classPrivateFieldGet(this, _Rooms_ws, "f")) === null || _a === void 0 ? void 0 : _a.bufferedAmount) !== null && _b !== void 0 ? _b : 0) + __classPrivateFieldGet(this, _Rooms_queued, "f");
    }
    /** This member's state: everyone hears it, and members() shows it. */
    state(data) {
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_publish).call(this, "webapps.room.state", data);
    }
    /** A link that joins the room once, as the role given: the opener's or the leader's to make. */
    async link(o = {}) {
        var _a;
        const { page } = o, rest = __rest(o, ["page"]);
        const room = o.owner ? (_a = o.room) !== null && _a !== void 0 ? _a : "" : this.room;
        const seal = __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_sealFor).call(this, room);
        const base = new URL(page !== null && page !== void 0 ? page : location.pathname + location.search, location.href);
        if (seal && base.origin !== location.origin)
            throw new RoomsError("invalid", "A sealed link must open this app's own page.");
        const l = await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.link", rest);
        if (l.room !== room || seal !== __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_sealFor).call(this, room))
            throw new RoomsError("invalid", "the room changed while making this link");
        base.hash =
            `webapps.room=${encodeURIComponent(l.room)}&webapps.ticket=${encodeURIComponent(l.ticket)}` +
                (seal ? `&webapps.key=${seal.text}` : "");
        return Object.assign(Object.assign({}, l), { url: wrapped ? await homeLink(base, base.hash.slice(1)) : base.href });
    }
    /** A QR code of a link of this app's own, as a PNG data URL. */
    async qr(text) {
        // QR rendering is a server call. A sealed link must be drawn on the page.
        const url = new URL(text, location.href);
        const keyed = [url.hash, url.search].some(part => {
            var _a;
            const fields = new URLSearchParams(part.slice(1));
            return fields.has("webapps.fragment") || fields.has("webapps.key") || fields.has("join.key") || /^[A-Za-z0-9_-]{43}$/.test((_a = fields.get("key")) !== null && _a !== void 0 ? _a : "");
        });
        const includesKey = (key) => key !== "" && text.indexOf(key) !== -1;
        if (keyed || includesKey(this.key) || Array.from(__classPrivateFieldGet(this, _Rooms_opened, "f").values()).some(s => includesKey(s.text)))
            throw new RoomsError("unsupported", "Draw a sealed link's QR code on the page.");
        const d = await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.qr", { text });
        return d.qr;
    }
    /** The rooms' clock: its time in ms since the epoch, and the round trip it was read over. */
    async time() {
        const sent = performance.now();
        const d = await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.time");
        const rtt = performance.now() - sent;
        return { time: d.time + rtt / 2, rtt };
    }
    /** The app's listed rooms, newest first. */
    async list() {
        const d = await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.list");
        return d.rooms;
    }
    /** Sets a room's meta: its opener (with owner) or its leader. */
    async meta(meta, o = {}) {
        await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.meta", Object.assign(Object.assign({}, o), { meta }));
    }
    /** Ends a room: its opener's. */
    async close(room, owner) {
        var _a;
        await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.close", { room, owner });
        __classPrivateFieldGet(this, _Rooms_opened, "f").delete(room);
        if (this.room === room || ((_a = __classPrivateFieldGet(this, _Rooms_active, "f")) === null || _a === void 0 ? void 0 : _a.room) === room)
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_clearRoom).call(this);
    }
    /** Leaves the room this page is in. */
    async leave() {
        await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.leave");
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_clearRoom).call(this);
    }
    /** Closes the socket for good. */
    end() {
        var _a;
        if (__classPrivateFieldGet(this, _Rooms_ended, "f"))
            return;
        __classPrivateFieldSet(this, _Rooms_ended, true, "f");
        clearTimeout(__classPrivateFieldGet(this, _Rooms_reconnect, "f"));
        __classPrivateFieldGet(this, _Rooms_opened, "f").clear();
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_clearRoom).call(this);
        (_a = __classPrivateFieldGet(this, _Rooms_ws, "f")) === null || _a === void 0 ? void 0 : _a.close(1000);
    }
}
_Rooms_url = new WeakMap(), _Rooms_WS = new WeakMap(), _Rooms_source = new WeakMap(), _Rooms_ws = new WeakMap(), _Rooms_pending = new WeakMap(), _Rooms_handlers = new WeakMap(), _Rooms_rejoin = new WeakMap(), _Rooms_ended = new WeakMap(), _Rooms_reconnect = new WeakMap(), _Rooms_tries = new WeakMap(), _Rooms_opened = new WeakMap(), _Rooms_active = new WeakMap(), _Rooms_joining = new WeakMap(), _Rooms_out = new WeakMap(), _Rooms_queued = new WeakMap(), _Rooms_in = new WeakMap(), _Rooms_instances = new WeakSet(), _Rooms_emit = function _Rooms_emit(type, e) {
    var _a;
    for (const fn of (_a = __classPrivateFieldGet(this, _Rooms_handlers, "f").get(type)) !== null && _a !== void 0 ? _a : []) {
        try {
            fn(e);
        }
        catch (err) {
            // Report listener errors without interrupting other listeners or socket cleanup.
            setTimeout(() => { throw err; }, 0);
        }
    }
}, _Rooms_resetWrites = function _Rooms_resetWrites(seal) {
    __classPrivateFieldSet(this, _Rooms_active, seal, "f");
    __classPrivateFieldGet(this, _Rooms_out, "f").length = 0;
    __classPrivateFieldSet(this, _Rooms_queued, 0, "f");
}, _Rooms_encrypt = function _Rooms_encrypt(seal, plain, send, binary = false) {
    const ws = __classPrivateFieldGet(this, _Rooms_ws, "f");
    if (!ws || ws.readyState !== WebSocket.OPEN)
        throw new RoomsError("disconnected", "not connected");
    const sealed = plain.length + 12 + 16; // IV and authentication tag
    const size = binary ? 3 + sealed : Math.ceil(sealed * 4 / 3);
    if (__classPrivateFieldGet(this, _Rooms_out, "f").length >= MAX_WRITES || __classPrivateFieldGet(this, _Rooms_queued, "f") + size > MAX_QUEUED)
        return false;
    __classPrivateFieldSet(this, _Rooms_queued, __classPrivateFieldGet(this, _Rooms_queued, "f") + size, "f");
    __classPrivateFieldGet(this, _Rooms_out, "f").push({ size, plain: new Uint8Array(plain), send });
    if (__classPrivateFieldGet(this, _Rooms_out, "f").length === 1)
        void __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_flush).call(this, ws, seal);
    return true;
}, _Rooms_flush = async function _Rooms_flush(ws, seal) {
    while (__classPrivateFieldGet(this, _Rooms_out, "f").length) {
        const write = __classPrivateFieldGet(this, _Rooms_out, "f")[0];
        try {
            const iv = crypto.getRandomValues(new Uint8Array(12));
            const ct = new Uint8Array(await subtle().encrypt({ name: "AES-GCM", iv, additionalData: encode(seal.room) }, seal.key, write.plain));
            if (write !== __classPrivateFieldGet(this, _Rooms_out, "f")[0])
                return;
            const out = new Uint8Array(12 + ct.length);
            out.set(iv);
            out.set(ct, 12);
            if (ws.readyState === WebSocket.OPEN)
                write.send(out);
        }
        catch (_a) {
            // Skip this write. Never send the plaintext or stall later writes.
        }
        if (write !== __classPrivateFieldGet(this, _Rooms_out, "f")[0])
            return;
        __classPrivateFieldGet(this, _Rooms_out, "f").shift();
        __classPrivateFieldSet(this, _Rooms_queued, __classPrivateFieldGet(this, _Rooms_queued, "f") - write.size, "f");
    }
}, _Rooms_heard = function _Rooms_heard(raw) {
    var _a, _b, _c, _d, _e, _f;
    if (__classPrivateFieldGet(this, _Rooms_ended, "f"))
        return;
    const seal = __classPrivateFieldGet(this, _Rooms_active, "f");
    if (raw instanceof ArrayBuffer) {
        if (__classPrivateFieldGet(this, _Rooms_joining, "f") && !this.room)
            return;
        const b = new Uint8Array(raw);
        if (b.length < 3)
            return;
        const head = { channel: (_a = b[0]) !== null && _a !== void 0 ? _a : 0, from: (_b = b[1]) !== null && _b !== void 0 ? _b : 0, droppable: (((_c = b[2]) !== null && _c !== void 0 ? _c : 0) & 1) === 1 };
        if (!seal) {
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "bytes", Object.assign(Object.assign({}, head), { bytes: b.subarray(3) }));
            return;
        }
        __classPrivateFieldSet(this, _Rooms_in, __classPrivateFieldGet(this, _Rooms_in, "f").then(async () => {
            const bytes = await decrypt(seal, b.subarray(3));
            if (seal === __classPrivateFieldGet(this, _Rooms_active, "f"))
                __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "bytes", Object.assign(Object.assign({}, head), { bytes }));
        }).catch(() => undefined), "f");
        return;
    }
    let e;
    try {
        e = JSON.parse(String(raw));
    }
    catch (_g) {
        return;
    }
    const waiting = e.inreplyto === undefined ? undefined : __classPrivateFieldGet(this, _Rooms_pending, "f").get(e.inreplyto);
    if (waiting && e.inreplyto !== undefined && e.source === __classPrivateFieldGet(this, _Rooms_source, "f")
        && (e.type === waiting.expected || e.type === "webapps.room.error")) {
        __classPrivateFieldGet(this, _Rooms_pending, "f").delete(e.inreplyto);
        if (e.type === "webapps.room.error") {
            const d = ((_d = e.data) !== null && _d !== void 0 ? _d : {});
            waiting.reject(new RoomsError((_e = d.code) !== null && _e !== void 0 ? _e : "error", (_f = d.message) !== null && _f !== void 0 ? _f : "refused"));
        }
        else {
            waiting.resolve(e.data);
        }
        return;
    }
    if (__classPrivateFieldGet(this, _Rooms_joining, "f") && !this.room)
        return;
    if (seal) {
        __classPrivateFieldSet(this, _Rooms_in, __classPrivateFieldGet(this, _Rooms_in, "f").then(() => __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_dispatch).call(this, e, seal)).catch(() => undefined), "f");
        return;
    }
    void __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_dispatch).call(this, e, null);
}, _Rooms_dispatch = async function _Rooms_dispatch(e, seal) {
    var _a, _b, _c, _d, _e, _f, _g, _h, _j, _k, _l, _m;
    if (seal) {
        if (e.type === "webapps.room.message" || e.type === "webapps.room.state") {
            const data = await unseal(seal, e.data);
            if (data === undefined)
                return;
            e.data = data;
        }
        else if (e.type === "webapps.room.members") {
            const d = ((_a = e.data) !== null && _a !== void 0 ? _a : {});
            await readStates(seal, (_b = d.members) !== null && _b !== void 0 ? _b : []);
        }
        if (seal !== __classPrivateFieldGet(this, _Rooms_active, "f"))
            return;
    }
    const d = ((_c = e.data) !== null && _c !== void 0 ? _c : {});
    switch (e.type) {
        case "webapps.room.message":
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "message", {
                from: (_d = e.from) !== null && _d !== void 0 ? _d : 0,
                to: (_e = e.to) !== null && _e !== void 0 ? _e : "all",
                channel: (_f = e.channel) !== null && _f !== void 0 ? _f : 0,
                data: e.data,
                type: e.type,
                id: e.id,
            });
            break;
        case "webapps.room.members":
            this.members = (_g = d["members"]) !== null && _g !== void 0 ? _g : [];
            this.leader = Number((_h = d["leader"]) !== null && _h !== void 0 ? _h : 0);
            if (this.you)
                this.you = (_j = this.members.find((m) => { var _a; return m.n === ((_a = this.you) === null || _a === void 0 ? void 0 : _a.n); })) !== null && _j !== void 0 ? _j : this.you;
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "members", { members: this.members, leader: this.leader });
            break;
        case "webapps.room.leader":
            this.leader = Number((_k = d["leader"]) !== null && _k !== void 0 ? _k : 0);
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "leader", { leader: this.leader });
            break;
        case "webapps.room.state": {
            const member = this.members.find((m) => m.n === e.from);
            if (member)
                member.state = e.data;
            if (this.you && this.you.n === e.from)
                this.you.state = e.data;
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "state", { from: (_l = e.from) !== null && _l !== void 0 ? _l : 0, data: e.data });
            break;
        }
        case "webapps.room.closed":
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_closed).call(this, String((_m = d["reason"]) !== null && _m !== void 0 ? _m : ""));
            break;
    }
}, _Rooms_closed = function _Rooms_closed(reason) {
    if (__classPrivateFieldGet(this, _Rooms_ended, "f"))
        return;
    this.end();
    __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "closed", { reason });
}, _Rooms_lost = function _Rooms_lost(code, reason) {
    var _a, _b;
    __classPrivateFieldSet(this, _Rooms_ws, null, "f");
    // An old socket's pending decryptions must never deliver controls into
    // the resumed session. Keep the key, but give the next socket a new identity.
    __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_resetWrites).call(this, __classPrivateFieldGet(this, _Rooms_active, "f") && Object.assign({}, __classPrivateFieldGet(this, _Rooms_active, "f")));
    for (const p of __classPrivateFieldGet(this, _Rooms_pending, "f").values())
        p.reject(new RoomsError("disconnected", reason || "the connection went"));
    __classPrivateFieldGet(this, _Rooms_pending, "f").clear();
    if (code === 4001 || code === 4002 || code === 1008)
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_clearRoom).call(this);
    __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "connection", { connected: false, code, reason });
    if (code === 4002)
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_closed).call(this, reason || "ended");
    if (__classPrivateFieldGet(this, _Rooms_ended, "f") || code === 4001 || code === 1008)
        return;
    const wait = Math.min(10000, 250 * 2 ** (__classPrivateFieldSet(this, _Rooms_tries, (_b = __classPrivateFieldGet(this, _Rooms_tries, "f"), _a = _b++, _b), "f"), _a));
    __classPrivateFieldSet(this, _Rooms_reconnect, setTimeout(() => {
        if (__classPrivateFieldGet(this, _Rooms_ended, "f") || __classPrivateFieldGet(this, _Rooms_ws, "f"))
            return;
        this.start()
            .then(async () => {
            const again = __classPrivateFieldGet(this, _Rooms_rejoin, "f");
            if (again)
                await this.join(again).catch(() => {
                    if (__classPrivateFieldGet(this, _Rooms_ws, "f"))
                        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_closed).call(this, "expired");
                });
        })
            .catch(() => __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_lost).call(this, 1006, ""));
    }, wait), "f");
}, _Rooms_send = function _Rooms_send(type, data, ext = {}) {
    const ws = __classPrivateFieldGet(this, _Rooms_ws, "f");
    if (!ws || ws.readyState !== WebSocket.OPEN)
        throw new RoomsError("disconnected", "not connected");
    const e = Object.assign({ specversion: "1.0", type, source: location.pathname, id: nextID() }, ext);
    if (data !== undefined)
        e.data = data;
    ws.send(JSON.stringify(e));
    return e.id;
}, _Rooms_ask = function _Rooms_ask(type, data) {
    return new Promise((resolve, reject) => {
        var _a;
        try {
            const id = __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_send).call(this, type, data);
            __classPrivateFieldGet(this, _Rooms_pending, "f").set(id, { expected: (_a = replies[type]) !== null && _a !== void 0 ? _a : "webapps.room.ok", resolve: (d) => resolve(d), reject });
        }
        catch (err) {
            reject(err);
        }
    });
}, _Rooms_sealFor = function _Rooms_sealFor(room) {
    var _a;
    var _b;
    return ((_a = __classPrivateFieldGet(this, _Rooms_active, "f")) === null || _a === void 0 ? void 0 : _a.room) === room ? __classPrivateFieldGet(this, _Rooms_active, "f") : (_b = __classPrivateFieldGet(this, _Rooms_opened, "f").get(room)) !== null && _b !== void 0 ? _b : null;
}, _Rooms_publish = function _Rooms_publish(type, data, ext = {}) {
    if (__classPrivateFieldGet(this, _Rooms_joining, "f"))
        throw new RoomsError("unavailable", "a join is in progress");
    if (!__classPrivateFieldGet(this, _Rooms_active, "f")) {
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_send).call(this, type, data, ext);
        return;
    }
    if (!__classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_encrypt).call(this, __classPrivateFieldGet(this, _Rooms_active, "f"), encode(JSON.stringify(data)), bytes => __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_send).call(this, type, { sealed: toB64(bytes) }, ext)))
        throw new RoomsError("unavailable", "too many messages waiting for encryption");
}, _Rooms_clearRoom = function _Rooms_clearRoom() {
    __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_resetWrites).call(this, null);
    __classPrivateFieldSet(this, _Rooms_rejoin, null, "f");
    this.you = null;
    this.room = "";
    this.members = [];
    this.leader = 0;
};
/** Whether this page can seal a room: a secure page (https) with Web Crypto, or the old phones' stand-ins. */
export function canSeal() {
    return sealable();
}
/** Connect to this app's rooms with the same transport security as the page. */
export async function connect(o = {}) {
    if (location.protocol !== "http:" && location.protocol !== "https:")
        throw new RoomsError("unsupported", "rooms need an HTTP or HTTPS page");
    const url = new URL(PATH, location.origin);
    url.protocol = location.protocol === "https:" ? "wss:" : "ws:";
    const r = new Rooms(url.href, o.WebSocket);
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
    const key = h.get("webapps.key");
    if (key !== null)
        carried.set(linkID(room, ticket), key);
    h.delete("webapps.room");
    h.delete("webapps.ticket");
    h.delete("webapps.key");
    const rest = h.toString();
    history.replaceState(history.state, "", location.pathname + location.search + (rest ? `#${rest}` : ""));
    return { room, ticket };
}
