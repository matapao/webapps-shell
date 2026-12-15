// The stage: one app (or an app's maker) filling the page, or apps side by
// side with thin lines between, which drag. Browser tabs keep their own
// navigation. Installed windows share one small handle across all panes.

import { byId as $, h, icon, reloadFrame } from "./dom.js";
import { icons } from "./icons.js";
import { arrange, makeOf, viewOf, type Line, type View } from "./layout.js";
import type { App } from "./home.js";
import { w } from "./words.js";

type Panes = Extract<View, { kind: "panes" }>;

interface StageOptions {
  app: (id: string) => App | undefined;
  home: () => void;
  /** Update this history entry without navigating or replacing the focused divider. */
  resized: (v: Panes) => void;
  /** An app's maker, kept while the page is. */
  maker: (app: string) => HTMLElement;
}

export interface Stage {
  show: (v: Panes) => void;
  hide: () => void;
  /** Remove every frame of an app that was replaced, including its maker. */
  forget: (app: string) => void;
  /** Loads an app's pane anew: it changed under it. */
  reload: (app: string) => void;
}

/** A narrow screen, as a phone's held upright: apps side by side there stack, each the screen's width. */
const narrow = matchMedia("(max-width: 640px)");
const shapeOf = (v: Panes): Panes["layout"] => (narrow.matches && v.layout === "cols" ? "rows" : v.layout);

// Capture the launch mode before an app enters native fullscreen.
export const standalone = matchMedia("(display-mode: standalone)").matches ||
  (navigator as Navigator & { standalone?: boolean }).standalone === true;

/** Back steps through the browser's joint history, including cross-origin frames.
 *  All apps always goes directly to the overview. No child message grants navigation. */
function navigation(stage: HTMLElement, home: () => void): HTMLDialogElement {
  // A standalone deep link may have no earlier entry. Add the overview once.
  if (viewOf(location.hash).kind === "panes" && !history.state?.fromHome) {
    const target = location.href;
    history.replaceState(null, "", location.pathname + location.search);
    history.pushState({ fromHome: true }, "", target);
  }
  const label = w("stageNavigation");
  const edge = h("button", { type: "button", class: "stage-edge", title: label,
    "aria-label": label, "aria-haspopup": "dialog" });
  const menu = h("dialog", { class: "stage-nav", "aria-label": label },
    h("button", { type: "button", class: "stage-back", text: w("stageBack"),
      onclick: () => { menu.close(); history.back(); } }),
    h("button", { type: "button", class: "stage-home",
      onclick: () => { menu.close(); home(); } }, icon(icons.grid), w("stageHome")),
    h("button", { type: "button", "aria-label": w("close"), onclick: () => menu.close() }, icon(icons.cross)));
  menu.onclick = (e) => { if (e.target === menu) menu.close(); };
  stage.append(edge, menu);

  // Listen only on this small target. The app keeps its gestures everywhere else.
  let start: PointerEvent | undefined;
  let dragged = false;
  edge.onpointerdown = (e) => {
    if (!e.isPrimary || e.button !== 0) return;
    start = e;
    dragged = false;
    edge.setPointerCapture(e.pointerId);
  };
  edge.onpointerup = (e) => {
    if (start?.pointerId !== e.pointerId) return;
    const dx = e.clientX - start.clientX;
    const dy = Math.abs(e.clientY - start.clientY);
    start = undefined;
    dragged = Math.abs(dx) > 10 || dy > 10;
    if (dx >= 60 && dx > dy * 2) history.back();
  };
  edge.onlostpointercapture = () => { start = undefined; };
  edge.onclick = (e) => {
    if (!dragged || e.detail === 0) menu.showModal();
  };
  return menu;
}

export function setupStage(o: StageOptions): Stage {
  const stage = $("stage");
  const menu = standalone ? navigation(stage, o.home) : null;
  const slots = new Map<string, HTMLElement>();
  let lineEls: HTMLElement[] = [];
  let lines: Line[] = [];
  let view: Panes | null = null;
  let cancelDrag: (() => void) | undefined;

  function slotFor(key: string): HTMLElement {
    let slot = slots.get(key);
    if (slot) return slot;
    const made = makeOf(key);
    if (made) {
      slot = h("div", { class: "slot" }, o.maker(made));
    } else {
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

  function place(sizes: readonly number[]): void {
    if (!view) return;
    const got = arrange(shapeOf(view), view.panes.length, sizes);
    view.panes.forEach((key, i) => {
      const r = got.rects[i];
      const slot = slots.get(key);
      if (!r || !slot) return;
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
      if (l.dir === "v") Object.assign(el.style, { left: l.x + "%", top: l.y + "%", height: l.len + "%", width: "" });
      else Object.assign(el.style, { top: l.y + "%", left: l.x + "%", width: l.len + "%", height: "" });
      el.setAttribute("aria-valuenow", String(Math.round(l.dir === "v" ? l.x : l.y)));
    });
    for (const extra of lineEls.splice(lines.length)) extra.remove();
  }

  function lineEl(i: number, dir: "v" | "h"): HTMLElement {
    const el = h("div", {
      class: "line line-" + dir,
      role: "separator",
      tabindex: "0",
      "aria-orientation": dir === "v" ? "vertical" : "horizontal",
      "aria-label": w("moveLine"),
      "aria-valuemin": "0",
      "aria-valuemax": "100",
    });
    const moveTo = (pct: number): void => {
      const l = lines[i];
      if (!l || !view) return;
      view = { ...view, sizes: l.move(pct) };
      place(view.sizes);
    };
    el.addEventListener("pointerdown", (e) => {
      if (!e.isPrimary || e.button !== 0) return;
      e.preventDefault();
      cancelDrag?.();
      el.setPointerCapture(e.pointerId);
      document.body.classList.add("resizing", dir === "v" ? "resizing-v" : "resizing-h");
      const box = stage.getBoundingClientRect();
      const move = (ev: PointerEvent): void => {
        if (ev.pointerId !== e.pointerId) return;
        moveTo(dir === "v" ? ((ev.clientX - box.left) * 100) / box.width : ((ev.clientY - box.top) * 100) / box.height);
      };
      const up = (event: PointerEvent): void => {
        if (event.pointerId !== e.pointerId) return;
        cancelDrag?.();
        if (view) o.resized(view);
      };
      cancelDrag = () => {
        cancelDrag = undefined;
        document.body.classList.remove("resizing", "resizing-v", "resizing-h");
        el.removeEventListener("pointermove", move);
        el.removeEventListener("pointerup", up);
        el.removeEventListener("pointercancel", up);
        el.removeEventListener("lostpointercapture", up);
        if (el.hasPointerCapture(e.pointerId)) el.releasePointerCapture(e.pointerId);
      };
      el.addEventListener("pointermove", move);
      el.addEventListener("pointerup", up);
      el.addEventListener("pointercancel", up);
      el.addEventListener("lostpointercapture", up);
    });
    el.addEventListener("keydown", (e) => {
      const l = lines[i];
      if (!l || !view) return;
      const step = e.shiftKey ? 10 : 2;
      const at = l.dir === "v" ? l.x : l.y;
      let to: number | null = null;
      if (e.key === (dir === "v" ? "ArrowLeft" : "ArrowUp")) to = at - step;
      else if (e.key === (dir === "v" ? "ArrowRight" : "ArrowDown")) to = at + step;
      if (to === null) return;
      e.preventDefault();
      moveTo(to);
      o.resized(view);
    });
    return el;
  }

  const shown: Stage = {
    show(v) {
      cancelDrag?.();
      if (menu && !history.state?.fromHome) history.replaceState({ fromHome: true }, "");
      view = v;
      stage.hidden = false;
      for (const [key, slot] of slots) {
        if (v.panes.includes(key)) continue;
        slot.remove();
        slots.delete(key);
      }
      for (const key of v.panes) slotFor(key);
      place(v.sizes);
    },
    hide() {
      cancelDrag?.();
      menu?.close();
      view = null;
      stage.hidden = true;
      for (const slot of slots.values()) slot.remove();
      slots.clear();
      for (const el of lineEls) el.remove();
      lineEls = [];
    },
    forget(app) {
      menu?.close();
      for (const [key, slot] of slots) {
        if ((makeOf(key) || key) !== app) continue;
        slot.remove();
        slots.delete(key);
      }
    },
    reload(app) {
      const frame = slots.get(app)?.querySelector<HTMLIFrameElement>("iframe.app-frame");
      const url = o.app(app)?.url;
      if (frame && url) reloadFrame(frame, url);
    },
  };
  // Turned, or the window made narrower: the same apps, placed again.
  narrow.addEventListener("change", () => {
    if (view) shown.show(view);
  });
  return shown;
}

