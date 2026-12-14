// Small DOM helpers. Text from the API is always set as text, never as HTML.

/** A listener, for an attribute named on…. */
export type Listener = (event: Event) => void;

/** What an attribute of h() may be: see h(). */
export type AttrValue = string | number | boolean | null | undefined | Listener | Readonly<Record<string, string>>;

export type Attrs = Readonly<Record<string, AttrValue>>;

/** What h() appends: nodes, text, and lists of them; null, undefined and false are skipped. */
export type Child = Node | string | number | boolean | null | undefined | readonly Child[];

/**
 * h("div", {class: "x", onclick: fn}, child, "text", [more])
 * Attributes: on* become listeners, `class`, `text`, `html` (trusted SVG only),
 * booleans set or omit the attribute, null and undefined are skipped.
 */
export function h<K extends keyof HTMLElementTagNameMap>(tag: K, attrs: Attrs | null = {}, ...children: Child[]): HTMLElementTagNameMap[K] {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k.startsWith("on") && typeof v === "function") el.addEventListener(k.slice(2), v);
    else if (k === "text") el.textContent = String(v);
    else if (k === "html") el.innerHTML = String(v);
    else if (k === "dataset") {
      if (typeof v === "object") Object.assign(el.dataset, v);
    } else if (v === true) el.setAttribute(k, "");
    else el.setAttribute(k, String(v));
  }
  append(el, children);
  return el;
}

function append(el: HTMLElement, children: readonly Child[]): void {
  for (const c of children) {
    if (c === null || c === undefined || c === false) continue;
    if (Array.isArray(c)) append(el, c);
    else el.append(c instanceof Node ? c : String(c));
  }
}

/** An inline icon from icons.ts. */
export function icon(svg: string, cls = "icon"): HTMLSpanElement {
  const span = h("span", { class: cls, "aria-hidden": "true", html: svg });
  return span;
}

export function clear(el: Node): void {
  while (el.firstChild) el.firstChild.remove();
}

/** The page's element with this id, as the type it must be; throws when the page has none. */
export function byId(id: string): HTMLElement;
export function byId<T extends HTMLElement>(id: string, type: abstract new () => T): T;
export function byId(id: string, type: abstract new () => HTMLElement = HTMLElement): HTMLElement {
  const el = document.getElementById(id);
  if (!(el instanceof type)) throw new Error(`The page has no ${type.name} #${id}.`);
  return el;
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
const timeFmt = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
const fullFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "medium" });

/** "2 minutes ago" for recent times, the clock time after an hour. */
export function when(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const s = Math.round((d.getTime() - Date.now()) / 1000);
  if (Math.abs(s) < 10) return rtf.format(0, "second");
  if (Math.abs(s) < 60) return rtf.format(s, "second");
  if (Math.abs(s) < 3600) return rtf.format(Math.round(s / 60), "minute");
  if (Math.abs(s) < 86400) return timeFmt.format(d);
  return fullFmt.format(d);
}

export function fullTime(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "" : fullFmt.format(d);
}

/** A <time> that says when, with the full time as its tooltip. */
export function timeEl(iso: string): HTMLTimeElement {
  return h("time", { datetime: iso, title: fullTime(iso), text: when(iso) });
}

/** Re-renders every <time> under root, so "just now" ages. */
export function refreshTimes(root: ParentNode): void {
  for (const t of root.querySelectorAll("time[datetime]")) {
    const text = when(t.getAttribute("datetime") ?? "");
    if (t.textContent !== text) t.textContent = text;
  }
}

/** A grant is toggled against the last acknowledged list. The caller refreshes it after a save or conflict. */
export function grantButtons(apps: readonly { id: string; name: string }[], granted: readonly string[],
    change: (apps: string[]) => void, busy = false): HTMLElement {
  return h("span", { class: "conn-chips" }, apps.map((app) => {
    const allowed = granted.includes(app.id);
    return h("button", {
      type: "button", class: "conn-chip", disabled: busy, "aria-pressed": String(allowed),
      text: app.name && app.name !== app.id ? `${app.name} (${app.id})` : app.id,
      onclick: () => change(allowed ? granted.filter((id) => id !== app.id) : [...granted, app.id]),
    });
  }));
}
