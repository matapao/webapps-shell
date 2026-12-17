// A screen keeps each phone in its own sealed room, with a single-use ticket.
// Only the active app supplies its controller. The home never handles the controller's input.
import { isRecord } from "./api.js";
import { byId as $, h, icon } from "./dom.js";
import { icons } from "./icons.js";
import { MAX_PANES } from "./layout.js";
import { qrImage } from "./qr.js";
import { joinFromLocation } from "./rooms.js";
import { pairing, socket } from "./pair.js";
import { w } from "./words.js";
const dot = () => h("span", { class: "steer-dot", "aria-hidden": "true" });
function announce(el, text) {
    if (el.textContent !== text)
        el.replaceChildren(dot(), text);
}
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
        event.origin !== new URL(app.url).origin || !isRecord(event.data) || event.data.type !== "webapps.controller")
        return;
    return controllerURL(app, event.data.url);
}
export function command(data, sender, app) {
    if (!sender?.observer || !sender.connected || !isRecord(data) || typeof data.id !== "string")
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
    let paused = false;
    let nextAction = 0;
    const frameFor = (a) => [...$("stage").querySelectorAll("iframe.app-frame")].find(f => f.src === a.url);
    function picture(url) {
        const src = url && qrImage(url);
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
    function confirm(digits, decide) {
        pop.hidePopover?.();
        const dialog = h("dialog", { class: "pair-card", "aria-labelledby": "pair-title", "aria-describedby": "pair-digits pair-access", oncancel: () => decide(false) }, h("h2", { id: "pair-title", text: w("pairTitle") }), ...number(digits), h("p", { id: "pair-access", text: w("pairAccess") }), h("div", {}, h("button", { class: "button", id: "pair-deny", text: w("deny"), autofocus: true, onclick: () => decide(false) }), h("button", { class: "button primary", id: "pair-allow", text: w("allow"), onclick: () => decide(true) })));
        document.body.append(dialog);
        dialog.showModal();
        return () => {
            dialog.close();
            dialog.remove();
        };
    }
    function update() {
        const pads = panes().flatMap(id => {
            const a = app(id);
            const frame = a && frameFor(a);
            return frame ? [{ id, url: controllers.get(frame) ?? "" }] : [];
        });
        return pads.length > 1 ? { pads } : pads[0] ?? { id: "", url: "" };
    }
    const sessions = pairing({
        picture, confirm, update,
        status(phones, failed) {
            const label = w(phones === 1 ? "steerOne" : phones ? "steerMany" : failed ? "steerUnavailable" : "steerNone")
                .replace("{n}", String(phones));
            announce(state, label);
            caption.textContent = phones ? label : w("steer");
            document.body.classList.toggle("steer-live", !!phones);
            stop.hidden = !phones && !large.hasAttribute("src");
        },
        receive(data, r, from) {
            if (performance.now() < nextAction)
                return;
            const id = command(data, r.members.find(m => m.n === from), app);
            if (id === undefined || (id && panes().length))
                return;
            nextAction = performance.now() + 200;
            if (id || panes().length)
                open(id);
        },
    });
    window.addEventListener("message", (event) => {
        // The home and opaque sandboxed game frames cannot be an app's public origin.
        if (event.origin === location.origin || event.origin === "null")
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
            sessions.publish();
            return;
        }
    });
    function changed() {
        const home = !panes().length && !document.hidden;
        if (!home)
            pop.hidePopover?.();
        sessions.show(home && !paused && (wide.matches || (typeof pop.showPopover === "function" && pop.matches(":popover-open"))));
        preview.hidden = !wide.matches || !large.hasAttribute("src");
        sessions.publish();
    }
    stop.onclick = () => {
        paused = true;
        sessions.stop();
        pop.hidePopover?.();
    };
    pop.addEventListener("beforetoggle", e => {
        if (e.newState === "open") {
            paused = false;
            sessions.show(true);
        }
    });
    pop.addEventListener("toggle", () => {
        if (!wide.matches && !document.querySelector(".pair-card"))
            changed();
    });
    window.addEventListener("pagehide", () => sessions.stop());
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
    if (!isRecord(data))
        return;
    const list = Array.isArray(data.pads) ? data.pads : [data];
    if (!list.length || list.length > MAX_PANES)
        return;
    const pads = [];
    for (const value of list) {
        if (!isRecord(value) || typeof value.id !== "string")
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
function number(digits) {
    // Read all six digits individually, including leading zeroes.
    return [h("strong", { class: "pair-number", dir: "ltr", "aria-hidden": "true", text: digits }),
        h("span", { class: "visually-hidden", id: "pair-digits", text: digits.split("").join(" ") })];
}
export async function phone(app) {
    const join = invitation();
    const r = socket();
    const grid = $("app-grid");
    const status = $("bar-tagline");
    status.setAttribute("role", "status");
    const match = h("div", { class: "pair-card", role: "status", hidden: true });
    grid.before(match);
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
    let available = [];
    function show(pads, id) {
        const focused = document.activeElement;
        const pad = pads.find(p => p.id === id) ?? pads[0];
        active = pad?.id ?? "";
        $("dock").hidden = !pad;
        if (available.length !== pads.length || pads.some((p, i) => p.id !== available[i]?.id)) {
            choose.replaceChildren();
            if (pads.length > 1)
                for (const p of pads) {
                    choose.append(h("button", { type: "button", class: "dock-item", text: app(p.id)?.name ?? p.id,
                        onclick: () => show(available, p.id) }));
                }
        }
        available = pads;
        for (const [i, button] of choose.querySelectorAll("button").entries())
            button.setAttribute("aria-pressed", String(pads[i] === pad));
        if (live)
            announce(status, pad && !pad.url ? app(pad.id)?.name ?? pad.id : w("steering"));
        grid.hidden = !!pad || !live;
        if (pad && (grid.contains(focused) || (focused && !focused.isConnected)))
            home.focus();
        if (live && !pad && (focused === home || focused === panel || !focused?.isConnected))
            grid.querySelector("a")?.focus();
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
        match.hidden = true;
        grid.inert = true;
        document.body.classList.remove("steer-live");
        if (ended)
            r.end();
        show([], "");
        announce(status, w(ended ? "steerLost" : "steerReaching"));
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
        const value = data ?? screen.state;
        if (!live && isRecord(value) && typeof value.compare === "string" && /^[0-9]{6}$/.test(value.compare)) {
            match.replaceChildren(h("h2", { text: w("pairTitle") }), ...number(value.compare), h("p", { text: w("pairWait") }));
            match.hidden = false;
            announce(status, w("pairPending"));
            return;
        }
        match.hidden = true;
        const pads = controls(value, app);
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
    window.addEventListener("pagehide", () => {
        if (r.you?.observer)
            void r.leave().catch(() => { });
        wait(true);
    });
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
