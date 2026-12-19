// The stage: one app (or an app's maker) filling the page, or apps side by
// side with thin lines between, which drag. Browser tabs keep their own
// navigation. Installed windows share navigation across all panes.
import { requireHomeWorker } from "./api.js";
import { byId as $, h, icon, reloadFrame } from "./dom.js";
import { starterPreview } from "./creator.js";
import { icons } from "./icons.js";
import { CREATOR, MIN_SHARE, arrange, isWebView, makeOf, roomPage, viewOf } from "./layout.js";
import { w } from "./words.js";
/** The same name in the tab title and the split controls. */
export function paneLabel(key, app) {
    if (key === CREATOR)
        return w("creator");
    if (isWebView(key))
        return "WebView";
    const made = makeOf(key);
    const name = app(made || key)?.name || made || key;
    return made ? w("making", name) : name;
}
/** A narrow screen, as a phone's held upright: apps side by side there stack, each the screen's width. */
const narrow = matchMedia("(max-width: 640px)");
// Capture the launch mode before an app enters native fullscreen.
export const standalone = matchMedia("(display-mode: standalone)").matches ||
    matchMedia("(display-mode: window-controls-overlay)").matches ||
    navigator.standalone === true;
/** Back steps through the browser's joint history, including cross-origin frames.
 *  All apps always goes directly to the overview. No child message grants navigation. */
function navigation(stage, home, appAction) {
    // A standalone deep link may have no earlier entry. Add the overview once.
    if (standalone && viewOf(location.hash).kind === "panes" && !history.state?.fromHome) {
        const target = location.href;
        history.replaceState(null, "", location.pathname + location.search);
        history.pushState({ fromHome: true }, "", target);
    }
    const label = w("stageNavigation");
    const edge = h("button", { type: "button", class: "stage-edge", title: label,
        "aria-label": label, "aria-haspopup": "dialog" });
    const close = h("button", { type: "button", "aria-label": w("close"), onclick: () => menu.close() }, icon(icons.cross));
    const menu = h("dialog", { class: "stage-nav", "aria-label": label });
    const title = h("span", { class: "stage-title", dir: "auto" });
    const controls = h("nav", { class: "stage-controls", "aria-label": label }, h("button", { type: "button", class: "stage-back", text: w("stageBack"),
        onclick: () => { menu.close(); history.back(); } }), h("button", { type: "button", class: "stage-home",
        onclick: () => { menu.close(); home(); } }, icon(icons.grid), w("stageHome")), title, appAction, close);
    menu.onclick = (e) => { if (e.target === menu)
        menu.close(); };
    stage.append(edge, menu);
    // One set of controls, in the window bar on desktop and a swipe menu
    // on smaller displays. Moving them never reloads a running app.
    function arrangeControls() {
        const bar = standalone && !narrow.matches;
        menu.close();
        edge.hidden = bar;
        close.hidden = bar;
        title.hidden = !bar;
        stage.classList.toggle("with-nav", bar);
        if (bar)
            stage.prepend(controls);
        else
            menu.append(controls);
    }
    arrangeControls();
    if (standalone)
        narrow.addEventListener("change", arrangeControls);
    // Listen only on this small target. The app keeps its gestures everywhere else.
    let start;
    let dragged = false;
    edge.onpointerdown = (e) => {
        if (!e.isPrimary || e.button !== 0)
            return;
        start = e;
        dragged = false;
        edge.setPointerCapture(e.pointerId);
    };
    edge.onpointerup = (e) => {
        if (start?.pointerId !== e.pointerId)
            return;
        const dx = e.clientX - start.clientX;
        const dy = Math.abs(e.clientY - start.clientY);
        start = undefined;
        dragged = Math.abs(dx) > 10 || dy > 10;
        if (dx >= 60 && dx > dy * 2)
            history.back();
    };
    edge.onlostpointercapture = () => { start = undefined; };
    edge.onclick = (e) => {
        if (!dragged || e.detail === 0)
            menu.showModal();
    };
    return { menu, edge, title };
}
// The fixed launch page stays alongside the pane. It can ask Home for a
// new pass if the browser evicts the worker. It cannot choose a target.
const launches = new WeakMap();
function launchPage(status, app, origin, failed, room) {
    if (room && room.origin !== origin)
        return failed();
    const source = app.src;
    const helper = h("iframe", { hidden: true, "aria-hidden": "true", tabindex: -1, dataset: { page: origin }, src: source });
    let opening = true;
    const timer = window.setTimeout(() => {
        if (opening && helper.isConnected) {
            helper.remove();
            failed();
        }
    }, 30000);
    launches.set(helper, message => {
        try {
            requireHomeWorker();
        }
        catch {
            helper.remove();
            failed();
            return;
        }
        if (message === "webapps:ready")
            helper.contentWindow?.postMessage("webapps:frame", origin);
        if (message === "webapps:opened" && opening) {
            clearTimeout(timer);
            opening = false;
            app.src = room ? origin + "/#" + new URLSearchParams({ room: room.href, home: location.origin }) : origin + "/.webapps/launch";
            status.replaceWith(app);
        }
        if (message === "webapps:renew" && !opening && app.isConnected) {
            helper.contentWindow?.location.replace(source);
        }
    });
    status.after(helper);
}
/** A frame hides TLS and network errors from Home. Follow the same route
 *  without an app credential before navigating. An opaque response means
 *  the other address answered. The real launch still checks every grant. */
async function openOnDevice(slot, frame, room) {
    const status = h("div", { class: "app-opening", role: "status" }, w("openingApp", frame.title));
    slot.replaceChildren(status);
    let message = w("appUnreachable");
    const failed = () => status.replaceChildren(h("strong", { text: frame.title }), h("span", { text: message }), h("button", { type: "button", class: "button", text: w("retry"), onclick: () => void openOnDevice(slot, frame, room) }));
    try {
        requireHomeWorker();
        const response = await fetch(frame.src, {
            method: "HEAD", mode: "no-cors", credentials: "same-origin", cache: "no-store",
            referrerPolicy: "no-referrer", signal: AbortSignal.timeout?.(15000),
        });
        if (response.type === "opaque" || response.status === 204) {
            const target = response.headers.get("X-WebApps-Page");
            if (!status.isConnected)
                return;
            requireHomeWorker();
            if (target)
                launchPage(status, frame, target, failed, room);
            else if (room)
                failed();
            else
                status.replaceWith(frame);
            return;
        }
        if (response.status === 403 || response.status === 404)
            message = w("viewGone");
    }
    catch {
        // The browser cannot disclose whether DNS, TLS or the connection failed.
    }
    failed();
}
export function setupStage(o) {
    const stage = $("stage");
    let invitation = o.paired ? roomPage(location.hash) : undefined;
    if (invitation)
        history.replaceState(history.state, "", "/#app=" + invitation.app);
    // Only acknowledge the expected origin in the frame opened for this app.
    // No credentials or commands cross the window boundary.
    if (o.paired)
        window.addEventListener("message", event => {
            if (!event.source || typeof event.data !== "string" || !event.data.startsWith("webapps:"))
                return;
            for (const frame of stage.querySelectorAll("iframe[data-page]")) {
                if (frame.contentWindow === event.source && frame.dataset.page === event.origin) {
                    launches.get(frame)?.(event.data);
                    return;
                }
            }
        });
    const appAction = o.paired && standalone
        ? h("button", { type: "button", class: "stage-retry", hidden: true }, w("retry"))
        : o.creator && o.openCreator
            ? h("button", { type: "button", class: "stage-creator", hidden: true }, icon(icons.creator), w("openCreator"))
            : null;
    let nav = standalone ? navigation(stage, o.home, appAction) : null;
    const slots = new Map();
    let lineEls = [];
    let lines = [];
    let view = null;
    let cancelDrag;
    function singleApp() {
        const key = view?.panes.length === 1 ? view.panes[0] : undefined;
        return key && key !== CREATOR && !makeOf(key) && o.app(key) ? key : undefined;
    }
    if (appAction)
        appAction.onclick = () => {
            const app = singleApp();
            if (!app || !nav || (!nav.edge.hidden && !nav.menu.open))
                return;
            nav.menu.close();
            if (o.paired)
                shown.reload(app);
            else
                o.openCreator?.(app);
        };
    // The divider belongs to the shell. Turning a slot preserves its frame, origin and live session.
    const handle = h("button", { type: "button", class: "split-handle", title: w("splitTools"),
        "aria-label": w("splitTools"), "aria-haspopup": "dialog", hidden: true }, icon(icons.dots));
    const axis = h("button", { type: "button", class: "split-axis" });
    const tools = h("dialog", { class: "split-tools", "aria-label": w("splitTools") });
    const range = h("input", { type: "range", min: MIN_SHARE, step: "any" });
    const caption = h("span");
    const size = h("label", { class: "split-size" }, caption, range);
    let editing = 0;
    stage.append(handle, tools);
    let manualColumns = false;
    let dragged = false;
    function openTools(i, trigger) {
        if (!view || !lines[i] || tools.open)
            return;
        editing = i;
        const pair = view.panes.length === 2;
        const turns = (pair ? view.panes : []).map((key) => {
            const label = w("turnPane", paneLabel(key, o.app));
            const turn = h("button", { type: "button", class: "split-turn",
                "aria-pressed": String(slots.get(key)?.classList.contains("turned") ?? false) }, icon(icons.turn), label);
            turn.onclick = () => {
                const slot = slots.get(key);
                if (slot)
                    turn.setAttribute("aria-pressed", String(slot.classList.toggle("turned")));
            };
            return turn;
        });
        tools.replaceChildren(...(pair ? [axis] : []), size, ...turns, h("button", { type: "button", onclick: o.home }, icon(icons.grid), w("stageHome")), h("button", { type: "button", class: "split-close", onclick: () => tools.close() }, w("done")));
        syncRange();
        // Pointer capture prevented default focus. Native dialog dismissal
        // restores it to the control that opened the dialog.
        trigger.focus({ preventScroll: true });
        tools.showModal();
    }
    handle.onclick = (e) => {
        if (!handle.hidden && (!dragged || e.detail === 0))
            openTools(0, handle);
    };
    tools.onclick = (e) => { if (e.target === tools)
        tools.close(); };
    range.oninput = () => resize(editing, range.valueAsNumber);
    range.onchange = () => { if (view && tools.open)
        o.resized(view); };
    function syncRange() {
        const el = lineEls[editing];
        if (!el)
            return;
        const label = el.getAttribute("aria-label") ?? "";
        range.max = el.getAttribute("aria-valuemax") ?? "";
        range.value = el.getAttribute("aria-valuenow") ?? "";
        range.setAttribute("aria-label", label);
        range.setAttribute("aria-valuetext", range.value + "%");
        caption.textContent = label + " · " + range.value + "%";
    }
    function resize(i, n) {
        const divider = lines[i];
        if (!view || !divider || !Number.isFinite(n))
            return;
        view = { ...view, sizes: divider.resize(n) };
        place(view.sizes);
    }
    axis.onclick = () => {
        const line = lines[0];
        if (!view || !line || handle.hidden)
            return;
        const layout = line.dir === "v" ? "rows" : "cols";
        const share = line.dir === "v" ? line.x : line.y;
        manualColumns = layout === "cols";
        view = { ...view, layout, sizes: [share, 100 - share] };
        place(view.sizes);
        o.resized(view);
    };
    function slotFor(key) {
        let slot = slots.get(key);
        const app = o.app(key);
        const edit = o.creatorOn?.() ? o.editStarter : undefined;
        const starter = !!(app?.starter && edit);
        if (slot && slot.classList.contains("starter") === starter)
            return slot;
        slot?.remove();
        const made = makeOf(key);
        if (key === CREATOR) {
            slot = h("div", { class: "slot" }, o.creator?.());
        }
        else if (isWebView(key)) {
            slot = h("div", { class: "slot" }, o.webView?.(key));
        }
        else if (made) {
            slot = h("div", { class: "slot" }, o.maker(made));
        }
        else if (app?.starter && edit) {
            slot = h("div", { class: "slot starter" }, starterPreview(app.name, () => edit(key)));
        }
        else {
            const frame = h("iframe", {
                class: "app-frame", dataset: { app: key },
                src: app?.url ?? "about:blank",
                title: app?.name || key,
                // An app may fill the screen, take a gamepad, play sound, copy to the clipboard and share, as it can in a tab
                // of its own.
                allow: "fullscreen; gamepad; autoplay; screen-wake-lock; clipboard-write; web-share",
            });
            slot = h("div", { class: "slot" });
            if (o.paired && app) {
                const room = invitation?.app === key ? invitation.page : undefined;
                invitation = undefined;
                void openOnDevice(slot, frame, room);
            }
            else
                slot.append(frame);
        }
        slots.set(key, slot);
        stage.append(slot);
        return slot;
    }
    function place(sizes) {
        if (!view)
            return;
        const panes = view.panes;
        const stack = !manualColumns && narrow.matches && view.layout === "cols";
        const got = arrange(stack ? "rows" : view.layout, view.panes.length, sizes);
        view.panes.forEach((key, i) => {
            const r = got.rects[i];
            const slot = slots.get(key);
            if (!r || !slot)
                return;
            slot.id = "stage-pane-" + i;
            Object.assign(slot.style, { left: r.x + "%", top: r.y + "%", width: r.w + "%", height: r.h + "%" });
        });
        lines = got.lines;
        lines.forEach((l, i) => {
            let el = lineEls[i];
            if (!el) {
                lineEls[i] = el = lineEl(i);
                stage.append(el);
            }
            el.className = "line line-" + l.dir;
            if (l.dir === "v")
                Object.assign(el.style, { left: l.x + "%", top: l.y + "%", height: l.len + "%", width: "" });
            else
                Object.assign(el.style, { top: l.y + "%", left: l.x + "%", width: l.len + "%", height: "" });
            const name = paneLabel(panes[l.pane] ?? "", o.app);
            const value = String(Math.round(l.size * 10) / 10);
            el.setAttribute("aria-label", w(l.dir === "v" ? "paneWidth" : "paneHeight", name));
            el.setAttribute("aria-controls", "stage-pane-" + l.pane);
            el.setAttribute("aria-orientation", l.dir === "v" ? "vertical" : "horizontal");
            el.setAttribute("aria-valuemax", String(Math.round(l.max * 10) / 10));
            el.setAttribute("aria-valuenow", value);
            el.setAttribute("aria-valuetext", value + "%");
        });
        for (const extra of lineEls.splice(lines.length))
            extra.remove();
        if (tools.open) {
            if (lines[editing])
                syncRange();
            else
                tools.close();
        }
        const divider = lines[0];
        handle.hidden = !divider || view.panes.length !== 2;
        if (divider && !handle.hidden) {
            const vertical = divider.dir === "v";
            handle.style.left = vertical ? divider.x + "%" : "50%";
            handle.style.top = vertical ? "50%" : divider.y + "%";
            handle.onpointerdown = lineEls[0]?.onpointerdown ?? null;
            if (axis.dataset["direction"] !== divider.dir) {
                axis.dataset["direction"] = divider.dir;
                axis.replaceChildren(icon(vertical ? icons.rows : icons.cols), w(vertical ? "layoutRows" : "layoutCols"));
            }
        }
    }
    function lineEl(i) {
        const el = h("div", {
            role: "separator",
            tabindex: "0",
            title: w("moveLine"),
            "aria-valuemin": MIN_SHARE,
            "aria-haspopup": "dialog",
        });
        el.onclick = (e) => { if (!dragged || e.detail === 0)
            openTools(i, el); };
        const moveTo = (pct) => {
            const l = lines[i];
            if (!l || !view || !Number.isFinite(pct))
                return;
            view = { ...view, sizes: l.move(pct) };
            place(view.sizes);
        };
        el.onpointerdown = (e) => {
            const dir = lines[i]?.dir;
            if (!dir || !e.isPrimary || e.button !== 0)
                return;
            e.preventDefault();
            cancelDrag?.();
            dragged = false;
            const grip = e.currentTarget === handle ? handle : el;
            grip.setPointerCapture(e.pointerId);
            document.body.classList.add("resizing", dir === "v" ? "resizing-v" : "resizing-h");
            const box = stage.getBoundingClientRect();
            const move = (ev) => {
                if (ev.pointerId !== e.pointerId)
                    return;
                if (!dragged && Math.hypot(ev.clientX - e.clientX, ev.clientY - e.clientY) < 5)
                    return;
                dragged = true;
                moveTo(dir === "v" ? ((ev.clientX - box.left) * 100) / box.width : ((ev.clientY - box.top) * 100) / box.height);
            };
            const up = (event) => {
                if (event.pointerId !== e.pointerId)
                    return;
                cancelDrag?.();
                if (dragged && view)
                    o.resized(view);
            };
            cancelDrag = () => {
                cancelDrag = undefined;
                document.body.classList.remove("resizing", "resizing-v", "resizing-h");
                grip.removeEventListener("pointermove", move);
                grip.removeEventListener("pointerup", up);
                grip.removeEventListener("pointercancel", up);
                grip.removeEventListener("lostpointercapture", up);
                if (grip.hasPointerCapture(e.pointerId))
                    grip.releasePointerCapture(e.pointerId);
            };
            grip.addEventListener("pointermove", move);
            grip.addEventListener("pointerup", up);
            grip.addEventListener("pointercancel", up);
            grip.addEventListener("lostpointercapture", up);
        };
        el.addEventListener("keydown", (e) => {
            const l = lines[i];
            if (!l || !view || e.metaKey || e.altKey || e.ctrlKey)
                return;
            const step = e.shiftKey ? 10 : 2;
            let to;
            if (e.key === (l.dir === "v" ? "ArrowLeft" : "ArrowUp"))
                to = l.size - step;
            else if (e.key === (l.dir === "v" ? "ArrowRight" : "ArrowDown"))
                to = l.size + step;
            else if (e.key === "Home")
                to = MIN_SHARE;
            else if (e.key === "End")
                to = l.max;
            else if (e.key === "Enter" || e.key === " ") {
                e.preventDefault();
                openTools(i, el);
                return;
            }
            else
                return;
            e.preventDefault();
            resize(i, to);
            o.resized(view);
        });
        return el;
    }
    const shown = {
        // The home entered fullscreen, hiding the browser's Back button.
        fullscreen(active) {
            if (standalone || active === !!nav)
                return;
            nav?.menu.close();
            nav?.menu.remove();
            nav?.edge.remove();
            nav = active ? navigation(stage, o.home, appAction) : null;
        },
        show(v) {
            cancelDrag?.();
            if (nav && !history.state?.fromHome)
                history.replaceState({ fromHome: true }, "");
            if (view?.panes.join() !== v.panes.join())
                tools.close();
            // When Creator becomes a maker, keep the other pane's orientation.
            if (v.panes.length !== 2 || view?.panes.length !== 2 || !v.panes.some((key) => slots.has(key))) {
                manualColumns = false;
                for (const slot of slots.values())
                    slot.classList.remove("turned");
            }
            view = v;
            if (appAction)
                appAction.hidden = !singleApp() || (!o.paired && !o.creatorOn?.());
            if (nav)
                nav.title.textContent = v.panes.map((key) => paneLabel(key, o.app)).join(" · ");
            stage.hidden = false;
            for (const [key, slot] of slots) {
                if (v.panes.includes(key))
                    continue;
                slot.remove();
                slots.delete(key);
            }
            for (const key of v.panes)
                slotFor(key);
            place(v.sizes);
        },
        hide() {
            cancelDrag?.();
            nav?.menu.close();
            tools.close();
            handle.hidden = true;
            handle.onpointerdown = null;
            view = null;
            stage.hidden = true;
            for (const slot of slots.values())
                slot.remove();
            slots.clear();
            for (const el of lineEls)
                el.remove();
            lineEls = [];
        },
        forget(app) {
            nav?.menu.close();
            tools.close();
            for (const [key, slot] of slots) {
                if ((makeOf(key) || key) !== app)
                    continue;
                slot.remove();
                slots.delete(key);
            }
        },
        reload(app) {
            const slot = slots.get(app);
            const url = o.app(app)?.url;
            if (!slot || !url)
                return;
            const frame = slot.querySelector("iframe.app-frame");
            if (!frame) {
                slot.querySelector(".app-opening button")?.click();
                return;
            }
            if (o.paired)
                frame.remove();
            reloadFrame(frame, url);
            if (o.paired)
                void openOnDevice(slot, frame);
        },
    };
    // Turned, or the window made narrower: the same apps, placed again.
    narrow.addEventListener("change", () => {
        if (view)
            shown.show(view);
    });
    return shown;
}
