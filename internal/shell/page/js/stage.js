// The stage: one app (or an app's maker) filling the page, or apps side by
// side with thin lines between, which drag. Browser tabs keep their own
// navigation. Installed windows share one small handle across all panes.
import { byId as $, h, icon, reloadFrame } from "./dom.js";
import { icons } from "./icons.js";
import { arrange, makeOf, viewOf } from "./layout.js";
import { w } from "./words.js";
/** A narrow screen, as a phone's held upright: apps side by side there stack, each the screen's width. */
const narrow = matchMedia("(max-width: 640px)");
// Capture the launch mode before an app enters native fullscreen.
export const standalone = matchMedia("(display-mode: standalone)").matches ||
    navigator.standalone === true;
/** Back steps through the browser's joint history, including cross-origin frames.
 *  All apps always goes directly to the overview. No child message grants navigation. */
function navigation(stage, home) {
    // A standalone deep link may have no earlier entry. Add the overview once.
    if (standalone && viewOf(location.hash).kind === "panes" && !history.state?.fromHome) {
        const target = location.href;
        history.replaceState(null, "", location.pathname + location.search);
        history.pushState({ fromHome: true }, "", target);
    }
    const label = w("stageNavigation");
    const edge = h("button", { type: "button", class: "stage-edge", title: label,
        "aria-label": label, "aria-haspopup": "dialog" });
    const menu = h("dialog", { class: "stage-nav", "aria-label": label }, h("button", { type: "button", class: "stage-back", text: w("stageBack"),
        onclick: () => { menu.close(); history.back(); } }), h("button", { type: "button", class: "stage-home",
        onclick: () => { menu.close(); home(); } }, icon(icons.grid), w("stageHome")), h("button", { type: "button", "aria-label": w("close"), onclick: () => menu.close() }, icon(icons.cross)));
    menu.onclick = (e) => { if (e.target === menu)
        menu.close(); };
    stage.append(edge, menu);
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
    return { menu, edge };
}
export function setupStage(o) {
    const stage = $("stage");
    let nav = standalone ? navigation(stage, o.home) : null;
    const slots = new Map();
    let lineEls = [];
    let lines = [];
    let view = null;
    let cancelDrag;
    // The divider belongs to the shell. Turning a slot preserves its frame, origin and live session.
    const handle = h("button", { type: "button", class: "split-handle", title: w("splitTools"),
        "aria-label": w("splitTools"), "aria-haspopup": "dialog", hidden: true }, icon(icons.dots));
    const axis = h("button", { type: "button", class: "split-axis" });
    const tools = h("dialog", { class: "split-tools", "aria-label": w("splitTools") });
    stage.append(handle, tools);
    let manualColumns = false;
    let dragged = false;
    handle.onclick = (e) => {
        if (!view || handle.hidden || (dragged && e.detail > 0))
            return;
        const turns = view.panes.map((key) => {
            const label = w("turnPane", o.app(key)?.name || key);
            const turn = h("button", { type: "button", class: "split-turn",
                "aria-pressed": String(slots.get(key)?.classList.contains("turned") ?? false) }, icon(icons.turn), label);
            turn.onclick = () => {
                const slot = slots.get(key);
                if (slot)
                    turn.setAttribute("aria-pressed", String(slot.classList.toggle("turned")));
            };
            return turn;
        });
        tools.replaceChildren(axis, ...turns, h("button", { type: "button", onclick: o.home }, icon(icons.grid), w("stageHome")), h("button", { type: "button", class: "split-close", onclick: () => tools.close() }, w("done")));
        tools.showModal();
    };
    tools.onclick = (e) => { if (e.target === tools)
        tools.close(); };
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
        if (slot)
            return slot;
        const made = makeOf(key);
        if (made) {
            slot = h("div", { class: "slot" }, o.maker(made));
        }
        else {
            const app = o.app(key);
            slot = h("div", { class: "slot" }, h("iframe", {
                class: "app-frame",
                src: app?.url ?? "about:blank",
                title: app?.name || key,
                // An app may fill the screen, take a gamepad, play sound, copy to the clipboard and share, as it can in a tab
                // of its own.
                allow: "fullscreen; gamepad; autoplay; screen-wake-lock; clipboard-write; web-share",
            }));
        }
        slots.set(key, slot);
        stage.append(slot);
        return slot;
    }
    function place(sizes) {
        if (!view)
            return;
        const stack = !manualColumns && narrow.matches && view.layout === "cols";
        const got = arrange(stack ? "rows" : view.layout, view.panes.length, sizes);
        view.panes.forEach((key, i) => {
            const r = got.rects[i];
            const slot = slots.get(key);
            if (!r || !slot)
                return;
            Object.assign(slot.style, { left: r.x + "%", top: r.y + "%", width: r.w + "%", height: r.h + "%" });
        });
        lines = got.lines;
        lines.forEach((l, i) => {
            let el = lineEls[i];
            if (!el || !el.classList.contains("line-" + l.dir)) {
                el?.remove();
                lineEls[i] = el = lineEl(i, l.dir);
                stage.append(el);
            }
            if (l.dir === "v")
                Object.assign(el.style, { left: l.x + "%", top: l.y + "%", height: l.len + "%", width: "" });
            else
                Object.assign(el.style, { top: l.y + "%", left: l.x + "%", width: l.len + "%", height: "" });
            el.setAttribute("aria-valuenow", String(Math.round(l.dir === "v" ? l.x : l.y)));
        });
        for (const extra of lineEls.splice(lines.length))
            extra.remove();
        const divider = lines[0];
        handle.hidden = !divider || view.panes.length !== 2 || view.panes.some(makeOf);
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
    function lineEl(i, dir) {
        const el = h("div", {
            class: "line line-" + dir,
            role: "separator",
            tabindex: "0",
            "aria-orientation": dir === "v" ? "vertical" : "horizontal",
            "aria-label": w("moveLine"),
            "aria-valuemin": "0",
            "aria-valuemax": "100",
        });
        const moveTo = (pct) => {
            const l = lines[i];
            if (!l || !view)
                return;
            view = { ...view, sizes: l.move(pct) };
            place(view.sizes);
        };
        el.onpointerdown = (e) => {
            if (!e.isPrimary || e.button !== 0)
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
            if (!l || !view)
                return;
            const step = e.shiftKey ? 10 : 2;
            const at = l.dir === "v" ? l.x : l.y;
            let to = null;
            if (e.key === (dir === "v" ? "ArrowLeft" : "ArrowUp"))
                to = at - step;
            else if (e.key === (dir === "v" ? "ArrowRight" : "ArrowDown"))
                to = at + step;
            if (to === null)
                return;
            e.preventDefault();
            moveTo(to);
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
            nav = active ? navigation(stage, o.home) : null;
        },
        show(v) {
            cancelDrag?.();
            if (nav && !history.state?.fromHome)
                history.replaceState({ fromHome: true }, "");
            if (v.panes.length !== 2 || view?.panes.join() !== v.panes.join()) {
                manualColumns = false;
                tools.close();
                for (const slot of slots.values())
                    slot.classList.remove("turned");
            }
            view = v;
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
            const frame = slots.get(app)?.querySelector("iframe.app-frame");
            const url = o.app(app)?.url;
            if (frame && url)
                reloadFrame(frame, url);
        },
    };
    // Turned, or the window made narrower: the same apps, placed again.
    narrow.addEventListener("change", () => {
        if (view)
            shown.show(view);
    });
    return shown;
}
