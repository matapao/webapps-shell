// What the page shows, as its address says it: the icons (with the chat open
// over them, or not), one app, an app's maker, the settings, or apps side by
// side. Every view is an address (its fragment), so the browser's Back,
// Forward, bookmarks, new tabs and windows work on it; nothing here touches
// the DOM.
/** An app's maker, as a pane: its app, as it is made, beside a conversation with the person's agent. */
const MAKE = ":make=";
export const makeKey = (app) => MAKE + app;
/** The app a pane makes, or "" when it is no maker. */
export const makeOf = (key) => (key.startsWith(MAKE) ? key.slice(MAKE.length) : "");
/** How a split is laid out: side by side, stacked, a grid, or one large beside a column. */
export const LAYOUTS = ["cols", "rows", "grid", "main"];
const isLayout = (v) => LAYOUTS.some((l) => l === v);
/** The most panes a split holds. */
export const MAX_PANES = 4;
/** The least share of the stage a pane keeps, in percent. */
const MIN = 10;
/** The view an address's fragment names. */
export function viewOf(hash) {
    const params = new URLSearchParams(hash.replace(/^#/, ""));
    if (params.has("settings"))
        return { kind: "settings" };
    if (params.has("chat"))
        return { kind: "home", chat: true };
    const app = params.get("app");
    if (app)
        return { kind: "panes", layout: "cols", panes: [app], sizes: [100] };
    const make = params.get("make");
    if (make)
        return { kind: "panes", layout: "cols", panes: [makeKey(make)], sizes: [100] };
    const split = params.get("split");
    if (split !== null) {
        const layout = isLayout(split) ? split : "cols";
        // No app's id starts with a colon: a pane that does is a maker, or nothing.
        const panes = [...new Set((params.get("p") || "").split(",").filter((k) => k !== "" && (!k.startsWith(":") || makeOf(k) !== "")))].slice(0, MAX_PANES);
        if (panes.length === 0)
            return { kind: "home" };
        const sizes = (params.get("s") || "").split(",").map(Number);
        return { kind: "panes", layout, panes, sizes: sizesFor(layout, panes.length, sizes) };
    }
    return { kind: "home" };
}
/** The fragment of a view, without its #. The chat is #chat; one pane is #app=… or #make=…; more are #split=…&p=…&s=…. */
export function hashOf(v) {
    if (v.kind === "home")
        return v.chat ? "chat" : "";
    if (v.kind === "settings")
        return "settings";
    const [only] = v.panes;
    if (v.panes.length === 1 && only !== undefined) {
        if (makeOf(only))
            return "make=" + encodeURIComponent(makeOf(only));
        return "app=" + encodeURIComponent(only);
    }
    const p = new URLSearchParams({ split: v.layout, p: v.panes.join(","), s: v.sizes.map((n) => Math.round(n * 10) / 10).join(",") });
    return p.toString().replace(/%2C/g, ",").replace(/%3A/g, ":").replace(/%3D/g, "=");
}
const inRange = (x) => Number.isFinite(x) && x >= MIN && x <= 100 - MIN;
/** Shares of a whole: each at least MIN, together 100. */
const whole = (a) => a.every((x) => Number.isFinite(x) && x >= MIN) && Math.abs(a.reduce((x, y) => x + y, 0) - 100) < 1;
/**
 * The sizes given, when they fit the layout of n panes; even ones when not.
 * cols and rows: each pane's share. grid: where the column line and the row
 * line are. main: the large pane's width, then the shares of the column.
 */
export function sizesFor(layout, n, given) {
    if (n <= 1)
        return [100];
    if (layout === "grid")
        return given.length === 2 && given.every(inRange) ? [...given] : [50, 50];
    if (layout === "main") {
        const [x = NaN, ...column] = given;
        return given.length === n && inRange(x) && whole(column) ? [...given] : [62, ...even(n - 1)];
    }
    return given.length === n && whole(given) ? [...given] : even(n);
}
function even(n) {
    return Array.from({ length: n }, () => 100 / n);
}
const clamp = (v, lo, hi) => Math.min(hi, Math.max(lo, v));
/** The lines between consecutive shares of `span` (from `from`), each moving the two shares beside it. */
function runLines(dir, shares, from, span, across, rebuild) {
    const lines = [];
    let edge = 0;
    for (let i = 0; i < shares.length - 1; i++) {
        edge += shares[i] ?? 0;
        const before = edge - (shares[i] ?? 0);
        const after = edge + (shares[i + 1] ?? 0);
        const at = from + (edge * span) / 100;
        lines.push({
            dir,
            x: dir === "v" ? at : across[0],
            y: dir === "v" ? across[0] : at,
            len: across[1],
            move: (pos) => {
                const p = clamp(((pos - from) * 100) / span, before + MIN, after - MIN);
                const next = [...shares];
                next[i] = p - before;
                next[i + 1] = after - p;
                return rebuild(next);
            },
        });
    }
    return lines;
}
/** Each pane's place and the lines between them, for a layout of n panes with its sizes. */
export function arrange(layout, n, sizes) {
    if (n <= 1)
        return { rects: [{ x: 0, y: 0, w: 100, h: 100 }], lines: [] };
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
        const rebuild = layout === "grid" ? (next) => [next[0] ?? 50, s[1] ?? 50] : (next) => next;
        return { rects, lines: runLines(v ? "v" : "h", shares, 0, 100, [0, 100], rebuild) };
    }
    if (layout === "grid") {
        const x = s[0] ?? 50;
        const y = s[1] ?? 50;
        const rects = [
            { x: 0, y: 0, w: x, h: y },
            { x, y: 0, w: 100 - x, h: y },
        ];
        if (n === 3)
            rects.push({ x: 0, y, w: 100, h: 100 - y });
        else
            rects.push({ x: 0, y, w: x, h: 100 - y }, { x, y, w: 100 - x, h: 100 - y });
        const lines = [
            { dir: "v", x, y: 0, len: n === 3 ? y : 100, move: (p) => [clamp(p, MIN, 100 - MIN), y] },
            { dir: "h", x: 0, y, len: 100, move: (p) => [x, clamp(p, MIN, 100 - MIN)] },
        ];
        return { rects, lines };
    }
    // main: the first pane large on the left, the rest in a column on the right.
    const x = s[0] ?? 62;
    const column = s.slice(1);
    let at = 0;
    const rects = [{ x: 0, y: 0, w: x, h: 100 }];
    for (const h of column) {
        rects.push({ x, y: at, w: 100 - x, h });
        at += h;
    }
    const lines = [
        { dir: "v", x, y: 0, len: 100, move: (p) => [clamp(p, MIN, 100 - MIN), ...column] },
        ...runLines("h", column, 0, 100, [x, 100 - x], (next) => [x, ...next]),
    ];
    return { rects, lines };
}
