// The shell's page: the launcher, the open app, and the sidebar.
import { api, errorMessage, errorStatus, listIn, takeToken, forgetToken, onUnauthorised } from "./api.js";
import { byId as $, h, icon, clear, timeEl, refreshTimes } from "./dom.js";
import { icons } from "./icons.js";
import { setupChat, chatShown } from "./chat.js";
import { setupBoxes } from "./cards.js";
const prefs = {
    /** The preference saved under key, or undefined when there is none. */
    get(key) {
        try {
            const v = localStorage.getItem("webapps-shell-" + key);
            return v === null ? undefined : JSON.parse(v);
        }
        catch {
            return undefined;
        }
    },
    set(key, value) {
        try {
            localStorage.setItem("webapps-shell-" + key, JSON.stringify(value));
        }
        catch {
            // private mode: preferences last for this page only
        }
    },
};
// ------------------------------------------------------------------ token ---
function showNoToken() {
    $("launcher").hidden = true;
    $("app-view").hidden = true;
    $("no-token").hidden = false;
    $("sidebar").hidden = true;
    $("resizer").hidden = true;
    $("app-frame").removeAttribute("src");
    stopped = true;
}
let stopped = false;
// ---------------------------------------------------------------- apps ---
let apps = [];
let appsLoaded = false;
let openId = "";
function hashParams() {
    return new URLSearchParams(location.hash.slice(1));
}
function setHashApp(id) {
    const params = hashParams();
    if (id)
        params.set("app", id);
    else
        params.delete("app");
    const rest = params.toString();
    const url = location.pathname + location.search + (rest ? "#" + rest : "");
    if (url !== location.pathname + location.search + location.hash)
        history.pushState(null, "", url);
    route();
}
function tileFor(app) {
    const letter = h("span", { class: "app-letter", text: (app.name || app.id || "?").trim().charAt(0).toUpperCase() });
    letter.style.setProperty("--hue", String(hue(app.id)));
    const art = h("span", { class: "app-art" }, letter);
    if (app.icon) {
        const img = h("img", { src: app.icon, alt: "", width: 64, height: 64, loading: "lazy", draggable: "false" });
        img.addEventListener("load", () => art.classList.add("has-image"));
        img.addEventListener("error", () => img.remove());
        art.prepend(img);
    }
    return art;
}
function hue(s) {
    let n = 0;
    for (const c of String(s))
        n = (n * 31 + c.charCodeAt(0)) % 360;
    return n;
}
function renderApps() {
    const grid = $("app-grid");
    clear(grid);
    for (const app of apps) {
        const link = h("a", {
            class: "app-tile",
            href: "#app=" + encodeURIComponent(app.id),
            title: app.version ? `${app.name} ${app.version}` : app.name,
            onclick: (e) => {
                e.preventDefault();
                setHashApp(app.id);
            },
        }, tileFor(app), h("span", { class: "app-name", text: app.name || app.id }));
        grid.append(h("li", {}, link));
    }
    $("apps-empty").hidden = apps.length > 0;
    $("launcher-sub").textContent = apps.length ? `${apps.length} installed` : "";
}
async function loadApps() {
    try {
        const got = await api("/shell/apps");
        apps = listIn(got, "apps");
        appsLoaded = true;
        $("apps-error").hidden = true;
    }
    catch (err) {
        if (errorStatus(err) === 401)
            return;
        $("apps-error").textContent = "Couldn't read the installed apps: " + errorMessage(err);
        $("apps-error").hidden = false;
    }
    renderApps();
    route();
}
function route() {
    if (stopped)
        return;
    const id = hashParams().get("app") || "";
    const app = apps.find((a) => a.id === id);
    const frame = $("app-frame", HTMLIFrameElement);
    if (!id || (!app && appsLoaded)) {
        // No app, or one that is no longer installed: back to the icons.
        if (id && !app)
            setTimeout(() => setHashApp(""), 0);
        openId = "";
        frame.removeAttribute("src");
        $("app-view").hidden = true;
        $("launcher").hidden = false;
        document.title = titleWith("webapps-shell");
        return;
    }
    if (!app)
        return; // the list hasn't arrived yet
    $("launcher").hidden = true;
    $("app-view").hidden = false;
    $("app-bar-name").textContent = app.name || app.id;
    $("app-bar-version").textContent = app.version || "";
    const barIcon = $("app-bar-icon", HTMLImageElement);
    if (app.icon) {
        barIcon.src = app.icon;
        barIcon.hidden = false;
        barIcon.onerror = () => (barIcon.hidden = true);
    }
    else
        barIcon.hidden = true;
    frame.title = app.name || app.id;
    if (openId !== app.id) {
        openId = app.id;
        frame.src = app.url;
    }
    document.title = titleWith(app.name || app.id);
}
let pendingTotal = 0;
function titleWith(base) {
    return pendingTotal ? `(${pendingTotal}) ${base}` : base;
}
function setPendingTotal(n) {
    pendingTotal = n;
    const app = apps.find((a) => a.id === openId);
    document.title = titleWith(app ? app.name || app.id : "webapps-shell");
}
// --------------------------------------------------------------- sidebar ---
const TABS = ["chat", "activity"];
const isTab = (v) => TABS.some((t) => t === v);
const savedTab = prefs.get("tab");
let tab = isTab(savedTab) ? savedTab : "chat";
let collapsed = prefs.get("collapsed") === true;
const MIN_W = 300;
const DEFAULT_W = 380;
function maxWidth() {
    return Math.max(MIN_W, Math.min(720, Math.floor(window.innerWidth * 0.55)));
}
function setWidth(px) {
    const w = Math.round(Math.min(maxWidth(), Math.max(MIN_W, px)));
    document.documentElement.style.setProperty("--panel-w", w + "px");
    $("resizer").setAttribute("aria-valuenow", String(w));
    $("resizer").setAttribute("aria-valuemin", String(MIN_W));
    $("resizer").setAttribute("aria-valuemax", String(maxWidth()));
    return w;
}
function panelWidth() {
    return $("panel").getBoundingClientRect().width || DEFAULT_W;
}
function applySidebar() {
    $("shell").classList.toggle("collapsed", collapsed);
    $("panel").hidden = collapsed;
    $("resizer").hidden = collapsed;
    const toggle = $("sidebar-toggle");
    clear(toggle);
    toggle.append(icon(collapsed ? icons.panelOpen : icons.panelClose));
    toggle.setAttribute("aria-expanded", String(!collapsed));
    toggle.title = collapsed ? "Show the sidebar" : "Hide the sidebar";
    toggle.setAttribute("aria-label", toggle.title);
    for (const name of TABS) {
        const btn = $("tab-" + name);
        const active = name === tab;
        btn.setAttribute("aria-selected", String(active && !collapsed));
        btn.classList.toggle("active", active && !collapsed);
        btn.tabIndex = active ? 0 : -1;
        $("pane-" + name).hidden = !active || collapsed;
    }
    onSidebarChange();
}
function selectTab(name, { focus = false, fold = true } = {}) {
    if (name === tab && !collapsed && fold) {
        collapsed = true; // clicking the open tab folds the sidebar away
    }
    else {
        tab = name;
        collapsed = false;
    }
    prefs.set("tab", tab);
    prefs.set("collapsed", collapsed);
    applySidebar();
    if (focus)
        $("tab-" + tab).focus();
}
function setupSidebar() {
    const labels = { chat: icons.chat, activity: icons.activity };
    for (const name of TABS) {
        const btn = $("tab-" + name);
        btn.prepend(icon(labels[name]));
        btn.title = btn.querySelector(".rail-label")?.textContent ?? "";
        // A pointer click on the open tab folds the sidebar; Enter or Space on it only shows it.
        btn.addEventListener("click", (e) => selectTab(name, { fold: e.detail !== 0 }));
    }
    $("rail-tabs").addEventListener("keydown", (e) => {
        const active = document.activeElement;
        const i = active instanceof HTMLElement ? TABS.findIndex((t) => t === active.dataset.tab) : -1;
        if (i === -1)
            return;
        let next = -1;
        if (e.key === "ArrowDown" || e.key === "ArrowRight")
            next = (i + 1) % TABS.length;
        else if (e.key === "ArrowUp" || e.key === "ArrowLeft")
            next = (i - 1 + TABS.length) % TABS.length;
        else if (e.key === "Home")
            next = 0;
        else if (e.key === "End")
            next = TABS.length - 1;
        if (next === -1)
            return;
        e.preventDefault();
        tab = TABS[next] ?? tab;
        prefs.set("tab", tab);
        if (!collapsed)
            applySidebar();
        else
            for (const n of TABS)
                $("tab-" + n).tabIndex = n === tab ? 0 : -1;
        $("tab-" + tab).focus();
    });
    $("sidebar-toggle").addEventListener("click", () => {
        collapsed = !collapsed;
        prefs.set("collapsed", collapsed);
        applySidebar();
    });
    // Resizing: drag the separator, or focus it and use the arrow keys.
    const savedWidth = prefs.get("width");
    setWidth(typeof savedWidth === "number" ? savedWidth : DEFAULT_W);
    const resizer = $("resizer");
    resizer.addEventListener("pointerdown", (e) => {
        e.preventDefault();
        resizer.setPointerCapture(e.pointerId);
        const startX = e.clientX;
        const startW = panelWidth();
        document.body.classList.add("resizing");
        const move = (ev) => setWidth(startW + (startX - ev.clientX));
        const up = () => {
            document.body.classList.remove("resizing");
            resizer.removeEventListener("pointermove", move);
            resizer.removeEventListener("pointerup", up);
            resizer.removeEventListener("pointercancel", up);
            prefs.set("width", panelWidth());
        };
        resizer.addEventListener("pointermove", move);
        resizer.addEventListener("pointerup", up);
        resizer.addEventListener("pointercancel", up);
    });
    resizer.addEventListener("dblclick", () => prefs.set("width", setWidth(DEFAULT_W)));
    resizer.addEventListener("keydown", (e) => {
        const step = e.shiftKey ? 64 : 16;
        let w = null;
        if (e.key === "ArrowLeft")
            w = panelWidth() + step;
        else if (e.key === "ArrowRight")
            w = panelWidth() - step;
        else if (e.key === "Home")
            w = maxWidth();
        else if (e.key === "End")
            w = MIN_W;
        else if (e.key === "Enter")
            w = DEFAULT_W;
        if (w === null)
            return;
        e.preventDefault();
        prefs.set("width", setWidth(w));
    });
    window.addEventListener("resize", () => setWidth(panelWidth()));
    // Ctrl/Cmd + . toggles the sidebar from anywhere on the page.
    document.addEventListener("keydown", (e) => {
        if ((e.ctrlKey || e.metaKey) && e.key === ".") {
            e.preventDefault();
            collapsed = !collapsed;
            prefs.set("collapsed", collapsed);
            applySidebar();
            if (!collapsed)
                $("tab-" + tab).focus();
        }
    });
    applySidebar();
}
function visible(name) {
    return !stopped && !collapsed && tab === name && document.visibilityState === "visible";
}
const sidebarListeners = [];
function onSidebarChange() {
    for (const fn of sidebarListeners)
        fn();
}
// -------------------------------------------------------------- activity ---
const KIND_LABEL = { turn: "Turn", decision: "Decision", call: "Call" };
let activityTimer = 0;
let activityBusy = false;
async function pollActivity() {
    clearTimeout(activityTimer);
    if (!visible("activity"))
        return;
    if (!activityBusy) {
        activityBusy = true;
        try {
            const got = await api("/shell/activity");
            renderActivity(listIn(got, "items"));
            $("activity-error").hidden = true;
        }
        catch (err) {
            if (errorStatus(err) !== 401) {
                $("activity-error").textContent = "Couldn't read the activity: " + errorMessage(err);
                $("activity-error").hidden = false;
            }
        }
        finally {
            activityBusy = false;
        }
    }
    activityTimer = setTimeout(pollActivity, 3000);
}
let activitySig = "";
function renderActivity(items) {
    const sorted = [...items].sort((a, b) => ms(b.at) - ms(a.at));
    const sig = JSON.stringify(sorted);
    const list = $("activity-list");
    if (sig !== activitySig) {
        activitySig = sig;
        clear(list);
        for (const it of sorted) {
            const where = [it.app, it.folder].filter(Boolean).join(" / ");
            list.append(h("li", { class: "activity-item kind-" + (it.kind || "other") }, h("span", { class: "activity-dot", "aria-hidden": "true" }), h("div", { class: "activity-body" }, h("div", { class: "activity-text", text: it.text || "" }), h("div", { class: "activity-meta" }, h("span", { class: "kind", text: KIND_LABEL[it.kind] || it.kind || "" }), where ? h("span", { class: "where", text: where }) : null, timeEl(it.at)))));
        }
    }
    else
        refreshTimes(list);
    $("activity-empty").hidden = sorted.length > 0;
    $("activity-updated").textContent = "Updated every 3 s";
}
function ms(iso) {
    const t = Date.parse(iso);
    return Number.isNaN(t) ? 0 : t;
}
// ----------------------------------------------------------------- start ---
function start() {
    const tok = takeToken();
    onUnauthorised(() => {
        forgetToken();
        showNoToken();
    });
    const back = $("app-back");
    back.append(icon(icons.grid));
    back.addEventListener("click", () => setHashApp(""));
    const reload = $("app-reload");
    reload.append(icon(icons.reload));
    reload.addEventListener("click", () => {
        const frame = $("app-frame", HTMLIFrameElement);
        const app = apps.find((a) => a.id === openId);
        if (app)
            frame.src = app.url;
    });
    if (!tok) {
        showNoToken();
        return;
    }
    setupSidebar();
    const boxes = setupBoxes({ visible, onPending: setPendingTotal, isStopped: () => stopped });
    const chat = setupChat({ isStopped: () => stopped });
    sidebarListeners.push(() => {
        if (visible("activity"))
            void pollActivity();
        boxes.sidebarChanged();
        if (!collapsed && tab === "chat")
            chatShown();
    });
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible") {
            void pollActivity();
            void boxes.poll();
        }
    });
    window.addEventListener("hashchange", route);
    window.addEventListener("popstate", route);
    window.addEventListener("focus", () => {
        if (!openId)
            void loadApps();
    });
    void loadApps();
    void boxes.poll();
    chat.start();
    onSidebarChange();
}
start();
