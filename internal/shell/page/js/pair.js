// One private, single-use room per phone. Before approval the only state
// in that room is a comparison number. No controller URL or command crosses it.
import { Rooms } from "./rooms.js";
export const socket = () => new Rooms("wss://" + location.host + "/shell/steer");
const limit = 8;
// sixDigits is a number to compare, each as likely as another: twenty random
// bits, drawn again when they make a million or more.
export function sixDigits() {
    const bits = new Uint32Array(1);
    for (;;) {
        const n = crypto.getRandomValues(bits)[0] & 0xfffff;
        if (n < 1_000_000)
            return String(n).padStart(6, "0");
    }
}
export function pairing(display) {
    const sessions = new Map();
    let pending;
    let visible = false;
    const status = (failed = false) => display.status(sessions.size - Number(!!pending), failed);
    async function offer() {
        if (!visible || pending || sessions.size >= limit)
            return;
        const r = pending = socket();
        let opened;
        let dismiss;
        let timer = 0;
        let observer = 0;
        let approved = false;
        let last = "";
        function clear() {
            clearTimeout(timer);
            dismiss?.();
            dismiss = undefined;
            if (pending === r) {
                pending = undefined;
                display.picture();
            }
        }
        function close(failed = false) {
            if (!sessions.delete(r))
                return;
            clear();
            if (opened)
                void r.close(opened.room, opened.owner).catch(() => { });
            r.end();
            status(failed);
            if (!failed)
                void offer();
        }
        function publish() {
            if (!approved || !r.sealed || !r.leading || !sessions.has(r))
                return;
            const data = display.update();
            const json = JSON.stringify(data);
            if (last === json)
                return;
            try {
                r.state(data);
                last = json;
            }
            catch {
                last = "";
            }
        }
        const peer = () => r.members.find(m => m.observer);
        function members() {
            if (!sessions.has(r))
                return;
            const phone = peer();
            if (!r.sealed || !r.leading || (observer && observer !== phone?.n))
                return close();
            if (!phone)
                return;
            if (approved) {
                last = "";
                publish();
                return;
            }
            if (!phone.connected)
                return close();
            if (observer)
                return;
            observer = phone.n;
            display.picture();
            clearTimeout(timer);
            const deadline = Date.now() + 60_000;
            timer = window.setTimeout(close, 60_000);
            const digits = sixDigits();
            try {
                r.state({ compare: digits });
                dismiss = display.confirm(digits, allow => {
                    if (pending !== r)
                        return;
                    if (!allow || Date.now() >= deadline || document.hidden || !r.sealed || !r.leading ||
                        !peer()?.connected || peer()?.n !== observer)
                        return close();
                    clear();
                    approved = true;
                    status();
                    publish();
                    void offer();
                });
            }
            catch {
                close(true);
            }
        }
        sessions.set(r, { close, publish });
        r.on("members", members);
        r.on("message", ({ from, data }) => {
            if (approved && from === observer && sessions.has(r) && r.sealed && r.leading)
                display.receive(data, r, from);
        });
        r.on("closed", () => close(true));
        r.on("connection", e => {
            if (!e.connected && (!approved || !r.room))
                close(true);
        });
        try {
            await r.start();
            if (pending !== r)
                return;
            opened = await r.open({ sealed: true, participants: 1, observers: 1, grace: 20 });
            if (pending !== r)
                return;
            await r.join({ room: opened.room, owner: opened.owner });
            if (pending !== r)
                return;
            if (!r.sealed || !r.leading || r.you?.observer)
                throw new Error();
            const link = await r.link({ page: "/?steer", observer: true, ttl: 120 });
            if (pending !== r || observer)
                return;
            display.picture(link.url);
            timer = window.setTimeout(close, 105_000);
            status();
        }
        catch {
            close(true);
        }
    }
    return {
        show(show) {
            visible = show;
            if (show)
                void offer();
            else if (pending)
                sessions.get(pending)?.close();
        },
        publish() {
            for (const session of sessions.values())
                session.publish();
        },
        stop() {
            visible = false;
            for (const session of sessions.values())
                session.close();
        },
    };
}
