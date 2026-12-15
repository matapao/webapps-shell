// The shell's page: its icons (home), and tiles of apps saved together, with
// the assistant over them when it is open; one app or an app's maker filling
// the page, or apps side by side; and
// the settings, each at an address of its own (layout.ts), so the browser's
// history, tabs, windows and bookmarks do the rest. An app shows alone, with
// nothing of the shell over it: what to show, and how, is chosen on the home,
// and the browser's Back returns there.
import { w, lang } from "./words.js";
import { setupRemote, showDeviceCode } from "./remote.js";
import { api, errorMessage, errorStatus, isRecord, listIn, text, takeToken, useToken, forgetToken, onUnauthorised, askPeers, answerPeers } from "./api.js";
import { byId as $, h, icon, clear, timeEl, refreshTimes } from "./dom.js";
import { icons } from "./icons.js";
import { setupChat } from "./chat.js";
import { setupBoxes } from "./cards.js";
import { LAYOUTS, MAX_PANES, hashOf, makeKey, makeOf, sizesFor, viewOf } from "./layout.js";
import { setupStage } from "./stage.js";
import { makeMaker, makerKey } from "./maker.js";
import { setupTour } from "./tour.js";
import { assistantFunctions } from "./assistant.js";
import { openStorage } from "./storage.js";
import { openAdd, sharePackage } from "./catalogue.js";
import { showConnectors } from "./connectors.js";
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
let stopped = false;
/** A public home: the apps a web server offers anyone, and nothing of a person's (no chat, settings or sign-in). */
let publicMode = false;
/**
 * A device's seat, at its home (seat.go): the apps it reaches, alone, side by side or saved together; and with edit,
 * managing their versions and locks. Never the devices or the settings, which are the computer's. Null on
 * the computer itself.
 */
let seat = null;
/** Whether this page may make and change apps, with the person's own agent. */
// The device home has no maker agent. Individual apps can run their own tasks there.
const canEdit = () => !publicMode && seat === null;
function showNoToken() {
    stopped = true;
    stage?.hide();
    $("home").hidden = true;
    $("settings").hidden = true;
    $("no-token").hidden = false;
}
// ---------------------------------------------------------------- views ---
let apps = [];
let appsLoaded = false;
/** Apps saved together, each a tile on the home after the apps'. */
let saved = [];
let view = { kind: "home" };
let stage = null;
const viewListeners = [];
/** Goes to a view: a new entry in the browser's history, or (replace) this one changed, as a dragged line does. */
function go(v, replace = false) {
    const hash = hashOf(v);
    const url = location.pathname + location.search + (hash ? "#" + hash : "");
    if (url !== location.pathname + location.search + location.hash) {
        if (replace)
            history.replaceState(null, "", url);
        else
            history.pushState(null, "", url);
    }
    route();
}
function route() {
    if (stopped)
        return;
    let v = viewOf(location.hash);
    if ((publicMode || seat) && v.kind === "settings")
        v = { kind: "home" };
    if (v.kind === "panes") {
        const known = v.panes.filter((k) => {
            // A public home makes no app, nor a device that changes nothing.
            const made = makeOf(k);
            if (made && !canEdit() && !seat?.edit)
                return false;
            return apps.some((a) => a.id === (made || k));
        });
        if (known.length < v.panes.length) {
            if (!appsLoaded)
                return; // the list hasn't arrived yet
            // An app that is no longer installed: the rest of the view, or the icons.
            v = known.length ? { ...v, panes: known, sizes: [] } : { kind: "home" };
            go(viewOf(hashOf(v)), true);
            return;
        }
    }
    if (!canEdit() && v.kind === "home" && v.chat)
        v = { kind: "home" }; // a public home has no chat, nor a device that changes nothing
    const cameHome = v.kind === "home" && view.kind !== "home";
    // The chat opened from the home is closed by going back to it: so Back closes it too.
    chatPushed = v.kind === "home" && v.chat === true && view.kind === "home" && !view.chat;
    if (v.kind !== "home")
        setMode("none");
    view = v;
    if (v.kind === "panes")
        markSeen(v.panes);
    // Back on the home: the apps as they are now, one an agent installed meanwhile too.
    if (cameHome && appsLoaded)
        void loadApps();
    $("home").hidden = v.kind !== "home";
    showChat(v.kind === "home" && v.chat === true);
    $("settings").hidden = v.kind !== "settings";
    if (v.kind === "panes") {
        stage?.show(v);
        for (const k of v.panes)
            if (makeOf(k))
                makers.get(makeOf(k))?.shown();
    }
    else
        stage?.hide();
    if (v.kind === "home" && !v.chat && tourDue())
        tour?.start();
    else
        tour?.stop();
    if (v.kind === "settings") {
        $("name-input", HTMLInputElement).value = shellName;
        $("name-saved").textContent = "";
        void showConnectors($("connectors"));
    }
    setTitle();
    for (const fn of viewListeners)
        fn();
}
/** The tab's title and icon: the app's own when one app fills the page. */
/** What the person calls the shell on this computer (/shell/name), and whether they have named it yet. */
let shellName = "WebApps";
let named = true;
function showName() {
    $("home-title").textContent = shellName;
    $("welcome").hidden = named;
    $("welcome-keep").textContent = w("keep", shellName);
    setTitle();
}
async function loadName() {
    try {
        const got = (await api("/shell/name"));
        if (typeof got?.name === "string" && got.name)
            shellName = got.name;
        named = got?.named !== false;
        $("welcome-name", HTMLInputElement).value = shellName;
    }
    catch {
        // The name stays WebApps until it can be read.
    }
    showName();
}
/** Names it, and says in errorEl why its icon on the computer didn't take the name, if it didn't. */
async function putName(name, errorEl) {
    errorEl.hidden = true;
    try {
        const got = (await api("/shell/name", { method: "PUT", body: { name } }));
        if (typeof got?.name === "string")
            shellName = got.name;
        named = true;
        if (typeof got?.error === "string" && got.error) {
            errorEl.textContent = w("renameFailed") + got.error;
            errorEl.hidden = false;
        }
        showName();
        return true;
    }
    catch (err) {
        errorEl.textContent = w("renameFailed") + errorMessage(err);
        errorEl.hidden = false;
        return false;
    }
}
async function saveName() {
    const input = $("name-input", HTMLInputElement);
    $("name-saved").textContent = "";
    if (await putName(input.value, $("name-error"))) {
        input.value = shellName;
        $("name-saved").textContent = w("saved");
    }
}
function setTitle() {
    let base = shellName;
    let favicon = "/shell/icon.svg";
    if (view.kind === "settings")
        base = w("settings");
    else if (view.kind === "panes") {
        const panes = view.panes;
        base = panes.map(paneName).join(" · ");
        const only = panes.length === 1 ? apps.find((a) => a.id === (makeOf(panes[0] ?? "") || panes[0])) : undefined;
        if (only?.icon)
            favicon = only.icon;
    }
    document.title = pendingTotal ? `(${pendingTotal}) ${base}` : base;
    const link = $("favicon", HTMLLinkElement);
    if (link.getAttribute("href") !== favicon)
        link.href = favicon;
}
/** A pane's name: an app, or an app being made. */
function paneName(k) {
    const made = makeOf(k);
    const name = (id) => apps.find((a) => a.id === id)?.name || id;
    return made ? w("making", name(made)) : name(k);
}
// The tab's count: the person's own calls waiting (the cards), and those of apps' turns (each tile's).
let pendingTotal = 0;
let ownPending = 0;
let appsPending = 0;
function setPendingTotal(n) {
    ownPending = n;
    pendingTotal = ownPending + appsPending;
    setTitle();
}
function setAppsPending(n) {
    appsPending = n;
    pendingTotal = ownPending + appsPending;
    setTitle();
}
// ----------------------------------------------------------------- chat ---
/** Whether the chat was opened from the home in this tab, so closing it is going back. */
let chatPushed = false;
function showChat(open) {
    const drawer = $("chat-drawer");
    if (drawer.hidden === !open)
        return;
    drawer.hidden = !open;
    $("chat-scrim").hidden = !open;
    $("to-chat").setAttribute("aria-expanded", String(open));
    if (open)
        $("chat-input").focus();
}
function closeChat() {
    if (chatPushed)
        history.back();
    else
        go({ kind: "home" }, true);
}
// ----------------------------------------------------------------- tour ---
let tour = null;
const tourDue = () => !publicMode && named && prefs.get("tour") === undefined && appsLoaded;
// ----------------------------------------------------------------- home ---
/** An app's status on its tile: one mark, the most pressing first, its words for whoever doesn't see it. */
function statusOf(app) {
    const st = app.status;
    if (!st)
        return null;
    let kind = "";
    let text = "";
    let mark = "";
    if (st.waiting) {
        kind = "waiting";
        text = w("statusWaiting").replace("{n}", String(st.waiting));
        mark = String(st.waiting);
    }
    else if (st.working) {
        kind = "working";
        text = w("statusWorking");
    }
    else if (st.failed) {
        kind = "failed";
        text = w("statusFailed");
        mark = "!";
    }
    else if (st.done) {
        kind = "done";
        text = w("statusDone");
    }
    else
        return null;
    return h("span", { class: "app-status " + kind, title: text }, h("span", { "aria-hidden": "true", text: mark }), h("span", { class: "visually-hidden", text: ", " + text }));
}
/** The home's tiles told how each app is now, in place: nothing else of them changes, nor where focus is. */
function showStatus() {
    let waiting = 0;
    for (const app of apps) {
        waiting += app.status?.waiting ?? 0;
        const tile = $("app-grid").querySelector(`a.app-tile[data-app="${CSS.escape(app.id)}"]`);
        if (!tile)
            continue;
        tile.querySelector(".app-status")?.remove();
        const mark = statusOf(app);
        if (mark)
            tile.append(mark);
    }
    setAppsPending(waiting);
}
let statusTimer = 0;
/** Refresh status on the home and retire replaced frames even in an open editor. */
async function pollStatus() {
    clearTimeout(statusTimer);
    if (stopped || publicMode || document.visibilityState !== "visible")
        return;
    if (view.kind !== "settings" && appsLoaded) {
        try {
            const before = apps;
            const now = listIn(await api("/shell/apps"), "apps");
            if (before === apps) {
                if (now.length !== apps.length || apps.some((a) => !now.some((b) => sameInstallation(a, b)))) {
                    await loadApps();
                }
                else if (view.kind === "home") {
                    for (const app of apps) {
                        const st = now.find((a) => a.id === app.id)?.status;
                        if (st)
                            app.status = st;
                        else
                            delete app.status;
                    }
                    showStatus();
                }
            }
        }
        catch {
            // The next one tries again.
        }
    }
    statusTimer = window.setTimeout(() => void pollStatus(), 4000);
}
/** The person opened these apps: how their last turns ended is seen. */
function markSeen(panes) {
    if (publicMode)
        return;
    for (const k of panes) {
        const id = makeOf(k) || k;
        const app = apps.find((a) => a.id === id);
        if (app?.status) {
            app.status.done = false;
            app.status.failed = false;
        }
        void api("/shell/apps/" + encodeURIComponent(id) + "/seen", { method: "POST" }).catch(() => undefined);
    }
}
function tileFor(app) {
    const letter = h("span", { class: "app-letter", text: (app.name || app.id || "?").trim().charAt(0).toUpperCase() });
    letter.style.setProperty("--hue", String(hue(app.id)));
    const art = h("span", { class: "app-art", "aria-hidden": "true" }, letter);
    if (app.icon) {
        const img = h("img", { src: app.icon, alt: "", width: 64, height: 64, loading: "lazy", draggable: "false" });
        img.addEventListener("load", () => art.classList.add("has-image"));
        img.addEventListener("error", () => img.remove());
        art.prepend(img);
    }
    return art;
}
/** A tile's picture of apps saved together: each one's icon, or its letter on its colour. */
function savedArt(panes) {
    return h("span", { class: "app-art view-art", "aria-hidden": "true" }, panes.map((id) => {
        const app = apps.find((a) => a.id === id);
        const mini = h("span", { class: "view-mini", text: (app?.name || id).trim().charAt(0).toUpperCase() });
        mini.style.setProperty("--hue", String(hue(id)));
        if (app?.icon) {
            const img = h("img", { src: app.icon, alt: "", loading: "lazy", draggable: "false" });
            img.addEventListener("error", () => img.remove());
            mini.append(img);
        }
        return mini;
    }));
}
async function saveView(name, v) {
    await api("/shell/views", { method: "POST", body: { name, view: hashOf(v) } });
    await loadApps();
}
async function removeView(id) {
    await api("/shell/views/" + encodeURIComponent(id), { method: "DELETE" });
    await loadApps();
}
/** The dialog that names apps chosen side by side, and saves them together on the home. */
function openSaveDialog(v) {
    const dialog = $("view-dialog", HTMLDialogElement);
    $("view-name", HTMLInputElement).value = "";
    $("view-error").hidden = true;
    dialog.onsubmit = (e) => {
        e.preventDefault();
        const name = $("view-name", HTMLInputElement).value.trim();
        if (!name)
            return;
        void saveView(name, v).then(() => {
            dialog.close();
            setMode("none");
        }, (err) => {
            $("view-error").textContent = w("viewError") + errorMessage(err);
            $("view-error").hidden = false;
        });
    };
    dialog.showModal();
}
function hue(s) {
    let n = 0;
    for (const c of String(s))
        n = (n * 31 + c.charCodeAt(0)) % 360;
    return n;
}
let mode = "none";
let picked = [];
let pickLayout = "cols";
const LAYOUT_ICON = { cols: icons.cols, rows: icons.rows, grid: icons.grid2, main: icons.main };
const LAYOUT_NAME = { cols: "layoutCols", rows: "layoutRows", grid: "layoutGrid", main: "layoutMain" };
function setMode(m) {
    if (m === mode)
        return;
    mode = m;
    picked = [];
    $("home").dataset["mode"] = m;
    $("to-split").setAttribute("aria-pressed", String(m === "split"));
    $("to-edit").setAttribute("aria-pressed", String(m === "edit"));
    renderApps();
}
/** The bar under the home's, while it chooses: what to do, and its buttons. */
function renderModeBar() {
    const bar = $("mode-bar");
    bar.hidden = mode === "none";
    if (mode === "none") {
        bar.replaceChildren();
        return;
    }
    const done = h("button", { type: "button", class: "button", text: mode === "edit" ? w("done") : w("cancel"), onclick: () => setMode("none") });
    if (mode === "edit") {
        bar.replaceChildren(h("p", { text: w("editHint") }), h("span", { class: "mode-actions" }, done));
        return;
    }
    const layouts = picked.length > 1
        ? h("span", { class: "segmented icons", role: "radiogroup", "aria-label": w("layoutLabel") }, LAYOUTS.filter((l) => picked.length > 2 || l === "cols" || l === "rows").map((l) => h("button", { type: "button", role: "radio", class: "icon-button", title: w(LAYOUT_NAME[l]), "aria-label": w(LAYOUT_NAME[l]),
            "aria-checked": String(pickLayout === l), onclick: () => {
                pickLayout = l;
                renderModeBar();
            } }, icon(LAYOUT_ICON[l]))))
        : null;
    const chosen = () => {
        const panes = [...picked];
        const layout = panes.length > 2 || pickLayout === "cols" || pickLayout === "rows" ? pickLayout : "cols";
        return { kind: "panes", layout, panes, sizes: sizesFor(layout, panes.length, []) };
    };
    const save = h("button", { type: "button", class: "button", text: w("pickSave"), disabled: picked.length < 2, onclick: () => openSaveDialog(chosen()) });
    const open = h("button", { type: "button", class: "button primary", text: w("pickOpen"), disabled: picked.length < 2, onclick: () => {
            const v = chosen();
            setMode("none");
            go(v);
        } });
    bar.replaceChildren(h("p", { text: picked.length ? w("pickCount").replace("{n}", String(picked.length)).replace("{m}", String(MAX_PANES)) : w("pickHint") }), h("span", { class: "mode-actions" }, layouts, done, save, open));
}
function renderApps() {
    const grid = $("app-grid");
    clear(grid);
    for (const app of apps) {
        // A plain link: a click opens the app in this tab, Cmd or Ctrl and click (or the middle button) in a new one,
        // and the browser's own menu offers a new window, copying the address, and the rest. Choosing, it is the choice.
        const chosen = picked.indexOf(app.id);
        const href = mode === "edit" ? "#make=" + encodeURIComponent(app.id) : "#app=" + encodeURIComponent(app.id);
        const link = h("a", { class: "app-tile" + (chosen >= 0 ? " picked" : ""), href, title: app.version ? `${app.name} ${app.version}` : app.name,
            "aria-pressed": mode === "split" ? String(chosen >= 0) : null, role: mode === "split" ? "button" : null }, tileFor(app), h("span", { class: "app-name", text: app.name || app.id }), mode === "split" && chosen >= 0 ? h("span", { class: "pick-mark", "aria-hidden": "true", text: String(chosen + 1) }) : null, mode === "edit" ? h("span", { class: "edit-mark" }, icon(icons.pencil), w("changeShort")) : null, app.locked ? h("span", { class: "visually-hidden", text: ", " + w("locked") }) : null, app.changed ? h("span", { class: "app-changed", text: w("changedOutside") }) : null, statusOf(app));
        link.dataset.app = app.id;
        if (mode === "split") {
            link.addEventListener("click", (e) => {
                e.preventDefault();
                const i = picked.indexOf(app.id);
                if (i >= 0)
                    picked.splice(i, 1);
                else if (picked.length < MAX_PANES)
                    picked.push(app.id);
                renderApps();
                grid.querySelector(`a[href="#app=${CSS.escape(encodeURIComponent(app.id))}"]`)?.focus();
            });
        }
        grid.append(h("li", {}, link));
    }
    // Apps saved together, as long as each is installed: opened as they were arranged, or in Edit, removed.
    if (mode !== "split") {
        for (const s of saved) {
            const v = viewOf("#" + s.view);
            if (v.kind !== "panes" || !v.panes.every((k) => apps.some((a) => a.id === k)))
                continue;
            const link = h("a", { class: "app-tile view-tile", href: "#" + s.view, title: s.name }, savedArt(v.panes), h("span", { class: "app-name", text: s.name }), mode === "edit" ? h("span", { class: "edit-mark remove-mark" }, icon(icons.cross), w("viewRemove")) : null);
            const remove = (e) => {
                e.preventDefault();
                void removeView(s.id).catch((err) => {
                    $("apps-error").textContent = errorMessage(err);
                    $("apps-error").hidden = false;
                });
            };
            if (mode === "edit")
                link.addEventListener("click", remove);
            // A device without Edit still owns the layouts it saved.
            const button = seat && !seat.edit ? h("button", { class: "button", type: "button",
                "aria-label": w("viewRemove") + " " + s.name, text: w("viewRemove"), onclick: remove }) : null;
            grid.append(h("li", {}, link, button));
        }
    }
    // The last tile makes a new app, with the person's own agent: in Edit, or on a home with no app yet. Never on a public
    // home, which has no agent.
    if (canEdit() && (mode === "edit" || (mode === "none" && apps.length === 0))) {
        const make = h("button", { class: "app-tile make-tile", type: "button", onclick: openMake }, h("span", { class: "app-art make-art", "aria-hidden": "true" }, icon(icons.newChat)), h("span", { class: "app-name", text: w("make") }));
        grid.append(h("li", {}, make));
        // Beside it, adding an app from elsewhere: this computer's alone, as its settings are.
        if (!seat) {
            const add = h("button", { class: "app-tile make-tile", type: "button", onclick: () => showAdd() }, h("span", { class: "app-art make-art", "aria-hidden": "true" }, icon(icons.download)), h("span", { class: "app-name", text: w("addTitle") }));
            grid.append(h("li", {}, add));
        }
    }
    $("apps-empty").hidden = apps.length > 0;
    // Side by side takes two apps at least.
    $("to-split", HTMLButtonElement).disabled = apps.length < 2;
    renderModeBar();
}
// ------------------------------------------------------------------ add ---
/** Add an app: from a catalogue, an address, a file; or where the page was opened to start (#add=, #offer=). */
function showAdd(start = {}) {
    openAdd({ appsChanged: loadApps, open: (id) => go({ kind: "panes", layout: "cols", panes: [id], sizes: [100] }) }, start);
}
/** What webapps-shell open was given (a .webapp file, a webapps: link), taken from the address: shown in Add an app. */
function takeAddStart() {
    const params = new URLSearchParams(location.hash.slice(1));
    const add = params.get("add");
    const offer = params.get("offer");
    if (!add && !offer)
        return null;
    params.delete("add");
    params.delete("offer");
    const rest = params.toString();
    history.replaceState(null, "", location.pathname + location.search + (rest ? "#" + rest : ""));
    return offer ? { offer } : { add: add ?? "" };
}
// ----------------------------------------------------------------- make ---
/** The dialog that asks a new app's name, and makes it. */
function openMake() {
    const dialog = $("make-dialog", HTMLDialogElement);
    $("make-name", HTMLInputElement).value = "";
    $("make-error").hidden = true;
    dialog.showModal();
}
async function makeApp() {
    const name = $("make-name", HTMLInputElement).value.trim();
    if (!name)
        return;
    const start = $("make-start", HTMLButtonElement);
    start.disabled = true;
    try {
        const got = await api("/shell/apps/new", { method: "POST", body: { name } });
        const id = isRecord(got) ? text(got.id) : "";
        await loadApps();
        $("make-dialog", HTMLDialogElement).close();
        if (id)
            go({ kind: "panes", layout: "cols", panes: [makeKey(id)], sizes: [100] });
    }
    catch (err) {
        $("make-error").textContent = w("makeError") + errorMessage(err);
        $("make-error").hidden = false;
    }
    finally {
        start.disabled = false;
    }
}
const makers = new Map();
/** An app's maker, made the first time it shows and kept while the page is. */
function makerFor(id) {
    let m = makers.get(id);
    if (!m) {
        const installation = apps.find((a) => a.id === id)?.installation ?? "";
        m = makeMaker(id, {
            agent: canEdit(),
            app: () => apps.find((a) => a.id === id),
            nameOf: (other) => apps.find((a) => a.id === other)?.name || other,
            isStopped: () => stopped,
            appsChanged: loadApps,
            open: (hash) => go(viewOf(hash)),
            // Where it is kept besides this computer is this computer's to choose.
            ...(seat
                ? {}
                : {
                    storage: () => openStorage(id, apps.find((a) => a.id === id)?.name ?? id, installation, () => {
                        stage?.reload(id);
                        makers.get(id)?.changed();
                    }),
                    share: () => sharePackage(id),
                }),
        });
        makers.set(id, m);
    }
    return m.el;
}
function sameInstallation(a, b) {
    return a.id === b.id && a.installation === b.installation;
}
let loading = 0;
async function loadApps() {
    const request = ++loading;
    try {
        const [got, views] = await Promise.all([
            api(publicMode ? "/shell/public" : "/shell/apps"),
            publicMode ? null : api("/shell/views").catch(() => null),
        ]);
        if (request !== loading)
            return;
        const next = listIn(got, "apps");
        for (const old of apps) {
            if (next.some((a) => sameInstallation(a, old)))
                continue;
            stage?.forget(old.id);
            makers.get(old.id)?.dispose();
            makers.delete(old.id);
            picked = picked.filter((id) => id !== old.id);
            sessionStorage.removeItem(makerKey(old.id, old.installation));
        }
        apps = next;
        if (views)
            saved = listIn(views, "views");
        appsLoaded = true;
        setAppsPending(apps.reduce((n, a) => n + (a.status?.waiting ?? 0), 0));
        $("apps-error").hidden = true;
    }
    catch (err) {
        if (request !== loading || errorStatus(err) === 401)
            return;
        $("apps-error").textContent = w("appsError") + errorMessage(err);
        $("apps-error").hidden = false;
    }
    renderApps();
    route();
}
// -------------------------------------------------------------- activity ---
const KIND_LABEL = { turn: w("kindTurn"), decision: w("kindDecision"), call: w("kindCall"), app: w("kindApp") };
let activityTimer = 0;
let activityBusy = false;
async function pollActivity() {
    clearTimeout(activityTimer);
    if (stopped || view.kind !== "settings" || document.visibilityState !== "visible")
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
    $("activity-updated").textContent = w("activityEvery");
}
function ms(iso) {
    const t = Date.parse(iso);
    return Number.isNaN(t) ? 0 : t;
}
// ----------------------------------------------------------------- start ---
async function start() {
    onUnauthorised(() => {
        forgetToken();
        showNoToken();
    });
    // A device at its home is given its token there, by its page alone.
    seat = await deviceSeat();
    if (seat) {
        onUnauthorised(() => location.reload()); // forgotten, or no longer approved: its home says what to do
    }
    // A tab opened from another (Cmd or Ctrl and click) asks that one for the token.
    const tok = (await takeToken()) || (await askPeers());
    if (!tok && (await startPublic()))
        return;
    if (!tok) {
        showNoToken();
        // The shell's own address with its token, given to this tab after all (webapps-shell open): start again with it.
        window.addEventListener("hashchange", () => {
            const params = new URLSearchParams(location.hash.slice(1));
            if (params.has("token") || params.has("launch"))
                location.reload();
        });
        return;
    }
    answerPeers();
    if (seat) {
        for (const id of ["to-settings", "to-remote", "welcome"])
            $(id).hidden = true;
        $("to-chat").hidden = true;
        if (!seat.edit)
            $("to-edit").hidden = true;
    }
    else
        setupRemote();
    document.documentElement.lang = lang;
    $("to-chat-label").textContent = w("chat");
    $("to-settings-label").textContent = w("settings");
    $("settings-home-label").textContent = w("apps");
    $("settings-title").textContent = w("settings");
    $("apps-title").textContent = w("apps");
    for (const [id, key] of [
        ["name-title", "nameTitle"], ["name-label", "nameLabel"], ["name-help", "nameHelp"], ["name-save", "save"],
        ["tour-again-title", "tourAgainTitle"], ["tour-again-help", "tourAgainHelp"], ["tour-again", "tourAgain"],
        ["to-split-label", "sideBySide"], ["to-edit-label", "edit"],
        ["activity-title", "activity"], ["activity-empty", "activityNone"], ["connectors-title", "connTitle"],
    ])
        $(id).textContent = w(key);
    $("apps-none").textContent = w("appsNone");
    const [before, after] = w("appsHow").split("{name}");
    $("apps-how").replaceChildren(before ?? "", h("code", { text: "webapps-shell install <folder>" }), after ?? "");
    $("make-title").textContent = w("make");
    $("make-name-label").textContent = w("makeName");
    $("make-start").textContent = w("makeStart");
    $("make-cancel").textContent = w("cancel");
    $("make-cancel").addEventListener("click", () => $("make-dialog", HTMLDialogElement).close());
    $("view-title").textContent = w("viewTitle");
    $("view-help").textContent = w("viewHelp");
    $("view-name-label").textContent = w("viewName");
    $("view-save").textContent = w("save");
    $("view-cancel").textContent = w("cancel");
    $("view-cancel").addEventListener("click", () => $("view-dialog", HTMLDialogElement).close());
    $("make-form").addEventListener("submit", (e) => {
        e.preventDefault();
        void makeApp();
    });
    $("welcome-title").textContent = w("welcome");
    $("welcome-text").textContent = w("nameIt");
    $("welcome-save").textContent = w("save");
    $("to-chat").prepend(icon(icons.assistant));
    $("to-settings").prepend(icon(icons.settings));
    $("to-split").prepend(icon(icons.split));
    $("to-edit").prepend(icon(icons.pencil));
    $("to-split").addEventListener("click", () => setMode(mode === "split" ? "none" : "split"));
    $("to-edit").addEventListener("click", () => setMode(mode === "edit" ? "none" : "edit"));
    $("chat-close").append(icon(icons.cross));
    $("chat-close").title = w("close");
    $("chat-close").setAttribute("aria-label", w("close"));
    $("chat-close").addEventListener("click", closeChat);
    $("chat-scrim").addEventListener("click", closeChat);
    $("chat-drawer").setAttribute("aria-label", w("chat"));
    document.addEventListener("keydown", (e) => {
        if (e.key !== "Escape" || e.defaultPrevented)
            return;
        if (view.kind === "home" && view.chat)
            closeChat();
        else if (mode !== "none")
            setMode("none");
    });
    tour = setupTour(() => prefs.set("tour", "done"));
    $("tour-again").addEventListener("click", showTour);
    $("settings-home").prepend(icon(icons.grid));
    $("welcome").addEventListener("submit", (e) => {
        e.preventDefault();
        void putName($("welcome-name", HTMLInputElement).value, $("welcome-error"));
    });
    $("welcome-keep").addEventListener("click", () => void putName(shellName, $("welcome-error")));
    $("name-form").addEventListener("submit", (e) => {
        e.preventDefault();
        void saveName();
    });
    stage = setupStage({ apps: () => apps, go, maker: makerFor });
    const chatVisible = () => !stopped && view.kind === "home" && view.chat === true && document.visibilityState === "visible";
    // The shell's own held calls are the computer's to decide: a device has none to show.
    const boxes = seat ? null : setupBoxes({ visible: chatVisible, onPending: setPendingTotal, isStopped: () => stopped });
    const computer = seat
        ? {}
        : {
            rename: async (name) => {
                const error = h("p", {});
                if (!(await putName(name, error)))
                    throw new Error(error.textContent || "It couldn't be renamed.");
                return shellName;
            },
            addDevice: (scope) => showDeviceCode(scope, apps),
        };
    const chat = canEdit()
        ? setupChat({
            isStopped: () => stopped,
            functions: assistantFunctions({ apps: () => apps, views: () => saved, go, saveView, removeView, tour: showTour, ...computer }),
        })
        : null;
    viewListeners.push(() => {
        void pollActivity();
        boxes?.viewChanged();
        if (chatVisible())
            chat?.shown();
    });
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible") {
            void pollActivity();
            void pollStatus();
            void boxes?.poll();
        }
    });
    window.addEventListener("hashchange", route);
    window.addEventListener("popstate", route);
    window.addEventListener("focus", () => {
        if (view.kind !== "settings")
            void loadApps();
    });
    const adding = seat ? null : takeAddStart();
    // A .webapp file dropped on the home is offered as one chosen in Add an app.
    if (!seat) {
        document.addEventListener("dragover", (e) => {
            if (view.kind === "home" && e.dataTransfer?.types.includes("Files"))
                e.preventDefault();
        });
        document.addEventListener("drop", (e) => {
            const f = e.dataTransfer?.files[0];
            if (view.kind !== "home" || !f || document.querySelector("dialog[open]"))
                return;
            e.preventDefault();
            showAdd({ file: f });
        });
    }
    route();
    if (adding)
        showAdd(adding);
    void loadName().then(() => {
        if (view.kind === "settings")
            $("name-input", HTMLInputElement).value = shellName;
    });
    void loadApps().then(() => pollStatus());
    void boxes?.poll();
    chat?.start();
}
/** The device's seat at its home, when this page is one: its name, what it may do, and its token. */
async function deviceSeat() {
    try {
        const res = await fetch("/shell/seat", { credentials: "same-origin" });
        if (!res.ok)
            return null;
        const got = await res.json();
        if (!isRecord(got) || got.seat !== "device" || !text(got.token))
            return null;
        useToken(text(got.token));
        return { label: text(got.label), edit: got.edit === true };
    }
    catch {
        return null;
    }
}
/** The tour again, on the home: from the settings, or as the assistant shows it. */
function showTour() {
    try {
        localStorage.removeItem("webapps-shell-tour");
    }
    catch {
        // private mode: it shows again on this page all the same
    }
    go({ kind: "home" });
}
/** A public home, when this is one (/shell/public answers): its apps' icons, each opening on the stage. */
async function startPublic() {
    let got;
    try {
        const res = await fetch("/shell/public", { credentials: "omit" });
        if (!res.ok)
            return false;
        got = await res.json();
    }
    catch {
        return false;
    }
    publicMode = true;
    document.documentElement.lang = lang;
    for (const id of ["to-chat", "to-settings", "to-remote", "to-split", "to-edit", "welcome"])
        $(id).hidden = true;
    const name = got.name;
    if (typeof name === "string" && name)
        shellName = name;
    $("home-title").textContent = shellName;
    $("apps-title").textContent = w("apps");
    $("apps-none").textContent = w("appsNone");
    stage = setupStage({ apps: () => apps, go, maker: () => h("div", {}) });
    apps = listIn(got, "apps");
    appsLoaded = true;
    renderApps();
    window.addEventListener("hashchange", route);
    window.addEventListener("popstate", route);
    route();
    return true;
}
void start();
