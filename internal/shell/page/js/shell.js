// The shell's page: its icons (home), and tiles of apps saved together, with
// the assistant over them when it is open; one app or an app's maker filling
// the page, or apps side by side; and
// the settings, each at an address of its own (layout.ts), so the browser's
// history, tabs, windows and bookmarks do the rest. Installed windows have
// their own navigation handle because the browser toolbar is absent.
import { w, lang } from "./words.js";
import { setupRemote, showDeviceCode } from "./remote.js";
import { api, errorMessage, errorStatus, isRecord, listIn, text, takeToken, useProfile, useToken, onUnauthorised, askPeers, answerPeers } from "./api.js";
import { byId as $, h, icon, withCode } from "./dom.js";
import { icons } from "./icons.js";
import { forgetConversation, setupChat } from "./chat.js";
import { setupActivity } from "./activity.js";
import { savedArt, statusOf, tileFor } from "./home.js";
import { setupBoxes } from "./cards.js";
import { LAYOUTS, MAX_PANES, hashOf, makeKey, makeOf, sizesFor, viewOf } from "./layout.js";
import { screen, phone } from "./steer.js";
import { setupStage, standalone } from "./stage.js";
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
    if (stopped)
        return;
    stopped = true;
    for (const d of document.querySelectorAll("dialog[open]"))
        d.close();
    stage?.hide();
    $("home").hidden = true;
    $("settings").hidden = true;
    $("no-token-title").textContent = w("noTokenTitle");
    $("no-token-why").replaceChildren(...withCode(w("noTokenWhy"), "webapps-shell"));
    $("no-token-how").replaceChildren(...withCode(w("noTokenHow"), "webapps-shell open"));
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
            // A public home makes no app, nor a device that changes nothing.
            const made = makeOf(k);
            if (made && !canEdit() && !seat?.edit)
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
    if (!canEdit() && v.kind === "home" && v.chat)
        v = { kind: "home" }; // a public home has no chat, nor a device that changes nothing
    const cameHome = v.kind === "home" && view.kind !== "home";
    // The chat opened from the home is closed by going back to it: so Back closes it too.
    if (v.kind !== "home" || !v.chat)
        chatPushed = false;
    else if (view.kind === "home" && !view.chat)
        chatPushed = !$("home").hidden;
    if (v.kind !== "home")
        setMode("none");
    if (v.kind === "panes")
        markSeen(v.panes);
    view = v;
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
        const input = $("name-input", HTMLInputElement);
        input.setCustomValidity("");
        input.value = shellName;
        $("name-saved").textContent = "";
        void showConnectors($("connectors"));
    }
    setTitle();
    for (const fn of viewListeners)
        fn();
}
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
        base = panes.map(paneName).join(" · ");
        const only = panes.length === 1 ? appOf(makeOf(panes[0] ?? "") || panes[0] || "") : undefined;
        if (only?.icon)
            favicon = only.icon;
    }
    const pendingTotal = ownPending + appsPending;
    document.title = pendingTotal ? `(${pendingTotal}) ${base}` : base;
    const link = $("favicon", HTMLLinkElement);
    if (link.getAttribute("href") !== favicon)
        link.href = favicon;
}
/** A pane's name: an app, or an app being made. */
function paneName(k) {
    const made = makeOf(k);
    const name = appOf(made || k)?.name || made || k;
    return made ? w("making", name) : name;
}
// The tab's count: the person's own calls waiting (the cards), and those of apps' turns (each tile's).
let ownPending = 0;
let appsPending = 0;
function setPendingTotal(n) {
    ownPending = n;
    setTitle();
}
function updateAppsPending() {
    appsPending = apps.reduce((n, a) => n + (a.status?.waiting ?? 0), 0);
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
    else if (view.kind === "home")
        $("to-chat").focus();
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
    updateAppsPending();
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
                if (editChanged(got) || now.size !== apps.length || apps.some((a) => !sameInstallation(a, now.get(a.id)))) {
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
    statusTimer = window.setTimeout(() => void pollStatus(), 4000);
}
/** The person opened these apps: how their last turns ended is seen. */
function markSeen(panes) {
    if (publicMode || seat)
        return;
    const idOf = (k) => makeOf(k) || k;
    const previous = new Set(view.kind === "panes" ? view.panes.map(idOf) : []);
    for (const id of new Set(panes.map(idOf))) {
        if (previous.has(id))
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
    // A public home keeps nothing of a visitor's: no arrangement saved.
    const save = publicMode ? null : h("button", { type: "button", class: "button", text: w("pickSave"), disabled: picked.length < 2, onclick: () => openSaveDialog(chosen()) });
    const open = h("button", { type: "button", class: "button primary", text: w("pickOpen"), disabled: picked.length < 2, onclick: () => {
            const v = chosen();
            setMode("none");
            go(v);
        } });
    bar.replaceChildren(h("p", { text: picked.length ? w("pickCount").replace("{n}", String(picked.length)).replace("{m}", String(MAX_PANES)) : w("pickHint") }), h("span", { class: "mode-actions" }, layouts, done, save, open));
}
function renderApps() {
    const grid = $("app-grid");
    grid.replaceChildren();
    for (const app of apps) {
        // A plain link: a click opens the app in this tab, Cmd or Ctrl and click (or the middle button) in a new one,
        // and the browser's own menu offers a new window, copying the address, and the rest. Choosing, it is the choice.
        const chosen = picked.indexOf(app.id);
        const href = mode === "edit" ? "#make=" + encodeURIComponent(app.id) : "#app=" + encodeURIComponent(app.id);
        const link = h("a", { class: "app-tile" + (chosen >= 0 ? " picked" : ""), href, title: app.version ? `${app.name} ${app.version}` : app.name,
            "aria-pressed": mode === "split" ? String(chosen >= 0) : null, role: mode === "split" ? "button" : null }, tileFor(app, publicMode), h("span", { class: "app-name", text: app.name || app.id }), mode === "split" && chosen >= 0 ? h("span", { class: "pick-mark", "aria-hidden": "true", text: String(chosen + 1) }) : null, mode === "edit" ? h("span", { class: "edit-mark" }, icon(icons.pencil), w("changeShort")) : null, app.locked ? h("span", { class: "visually-hidden", text: ", " + w("locked") }) : null, app.changed ? h("span", { class: "app-changed", text: w("changedOutside") }) : null, statusOf(app));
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
            if (v.kind !== "panes" || !v.panes.every((k) => byID.has(makeOf(k) || k)))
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
    // The last tile makes a new app, with the person's own agent: in Edit, or on a home with no app yet. Never on a public
    // home, which has no agent.
    if (canEdit() && (mode === "edit" || (mode === "none" && apps.length === 0))) {
        const make = h("button", { class: "app-tile make-tile", type: "button", onclick: openMake }, h("span", { class: "app-art make-art", "aria-hidden": "true" }, icon(icons.newChat)), h("span", { class: "app-name", text: w("make") }));
        grid.append(h("li", {}, make));
        // Beside it, adding an app from elsewhere: this computer's alone, as its settings are.
        const add = h("button", { class: "app-tile make-tile", type: "button", onclick: () => showAdd() }, h("span", { class: "app-art make-art", "aria-hidden": "true" }, icon(icons.download)), h("span", { class: "app-name", text: w("addTitle") }));
        grid.append(h("li", {}, add));
    }
    $("apps-empty").hidden = apps.length > 0;
    // Side by side takes two apps at least.
    $("to-split", HTMLButtonElement).disabled = apps.length < 2;
    if (publicMode)
        $("to-split").hidden = apps.length < 2;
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
        const installation = appOf(id)?.installation ?? "";
        m = makeMaker(id, {
            agent: canEdit(),
            app: () => appOf(id),
            nameOf: (other) => appOf(other)?.name || other,
            isStopped: () => stopped,
            appsChanged: loadApps,
            open: (hash) => go(viewOf(hash)),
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
        if (views)
            saved = listIn(views, "views");
        appsLoaded = true;
        updateAppsPending();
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
    onUnauthorised(() => {
        useToken("");
        showNoToken();
    });
    // A device at its home is given its token there, by its page alone.
    const current = await deviceSeat();
    if (current === undefined) {
        showNoToken();
        return;
    }
    seat = current;
    if (seat) {
        onUnauthorised(() => location.reload()); // forgotten, or no longer approved: its home says what to do
    }
    // A tab opened from another (Cmd or Ctrl and click) asks that one for the token.
    const tok = (await takeToken()) || (await askPeers());
    if (!tok && (await startPublic()))
        return;
    if (!tok) {
        showNoToken();
        return;
    }
    answerPeers();
    const preview = h("input", { type: "checkbox", id: "live-preview", autocomplete: "off" });
    preview.onchange = () => { livePreview = preview.checked; };
    $("app-grid").after(h("label", { class: "preview-option" }, preview, w("livePreview"), h("span", { class: "muted", text: w("previewWarning") })));
    if (seat) {
        for (const id of ["to-settings", "to-remote", "welcome"])
            $(id).hidden = true;
        $("to-chat").hidden = true;
        if (!seat.edit)
            $("to-edit").hidden = true;
    }
    else
        setupRemote();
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
    $("apps-how").replaceChildren(...withCode(w("appsHow"), "webapps-shell install <folder>"));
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
    stage = setupStage({ app: appOf, resized, home: () => go({ kind: "home" }), maker: makerFor });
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
    const pollActivity = setupActivity(() => !stopped && view.kind === "settings");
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
    const previous = shellName;
    void loadName().then(() => {
        const input = $("name-input", HTMLInputElement);
        if (view.kind === "settings" && input.value === previous)
            input.value = shellName;
    });
    void loadApps().then(() => pollStatus());
    void boxes?.poll();
    chat?.start();
}
/** Identify the home first. An unavailable home must never resume a previous profile's session. */
async function deviceSeat() {
    try {
        const res = await fetch("/shell/seat", { credentials: "same-origin", cache: "no-store", redirect: "error" });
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
        return { label: text(got.label), edit: got.edit === true };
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
const SYSTEMS = { macos: "macOS", windows: "Windows", linux: "Linux" };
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
        // Each system the home lists, this one's first: one without an installer yet is grayed, and says so when chosen.
        const systems = Object.keys(SYSTEMS).filter((k) => installers.some((i) => i.system === k));
        systems.sort((a, b) => Number(b === here) - Number(a === here));
        for (const sys of systems) {
            const name = SYSTEMS[sys] ?? sys;
            const of = installers.filter((i) => i.system === sys && typeof i.url === "string" && i.url !== "");
            const cls = "dock-item" + (sys === here ? " here" : "");
            if (of.length === 0) {
                const soon = w("soonFor").replace("{os}", name);
                const note = h("div", { class: "dock-menu dock-note", id: "dock-" + sys, popover: "" }, h("strong", { text: w("soon") }), h("p", { text: soon }));
                const button = h("button", { class: "dock-item soon", type: "button", title: soon, "aria-label": soon, popovertarget: "dock-" + sys }, icon(icons.info), h("span", { text: name }));
                aboveIt(button, note);
                dock.append(button, note);
                continue;
            }
            const label = [icon(icons.download), h("span", { text: name })];
            const title = w("getFor").replace("{os}", name);
            if (of.length === 1) {
                dock.append(h("a", { class: cls, href: of[0]?.url, download: "", title }, ...label));
                continue;
            }
            // Several, one for each kind of processor: a menu of them.
            const menu = h("div", { class: "dock-menu", id: "dock-" + sys, popover: "" }, of.map((i) => h("a", { href: i.url, download: "", text: i.arch === "arm64" ? w("archArm") : w("archX64") })));
            const button = h("button", { class: cls, type: "button", title, popovertarget: "dock-" + sys }, ...label);
            aboveIt(button, menu);
            dock.append(button, menu);
        }
        if (systems.length)
            dock.setAttribute("aria-label", w("getWebApps"));
    }
    dock.hidden = dock.childElementCount === 0;
}
/** A dock's menu or note opens over its button, as a dock's menus do. */
function aboveIt(button, menu) {
    menu.addEventListener("beforetoggle", (e) => {
        if (e.newState !== "open")
            return;
        const at = button.getBoundingClientRect();
        menu.style.left = `${at.left + at.width / 2}px`;
        menu.style.bottom = `${window.innerHeight - at.top + 10}px`;
    });
}
/** WebApps' license, at the foot of a public home: what it is, and that it comes as it is, without warranty. */
function renderLicense() {
    const pop = h("div", { class: "bar-pop license-pop", id: "license-pop", popover: "" }, h("h2", { text: w("licenseTitle") }), h("p", { text: w("licenseWhat") }), h("p", { text: w("licenseAsIs") }), h("p", { text: w("licenseParts") }), h("p", {}, h("a", { href: CODE + "/blob/main/LICENSE", target: "_blank", rel: "noopener noreferrer", text: w("licenseRead") })));
    const line = h("button", { class: "license-line", id: "license-line", type: "button", popovertarget: "license-pop" }, w("licenseLine"));
    pop.addEventListener("beforetoggle", (e) => {
        if (e.newState !== "open")
            return;
        const r = line.getBoundingClientRect(), width = Math.min(340, innerWidth - 24); // as .license-pop is
        pop.style.left = `${Math.max(12, Math.min(innerWidth - 12 - width, r.left + r.width / 2 - width / 2))}px`;
        pop.style.bottom = `${innerHeight - r.top + 8}px`;
    });
    $("home").append(line, pop);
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
    sheet.replaceChildren(h("h2", { class: "sheet-head", id: "add-title", text: title }), h("p", { class: "sheet-lead", text: lead }), ...body, h("button", { class: "button primary sheet-done", type: "button", text: w("done"), onclick: () => sheet.close() }));
    sheet.onclick = (e) => {
        if (e.target === sheet)
            sheet.close();
    };
    sheet.showModal();
    sheet.scrollTop = 0;
}
/** Static instructions only. The public home never contacts a local server or asks for a credential. */
function openMCP() {
    const more = (label, ...body) => h("details", {}, h("summary", { text: label }), ...body);
    const settings = (...labels) => h("p", {}, h("strong", { text: [w("settings"), w("remoteTitle"), ...labels].join(" → ") }));
    openSheet(w("mcpSetup"), w("mcpIntro"), h("div", { class: "mcp-guide" }, h("ol", { class: "sheet-steps" }, h("li", {}, h("span", {}, ...withCode(w("mcpLocal"), "http://127.0.0.1:8099/mcp"))), h("li", {}, h("span", {}, ...withCode(w("mcpSecret"), "mcp-tokens"))), h("li", {}, h("span", {}, ...marked(w("mcpCheck"))))), more(w("mcpFiles"), h("code", { text: "macOS  ~/Library/Application Support/webapps-shell/" }), h("code", { text: "Windows  %LOCALAPPDATA%\\webapps-shell\\" }), h("code", { text: "Linux  ~/.config/webapps-shell/" }), h("p", { text: w("mcpRevoke") })), more(w("mcpChat"), settings(w("aiTitle"), w("aiConnect")), h("p", { text: w("mcpChatHow") })), more(w("mcpDevice"), settings(w("remoteAdd")), h("p", { text: w("mcpDeviceHow") }), h("p", { text: w("mcpPreview") }))));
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
    const button = h("button", { class: "pill bar-sign", id: "to-fullscreen", type: "button" });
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
    const button = h("button", { class: "pill bar-sign", id: "to-" + id, type: "button", title: label, "aria-label": label, popovertarget: id + "-pop" }, icon(glyph));
    pop.addEventListener("beforetoggle", (e) => {
        if (e.newState !== "open")
            return;
        const r = button.getBoundingClientRect();
        pop.style.top = `${r.bottom + 8}px`;
        pop.style.right = `${Math.max(12, innerWidth - r.right)}px`;
    });
    document.body.append(pop);
    return button;
}
/** A phone stays a phone in landscape. A narrow pane on a tablet can still be a display. */
function displayTools() {
    const size = window.screen;
    const short = Math.min(size.width, size.height) || Math.min(innerWidth, innerHeight);
    return !standalone && !/iPhone|iPod|Android.*Mobile/.test(navigator.userAgent) &&
        !(navigator.maxTouchPoints > 0 && short <= 600);
}
/** A public home's top line: no name and no words, only a few small signs on the right for what it does beyond
 *  opening an app, each shown as it is chosen. Its name stays a heading for screen readers. A phone that steers the
 *  screen says so on the left. */
function renderTopLine() {
    $("home-title").classList.add("visually-hidden");
    if (steering()) {
        $("home-title").after(h("p", { class: "bar-tagline", id: "bar-tagline" }, h("span", { class: "steer-dot", "aria-hidden": "true" }), w("steerReaching")));
    }
    const split = $("to-split");
    split.classList.add("bar-sign");
    split.title = w("sideBySide");
    split.setAttribute("aria-label", w("sideBySide"));
    $("to-split-label").textContent = w("sideBySide");
    split.prepend(icon(icons.split));
    split.addEventListener("click", () => setMode(mode === "split" ? "none" : "split"));
    if (steering())
        return;
    const nav = $("home-nav");
    if (displayTools()) {
        nav.append(barSign("steer", icons.qr, w("steer"), h("figure", { class: "steer-qr", hidden: true }, h("img", { id: "steer-qr", alt: "", width: 228, height: 228 })), h("h2", { text: w("steer") }), h("p", { text: w("steerHow") }), h("p", { class: "steer-state", id: "steer-state", role: "status" }), h("button", { class: "button", id: "steer-stop", type: "button", hidden: true, text: w("steerStop") })));
        nav.append(barSign("assistant", icons.assistant, w("chat"), h("h2", { text: w("chat") }), h("p", { text: w("chatHow") })));
        nav.append(h("a", { class: "pill bar-sign", id: "to-code", href: CODE, target: "_blank", rel: "noopener noreferrer", title: w("code"), "aria-label": w("code") }, icon(icons.github)));
    }
    nav.append(h("button", { class: "pill bar-sign", id: "to-mcp", type: "button", title: w("mcpSetup"), text: "MCP",
        "aria-label": w("mcpSetup"), "aria-haspopup": "dialog", onclick: openMCP }));
    const fullscreen = fullscreenButton();
    if (fullscreen)
        nav.append(fullscreen);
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
    if (displayTools())
        viewListeners.push(screen(appOf, () => view.kind === "panes" ? view.panes : [], id => go(id ? { kind: "panes", layout: "cols", panes: [id], sizes: [100] } : { kind: "home" })));
    window.addEventListener("hashchange", route);
    route();
    return true;
}
void start();
