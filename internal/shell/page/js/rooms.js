// The rooms' client: what an app's page imports, as
// `import { connect } from "/.webapps/rooms.js"`, to meet its other pages
// live, on this computer, on other devices and on a public name alike. One
// socket a page; every message a CloudEvent in its JSON format; binary
// messages [channel][to or from][flags][bytes], flags 1 droppable. It knows no app: what roles,
// messages and states mean is the app's.
var __classPrivateFieldSet = (this && this.__classPrivateFieldSet) || function (receiver, state, value, kind, f) {
    if (kind === "m") throw new TypeError("Private method is not writable");
    if (kind === "a" && !f) throw new TypeError("Private accessor was defined without a setter");
    if (typeof state === "function" ? receiver !== state || !f : !state.has(receiver)) throw new TypeError("Cannot write private member to an object whose class did not declare it");
    return (kind === "a" ? f.call(receiver, value) : f ? f.value = value : state.set(receiver, value)), value;
};
var __classPrivateFieldGet = (this && this.__classPrivateFieldGet) || function (receiver, state, kind, f) {
    if (kind === "a" && !f) throw new TypeError("Private accessor was defined without a getter");
    if (typeof state === "function" ? receiver !== state || !f : !state.has(receiver)) throw new TypeError("Cannot read private member from an object whose class did not declare it");
    return kind === "m" ? f : kind === "a" ? f.call(receiver) : f ? f.value : state.get(receiver);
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
var _Rooms_instances, _Rooms_url, _Rooms_WS, _Rooms_source, _Rooms_ws, _Rooms_pending, _Rooms_handlers, _Rooms_rejoin, _Rooms_ended, _Rooms_reconnect, _Rooms_tries, _Rooms_emit, _Rooms_heard, _Rooms_closed, _Rooms_lost, _Rooms_send, _Rooms_ask, _Rooms_clearRoom;
const PROTOCOL = "webapps.rooms.v1";
const PATH = "/.webapps/rooms";
/** Bytes waiting to go, past which a droppable message isn't sent. */
const BEHIND = 16 << 10;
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
let seq = 0;
const nextID = () => `${Date.now().toString(36)}-${(++seq).toString(36)}`;
/** The rooms of this page's app, on one socket. */
export class Rooms {
    constructor(url, WS = WebSocket) {
        _Rooms_instances.add(this);
        _Rooms_url.set(this, void 0);
        _Rooms_WS.set(this, void 0);
        _Rooms_source.set(this, "/apps/" + location.pathname.split("/")[2] + "/rooms");
        _Rooms_ws.set(this, null);
        _Rooms_pending.set(this, new Map());
        _Rooms_handlers.set(this, new Map());
        _Rooms_rejoin.set(this, null);
        _Rooms_ended.set(this, false);
        _Rooms_reconnect.set(this, 0);
        _Rooms_tries.set(this, 0);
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
            const ws = new (__classPrivateFieldGet(this, _Rooms_WS, "f"))(__classPrivateFieldGet(this, _Rooms_url, "f"), PROTOCOL);
            __classPrivateFieldSet(this, _Rooms_ws, ws, "f");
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
    /** Opens a room; join it (with its owner) to be in it. */
    open(o = {}) {
        return __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.open", o);
    }
    /** Joins a room: one a socket. */
    async join(o) {
        const w = await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.join", o);
        if (__classPrivateFieldGet(this, _Rooms_ended, "f"))
            throw new RoomsError("closed", "the room closed");
        this.you = w.you;
        this.room = w.room;
        this.leader = w.leader;
        this.members = w.members;
        // Coming back is as this member, whatever it first joined with.
        __classPrivateFieldSet(this, _Rooms_rejoin, { room: w.room, resume: w.resume }, "f");
        return w;
    }
    /** A message to everyone else, the leader or one member, as JSON. */
    send(data, o = {}) {
        const { to, channel } = address(o);
        const ext = {};
        if (to !== "all")
            ext.to = String(to);
        if (channel)
            ext.channel = channel;
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_send).call(this, "webapps.room.send", data, ext);
    }
    /**
     * Bytes to everyone else, the leader or one member, as they are. Droppable
     * ones (a stream's, which the next replaces) are left out for a reader
     * already behind, and not sent while this socket is: it says whether it sent.
     */
    sendBytes(bytes, o = {}) {
        const { to, channel } = address(o);
        const ws = __classPrivateFieldGet(this, _Rooms_ws, "f");
        if (!ws || ws.readyState !== WebSocket.OPEN)
            return false;
        if (o.droppable && ws.bufferedAmount > BEHIND)
            return false;
        const frame = new Uint8Array(bytes.length + 3);
        frame[0] = channel;
        frame[1] = to === "leader" ? 255 : to === "all" ? 0 : to;
        frame[2] = o.droppable ? 1 : 0;
        frame.set(bytes, 3);
        ws.send(frame);
        return true;
    }
    /** The bytes this socket has yet to send. */
    get buffered() {
        var _a;
        var _b;
        return (_b = (_a = __classPrivateFieldGet(this, _Rooms_ws, "f")) === null || _a === void 0 ? void 0 : _a.bufferedAmount) !== null && _b !== void 0 ? _b : 0;
    }
    /** This member's state: everyone hears it, and members() shows it. */
    state(data) {
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_send).call(this, "webapps.room.state", data);
    }
    /** A link that joins the room once, as the role given: the opener's or the leader's to make. */
    async link(o = {}) {
        const { page } = o, rest = __rest(o, ["page"]);
        const l = await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.link", rest);
        const base = new URL(page !== null && page !== void 0 ? page : location.pathname + location.search, location.href);
        base.hash = `webapps.room=${encodeURIComponent(l.room)}&webapps.ticket=${encodeURIComponent(l.ticket)}`;
        return Object.assign(Object.assign({}, l), { url: base.href });
    }
    /** A QR code of a link of this app's own, as a PNG data URL. */
    async qr(text) {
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
        await __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_ask).call(this, "webapps.room.close", { room, owner });
        if (this.room === room)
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
        __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_clearRoom).call(this);
        (_a = __classPrivateFieldGet(this, _Rooms_ws, "f")) === null || _a === void 0 ? void 0 : _a.close(1000);
    }
}
_Rooms_url = new WeakMap(), _Rooms_WS = new WeakMap(), _Rooms_source = new WeakMap(), _Rooms_ws = new WeakMap(), _Rooms_pending = new WeakMap(), _Rooms_handlers = new WeakMap(), _Rooms_rejoin = new WeakMap(), _Rooms_ended = new WeakMap(), _Rooms_reconnect = new WeakMap(), _Rooms_tries = new WeakMap(), _Rooms_instances = new WeakSet(), _Rooms_emit = function _Rooms_emit(type, e) {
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
}, _Rooms_heard = function _Rooms_heard(raw) {
    var _a, _b, _c, _d, _e, _f, _g, _h, _j, _k, _l, _m, _o, _p, _q, _r;
    if (__classPrivateFieldGet(this, _Rooms_ended, "f"))
        return;
    if (raw instanceof ArrayBuffer) {
        const b = new Uint8Array(raw);
        if (b.length >= 3)
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "bytes", {
                channel: (_a = b[0]) !== null && _a !== void 0 ? _a : 0,
                from: (_b = b[1]) !== null && _b !== void 0 ? _b : 0,
                droppable: (((_c = b[2]) !== null && _c !== void 0 ? _c : 0) & 1) === 1,
                bytes: b.subarray(3),
            });
        return;
    }
    let e;
    try {
        e = JSON.parse(String(raw));
    }
    catch (_s) {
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
    const d = ((_g = e.data) !== null && _g !== void 0 ? _g : {});
    switch (e.type) {
        case "webapps.room.message":
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "message", {
                from: (_h = e.from) !== null && _h !== void 0 ? _h : 0,
                to: (_j = e.to) !== null && _j !== void 0 ? _j : "all",
                channel: (_k = e.channel) !== null && _k !== void 0 ? _k : 0,
                data: e.data,
                type: e.type,
                id: e.id,
            });
            break;
        case "webapps.room.members":
            this.members = (_l = d["members"]) !== null && _l !== void 0 ? _l : [];
            this.leader = Number((_m = d["leader"]) !== null && _m !== void 0 ? _m : 0);
            if (this.you)
                this.you = (_o = this.members.find((m) => { var _a; return m.n === ((_a = this.you) === null || _a === void 0 ? void 0 : _a.n); })) !== null && _o !== void 0 ? _o : this.you;
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "members", { members: this.members, leader: this.leader });
            break;
        case "webapps.room.leader":
            this.leader = Number((_p = d["leader"]) !== null && _p !== void 0 ? _p : 0);
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "leader", { leader: this.leader });
            break;
        case "webapps.room.state": {
            const member = this.members.find((m) => m.n === e.from);
            if (member)
                member.state = e.data;
            if (this.you && this.you.n === e.from)
                this.you.state = e.data;
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_emit).call(this, "state", { from: (_q = e.from) !== null && _q !== void 0 ? _q : 0, data: e.data });
            break;
        }
        case "webapps.room.closed":
            __classPrivateFieldGet(this, _Rooms_instances, "m", _Rooms_closed).call(this, String((_r = d["reason"]) !== null && _r !== void 0 ? _r : ""));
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
}, _Rooms_clearRoom = function _Rooms_clearRoom() {
    __classPrivateFieldSet(this, _Rooms_rejoin, null, "f");
    this.you = null;
    this.room = "";
    this.members = [];
    this.leader = 0;
};
/** Connects this page to its app's rooms: by the page's WebSocket, or WS. */
export async function connect(o = {}) {
    const url = new URL(PATH, location.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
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
    h.delete("webapps.room");
    h.delete("webapps.ticket");
    const rest = h.toString();
    history.replaceState(history.state, "", location.pathname + location.search + (rest ? `#${rest}` : ""));
    return { room, ticket };
}
