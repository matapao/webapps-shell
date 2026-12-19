// The shell's page: its icons (home), and tiles of apps saved together, with
// the assistant over them when it is open; one app or an app's maker filling
// the page, or apps side by side; and
// the settings, each at an address of its own (layout.ts), so the browser's
// history, tabs, windows and bookmarks do the rest. Installed windows have
// their own navigation handle because the browser toolbar is absent.
import { w, lang } from "./words.js";
import { openLocalBrowser, setupBrowsers } from "./browser.js";
import { setupRemote, showDeviceCode, showGuestCode } from "./remote.js";
import { api, requireHomeWorker, wrappedHome, errorMessage, errorStatus, isRecord, listIn, text, takeToken, useProfile, useToken, onUnauthorised, askPeers, answerPeers } from "./api.js";
import { appLabel, byId as $, h, icon, withCode } from "./dom.js";
import { icons } from "./icons.js";
import { agentsChanged, forgetConversation, setupChat } from "./chat.js";
import { setupActivity } from "./activity.js";
import { savedArt, statusOf, tileFor } from "./home.js";
import { setupWork } from "./work.js";
import { partsIn, setupParts } from "./parts.js";
import { setupBoxes } from "./cards.js";
import { composeView, endpoint, showGuest, showWebView, webView, webViewPane } from "./webviews.js";
import { CREATOR, LAYOUTS, MAX_PANES, isWebView, viewKey, hashOf, makeKey, makeOf, sizesFor, viewOf } from "./layout.js";
import { creatorMark, creatorStart } from "./creator.js";
import { screen, phone } from "./steer.js";
import { paneLabel, setupStage, standalone } from "./stage.js";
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
/** The parts the person has on, as they were here last until the shell tells them with the apps. */
let parts = partsIn({ parts: prefs.get("parts") });
const canMake = () => canEdit() && parts.creator;
const canAsk = () => canEdit() && parts.agents;
/** What the assistant's panel is called: without an agent it shows only what waits for the person. */
const panelTitle = () => w(canAsk() ? "chat" : "activity");
let chat = null;
let chatStarted = false;
/** The home's buttons, for the parts that are on. What waits for the person is always theirs to open. */
function showParts() {
    const ask = $("to-chat");
    ask.hidden = !canAsk() && !pending;
    ask.title = panelTitle();
    if (!pending)
        ask.setAttribute("aria-label", panelTitle());
    for (const id of ["to-make", "to-view"]) {
        const make = document.getElementById(id);
        if (make)
            make.hidden = !canMake();
    }
    $("apps-how").replaceChildren(...(canEdit() && !parts.creator ? [w("addFirst")] : withCode(w("appsHow"), "webapps-shell install <folder>")));
}
function takeParts(next) {
    const asked = canAsk();
    parts = next;
    prefs.set("parts", { creator: parts.creator, agents: parts.agents ? ["on"] : [] });
    showParts();
    if (asked !== canAsk())
        work?.agentsChanged();
    if (!canAsk() || chatStarted)
        return;
    chatStarted = true;
    chat?.start();
}
function closeHomeMenus() {
    for (const menu of document.querySelectorAll("#home [popover]"))
        menu.hidePopover?.();
}
function showNoToken() {
    if (stopped)
        return;
    stopped = true;
    work?.close();
    void work?.refresh();
    for (const d of document.querySelectorAll("dialog[open]"))
        d.close();
    stage?.hide();
    closeHomeMenus();
    $("home").hidden = true;
    $("settings").hidden = true;
    if (wrappedHome()) {
        $("no-token-title").textContent = w("remoteTitle");
        $("no-token-why").textContent = w("reconnectDevice");
        $("no-token-how").replaceChildren(h("button", { type: "button", class: "button primary",
            text: w("retry"), onclick: () => location.replace("/") }));
        $("no-token").hidden = false;
        return;
    }
    $("no-token-title").textContent = w("noTokenTitle");
    $("no-token-why").replaceChildren(...withCode(w("noTokenWhy"), "webapps-shell"));
    $("no-token-how").replaceChildren(...withCode(w("noTokenHow"), "webapps-shell open -browser"));
    $("no-token").hidden = false;
    window.addEventListener("hashchange", () => {
        const params = new URLSearchParams(location.hash.slice(1));
        if (params.has("token") || params.has("launch"))
            location.reload();
    });
}
// ---------------------------------------------------------------- views ---
let apps = [];
let byID = new Map();
const appOf = (id) => byID.get(id);
let appsLoaded = false;
/** Apps saved together, each a tile on the home after the apps'. */
let saved = [];
const documents = new Map();
let view = { kind: "home" };
let stage = null;
const viewListeners = [];
function address(v, replace) {
    const hash = hashOf(v);
    const url = location.pathname + location.search + (hash ? "#" + hash : "");
    if (url !== location.pathname + location.search + location.hash) {
        if (replace)
            history.replaceState(history.state, "", url);
        else
            history.pushState(null, "", url);
    }
}
function go(v, replace = false) {
    address(v, replace);
    route();
}
function resized(v) {
    view = v;
    address(v, true);
}
function route() {
    if (stopped)
        return;
    let v = viewOf(location.hash);
    if ((publicMode || seat) && v.kind === "settings")
        v = { kind: "home" };
    if (v.kind === "panes") {
        const known = v.panes.filter((k) => {
            if (isWebView(k))
                return canEdit() && documents.has(k);
            const open = view.kind === "panes" && view.panes.includes(k); // turned off in another window meanwhile
            if (k === CREATOR)
                return canEdit() && (parts.creator || open) && appsLoaded;
            // A public home makes no app, nor a device that changes nothing.
            const made = makeOf(k);
            if (made && !(canEdit() ? parts.creator || open : seat?.edit))
                return false;
            return byID.has(made || k);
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
    // A public home has no chat, nor a device that changes nothing. Without an agent the panel opens while something
    // waits, and stays until it is closed.
    const asks = canEdit() && (parts.agents || pending > 0 || !appsLoaded || $("chat-drawer", HTMLDialogElement).open);
    if (!asks && v.kind === "home" && v.chat)
        return go({ kind: "home" }, true);
    const previous = view.kind === "panes" ? view.panes : [];
    const cameHome = v.kind === "home" && view.kind !== "home";
    // The chat opened from the home is closed by going back to it: so Back closes it too.
    if (v.kind !== "home" || !v.chat)
        chatPushed = false;
    else if (view.kind === "home" && !view.chat)
        chatPushed = !$("home").hidden;
    if (v.kind !== "home") {
        closeHomeMenus();
        setMode("none");
    }
    if (v.kind === "panes")
        markSeen(v.panes);
    view = v;
    if (v.kind !== "panes" || !v.panes.includes(CREATOR))
        chooser = undefined;
    // Back on the home: the apps as they are now, one an agent installed meanwhile too.
    if (cameHome && appsLoaded)
        void loadApps();
    $("home").hidden = v.kind !== "home";
    showChat((v.kind === "home" && v.chat === true) || (v.kind === "panes" &&
        previous.join() === v.panes.join() && $("chat-drawer", HTMLDialogElement).open));
    $("settings").hidden = v.kind !== "settings";
    if (v.kind === "panes") {
        stage?.show(v);
        for (const k of v.panes)
            if (makeOf(k))
                makers.get(makeOf(k))?.shown();
        if (chooser && previous.includes(CREATOR) && previous.join() !== v.panes.join())
            refreshChooser();
        const entered = v.panes.find((k) => !previous.includes(k) && (k === CREATOR || makeOf(k)));
        if (entered) {
            const pane = entered === CREATOR ? chooser?.el : makers.get(makeOf(entered))?.el;
            pane?.querySelector(".creator-new, .maker-tab[aria-selected=true]")?.focus({ preventScroll: true });
        }
    }
    else {
        stage?.hide();
        if (cameHome && v.kind === "home" && !v.chat && previous.some((k) => k === CREATOR || makeOf(k)))
            document.getElementById("to-creator")?.focus();
    }
    updateTour();
    if (v.kind === "settings") {
        const input = $("name-input", HTMLInputElement);
        input.setCustomValidity("");
        input.value = shellName;
        $("name-saved").textContent = "";
        void showConnectors($("connectors"));
        void readParts?.();
    }
    setTitle();
    for (const fn of viewListeners)
        fn();
}
/** What the person calls the shell on this computer (/shell/name), and whether they have named it yet. */
let shellName = "WebApps";
let named = false;
function showName() {
    $("home-title").textContent = shellName;
    $("welcome").hidden = named || seat !== null;
    $("welcome-keep").textContent = w("keep", shellName);
    setTitle();
    updateTour();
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
        named = true;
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
    const name = input.value;
    $("name-saved").textContent = "";
    if (await putName(name, $("name-error")) && input.value === name) {
        input.value = shellName;
        $("name-saved").textContent = w("saved");
    }
}
/** The tab's title and icon: the app's own when one app fills the page. */
function setTitle() {
    let base = shellName;
    let favicon = "/shell/icon.svg";
    if (view.kind === "settings")
        base = w("settings");
    else if (view.kind === "panes") {
        const panes = view.panes;
        base = panes.map((key) => documents.get(key)?.title ?? paneLabel(key, appOf)).join(" · ");
        const only = panes.length === 1 ? appOf(makeOf(panes[0] ?? "") || panes[0] || "") : undefined;
        if (only?.icon)
            favicon = only.icon;
    }
    const pendingTotal = pending;
    document.title = pendingTotal ? `(${pendingTotal}) ${base}` : base;
    const link = $("favicon", HTMLLinkElement);
    if (link.getAttribute("href") !== favicon)
        link.href = favicon;
}
// The owner's /boxes already includes work from individual apps.
let pending = 0;
function setPendingTotal(n) {
    pending = n;
    showParts();
    work?.pending(n);
    setTitle();
}
// ----------------------------------------------------------------- chat ---
/** Whether the chat was opened from the home in this tab, so closing it is going back. */
let chatPushed = false;
let work;
/** Reads the settings' switches for the parts again. */
let readParts;
function showChat(open) {
    const drawer = $("chat-drawer", HTMLDialogElement);
    if (drawer.hidden === !open)
        return;
    $("to-chat").setAttribute("aria-expanded", String(open));
    if (open) {
        closeHomeMenus();
        drawer.hidden = false;
        drawer.showModal();
        work?.shown();
    }
    else {
        drawer.close();
        drawer.hidden = true;
        work?.close();
        if (view.kind === "home")
            ($("to-chat").hidden ? $("to-settings") : $("to-chat")).focus();
        showParts();
    }
}
function closeChat() {
    if (view.kind === "panes")
        showChat(false);
    else if (chatPushed)
        history.back();
    else
        go({ kind: "home" }, true);
}
// ----------------------------------------------------------------- tour ---
let tour = null;
function updateTour() {
    if (!tour)
        return;
    if (!stopped && view.kind === "home" && !view.chat && named && appsLoaded && prefs.get("tour") === undefined)
        tour.start();
    else
        tour.stop();
}
// ----------------------------------------------------------------- home ---
/** The home's tiles told how each app is now, in place: nothing else of them changes, nor where focus is. */
function showStatus() {
    for (const tile of $("app-grid").querySelectorAll("a.app-tile[data-app]")) {
        const app = byID.get(tile.dataset.app ?? "");
        if (!app)
            continue;
        tile.querySelector(".app-status")?.remove();
        const mark = statusOf(app);
        if (mark)
            tile.append(mark);
    }
}
// A preview is local to this tab. Reuse the private app list poll. A code
// change reloads just that frame, never an editor, document change or replacement.
let livePreview = false;
function previewUpdates(next) {
    for (const app of apps) {
        const update = next.get(app.id);
        if (!update?.build || !sameInstallation(app, update) || app.build === update.build)
            continue;
        if (app.build && livePreview)
            stage?.reload(app.id);
        app.build = update.build;
    }
}
let statusTimer = 0;
let statusBusy = false;
/** Refresh status on the home and retire replaced frames even in an open editor. */
async function pollStatus() {
    clearTimeout(statusTimer);
    if (stopped || publicMode || statusBusy || document.visibilityState !== "visible")
        return;
    if (view.kind !== "settings" && appsLoaded) {
        statusBusy = true;
        try {
            const before = apps;
            const got = await api("/shell/apps");
            const now = indexApps(listIn(got, "apps"));
            if (before === apps) {
                previewUpdates(now);
                if (editChanged(got) || partsChanged(got) || now.size !== apps.length || apps.some((a) => !sameInstallation(a, now.get(a.id)) || a.starter !== now.get(a.id)?.starter)) {
                    await loadApps();
                }
                else if (view.kind === "home") {
                    for (const app of apps) {
                        const st = now.get(app.id)?.status;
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
        finally {
            statusBusy = false;
        }
    }
    void work?.refresh();
    statusTimer = window.setTimeout(() => void pollStatus(), 4000);
}
/** The person opened these apps: how their last turns ended is seen. */
function markSeen(panes) {
    if (publicMode || seat)
        return;
    const idOf = (k) => makeOf(k) || k;
    const previous = new Set(view.kind === "panes" ? view.panes.map(idOf) : []);
    for (const id of new Set(panes.map(idOf))) {
        if (id === CREATOR || isWebView(id) || previous.has(id))
            continue;
        const app = appOf(id);
        if (app?.status) {
            app.status.done = false;
            app.status.failed = false;
        }
        void api("/shell/apps/" + encodeURIComponent(id) + "/seen", { method: "POST" }).catch(() => undefined);
    }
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
        bar.replaceChildren(h("p", { text: w(canMake() ? "manageHint" : canEdit() ? "deleteHint" : "editHint") }), h("span", { class: "mode-actions" }, done));
        return;
    }
    const options = LAYOUTS.filter((l) => picked.length > 2 || l === "cols" || l === "rows");
    if (!options.includes(pickLayout))
        pickLayout = "cols";
    const layouts = picked.length > 1
        ? h("span", { class: "segmented icons", role: "radiogroup", "aria-label": w("layoutLabel") }, options.map((l) => [
            h("input", { type: "radio", id: "layout-" + l, name: "pick-layout", checked: pickLayout === l,
                onchange: () => { pickLayout = l; } }),
            h("label", { for: "layout-" + l, title: w(LAYOUT_NAME[l]) }, icon(LAYOUT_ICON[l]), h("span", { class: "visually-hidden", text: w(LAYOUT_NAME[l]) })),
        ])) : null;
    const chosen = () => {
        const panes = [...picked];
        const layout = pickLayout;
        return { kind: "panes", layout, panes, sizes: sizesFor(layout, panes.length, []) };
    };
    // A public home keeps nothing of a visitor's: no arrangement saved.
    const save = publicMode || picked.includes(CREATOR) || picked.some(isWebView) ? null : h("button", { type: "button", class: "button", text: w("pickSave"), disabled: picked.length < 2, onclick: () => openSaveDialog(chosen()) });
    const open = h("button", { type: "button", class: "button primary", text: w("pickOpen"), disabled: picked.length < 2, onclick: () => {
            const v = chosen();
            setMode("none");
            go(v);
        } });
    bar.replaceChildren(h("p", { text: picked.length ? w("pickCount").replace("{n}", String(picked.length)).replace("{m}", String(MAX_PANES)) : w("pickHint") }), h("span", { class: "mode-actions" }, layouts, done, save, open));
}
function pick(id) {
    const i = picked.indexOf(id);
    if (i >= 0)
        picked.splice(i, 1);
    else if (picked.length < MAX_PANES)
        picked.push(id);
    renderApps();
    $("app-grid").querySelector(id === CREATOR ? "#pick-creator" : '[data-app="' + CSS.escape(id) + '"]')?.focus();
}
const pickMark = (i) => i < 0 ? null : h("span", { class: "pick-mark", "aria-hidden": "true", text: String(i + 1) });
function renderApps() {
    const grid = $("app-grid");
    const focused = grid.contains(document.activeElement) ? document.activeElement : null;
    grid.replaceChildren();
    for (const app of apps) {
        // A plain link: a click opens the app in this tab, Cmd or Ctrl and click (or the middle button) in a new one,
        // and the browser's own menu offers a new window, copying the address, and the rest. Choosing, it is the choice.
        const chosen = picked.indexOf(app.id);
        const change = mode === "edit" && (canMake() || !canEdit());
        const href = change ? "#make=" + encodeURIComponent(app.id) : "#app=" + encodeURIComponent(app.id);
        const link = h("a", { class: "app-tile" + (chosen >= 0 ? " picked" : ""), href, title: app.version ? `${app.name} ${app.version}` : app.name,
            "aria-pressed": mode === "split" ? String(chosen >= 0) : null, role: mode === "split" ? "button" : null }, tileFor(app, publicMode), h("span", { class: "app-name", text: app.name || app.id }), pickMark(chosen), change ? h("span", { class: "edit-mark" }, icon(icons.pencil), w("changeShort")) : null, app.locked ? h("span", { class: "visually-hidden", text: ", " + w("locked") }) : null, app.changed ? h("span", { class: "app-changed", text: w("changedOutside") }) : null, statusOf(app));
        link.dataset.app = app.id;
        if (mode === "split") {
            link.addEventListener("keydown", (e) => {
                if (e.key === " ") {
                    e.preventDefault();
                    if (!e.repeat)
                        link.click();
                }
            });
            link.addEventListener("click", (e) => {
                e.preventDefault();
                pick(app.id);
            });
        }
        const remove = mode === "edit" && canEdit() && h("button", {
            id: "delete-tile-" + app.id, class: "delete-app", type: "button", title: w("deleteApp"),
            "aria-label": w("deleteNamedApp", appLabel(app)), onclick: () => confirmDeleteApp(app),
        }, icon(icons.trash));
        grid.append(h("li", {}, link, remove));
    }
    if (canEdit() && mode !== "edit") {
        const choosing = mode === "split";
        for (const [key, doc] of documents) {
            const index = picked.indexOf(key);
            const label = doc.id.startsWith("t") ? w("viewTemporary") : "WebView · " + doc.id.slice(0, 8);
            grid.append(h("li", {}, h("button", {
                type: "button", class: "app-tile doc-tile" + (index >= 0 ? " picked" : ""),
                dataset: { view: doc.id }, title: doc.title + " · " + label, "aria-pressed": choosing ? String(index >= 0) : null,
                onclick: () => choosing ? pick(key) : go(viewOf("#view=" + doc.id)),
            }, h("span", { class: "app-art" }, icon(icons.panel)), h("span", { class: "app-name", dir: "auto", text: doc.title }), h("span", { class: "muted small", text: doc.id.startsWith("t") ? w("viewUnsaved") : "WebView" }), pickMark(index))));
        }
        const selected = picked.indexOf(CREATOR);
        if (canMake())
            grid.append(h("li", {}, h("button", {
                class: "app-tile creator-tile" + (selected >= 0 ? " picked" : ""), type: "button",
                id: choosing ? "pick-creator" : "to-creator", "aria-pressed": choosing ? String(selected >= 0) : null,
                onclick: () => choosing ? pick(CREATOR) : go(viewOf("#create")),
            }, h("span", { class: "app-art" }, creatorMark()), h("span", { class: "app-name", text: w("creator") }), pickMark(selected))));
    }
    // Apps saved together, as long as each is installed: opened as they were arranged, or in Edit, removed.
    if (mode !== "split") {
        for (const s of saved) {
            const v = viewOf("#" + s.view);
            if (v.kind !== "panes" || !v.panes.every((k) => byID.has(makeOf(k) || k) && (!makeOf(k) || canMake() || !canEdit())))
                continue;
            const link = h("a", { class: "app-tile view-tile", href: "#" + s.view, title: s.name }, savedArt(v.panes, byID), h("span", { class: "app-name", text: s.name }), mode === "edit" ? h("span", { class: "edit-mark remove-mark" }, icon(icons.cross), w("viewRemove")) : null);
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
    if (canEdit())
        $("dock").hidden = mode === "split";
    $("apps-empty").hidden = apps.length + documents.size > 0;
    // The owner can use Creator beside the first app.
    const split = $("to-split", HTMLButtonElement);
    split.disabled = apps.length + documents.size < (canMake() ? 1 : 2) || (publicMode && phoneScreen);
    if (publicMode)
        split.hidden = split.disabled;
    renderModeBar();
    if (focused?.id)
        document.getElementById(focused.id)?.focus({ preventScroll: true });
    else if (focused?.dataset.app)
        grid.querySelector('[data-app="' + CSS.escape(focused.dataset.app) + '"]')?.focus({ preventScroll: true });
}
/** Confirm the exact installation and build shown, even if Home refreshes while the dialog is open. */
function confirmDeleteApp(app) {
    if (!canEdit() || stopped || mode !== "edit")
        return;
    const cancel = h("button", { type: "button", class: "button", text: w("cancel"), autofocus: true });
    const remove = h("button", { type: "submit", class: "button delete-confirm", text: w("deleteApp") });
    const error = h("p", { role: "alert" });
    const form = h("form", {}, h("h2", { id: "delete-title", text: w("deleteTitle", app.name || app.id) }), h("code", { id: "delete-id", dir: "ltr", text: app.id }), h("p", { id: "delete-details", text: w("deleteDetails") }), error, h("div", { class: "dialog-actions" }, cancel, remove));
    const dialog = h("dialog", {
        id: "delete-app-dialog", class: "make-dialog", "aria-labelledby": "delete-title", "aria-describedby": "delete-id delete-details",
    }, form);
    const close = () => {
        dialog.close();
        dialog.remove();
        if (view.kind === "home")
            (document.getElementById("delete-tile-" + app.id) ?? $("to-edit")).focus();
    };
    cancel.onclick = close;
    dialog.oncancel = e => {
        e.preventDefault();
        if (!cancel.disabled)
            close();
    };
    form.onsubmit = async (e) => {
        e.preventDefault();
        if (!dialog.open || remove.disabled || stopped || !canEdit())
            return;
        cancel.disabled = remove.disabled = true;
        try {
            const result = await api("/shell/apps/" + encodeURIComponent(app.id), {
                method: "DELETE", installation: app.installation ?? "", body: { build: app.build, confirm: true },
            });
            if (isRecord(result) && result.cleanupPending)
                error.textContent = w("deletePending");
        }
        catch (err) {
            error.textContent = errorStatus(err) === 409 ? w("deleteChanged") : w("deleteFailed");
        }
        if (error.textContent) {
            remove.hidden = true;
            cancel.textContent = w("close");
            cancel.disabled = false;
            cancel.focus();
            void loadApps();
            return;
        }
        await loadApps();
        close();
    };
    document.body.append(dialog);
    dialog.showModal();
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
// Replace only the editor the person used. A game in another slot keeps
// its document, even when a new project is created or a copy opens.
function changePane(from, to = "") {
    if (stopped || view.kind !== "panes" || !view.panes.includes(from))
        return;
    const replace = to && !view.panes.includes(to);
    const panes = replace ? view.panes.map((key) => key === from ? to : key) : view.panes.filter((key) => key !== from);
    if (!panes.length)
        return go({ kind: "home" });
    go({ ...view, panes, sizes: replace ? view.sizes : sizesFor(view.layout, panes.length, []) });
}
let chooser;
function previewDocument(doc) {
    if (stopped || !canEdit() || view.kind !== "home" || !appsLoaded)
        throw new Error(w("viewGone"));
    const id = "t" + crypto.randomUUID().replaceAll("-", "");
    documents.set(viewKey(id), { ...doc, id });
    renderApps();
    go(viewOf("#view=" + id));
}
function openDocument(key) {
    const doc = documents.get(key);
    if (!doc)
        return h("p", { text: w("viewGone") });
    return webViewPane(key, doc, {
        change: changePane, reload: loadApps, share: showGuestCode,
        remove: k => { documents.delete(k); renderApps(); },
        saved: saved => {
            const next = viewKey(saved.id);
            documents.set(next, saved);
            changePane(key, next);
        },
    });
}
function refreshChooser() {
    if (!chooser || view.kind !== "panes")
        return;
    const { panes } = view;
    chooser.refresh(apps.filter((a) => !panes.includes(makeKey(a.id))));
}
function creatorFor() {
    chooser = creatorStart(() => changePane(CREATOR), openMake, (id) => changePane(CREATOR, makeKey(id)));
    refreshChooser();
    return chooser.el;
}
/** The dialog that asks a new app's name, and makes it. */
function openMake() {
    if (stopped || !canEdit())
        return;
    const dialog = $("make-dialog", HTMLDialogElement);
    const input = $("make-name", HTMLInputElement);
    input.value = "";
    input.setCustomValidity("");
    $("make-error").hidden = true;
    dialog.showModal();
}
async function makeApp() {
    const name = $("make-name", HTMLInputElement).value.trim();
    const dialog = $("make-dialog", HTMLDialogElement);
    const start = $("make-start", HTMLButtonElement);
    if (!name || !canEdit() || stopped || !dialog.open || start.disabled)
        return;
    const from = location.hash;
    start.disabled = true;
    try {
        const got = await api("/shell/apps/new", { method: "POST", body: { name } });
        const id = isRecord(got) ? text(got.id) : "";
        await loadApps();
        if (stopped || !dialog.open)
            return;
        dialog.close();
        if (!id || from !== location.hash || !appOf(id))
            return;
        if (view.kind === "panes")
            changePane(CREATOR, makeKey(id));
        else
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
        const installation = appOf(id)?.installation ?? "";
        m = makeMaker(id, {
            agent: canEdit(),
            ask: canAsk,
            app: () => appOf(id),
            nameOf: (other) => appOf(other)?.name || other,
            isStopped: () => stopped,
            appsChanged: loadApps,
            openCopy: (copy) => changePane(makeKey(id), makeKey(copy)),
            close: () => changePane(makeKey(id)),
            projects: () => changePane(makeKey(id), CREATOR),
            // Where it is kept besides this computer is this computer's to choose.
            ...(seat
                ? {}
                : {
                    storage: () => openStorage(id, appOf(id)?.name ?? id, installation, (copied) => {
                        if (!copied) {
                            stage?.reload(id);
                            makers.get(id)?.changed();
                        }
                        void loadApps();
                    }),
                    share: () => sharePackage(id),
                }),
        });
        makers.set(id, m);
    }
    return m.el;
}
function indexApps(list) {
    return new Map(list.map((a) => [a.id, a]));
}
function sameInstallation(a, b) {
    return !!b && a.id === b.id && a.installation === b.installation && a.url === b.url;
}
function editChanged(got) {
    return !!seat && isRecord(got) && typeof got.edit === "boolean" && got.edit !== seat.edit;
}
function partsChanged(got) {
    const now = partsIn(got);
    return canEdit() && (now.creator !== parts.creator || now.agents !== parts.agents);
}
let loading = 0;
async function loadApps() {
    const request = ++loading;
    try {
        const [got, views, docs] = await Promise.all([
            api(publicMode ? "/shell/public" : "/shell/apps"),
            publicMode ? null : api("/shell/views").catch(() => null),
            canEdit() ? api(endpoint).catch(() => null) : null,
        ]);
        if (request !== loading)
            return;
        const next = listIn(got, "apps");
        const indexed = indexApps(next);
        if (seat && editChanged(got)) {
            seat.edit = got.edit;
            $("to-edit").hidden = !seat.edit;
            if (!seat.edit) {
                if (mode === "edit")
                    setMode("none");
                for (const maker of makers.values())
                    maker.dispose();
                makers.clear();
            }
        }
        previewUpdates(indexed);
        for (const old of apps) {
            if (sameInstallation(old, indexed.get(old.id)))
                continue;
            stage?.forget(old.id);
            makers.get(old.id)?.dispose();
            makers.delete(old.id);
            picked = picked.filter((id) => id !== old.id);
            forgetConversation(makerKey(old.id, old.installation));
        }
        apps = next;
        byID = indexed;
        if (chooser?.el.isConnected)
            refreshChooser();
        if (canEdit())
            takeParts(partsIn(got));
        if (views)
            saved = listIn(views, "views");
        if (docs) {
            for (const [key, doc] of documents)
                if (!doc.id.startsWith("t"))
                    documents.delete(key);
            for (const raw of listIn(docs, "views")) {
                try {
                    const doc = webView(raw);
                    documents.set(viewKey(doc.id), doc);
                }
                catch { /* A malformed document cannot hide the other apps. */ }
            }
            picked = picked.filter(key => !isWebView(key) || documents.has(key));
        }
        appsLoaded = true;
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
// ----------------------------------------------------------------- start ---
async function start() {
    document.documentElement.lang = lang;
    if (location.pathname === "/.webapps/home" && wrappedHome()) {
        history.replaceState(history.state, "", "/" + location.hash);
    }
    onUnauthorised(() => {
        useToken("");
        if (!seat?.guestView)
            showNoToken();
    });
    // A device at its home is given its token there, by its page alone.
    const current = await deviceSeat();
    if (current === undefined) {
        showNoToken();
        return;
    }
    seat = current;
    if (seat?.guestView) {
        showGuest(seat.guestView);
        return;
    }
    if (seat) {
        onUnauthorised(() => location.reload()); // forgotten, or no longer approved: its home says what to do
    }
    // A tab opened from another (Cmd or Ctrl and click) asks that one for the token.
    // A failed or replayed launch must not silently become a fresh owner session.
    const params = new URLSearchParams(location.hash.slice(1));
    const local = !seat && location.protocol === "http:" && location.hostname === "127.0.0.1";
    const tok = (await takeToken()) || (await askPeers());
    if (!tok && (await startPublic()))
        return;
    if (!tok && !(local && !params.has("launch") && !params.has("token") && await openLocalBrowser())) {
        if ($("no-token").hidden)
            showNoToken();
        return;
    }
    answerPeers();
    renderTopLine();
    if (seat) {
        for (const id of ["to-settings", "to-remote", "to-chat", "welcome"])
            $(id).hidden = true;
        if (!seat.edit)
            $("to-edit").hidden = true;
    }
    else {
        if (local)
            setupBrowsers();
        setupRemote();
        const dock = $("dock");
        dock.setAttribute("aria-label", w("apps"));
        dock.append(h("button", { class: "dock-item", id: "to-make", type: "button", onclick: openMake }, icon(icons.newChat), w("make")), h("button", { class: "dock-item", id: "to-view", type: "button", onclick: () => composeView(previewDocument) }, icon(icons.panel), w("newWebView")), h("button", { class: "dock-item", id: "to-add", type: "button", onclick: () => showAdd() }, icon(icons.download), w("addTitle")));
    }
    $("settings-home-label").textContent = w("apps");
    $("settings-title").textContent = w("settings");
    $("apps-title").textContent = w("apps");
    for (const [id, key] of [
        ["name-title", "nameTitle"], ["name-label", "nameLabel"], ["name-help", "nameHelp"], ["name-save", "save"],
        ["tour-again-title", "tourAgainTitle"], ["tour-again-help", "tourAgainHelp"], ["tour-again", "tourAgain"],
        ["parts-title", "partsTitle"], ["activity-title", "activity"], ["activity-empty", "activityNone"], ["connectors-title", "connTitle"],
    ])
        $(id).textContent = w(key);
    $("apps-none").textContent = w("appsNone");
    showParts();
    // HTML maxlength counts UTF-16 units. The server accepts 60 Unicode code points.
    for (const id of ["welcome-name", "name-input", "view-name", "make-name"]) {
        const input = $(id, HTMLInputElement);
        input.addEventListener("input", () => {
            const length = [...input.value.trim()].length;
            input.setCustomValidity(length > 0 && length <= 60 ? "" : w("makeNameLength"));
        });
        input.form?.closest("dialog")?.addEventListener("close", () => input.setCustomValidity(""));
    }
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
    $("chat-close").append(icon(icons.cross));
    $("chat-close").title = w("close");
    $("chat-close").setAttribute("aria-label", w("close"));
    $("chat-close").addEventListener("click", closeChat);
    const assistant = $("chat-drawer", HTMLDialogElement);
    assistant.oncancel = (e) => { e.preventDefault(); closeChat(); };
    assistant.onclick = (e) => {
        if (e.target !== assistant)
            return;
        const box = assistant.getBoundingClientRect();
        if (e.clientX < box.left || e.clientX > box.right || e.clientY < box.top || e.clientY > box.bottom)
            closeChat();
    };
    document.addEventListener("keydown", (e) => {
        if (e.key !== "Escape" || e.defaultPrevented || document.querySelector("dialog[open]"))
            return;
        if (mode !== "none")
            setMode("none");
    });
    tour = setupTour(() => prefs.set("tour", "done"), () => !canEdit() || parts.creator);
    if (canEdit())
        readParts = setupParts(() => parts, (next) => {
            takeParts(next);
            renderApps();
            agentsChanged();
            if (view.kind !== "settings")
                route(); // left before the answer came: Creator shows it too
        });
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
    stage = setupStage({ app: appOf, resized, home: () => go({ kind: "home" }), maker: makerFor, paired: !!seat,
        ...(canEdit() && {
            creator: creatorFor, webView: openDocument,
            openCreator: (app) => go({ kind: "panes", layout: "cols", panes: [app, CREATOR], sizes: [50, 50] }),
            editStarter: (app) => changePane(app, makeKey(app)),
            creatorOn: canMake,
        }) });
    const chatVisible = () => !stopped && assistant.open && document.visibilityState === "visible";
    // Only the owner may see a combined queue across apps.
    const boxes = seat ? null : setupBoxes({ visible: chatVisible, onPending: setPendingTotal, title: panelTitle, isStopped: () => stopped });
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
    chat = canEdit()
        ? setupChat({
            isStopped: () => stopped,
            onAppSaved: async (id) => {
                const before = byID;
                await loadApps();
                return byID !== before ? appOf(id) : undefined;
            },
            functions: [
                ...assistantFunctions({ apps: () => apps, loadApps, views: () => saved, current: () => view, go, saveView, removeView, tour: showTour, ...computer }),
                showWebView(previewDocument),
            ],
        })
        : null;
    if (chat)
        work = setupWork(appOf, () => stopped, canAsk, () => {
            showChat(true);
            boxes?.viewChanged();
            chat?.shown();
        }, closeChat);
    const pollActivity = setupActivity(() => !stopped && view.kind === "settings");
    viewListeners.push(() => {
        void pollActivity();
        void work?.refresh();
        boxes?.viewChanged();
        if (chatVisible() && canAsk())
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
    window.addEventListener("focus", () => {
        if (view.kind !== "settings")
            void loadApps();
        else
            void readParts?.(); // an agent may have been installed or signed in meanwhile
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
    const previous = shellName;
    void loadName().then(() => {
        const input = $("name-input", HTMLInputElement);
        if (view.kind === "settings" && input.value === previous)
            input.value = shellName;
    });
    void loadApps().then(() => pollStatus());
    void boxes?.poll();
}
/** Identify the home first. An unavailable home must never resume a previous profile's session. */
async function deviceSeat() {
    try {
        requireHomeWorker();
        const res = await fetch("/shell/seat", { credentials: "same-origin", cache: "no-store", redirect: "error" });
        if (wrappedHome() && res.status !== 200)
            return undefined;
        if (res.status === 404)
            return null; // Public home or an older shell.
        if (res.status === 204) {
            const id = res.headers.get("X-WebApps-Profile");
            if (!id || !/^[a-f0-9]{32}$/.test(id))
                return undefined;
            useProfile(id);
            return null;
        }
        if (!res.ok)
            return undefined;
        const got = await res.json();
        if (!isRecord(got) || got.seat !== "device" || !text(got.token))
            return undefined;
        useToken(text(got.token));
        return { label: text(got.label), edit: got.edit === true, guestView: text(got.guestView) };
    }
    catch {
        return undefined;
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
const SYSTEMS = { macos: "macOS", linux: "Linux", windows: "Windows" };
/** The system this browser runs on, as the installers name it, or ios or android on a phone or tablet. */
function systemHere() {
    const ua = navigator.userAgent;
    if (/iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1))
        return "ios";
    if (/Android/.test(ua))
        return "android";
    if (/Windows/.test(ua))
        return "windows";
    if (/Macintosh|Mac OS X/.test(ua))
        return "macos";
    if (/Linux|X11/.test(ua) && !/CrOS/.test(ua))
        return "linux";
    return "";
}
/** A public home's dock, as a computer's: WebApps for each system, this one's first; on a phone, how to add this page
 *  to its home screen, as an app of its own under any name. Opened as that app, the dock has nothing to offer. */
function renderDock(installers) {
    const dock = $("dock");
    dock.replaceChildren();
    const here = systemHere();
    if (here === "ios" || here === "android") {
        if (!standalone) {
            dock.append(h("button", { class: "dock-item", type: "button", onclick: () => openAddSheet(here) }, icon(icons.addHome), h("span", { text: w("addHome") })));
        }
    }
    else {
        // Only an available download moves to the front on its own platform.
        const choices = h("div", { class: "download-options" });
        const systems = Object.keys(SYSTEMS).filter((k) => installers.some((i) => i.system === k));
        if (installers.some((i) => i.system === here && i.url)) {
            systems.sort((a, b) => Number(b === here) - Number(a === here));
        }
        for (const sys of systems) {
            const name = SYSTEMS[sys] ?? sys;
            const of = installers.filter((i) => i.system === sys && typeof i.url === "string" && i.url !== "");
            const cls = "dock-item" + (sys === here ? " here" : "");
            if (of.length === 0) {
                choices.append(h("span", { class: "dock-item soon" }, h("span", {}, name + " ", h("small", { text: w("soon") }))));
                continue;
            }
            const label = [icon(icons.download), h("span", { text: name })];
            const version = of[0]?.version;
            const title = w("getFor").replace("{os}", name) + (version ? " · " + version : "");
            if (of.length === 1) {
                choices.append(h("a", { class: cls, href: of[0]?.url, download: "", title }, ...label));
                continue;
            }
            const menu = h("div", { class: "dock-menu", id: "dock-" + sys, popover: "" }, of.map((i) => h("a", { href: i.url, download: "", text: i.arch === "arm64" ? w("archArm") : w("archX64") })));
            const button = h("button", { class: cls, type: "button", title, popovertarget: menu.id }, ...label);
            aboveIt(button, menu);
            choices.append(button, menu);
        }
        if (systems.length) {
            dock.setAttribute("aria-label", w("getWebApps"));
            dock.append(choices);
            if (installers.some(i => i.url))
                dock.append(h("p", { class: "download-hint", text: w("launchHint") }));
        }
    }
    dock.hidden = dock.childElementCount === 0;
}
/** A dock's menu opens over its button, as a dock's menus do. */
function aboveIt(button, menu) {
    function place() {
        const at = button.getBoundingClientRect();
        menu.style.setProperty("--button-center", `${at.left + at.width / 2}px`);
        menu.style.bottom = `${window.innerHeight - at.top + 10}px`;
        menu.style.maxHeight = `${Math.max(0, at.top - 22)}px`;
    }
    menu.addEventListener("beforetoggle", (e) => {
        if (e.newState !== "open") {
            window.removeEventListener("resize", place);
            return;
        }
        place();
        window.addEventListener("resize", place);
    });
}
/** WebApps' license, at the foot of a public home: a link to its page (license.html). */
function renderLicense() {
    $("home").append(h("a", { class: "license-line", id: "license-line", href: "/shell/license.html" }, w("licenseLine")));
}
/** A step's words, with what the screen shows (between asterisks) in bold. */
function marked(words) {
    return words.split("*").map((part, i) => (i % 2 ? h("strong", { text: part }) : part));
}
/** How to add this page to the home screen, on the phone's own system: a sheet from the foot of the screen. */
function openAddSheet(here, lead = w("addLead")) {
    const steps = here === "ios" ? ["addIos1", "addIos2", "addIos3"] : ["addAndroid1", "addAndroid2", "addAndroid3"];
    openSheet(w("addHome"), lead, h("ol", { class: "sheet-steps" }, steps.map((k) => h("li", {}, h("span", {}, ...marked(w(k)))))), h("p", { class: "sheet-other", text: w("addOther") }));
}
function openSheet(title, lead, ...body) {
    const sheet = $("add-sheet");
    sheet.replaceChildren(h("h2", { class: "sheet-head", id: "sheet-title", text: title }), h("p", { class: "sheet-lead", text: lead }), ...body, h("button", { class: "button primary sheet-done", type: "button", text: w("done"), onclick: () => sheet.close() }));
    sheet.onclick = (e) => {
        if (e.target === sheet)
            sheet.close();
    };
    sheet.showModal();
    sheet.scrollTop = 0;
}
/** Older iPads expose the prefixed API. Follow the browser's state, including Escape and system gestures. */
function fullscreenButton() {
    if (standalone)
        return null;
    const root = document.documentElement;
    const doc = document;
    const standard = doc.fullscreenEnabled && typeof root.requestFullscreen === "function" && typeof doc.exitFullscreen === "function";
    const prefixed = !standard && doc.webkitFullscreenEnabled !== false &&
        typeof root.webkitRequestFullscreen === "function" && typeof doc.webkitExitFullscreen === "function";
    const button = h("button", { class: "pill", id: "to-fullscreen", type: "button" });
    const active = () => (standard ? doc.fullscreenElement : doc.webkitFullscreenElement) === root;
    const update = () => {
        const on = active();
        button.title = w(on ? "exitFullscreen" : "fullscreen");
        button.setAttribute("aria-label", button.title);
        button.replaceChildren(icon(on ? icons.exitFullscreen : icons.fullscreen));
        stage?.fullscreen(on);
    };
    const help = () => {
        const here = systemHere();
        if (!active() && (here === "ios" || here === "android"))
            openAddSheet(here, w("fullscreenHome"));
        else
            openSheet(w("fullscreen"), w("fullscreenManual"));
    };
    button.onclick = async () => {
        try {
            if (standard)
                await (active() ? doc.exitFullscreen() : root.requestFullscreen());
            else if (!prefixed)
                help();
            else if (active())
                doc.webkitExitFullscreen?.();
            else
                root.webkitRequestFullscreen?.();
        }
        catch {
            help();
        }
    };
    doc.addEventListener(prefixed ? "webkitfullscreenchange" : "fullscreenchange", update);
    if (prefixed)
        doc.addEventListener("webkitfullscreenerror", help);
    update();
    return button;
}
/** Where WebApps' own code is, open to read: the public home links to it. */
const CODE = "https://github.com/matapao/webapps-shell";
/** A phone that steers a public home's screen: it came by the screen's code (?steer). */
const steering = () => new URLSearchParams(location.search).has("steer");
/** A sign on the top line, as a computer's menu bar has: a small icon that shows what it does when chosen. */
function barSign(id, glyph, label, ...body) {
    const pop = h("div", { class: "bar-pop", id: id + "-pop", popover: true }, ...body);
    const button = h("button", { class: "pill", id: "to-" + id, type: "button", title: label, "aria-label": label, popovertarget: id + "-pop" }, icon(glyph));
    pop.addEventListener("beforetoggle", (e) => {
        if (e.newState !== "open")
            return;
        const r = button.getBoundingClientRect();
        pop.style.top = `${r.bottom + 8}px`;
        pop.style.right = `${Math.max(12, innerWidth - Math.max(312, r.right))}px`;
    });
    $("home").append(pop);
    return button;
}
/** A phone stays a phone in landscape. A narrow pane on a tablet can still be a display. */
const shortSide = Math.min(window.screen.width, window.screen.height) || Math.min(innerWidth, innerHeight);
const phoneScreen = /iPhone|iPod|Android.*Mobile/.test(navigator.userAgent) ||
    (navigator.maxTouchPoints > 0 && shortSide <= 600);
const displayTools = !standalone && !phoneScreen;
/** Both homes share the split and fullscreen controls. Only a public home offers steering. */
function renderTopLine() {
    const nav = $("home-nav");
    const sign = (id, glyph, label) => {
        const button = $(id);
        button.title = label;
        button.setAttribute("aria-label", label);
        button.prepend(icon(glyph));
        return button;
    };
    sign("to-split", icons.split, w("sideBySide")).onclick = () => setMode(mode === "split" ? "none" : "split");
    if (publicMode) {
        $("home-title").classList.add("visually-hidden");
        if (steering()) {
            $("home-title").after(h("p", { class: "bar-tagline", id: "bar-tagline" }, h("span", { class: "steer-dot", "aria-hidden": "true" }), w("steerReaching")));
            return;
        }
        if (displayTools)
            publicTools(nav);
    }
    else {
        sign("to-chat", icons.assistant, w("chat"));
        sign("to-settings", icons.settings, w("settings"));
        sign("to-edit", icons.pencil, w("edit")).onclick = () => setMode(mode === "edit" ? "none" : "edit");
        const preview = h("input", { type: "checkbox", id: "live-preview", autocomplete: "off" });
        const button = barSign("preview", icons.preview, w("livePreview"), h("label", { class: "preview-option" }, preview, w("livePreview"), h("span", { class: "muted", text: w("previewWarning") })));
        button.setAttribute("aria-pressed", "false");
        preview.onchange = () => {
            livePreview = preview.checked;
            button.setAttribute("aria-pressed", String(livePreview));
        };
        nav.append(button);
    }
    const fullscreen = fullscreenButton();
    if (fullscreen)
        nav.append(fullscreen);
}
function publicTools(nav) {
    nav.append(barSign("steer", icons.qr, w("steer"), h("figure", { class: "steer-qr", hidden: true }, h("img", { id: "steer-qr", alt: w("steer"), width: 228, height: 228 })), h("h2", { text: w("steer") }), h("p", { text: w("steerHow") }), h("p", { class: "steer-state", id: "steer-state", role: "status" }), h("button", { class: "button", id: "steer-stop", type: "button", hidden: true, text: w("steerStop") })));
    nav.append(barSign("assistant", icons.assistant, w("chat"), h("h2", { text: w("chat") }), h("p", { text: w("chatHow") })));
    nav.append(h("a", { class: "pill", id: "to-code", href: CODE, target: "_blank", rel: "noopener noreferrer", title: w("code"), "aria-label": w("code") }, icon(icons.github)));
}
/** A public home, when this is one (/shell/public answers): its apps' icons, each opening on the stage. */
async function startPublic() {
    let got;
    try {
        requireHomeWorker();
        const res = await fetch("/shell/public", { credentials: "omit" });
        if (!res.ok)
            return false;
        got = await res.json();
    }
    catch {
        return false;
    }
    publicMode = true;
    document.body.classList.add("public");
    document.body.classList.toggle("steering", steering());
    for (const id of ["to-chat", "to-settings", "to-remote", "to-split", "to-edit", "welcome"])
        $(id).hidden = true;
    const name = got.name;
    if (typeof name === "string" && name)
        shellName = name;
    $("home-title").textContent = shellName;
    renderTopLine();
    $("apps-title").textContent = w("apps");
    $("apps-none").textContent = w("appsNone");
    stage = setupStage({ app: appOf, resized, home: () => go({ kind: "home" }), maker: () => h("div", {}) });
    apps = listIn(got, "apps");
    byID = indexApps(apps);
    appsLoaded = true;
    renderApps();
    if (steering()) {
        $("home").hidden = false;
        void phone(appOf);
        return true;
    }
    renderDock(listIn(got, "installers"));
    renderLicense();
    if (displayTools)
        viewListeners.push(screen(appOf, () => view.kind === "panes" ? view.panes : [], id => go(id ? { kind: "panes", layout: "cols", panes: [id], sizes: [100] } : { kind: "home" })));
    window.addEventListener("hashchange", route);
    route();
    return true;
}
void start();
