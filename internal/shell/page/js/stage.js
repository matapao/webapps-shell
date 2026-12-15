// The stage: one app (or an app's maker) filling the page, or apps side by
// side with thin lines between, which drag. Nothing of the shell shows over an
// app: what to show, and how, is chosen on the home, and the browser's Back
// returns there.
import { byId as $, h, reloadFrame } from "./dom.js";
import { arrange, makeOf } from "./layout.js";
import { w } from "./words.js";
/** A narrow screen, as a phone's held upright: apps side by side there stack, each the screen's width. */
const narrow = matchMedia("(max-width: 640px)");
const shapeOf = (v) => (narrow.matches && v.layout === "cols" ? "rows" : v.layout);
export function setupStage(o) {
    const stage = $("stage");
    const slots = new Map();
    let lineEls = [];
    let lines = [];
    let view = null;
    let cancelDrag;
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
        const got = arrange(shapeOf(view), view.panes.length, sizes);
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
        el.addEventListener("pointerdown", (e) => {
            if (!e.isPrimary || e.button !== 0)
                return;
            e.preventDefault();
            cancelDrag?.();
            el.setPointerCapture(e.pointerId);
            document.body.classList.add("resizing", dir === "v" ? "resizing-v" : "resizing-h");
            const box = stage.getBoundingClientRect();
            const move = (ev) => {
                if (ev.pointerId !== e.pointerId)
                    return;
                moveTo(dir === "v" ? ((ev.clientX - box.left) * 100) / box.width : ((ev.clientY - box.top) * 100) / box.height);
            };
            const up = (event) => {
                if (event.pointerId !== e.pointerId)
                    return;
                cancelDrag?.();
                if (view)
                    o.resized(view);
            };
            cancelDrag = () => {
                cancelDrag = undefined;
                document.body.classList.remove("resizing", "resizing-v", "resizing-h");
                el.removeEventListener("pointermove", move);
                el.removeEventListener("pointerup", up);
                el.removeEventListener("pointercancel", up);
                el.removeEventListener("lostpointercapture", up);
                if (el.hasPointerCapture(e.pointerId))
                    el.releasePointerCapture(e.pointerId);
            };
            el.addEventListener("pointermove", move);
            el.addEventListener("pointerup", up);
            el.addEventListener("pointercancel", up);
            el.addEventListener("lostpointercapture", up);
        });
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
        show(v) {
            cancelDrag?.();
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
