// What the page shows, as its address says it: the icons (with the chat open
// over them, or not), one app, an app's maker, the settings, or apps side by
// side. Every view is an address (its fragment), so the browser's Back,
// Forward, bookmarks, new tabs and windows work on it; nothing here touches
// the DOM.

/** The shell's start pane for a new app. It has no app ID or saved view. */
export const CREATOR = ":create";

/** WebViews are never app IDs. A temporary ID starts with t and belongs to one tab. */
const WEBVIEW = ":view=";
export const viewKey = (id: string): string => WEBVIEW + id;
export const isWebView = (key: string): boolean => /^:view=t?[a-f0-9]{32}$/.test(key);

const MAKE = ":make=";
export const makeKey = (app: string): string => MAKE + app;
/** The app a pane makes, or "" when it is no maker. */
export const makeOf = (key: string): string => (key.startsWith(MAKE) ? key.slice(MAKE.length) : "");

/** How a split is laid out: side by side, stacked, a grid, or one large beside a column. */
export const LAYOUTS = ["cols", "rows", "grid", "main"] as const;
export type Layout = (typeof LAYOUTS)[number];
const isLayout = (v: unknown): v is Layout => LAYOUTS.some((l) => l === v);

/** The most panes a split holds. */
export const MAX_PANES = 4;
/** The least share of the stage a pane keeps, in percent. */
export const MIN_SHARE = 10;
const validID = (id: string): boolean => id !== "shell" && /^[a-z0-9][a-z0-9-]{0,62}$/.test(id);

/** A room invitation names a page in one installation. The app must also
 * be available to the paired device. Check its exact origin at launch. */
export function roomPage(hash: string): { app: string; page: URL } | undefined {
  if (!hash.startsWith("#webapps.open=") || hash.length > 8192) return;
  const params = new URLSearchParams(hash.slice(1));
  const raw = params.get("webapps.open");
  if (!raw || params.getAll("webapps.open").length !== 1) return;
  let page: URL;
  try { page = new URL(raw); } catch { return; }
  const app = /^\/apps\/([^/]+)\//.exec(page.pathname)?.[1];
  if (!app || !validID(app) || page.protocol !== "https:" || page.username || page.password || page.hash ||
      !/^a[a-z2-7]{26}\./.test(page.hostname)) return;
  params.delete("webapps.open");
  const fragment = params.get("webapps.fragment");
  if (fragment && params.size === 1) {
    const fields = new URLSearchParams(fragment);
    if (fields.has("token") || fields.has("launch") || fields.has("webapps.room")) return;
    page.hash = fragment;
    return { app, page };
  }
  if (!params.get("webapps.room") || !params.get("webapps.ticket")) return;
  const allowed = ["webapps.room", "webapps.ticket", "webapps.key"];
  for (const key of params.keys()) if (!allowed.includes(key) || params.getAll(key).length !== 1) return;
  page.hash = params.toString();
  return { app, page };
}

export type View =
  /** The icons; chat: with the chat open over them. */
  | { kind: "home"; chat?: boolean }
  | { kind: "settings" }
  /** One pane or more, each an app ID, a maker (makeKey), or CREATOR. */
  | { kind: "panes"; layout: Layout; panes: string[]; sizes: number[] };

/** The view an address's fragment names. */
export function viewOf(hash: string): View {
  const fragment = hash.replace(/^#/, "");
  const home: View = { kind: "home" };
  // URLSearchParams silently skips empty fields and an initial "?". Match views.go.
  if (fragment.length > 1006 || /^[?&]|&&|&$/.test(fragment)) return home;
  const params = new URLSearchParams(fragment);
  if (params.size === 1) {
    if (params.get("create") === "") return { kind: "panes", layout: "cols", panes: [CREATOR], sizes: [100] };
    const doc = viewKey(params.get("view") ?? "");
    if (isWebView(doc)) return { kind: "panes", layout: "cols", panes: [doc], sizes: [100] };
    if (params.has("settings")) return { kind: "settings" };
    if (params.has("chat")) return { kind: "home", chat: true };
    const id = params.get("app") ?? params.get("make") ?? "";
    if (validID(id)) return { kind: "panes", layout: "cols", panes: [params.has("make") ? makeKey(id) : id], sizes: [100] };
  }
  // Creator is local to this tab. Other panes match saved views (views.go).
  const layout = params.get("split");
  const raw = params.get("s");
  if (!isLayout(layout) || !params.has("p") || params.size !== (raw === null ? 2 : 3)) return home;
  const panes = (params.get("p") ?? "").split(",");
  if (panes.length < 2 || panes.length > MAX_PANES || new Set(panes).size !== panes.length ||
      !panes.every((k) => k === CREATOR || isWebView(k) || validID(makeOf(k) || k))) return home;
  const parts = raw?.split(",") ?? [];
  if (!parts.every((s) => /^\d+(?:\.\d+)?$/.test(s))) return home;
  const sizes = checkedSizes(layout, panes.length, parts.map(Number));
  return sizes ? { kind: "panes", layout, panes, sizes } : home;
}

/** A view's fragment without its #. A single pane uses app=…, make=… or create. */
export function hashOf(v: View): string {
  if (v.kind === "home") return v.chat ? "chat" : "";
  if (v.kind === "settings") return "settings";
  const [only] = v.panes;
  if (v.panes.length === 1 && only !== undefined) {
    if (isWebView(only)) return only.slice(1);
    if (only === CREATOR) return "create";
    if (makeOf(only)) return "make=" + encodeURIComponent(makeOf(only));
    return "app=" + encodeURIComponent(only);
  }
  const p = new URLSearchParams({ split: v.layout, p: v.panes.join(",") });
  if (v.sizes.length) p.set("s", v.sizes.map((n) => Math.round(n * 10) / 10).join(","));
  return p.toString().replace(/%2C/g, ",").replace(/%3A/g, ":").replace(/%3D/g, "=");
}

const inRange = (x: number): boolean => Number.isFinite(x) && x >= MIN_SHARE && x <= 100 - MIN_SHARE;

function defaultSizes(layout: Layout, n: number): number[] {
  if (n <= 1) return [100];
  if (layout === "grid") return [50, 50];
  if (layout === "main") return [62, ...Array<number>(n - 1).fill(100 / (n - 1))];
  return Array<number>(n).fill(100 / n);
}

/** Fill any rounding gap in a bookmarked layout without reducing a minimum-size pane. */
function checkedSizes(layout: Layout, n: number, given: readonly number[]): number[] | null {
  if (!given.length || n <= 1) return defaultSizes(layout, n);
  if (layout === "grid") return given.length === 2 && given.every(inRange) ? [...given] : null;
  if (given.length !== n || !given.every((x) => Number.isFinite(x) && x >= MIN_SHARE)) return null;
  const main = layout === "main";
  const width = given[0] ?? 0;
  if (main && !inRange(width)) return null;
  const shares = given.slice(main ? 1 : 0);
  const gap = 100 - shares.reduce((x, y) => x + y, 0);
  if (Math.abs(gap) >= 1) return null;
  const largest = Math.max(...shares);
  shares[shares.indexOf(largest)] = largest + gap;
  return main ? [width, ...shares] : shares;
}

/**
 * The sizes given, when they fit the layout of n panes; even ones when not.
 * cols and rows: each pane's share. grid: where the column line and the row
 * line are. main: the large pane's width, then the shares of the column.
 */
export function sizesFor(layout: Layout, n: number, given: readonly number[]): number[] {
  return checkedSizes(layout, n, given) ?? defaultSizes(layout, n);
}

/** Where a pane sits on the stage, in percent of it. */
interface Rect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/**
 * A line between panes: vertical ("v", at x, from y for len) or horizontal
 * ("h", at y, from x for len), in percent; `move` gives the sizes with the line
 * moved to `at` (percent along its axis). The pane before it has a share
 * of `size` and can grow to `max` without moving a second line.
 */
export interface Line {
  dir: "v" | "h";
  x: number;
  y: number;
  len: number;
  pane: number;
  size: number;
  max: number;
  resize: (size: number) => number[];
  move: (at: number) => number[];
}

const clamp = (v: number, lo: number, hi: number): number => Math.min(hi, Math.max(lo, v));

/** Pointer positions are absolute. Keyboard and range controls resize the named pane. */
function line(dir: Line["dir"], pane: number, size: number, [cross, len]: [number, number],
  apply: (size: number) => number[], start = 0, total = 100): Line {
  const at = start + size;
  const max = total - MIN_SHARE;
  const resize = (n: number): number[] => apply(clamp(n, MIN_SHARE, max));
  return {
    dir, pane, size, max, len, resize,
    x: dir === "v" ? at : cross, y: dir === "h" ? at : cross,
    move: (pos) => resize(pos - start),
  };
}

/** Only the two panes beside a line change size. */
function runLines(dir: Line["dir"], shares: readonly number[], first: number, across: [number, number], rebuild: (s: number[]) => number[]): Line[] {
  const lines: Line[] = [];
  let edge = 0;
  for (let i = 0; i < shares.length - 1; i++) {
    const size = shares[i] ?? 0;
    const total = size + (shares[i + 1] ?? 0);
    lines.push(line(dir, first + i, size, across, (n) => {
      const next = [...shares];
      next[i] = n;
      next[i + 1] = total - n;
      return rebuild(next);
    }, edge, total));
    edge += size;
  }
  return lines;
}

/** Each pane's place and the lines between them, for a layout of n panes with its sizes. */
export function arrange(layout: Layout, n: number, sizes: readonly number[]): { rects: Rect[]; lines: Line[] } {
  if (n <= 1) return { rects: [{ x: 0, y: 0, w: 100, h: 100 }], lines: [] };
  const s = sizesFor(layout, n, sizes);
  if (layout === "cols" || layout === "rows" || (layout === "grid" && n === 2)) {
    const shares = layout === "grid" ? [s[0] ?? 50, 100 - (s[0] ?? 50)] : s;
    const v = layout !== "rows";
    let at = 0;
    const rects = shares.map((w) => {
      const r = v ? { x: at, y: 0, w, h: 100 } : { x: 0, y: at, w: 100, h: w };
      at += w;
      return r;
    });
    const rebuild = layout === "grid" ? (next: number[]) => [next[0] ?? 50, s[1] ?? 50] : (next: number[]) => next;
    return { rects, lines: runLines(v ? "v" : "h", shares, 0, [0, 100], rebuild) };
  }
  if (layout === "grid") {
    const x = s[0] ?? 50;
    const y = s[1] ?? 50;
    const rects: Rect[] = [
      { x: 0, y: 0, w: x, h: y },
      { x, y: 0, w: 100 - x, h: y },
    ];
    if (n === 3) rects.push({ x: 0, y, w: 100, h: 100 - y });
    else rects.push({ x: 0, y, w: x, h: 100 - y }, { x, y, w: 100 - x, h: 100 - y });
    const lines: Line[] = [
      line("v", 0, x, [0, n === 3 ? y : 100], (n) => [n, y]),
      line("h", 0, y, [0, 100], (n) => [x, n]),
    ];
    return { rects, lines };
  }
  // main: the first pane large on the left, the rest in a column on the right.
  const x = s[0] ?? 62;
  const column = s.slice(1);
  let at = 0;
  const rects: Rect[] = [{ x: 0, y: 0, w: x, h: 100 }];
  for (const h of column) {
    rects.push({ x, y: at, w: 100 - x, h });
    at += h;
  }
  const lines: Line[] = [
    line("v", 0, x, [0, 100], (n) => [n, ...column]),
    ...runLines("h", column, 1, [x, 100 - x], (next) => [x, ...next]),
  ];
  return { rects, lines };
}
