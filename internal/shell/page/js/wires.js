// indre/spec/wires-v1.txt. The owner authenticates the session and agrees
// on the bindings before handing this client an open, dedicated socket.
export const protocol = "indre.wires.v1";
export const Data = 0, Droppable = 1, End = 2, WireError = 4;
const Credit = 8, Window = 65536;
function invalid() { throw new Error("invalid wire frame"); }
function check({ flags, bytes }) {
    if (!(bytes instanceof Uint8Array))
        invalid();
    switch (flags) {
        case Data:
        case Droppable:
            if (bytes.length > Window)
                invalid();
            return;
        case End:
            if (bytes.length)
                invalid();
            return;
        case WireError:
            if (!bytes.length || bytes.length > 256)
                invalid();
            new TextDecoder("utf-8", { fatal: true }).decode(bytes);
            return;
        default: invalid();
    }
}
function cost(f) {
    return f.flags === End || f.flags === WireError ? 0 : Math.max(1024, f.bytes.length);
}
function uint(n) {
    const out = [];
    while (n >= 128) {
        out.push((n & 127) | 128);
        n >>>= 7;
    }
    out.push(n);
    return out;
}
function encode(id, { flags, bytes }) {
    const header = [...uint(id), flags, ...uint(bytes.length)];
    const message = new Uint8Array(header.length + bytes.length);
    message.set(header);
    message.set(bytes, header.length);
    return message;
}
function decode(data) {
    if (!(data instanceof ArrayBuffer) || data.byteLength > Window + 9)
        invalid();
    const b = new Uint8Array(data);
    let i = 0;
    function number() {
        let n = 0;
        for (let shift = 0; shift <= 28; shift += 7) {
            const v = b[i++];
            if (v === undefined || (shift && v === 0) || (shift === 28 && v > 15))
                invalid();
            n += (v & 127) * 2 ** shift;
            if (v < 128)
                return n;
        }
        return invalid();
    }
    const id = number();
    const flags = b[i++];
    const size = number();
    if (size !== b.length - i)
        invalid();
    if (flags === Credit) {
        const credit = number();
        if (!credit || i !== b.length)
            invalid();
        return { id, credit };
    }
    const frame = { flags, bytes: b.subarray(i) };
    check(frame);
    return { id, frame };
}
class Stream {
    incoming = [];
    outgoing = [];
    received = 0;
    queued = 0;
    sent = 0;
    grant = 0;
    readEnd = false;
    writeEnd = false;
    preferData = false;
    wake;
    // Alternate credit and data if both are pending on this wire.
    next() {
        const first = this.outgoing[0];
        const ready = first && this.sent + cost(first) <= Window;
        if (this.grant && (!this.preferData || !ready)) {
            const bytes = new Uint8Array(uint(this.grant));
            this.received -= this.grant;
            this.grant = 0;
            this.preferData = true;
            return { flags: Credit, bytes };
        }
        if (!ready)
            return;
        this.outgoing.shift();
        this.queued -= cost(first);
        this.sent += cost(first);
        this.preferData = false;
        return first;
    }
}
export class Wires {
    #socket;
    #streams = new Map();
    #ids;
    #next = 0;
    #scheduled = false;
    #closed = false;
    constructor(socket, ids) {
        if (socket.readyState !== WebSocket.OPEN || socket.protocol !== protocol)
            invalid();
        for (const id of ids) {
            if (!Number.isInteger(id) || id < 1 || id > 0xffffffff || this.#streams.has(id))
                invalid();
            this.#streams.set(id, new Stream());
        }
        this.#ids = [...this.#streams.keys()];
        this.#socket = socket;
        socket.binaryType = "arraybuffer";
        socket.onerror = socket.onclose = () => this.close();
        socket.onmessage = ({ data }) => {
            if (this.#closed)
                return;
            try {
                const { id, credit, frame } = decode(data);
                const s = this.#stream(id);
                if (credit !== undefined) {
                    if (credit > s.sent)
                        invalid();
                    s.sent -= credit;
                    this.#schedule();
                    return;
                }
                if (s.readEnd || s.received + cost(frame) > Window)
                    invalid();
                s.received += cost(frame);
                s.readEnd = frame.flags === End || frame.flags === WireError;
                s.incoming.push(frame);
                s.wake?.();
            }
            catch {
                this.close();
            }
        };
    }
    #stream(id) {
        return this.#streams.get(id) ?? invalid();
    }
    /** False means the queue is full. A terminal frame always fits. */
    send(id, bytes, flags = Data) {
        const s = this.#stream(id);
        if (this.#closed || this.#socket.readyState !== WebSocket.OPEN || s.writeEnd)
            throw new Error("wire closed");
        const f = { flags, bytes };
        check(f);
        const last = s.outgoing.at(-1);
        const replace = flags === Droppable && last?.flags === Droppable;
        const extra = cost(f) - (replace ? cost(last) : 0);
        if (s.queued + extra > Window)
            return false;
        f.bytes = new Uint8Array(bytes);
        s.queued += extra;
        if (replace)
            s.outgoing.pop();
        s.outgoing.push(f);
        s.writeEnd = flags === End || flags === WireError;
        this.#schedule();
        return true;
    }
    /** One pending read per wire. End and WireError follow all prior data. */
    async read(id) {
        const s = this.#stream(id);
        if (s.wake)
            throw new Error("read already pending");
        if (!s.incoming.length && !s.readEnd && !this.#closed) {
            await new Promise(resolve => { s.wake = resolve; });
            delete s.wake;
        }
        const f = s.incoming.shift();
        if (!f)
            throw new Error("wire closed");
        s.grant += cost(f);
        if (s.grant)
            this.#schedule();
        return f;
    }
    /** Close every wire, cancelling unsent data and releasing the bindings. */
    close() {
        if (this.#closed)
            return;
        this.#closed = true;
        for (const s of this.#streams.values()) {
            s.outgoing.length = 0;
            s.wake?.();
        }
        this.#socket.close();
    }
    #schedule() {
        if (this.#scheduled || this.#closed)
            return;
        this.#scheduled = true;
        queueMicrotask(() => this.#flush());
    }
    #flush() {
        if (this.#closed)
            return;
        if (this.#socket.readyState !== WebSocket.OPEN)
            return this.close();
        let idle = 0;
        while (idle < this.#ids.length) {
            // WebSocket has no drain event. Bound its buffer across all wires.
            if (this.#socket.bufferedAmount >= Window) {
                setTimeout(() => this.#flush(), 16);
                return;
            }
            const id = this.#ids[this.#next];
            this.#next = (this.#next + 1) % this.#ids.length;
            const f = this.#stream(id).next();
            if (!f) {
                idle++;
                continue;
            }
            try {
                this.#socket.send(encode(id, f));
            }
            catch {
                this.close();
                return;
            }
            idle = 0;
        }
        this.#scheduled = false;
    }
}
/** Bind in order. The first name gets id 1, the next id 2. */
export async function connect(token, names) {
    if (location.protocol !== "http:" || !/^([a-z0-9][a-z0-9-]{0,62}\.)+localhost(:\d+)?$/.test(location.host)) {
        throw new Error("wires need a local app origin");
    }
    const url = new URL("/.webapps/wires", location.origin);
    url.protocol = "ws:";
    if (typeof token !== "string" || !token || !Array.isArray(names) || !names.length)
        invalid();
    const binding = JSON.stringify(names.every(n => typeof n === "string")
        ? { token, names }
        : { token, bindings: names.map(n => typeof n === "string" ? { name: n } : n) });
    const ids = names.map((_, i) => i + 1);
    return new Promise((resolve, reject) => {
        const socket = new WebSocket(url.href, protocol);
        const fail = () => {
            socket.onopen = socket.onerror = socket.onclose = socket.onmessage = null;
            socket.close();
            reject(new Error("wire binding failed"));
        };
        socket.onerror = socket.onclose = fail;
        socket.onopen = () => {
            socket.onopen = null;
            if (socket.protocol !== protocol || socket.url !== url.href)
                return fail();
            socket.onmessage = ({ data }) => {
                if (data !== "ok" || socket.readyState !== WebSocket.OPEN)
                    return fail();
                resolve(new Wires(socket, ids));
            };
            try {
                socket.send(binding);
            }
            catch {
                fail();
            }
        };
    });
}
