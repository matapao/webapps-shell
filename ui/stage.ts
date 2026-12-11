// The stage: one app (or an app's maker, or the chat) filling the page, or a
// split of them with thin lines between, which drag. Nothing of the shell
// shows over an app but its corner: pointing at the top right corner of a
// pane shows its menu.

import { byId as $, h, icon } from "./dom.js";
import { icons } from "./icons.js";
import { CHAT, LAYOUTS, MAX_PANES, arrange, makeOf, sizesFor, type Layout, type Line, type View } from "./layout.js";
import { w } from "./words.js";

/** An app as the stage needs it. */
export interface StageApp {
  id: string;
  name: string;
  url: string;
}

type Panes = Extract<View, { kind: "panes" }>;

export interface StageOptions {
  apps: () => readonly StageApp[];
  /** Whether the person turned split screen on in the settings. */
  splitOn: () => boolean;
  /** Goes to a view: a new entry in the browser's history, or (replace) the same one changed. */
  go: (v: View, replace?: boolean) => void;
  /** Whether the person's own agent is here, for the chat and an app's maker: not on a public home. */
  chat?: boolean;
  /** An app's maker, kept while the page is. */
  maker: (app: string) => HTMLElement;
  /** Opens where an app is kept: on a public home, nowhere. */
  storage?: (app: string) => void;
}

export interface Stage {
  show: (v: Panes) => void;
  hide: () => void;
  /** Whether the chat is on the stage. */
  hasChat: () => boolean;
  /** Marks each pane's corner while something waits for the person. */
  attention: (on: boolean) => void;
  /** Loads an app's pane anew: it changed under it. */
  reload: (app: string) => void;
}

const LAYOUT_ICON: Record<Layout, string> = { cols: icons.cols, rows: icons.rows, grid: icons.grid2, main: icons.main };
const LAYOUT_NAME = { cols: "layoutCols", rows: "layoutRows", grid: "layoutGrid", main: "layoutMain" } as const satisfies Record<Layout, string>;

export function setupStage(o: StageOptions): Stage {
  const stage = $("stage");
  const chat = $("pane-chat");
  const slots = new Map<string, HTMLElement>();
  let lineEls: HTMLElement[] = [];
  let lines: Line[] = [];
  let view: Panes | null = null;
  let waiting = false;

  const appName = (id: string): string => o.apps().find((a) => a.id === id)?.name || id;
  const nameOf = (key: string): string => {
    if (key === CHAT) return w("chat");
    const made = makeOf(key);
    return made ? w("making", appName(made)) : appName(key);
  };
  const aloneHref = (key: string): string => {
    if (key === CHAT) return "#chat";
    const made = makeOf(key);
    return made ? "#make=" + encodeURIComponent(made) : "#app=" + encodeURIComponent(key);
  };

  function slotFor(key: string): HTMLElement {
    let slot = slots.get(key);
    if (slot) return slot;
    const made = makeOf(key);
    if (key === CHAT) {
      chat.hidden = false;
      slot = h("div", { class: "slot slot-chat" }, chat);
    } else if (made) {
      slot = h("div", { class: "slot slot-maker" }, o.maker(made));
    } else {
      const app = o.apps().find((a) => a.id === key);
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
    const got = arrange(view.layout, view.panes.length, sizes);
    view.panes.forEach((key, i) => {
      const r = got.rects[i];
      const slot = slots.get(key);
      if (!r || !slot) return;
      Object.assign(slot.style, { left: r.x + "%", top: r.y + "%", width: r.w + "%", height: r.h + "%" });
      // A pane that touches the top right corner of the stage carries the corner that marks what waits.
      slot.classList.toggle("top-right", r.y === 0 && Math.abs(r.x + r.w - 100) < 0.01);
    });
    lines = got.lines;
    lines.forEach((l, i) => {
      const el = lineEls[i];
      if (!el) return;
      if (l.dir === "v") Object.assign(el.style, { left: l.x + "%", top: l.y + "%", height: l.len + "%", width: "" });
      else Object.assign(el.style, { top: l.y + "%", left: l.x + "%", width: l.len + "%", height: "" });
      el.setAttribute("aria-valuenow", String(Math.round(l.dir === "v" ? l.x : l.y)));
    });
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
    let sizes: number[] = [];
    const moveTo = (pct: number): void => {
      const l = lines[i];
      if (!l) return;
      sizes = l.move(pct);
      place(sizes);
    };
    el.addEventListener("pointerdown", (e) => {
      e.preventDefault();
      el.setPointerCapture(e.pointerId);
      document.body.classList.add("resizing", dir === "v" ? "resizing-v" : "resizing-h");
      const box = stage.getBoundingClientRect();
      const move = (ev: PointerEvent): void =>
        moveTo(dir === "v" ? ((ev.clientX - box.left) * 100) / box.width : ((ev.clientY - box.top) * 100) / box.height);
      const up = (): void => {
        document.body.classList.remove("resizing", "resizing-v", "resizing-h");
        el.removeEventListener("pointermove", move);
        el.removeEventListener("pointerup", up);
        el.removeEventListener("pointercancel", up);
        if (view && sizes.length) o.go({ ...view, sizes }, true);
      };
      el.addEventListener("pointermove", move);
      el.addEventListener("pointerup", up);
      el.addEventListener("pointercancel", up);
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
      o.go({ ...view, sizes }, true);
    });
    return el;
  }

  /** The corner of a pane and the menu it shows when pointed at: what the pane can do, links where it goes. */
  function corner(key: string, v: Panes): HTMLElement {
    const n = v.panes.length;
    const items: HTMLElement[] = [link("#", icons.grid, w("allApps"))];
    const chatOn = o.chat !== false;
    if (chatOn && n === 1 && key !== CHAT && !o.splitOn()) items.push(link("#chat", icons.chat, w("chat")));
    // An app is changed in its maker, by the person's own agent.
    if (chatOn && key !== CHAT && !makeOf(key)) items.push(link("#make=" + encodeURIComponent(key), icons.pencil, w("change", appName(key))));
    const storage = o.storage;
    const app = makeOf(key) || key;
    if (storage && key !== CHAT) items.push(button(icons.storage, w("storageOf", appName(app)), () => storage(app)));
    const others = [...o.apps().map((a) => a.id), ...(chatOn ? [CHAT] : [])].filter((k) => !v.panes.includes(k));
    if (o.splitOn() && n < MAX_PANES && others.length) items.push(splitButton(key, v, others));
    if (n > 1) {
      for (const l of LAYOUTS) {
        const b = button(LAYOUT_ICON[l], w(LAYOUT_NAME[l]), () => o.go({ ...v, layout: l, sizes: sizesFor(l, n, []) }));
        b.setAttribute("aria-pressed", String(v.layout === l));
        items.push(b);
      }
      items.push(link(aloneHref(key), icons.alone, w("alone", nameOf(key))));
      items.push(button(icons.cross, w("closePane", nameOf(key)), () => close(key, v)));
    }
    const menu = h("div", { class: "corner-menu", role: "toolbar", "aria-label": nameOf(key) }, items);
    return h("div", { class: "corner" + (waiting ? " attention" : "") }, menu);
  }

  function splitButton(key: string, v: Panes, others: string[]): HTMLElement {
    const pick = h(
      "div",
      { class: "pick", role: "menu", hidden: true },
      others.map((k) =>
        h("button", {
          type: "button",
          role: "menuitem",
          class: "pick-item",
          text: nameOf(k),
          onclick: () => {
            const panes = [...v.panes];
            panes.splice(panes.indexOf(key) + 1, 0, k);
            const layout: Layout = v.panes.length === 1 ? "cols" : v.layout;
            o.go({ kind: "panes", layout, panes, sizes: sizesFor(layout, panes.length, []) });
          },
        }),
      ),
    );
    const b = button(icons.split, w("splitBeside", nameOf(key)), () => {
      pick.hidden = !pick.hidden;
      b.setAttribute("aria-expanded", String(!pick.hidden));
      if (!pick.hidden) pick.querySelector<HTMLElement>("button")?.focus();
    });
    b.setAttribute("aria-haspopup", "menu");
    return h("span", { class: "split-wrap" }, b, pick);
  }

  function close(key: string, v: Panes): void {
    const panes = v.panes.filter((k) => k !== key);
    o.go({ kind: "panes", layout: v.layout, panes, sizes: sizesFor(v.layout, panes.length, []) });
  }

  return {
    show(v) {
      view = { ...v, panes: [...v.panes], sizes: [...v.sizes] };
      stage.hidden = false;
      stage.classList.toggle("solo", v.panes.length === 1);
      for (const [key, slot] of slots) {
        if (v.panes.includes(key)) continue;
        if (key === CHAT) {
          chat.hidden = true;
          stage.append(chat);
        }
        slot.remove();
        slots.delete(key);
      }
      for (const key of v.panes) {
        const slot = slotFor(key);
        slot.querySelector(":scope > .corner")?.remove();
        slot.append(corner(key, v));
      }
      for (const el of lineEls) el.remove();
      const got = arrange(v.layout, v.panes.length, v.sizes);
      lineEls = got.lines.map((l, i) => lineEl(i, l.dir));
      stage.append(...lineEls);
      place(v.sizes);
    },
    hide() {
      view = null;
      stage.hidden = true;
      for (const [key, slot] of slots) {
        if (key === CHAT) {
          chat.hidden = true;
          stage.append(chat);
        }
        slot.remove();
      }
      slots.clear();
      for (const el of lineEls) el.remove();
      lineEls = [];
    },
    hasChat: () => slots.has(CHAT),
    attention(on) {
      waiting = on;
      for (const c of stage.querySelectorAll(".corner")) c.classList.toggle("attention", on);
    },
    reload(app) {
      const frame = slots.get(app)?.querySelector<HTMLIFrameElement>("iframe.app-frame");
      const url = o.apps().find((a) => a.id === app)?.url;
      if (!frame || !url) return;
      // Its address with a query of its own, so even the same address loads anew.
      const at = url.indexOf("#");
      const base = at < 0 ? url : url.slice(0, at);
      frame.src = base + (base.includes("?") ? "&" : "?") + "v=" + Date.now() + (at < 0 ? "" : url.slice(at));
    },
  };
}

function link(href: string, svg: string, label: string): HTMLElement {
  return h("a", { class: "icon-button", href, title: label, "aria-label": label }, icon(svg));
}

function button(svg: string, label: string, onclick: () => void): HTMLElement {
  const b = h("button", { class: "icon-button", type: "button", title: label, "aria-label": label, onclick });
  b.append(icon(svg));
  return b;
}
