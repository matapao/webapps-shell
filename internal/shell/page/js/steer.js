// One public screen leads a sealed room. Each phone joins as an observer with a single-use ticket.
// Only the active app supplies its controller. The home never handles the controller's input.
import { byId as $, h, icon } from "./dom.js";
import { icons } from "./icons.js";
import { MAX_PANES } from "./layout.js";
import { qrImage } from "./qr.js";
import { joinFromLocation, Rooms } from "./rooms.js";
import { w } from "./words.js";
const socket = () => new Rooms("wss://" + location.host + "/shell/steer");
const dot = () => h("span", { class: "steer-dot", "aria-hidden": "true" });
const record = (x) => typeof x === "object" && x !== null;
// Check the exact installed public origin and directory on BOTH devices. Only a fragment
// carries the invitation. No cross-app URLs, credentials, queries, or encoded path tricks.
export function controllerURL(app, value) {
    if (value === "")
        return "";
    if (typeof value !== "string" || value.length > 1024 || !value.startsWith(app.url))
        return;
    try {
        const url = new URL(value);
        if (url.protocol !== "https:" || url.origin === location.origin || url.href !== value ||
            app.url !== url.origin + "/apps/" + app.id + "/" || !url.hash)
            return;
        if (/^(?:[\w-]+\/)*(?:[\w-]+(?:\.html)?)?#[!-~]+$/.test(value.slice(app.url.length)))
            return value;
    }
    catch { /* An invalid app message changes nothing. */ }
    return undefined;
}
export function announcement(app, frame, event) {
    if (!event.source || event.source !== frame.contentWindow || frame.src !== app.url ||
        event.origin !== new URL(app.url).origin || !record(event.data) || event.data.type !== "webapps.controller")
        return;
    return controllerURL(app, event.data.url);
}
export function command(data, sender, app) {
    if (!sender?.observer || !sender.connected || !record(data) || typeof data.id !== "string")
        return;
    return data.id === "" || app(data.id) ? data.id : undefined;
}
export function screen(app, panes, open) {
    const pop = $("steer-pop");
    const large = $("steer-qr", HTMLImageElement);
    const state = $("steer-state");
    const stop = $("steer-stop", HTMLButtonElement);
    const small = h("img", { alt: "", width: 144, height: 144 });
    const caption = h("span", { text: w("steer") });
    const preview = h("button", { type: "button", id: "steer-preview", popovertarget: pop.id, hidden: true }, small, caption);
    $("home").append(preview);
    const wide = matchMedia("(min-width: 760px) and (min-height: 530px)");
    const controllers = new WeakMap();
    let room;
    let opened;
    let last = "";
    let phones = 0;
    let renew = 0;
    let issuing = false;
    let ready = false;
    let paused = false;
    const frameFor = (a) => [...$("stage").querySelectorAll("iframe.app-frame")].find(f => f.src === a.url);
    function picture(src) {
        for (const image of [large, small]) {
            if (src)
                image.src = src;
            else
                image.removeAttribute("src");
            image.hidden = !src;
        }
        preview.hidden = !src || !wide.matches;
        if (large.parentElement)
            large.parentElement.hidden = !src;
    }
    function status(label) {
        state.replaceChildren(dot(), label);
        caption.textContent = phones ? label : w("steer");
        document.body.classList.toggle("steer-live", !!phones);
        stop.hidden = !room;
    }
    function end(failed = false) {
        const old = room;
        room = undefined;
        clearTimeout(renew);
        if (old && opened)
            void old.close(opened.room, opened.owner).catch(() => { });
        old?.end();
        opened = undefined;
        ready = issuing = false;
        last = "";
        phones = 0;
        picture();
        status(w(failed ? "steerUnavailable" : "steerNone"));
    }
    function publish() {
        if (!room || !ready || !room.sealed || !room.leading)
            return;
        const pads = panes().flatMap(id => {
            const a = app(id);
            const frame = a && frameFor(a);
            return frame ? [{ id, url: controllers.get(frame) ?? "" }] : [];
        });
        const data = pads.length > 1 ? { pads } : pads[0] ?? { id: "", url: "" };
        const json = JSON.stringify(data);
        if (last === json)
            return;
        try {
            room.state(data);
            last = json;
        }
        catch {
            last = "";
        }
    }
    window.addEventListener("message", (event) => {
        // The home and opaque sandboxed game frames cannot be an app's public origin.
        if (!room || event.origin === location.origin || event.origin === "null")
            return;
        for (const id of panes()) {
            const a = app(id);
            const frame = a && frameFor(a);
            if (!a || !frame)
                continue;
            const url = announcement(a, frame, event);
            if (url === undefined)
                continue;
            controllers.set(frame, url);
            publish();
            return;
        }
    });
    async function issue(r) {
        if (issuing || !ready || document.hidden || r !== room || !r.sealed || !r.leading || panes().length)
            return;
        issuing = true;
        clearTimeout(renew);
        try {
            const link = await r.link({ page: "/?steer", observer: true, ttl: 120 });
            if (r !== room || !ready || document.hidden || panes().length)
                return;
            picture(qrImage(link.url));
            renew = window.setTimeout(() => void issue(r), 105_000);
        }
        catch {
            if (r === room && ready)
                end(true);
        }
        finally {
            if (r === room)
                issuing = false;
        }
    }
    async function begin() {
        if (room || panes().length)
            return;
        const r = room = socket();
        status(w("steerReaching"));
        let nextAction = 0;
        const members = () => {
            if (room !== r || !r.sealed || !r.leading || r.you?.observer)
                return;
            ready = true;
            const count = r.members.filter(m => m.observer && m.connected).length;
            if (count > phones)
                picture();
            phones = count;
            last = ""; // Recover an update missed during a disconnect or a busy room.
            status(w(count === 1 ? "steerOne" : count ? "steerMany" : "steerNone").replace("{n}", String(count)));
            publish();
            if (!large.hasAttribute("src"))
                void issue(r);
        };
        r.on("message", ({ from, data }) => {
            if (room !== r || !ready || !r.sealed || !r.leading || performance.now() < nextAction)
                return;
            const id = command(data, r.members.find(m => m.n === from), app);
            if (id === undefined || (id && panes().length))
                return;
            nextAction = performance.now() + 200;
            if (id || panes().length)
                open(id);
        });
        r.on("members", members);
        r.on("closed", () => { if (room === r)
            end(true); });
        r.on("connection", e => {
            if (room !== r || e.connected)
                return;
            if (!r.room)
                return end(true);
            ready = false;
            last = "";
            picture();
            status(w("steerReaching"));
        });
        try {
            await r.start();
            const o = await r.open({ sealed: true, participants: 1, observers: 8, grace: 20 });
            if (room !== r)
                return;
            opened = o;
            await r.join({ room: o.room, owner: o.owner });
            if (!r.sealed || !r.leading)
                throw new Error();
            members();
        }
        catch {
            if (room === r)
                end(true);
        }
    }
    function changed() {
        if (panes().length || document.hidden) {
            pop.hidePopover?.();
            picture();
            clearTimeout(renew);
            if (!phones && !room?.members.some(m => m.observer))
                end();
        }
        else if (room) {
            preview.hidden = !wide.matches || !large.hasAttribute("src");
            if (!large.hasAttribute("src"))
                void issue(room);
        }
        else if (wide.matches && !paused)
            void begin();
        publish();
    }
    stop.onclick = () => {
        paused = true;
        end();
        pop.hidePopover?.();
    };
    pop.addEventListener("beforetoggle", e => {
        if (e.newState === "open") {
            paused = false;
            void begin();
        }
    });
    window.addEventListener("pagehide", () => end());
    window.addEventListener("pageshow", e => { if (e.persisted)
        changed(); });
    document.addEventListener("visibilitychange", changed);
    wide.addEventListener("change", changed);
    picture();
    return changed;
}
// Remove the whole invitation from history before joining. Never try an unsealed fallback.
export function invitation() {
    if (/^#webapps\.room=[a-f0-9]{12}&webapps\.ticket=[a-f0-9]{36}&webapps\.key=[\w-]{43}$/.test(location.hash))
        return joinFromLocation();
    history.replaceState(null, "", location.pathname + location.search);
    return undefined;
}
export function controls(data, app) {
    if (!record(data))
        return;
    const list = Array.isArray(data.pads) ? data.pads : [data];
    if (!list.length || list.length > MAX_PANES)
        return;
    const pads = [];
    for (const value of list) {
        if (!record(value) || typeof value.id !== "string")
            return;
        if (list.length === 1 && value.id === "" && value.url === "")
            return [];
        const a = app(value.id);
        const url = a && controllerURL(a, value.url);
        if (url === undefined || pads.some(p => p.id === value.id))
            return;
        pads.push({ id: value.id, url });
    }
    return pads;
}
export async function phone(app) {
    const join = invitation();
    const r = socket();
    const grid = $("app-grid");
    const status = $("bar-tagline");
    let panel;
    const choose = h("div", { id: "steer-choose" });
    const home = h("button", { type: "button", id: "steer-home", class: "dock-item", onclick: () => send("") }, icon(icons.grid), w("steerHome"));
    $("dock").replaceChildren(home, choose);
    $("dock").hidden = true;
    $("to-split").hidden = true;
    let live = false;
    let active = "";
    let current = "";
    let leader = 0;
    function show(pads, id) {
        const pad = pads.find(p => p.id === id) ?? pads[0];
        active = pad?.id ?? "";
        $("dock").hidden = !pad;
        choose.replaceChildren();
        if (pads.length > 1)
            for (const p of pads) {
                choose.append(h("button", { type: "button", class: "dock-item", text: app(p.id)?.name ?? p.id,
                    "aria-pressed": String(p === pad), onclick: () => show(pads, p.id) }));
            }
        status.replaceChildren(dot(), pad && !pad.url ? app(pad.id)?.name ?? pad.id : w("steering"));
        grid.hidden = !!pad;
        if ((pad?.url ?? "") === current)
            return;
        current = pad?.url ?? "";
        panel?.remove();
        panel = undefined;
        if (!current)
            return;
        panel = h("iframe", {
            id: "steer-controller", src: current, title: app(active)?.name, referrerpolicy: "no-referrer",
            sandbox: "allow-same-origin allow-scripts", allow: "accelerometer; gyroscope; autoplay; screen-wake-lock",
        });
        $("home").append(panel);
    }
    function wait(ended) {
        live = false;
        grid.inert = true;
        document.body.classList.remove("steer-live");
        if (ended)
            r.end();
        show([], "");
        status.replaceChildren(dot(), w(ended ? "steerLost" : "steerReaching"));
    }
    function send(id) {
        if (!live || !leader || r.leader !== leader || !r.sealed)
            return;
        try {
            r.send({ id }, { to: "leader" });
        }
        catch {
            wait(false);
        }
    }
    grid.addEventListener("click", event => {
        event.preventDefault();
        const id = event.target instanceof Element && event.target.closest("[data-app]")?.dataset.app;
        if (id && app(id))
            send(id);
    });
    function refresh(data) {
        if (!leader || !r.sealed || !r.you?.observer)
            return;
        const screen = r.members.find(m => m.n === leader && !m.observer);
        if (!screen)
            return wait(true);
        if (!screen.connected || leader !== r.leader)
            return wait(false);
        const pads = controls(data ?? screen.state, app);
        if (!pads)
            return wait(false);
        live = true;
        grid.inert = false;
        document.body.classList.add("steer-live");
        show(pads, active);
    }
    wait(false);
    if (!join)
        return wait(true);
    r.on("state", ({ from, data }) => { if (from === leader)
        refresh(data); });
    r.on("members", () => refresh());
    r.on("leader", e => { if (leader && e.leader !== leader)
        wait(false); });
    r.on("closed", () => wait(true));
    r.on("connection", e => { if (!e.connected)
        wait(!r.room); });
    window.addEventListener("pagehide", () => wait(true));
    try {
        await r.start();
        const joined = await r.join({ ...join, observer: true });
        if (!r.sealed || !joined.you.observer || !joined.leader || joined.leader === joined.you.n)
            return wait(true);
        leader = joined.leader;
        refresh();
    }
    catch {
        wait(true);
    }
}
