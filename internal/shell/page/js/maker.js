// An app's maker, a pane of the stage like any app: the app as it is now fills it, and on its right a panel
// holds the conversation with the person's own agent, which works in the app's own folder, what a version
// changed in the app's files, and the app's versions, each to go back to. Every turn that changed the app is
// a version (the shell's revisions); the app reloads as one ends. WebApps shapes nothing of the app: what it
// is and looks like is the person's and their agent's.
import { sourceEditor } from "./source.js";
import { w } from "./words.js";
import { api, errorMessage, isRecord, listIn, profileKey, text } from "./api.js";
import { h, icon, timeEl, refreshTimes, fullTime, reloadFrame } from "./dom.js";
import { icons } from "./icons.js";
import { Conversation, conversationDom, emptyConversation } from "./chat.js";
import { closePaneButton, creatorMark, starterPreview } from "./creator.js";
const WIDTHS = [
    { key: "desktop", word: "widthFull", px: 0 },
    { key: "tablet", word: "widthTablet", px: 820 },
    { key: "phone", word: "widthPhone", px: 390 },
];
const TABS = [
    { key: "chat", word: "conversation" },
    { key: "files", word: "projectFiles" },
    { key: "changes", word: "tabChanges" },
    { key: "history", word: "tabHistory" },
];
/** A version's line as the person reads it: the shell's own (revisions.go) in the page's words, theirs as written. */
function said(message) {
    const m = /^(Made|Installed|A copy of|Back to:|From the folder:) (.+)$/s.exec(message);
    if (message === "As it was")
        return w("vAsWas");
    if (message === "Before going back")
        return w("vBeforeBack");
    if (!m)
        return message;
    const rest = m[2] ?? "";
    if (m[1] === "Made")
        return w("vMade", rest);
    if (m[1] === "Installed")
        return w("vInstalled", rest);
    if (m[1] === "A copy of")
        return w("aCopy", rest);
    if (m[1] === "From the folder:")
        return w("vFromFolder", fullTime(rest));
    return w("vBack", said(rest));
}
function counts(added, removed) {
    const label = w("linesAddedRemoved").replace("{added}", String(added)).replace("{removed}", String(removed));
    return h("span", { class: "counts", title: label }, h("span", { class: "visually-hidden", text: label }), h("span", { class: "plus", "aria-hidden": "true", text: "+" + added }), h("span", { class: "minus", "aria-hidden": "true", text: "−" + removed }));
}
const STATUS_WORD = { added: "fileAdded", removed: "fileRemoved", changed: "fileChanged" };
function fileEl(f) {
    const summary = h("summary", { class: "file-sum" }, h("span", { class: "file-status status-" + f.status, text: w(STATUS_WORD[f.status]) }), h("span", { class: "file-path", text: f.path }), f.from ? h("span", { class: "muted small", text: w("fileFrom", f.from) }) : null, counts(f.added, f.removed));
    const body = f.binary ? h("p", { class: "muted small file-note", text: w("fileBinary") }) : diffEl(f.patch || "");
    return h("details", { class: "file", open: f.added + f.removed <= 400 }, summary, body);
}
/** A unified diff, its lines marked as added, removed or kept; each keeps its + or − too. */
function diffEl(patch) {
    const lines = patch.replace(/\n$/, "").split("\n");
    const start = lines.findIndex((l) => l.startsWith("@@"));
    const pre = h("pre", { class: "diff" });
    for (const line of start < 0 ? [] : lines.slice(start)) {
        let cls = "ctx";
        if (line.startsWith("@@"))
            cls = "hunk";
        else if (line.startsWith("+"))
            cls = "add";
        else if (line.startsWith("-"))
            cls = "del";
        pre.append(h("span", { class: "diff-line " + cls, text: line + "\n" }));
    }
    return pre;
}
let makers = 0;
export function makerKey(id, installation = "") {
    return profileKey("make-" + id + (installation ? ":" + installation : ""));
}
export function makeMaker(id, o) {
    const n = ++makers;
    const uid = (part) => `maker-${n}-${part}`;
    const app = () => o.app() ?? { id, name: id, url: "about:blank" };
    const installation = app().installation ?? "";
    const locked = () => Boolean(app().locked);
    let historyRequest = 0;
    let changesRequest = 0;
    let tab = !o.agent ? "history" : o.ask() ? "chat" : "files";
    let selected = ""; // the version whose changes show; "" the newest
    let versions = [];
    // ------------------------------------------------------------ the app ---
    const frame = h("iframe", { class: "maker-frame" });
    const frameBox = h("div", { class: "maker-frame-box" }, frame);
    const reload = () => reloadFrame(frame, app().url);
    const syncPreview = () => {
        if (frame.hidden === !!app().starter)
            return;
        frame.hidden = !!app().starter;
        if (frame.hidden)
            frameBox.append(starterPreview(app().name, undefined, o.ask()));
        else {
            frameBox.querySelector(".preview-empty")?.remove();
            reload();
        }
    };
    const widths = h("div", { class: "segmented", role: "radiogroup", "aria-label": w("previewWidth") });
    for (const wd of WIDTHS) {
        const rid = uid("w-" + wd.key);
        widths.append(h("input", {
            type: "radio",
            name: uid("width"),
            id: rid,
            checked: wd.px === 0,
            onchange: () => {
                frameBox.style.setProperty("--frame-w", wd.px ? wd.px + "px" : "100%");
                frameBox.classList.toggle("framed", wd.px > 0);
            },
        }), h("label", { for: rid, title: w(wd.word) }, icon(icons[wd.key]), h("span", { class: "visually-hidden", text: w(wd.word) })));
    }
    const side = h("aside", { class: "maker-side", id: uid("side"), "aria-label": w("panel") });
    const panelButton = h("button", { class: "icon-button maker-toggle", type: "button",
        "aria-controls": side.id, "aria-expanded": "true", title: w("panel") }, h("span", { class: "wide-toggle" }, icon(icons.panel), h("span", { class: "visually-hidden", text: w("panel") })), h("span", { class: "narrow-toggle" }, icon(icons.preview), w("preview")));
    panelButton.addEventListener("click", () => {
        const open = side.hidden;
        side.hidden = !open;
        panelButton.setAttribute("aria-expanded", String(open));
        panelButton.querySelector(".narrow-toggle")?.replaceChildren(icon(open ? icons.preview : icons.panel), w(open ? "preview" : o.agent ? "creator" : "tabHistory"));
        if (open && tab === "chat")
            conversation?.shown();
    });
    const bar = h("div", { class: "maker-bar", role: "group", "aria-label": w("previewOf", app().name) }, closePaneButton(o.close), o.agent && h("button", { class: "maker-projects", type: "button", title: w("openCreator"), "aria-label": w("openCreator"),
        onclick: o.projects }, creatorMark(), h("span", { text: w("creator") })), h("span", { class: "maker-bar-gap" }), widths, h("button", { class: "icon-button", type: "button", title: w("reload"), "aria-label": w("reload"), onclick: () => frame.hidden ? void o.appsChanged() : reload() }, icon(icons.reload)), h("span", { class: "maker-bar-gap" }), panelButton);
    const view = h("div", { class: "maker-view" }, bar, frameBox);
    // ---------------------------------------------------------- the panel ---
    const title = h("h2", { class: "maker-title", id: uid("title") });
    const sub = h("p", { class: "maker-sub muted small" });
    const lockButton = h("button", { class: "button", type: "button" });
    const copyButton = h("button", { class: "button", type: "button" });
    const storage = o.storage;
    const storageButton = storage
        ? h("button", { class: "button", type: "button", onclick: storage, "aria-label": w("storage") }, icon(icons.storage))
        : null;
    const headError = h("p", { class: "error-line", role: "alert", hidden: true });
    const share = o.share;
    const shareButton = share
        ? h("button", { class: "button", type: "button", title: w("shareOf", app().name), "aria-label": w("share"), onclick: () => {
                void share().catch((err) => {
                    headError.textContent = errorMessage(err);
                    headError.hidden = false;
                });
            } }, icon(icons.share))
        : null;
    const head = h("header", { class: "maker-head" }, h("div", { class: "maker-names" }, title, sub), h("div", { class: "maker-actions" }, lockButton, copyButton, storageButton, shareButton), headError);
    const tabButtons = new Map();
    const panels = new Map();
    const tablist = h("div", { class: "maker-tabs", role: "tablist", "aria-labelledby": title.id });
    const tabs = TABS.filter((t) => o.agent || (t.key !== "chat" && t.key !== "files"));
    for (const t of tabs) {
        const b = h("button", { class: "maker-tab", type: "button", role: "tab", id: uid("tab-" + t.key), "aria-controls": uid("panel-" + t.key), text: w(t.word) });
        b.addEventListener("click", () => showTab(t.key));
        b.addEventListener("keydown", (e) => {
            const here = tabs.filter((x) => !tabButtons.get(x.key)?.hidden);
            const i = here.findIndex((x) => x.key === t.key);
            let to = -1;
            if (e.key === "ArrowRight")
                to = (i + 1) % here.length;
            else if (e.key === "ArrowLeft")
                to = (i - 1 + here.length) % here.length;
            else if (e.key === "Home")
                to = 0;
            else if (e.key === "End")
                to = here.length - 1;
            const next = here[to];
            if (!next)
                return;
            e.preventDefault();
            showTab(next.key);
            tabButtons.get(next.key)?.focus();
        });
        tabButtons.set(t.key, b);
        tablist.append(b);
        panels.set(t.key, h("div", { class: "maker-panel panel-" + t.key, role: "tabpanel", id: uid("panel-" + t.key), "aria-labelledby": b.id, tabindex: t.key === "chat" ? null : "0" }));
    }
    function showTab(t) {
        tab = t;
        for (const [key, b] of tabButtons) {
            b.setAttribute("aria-selected", String(key === t));
            b.tabIndex = key === t ? 0 : -1;
        }
        for (const [key, p] of panels)
            p.hidden = key !== t;
        if (t === "chat" && !side.hidden)
            conversation?.shown();
        if (t === "files")
            files?.();
        if (t === "history")
            void loadVersions();
        if (t === "changes")
            void loadChanges();
    }
    const blocked = () => app().maker ? w("makerLockedNote", app().name) : locked() ? w("lockedNote", app().name) : "";
    const files = o.agent ? sourceEditor(panels.get("files"), id, installation, blocked, async () => {
        selected = "";
        await o.appsChanged();
        syncPreview();
        if (!frame.hidden)
            reload();
    }) : null;
    // The conversation: the person's agent, working in the app's own folder.
    let conversation = null;
    if (o.agent) {
        const conv = conversationDom(uid("conv"));
        conversation = new Conversation(conv.els, {
            key: makerKey(id, installation),
            body: { make: id, installation },
            isStopped: o.isStopped,
            blocked,
            empty: () => emptyConversation(w("makeEmpty", app().name), w("makeEmptyMore")),
            onDone: (end) => {
                // Whatever the turn did, the app as it is now.
                if (!frame.hidden)
                    reload();
                if (!end.revision)
                    return;
                conversation?.add("note", w("keptVersion"));
                selected = "";
                void o.appsChanged();
                if (tab === "history")
                    void loadVersions();
                if (tab === "changes")
                    void loadChanges();
            },
        });
        panels.get("chat")?.append(conv.root);
    }
    // ----------------------------------------------------------- versions ---
    async function loadVersions(onError = panels.get("history")) {
        const request = ++historyRequest;
        try {
            const got = await api(`/shell/apps/${encodeURIComponent(id)}/revisions`, { installation });
            if (request !== historyRequest)
                return false;
            versions = listIn(got, "revisions");
            const history = panels.get("history");
            if (history)
                renderVersions(history);
            return true;
        }
        catch (err) {
            if (request === historyRequest)
                onError?.replaceChildren(h("p", { class: "error-line", role: "alert", text: w("historyError") + errorMessage(err) }));
            return false;
        }
    }
    function renderVersions(panel) {
        panel.replaceChildren();
        if (!versions.length) {
            panel.append(h("p", { class: "empty small", text: w("historyNone") }));
            return;
        }
        const list = h("ol", { class: "versions" });
        versions.forEach((v, i) => {
            const goBack = h("button", { class: "button", type: "button", text: w("goBack"), disabled: i === 0 || locked() });
            goBack.addEventListener("click", () => void back(v, goBack));
            list.append(h("li", { class: "version" + (i === 0 ? " current" : "") }, h("div", { class: "version-text" }, h("strong", { text: said(v.message) }), i === 0 ? h("span", { class: "tag", text: w("now") }) : null), h("div", { class: "version-meta muted small" }, timeEl(v.at), counts(v.added, v.removed)), h("div", { class: "version-actions" }, h("button", {
                class: "button",
                type: "button",
                text: w("seeChanges"),
                onclick: () => {
                    selected = v.hash;
                    showTab("changes");
                    tabButtons.get("changes")?.focus();
                },
            }), goBack)));
        });
        panel.append(list);
    }
    async function back(v, button) {
        button.disabled = true;
        try {
            await api(`/shell/apps/${encodeURIComponent(id)}/restore`, { method: "POST", installation, body: { hash: v.hash } });
            selected = "";
            reload();
            await loadVersions();
            void o.appsChanged();
        }
        catch (err) {
            button.disabled = false;
            panels.get("history")?.prepend(h("p", { class: "error-line", role: "alert", text: w("goBackError") + errorMessage(err) }));
        }
    }
    // ------------------------------------------------------------ changes ---
    async function loadChanges() {
        const panel = panels.get("changes");
        if (!panel)
            return;
        const request = ++changesRequest;
        if ((!selected || !versions.length) && !(await loadVersions(panel)))
            return;
        if (request !== changesRequest)
            return;
        const v = versions.find((x) => x.hash === selected) ?? versions[0];
        if (!v) {
            panel.replaceChildren(h("p", { class: "empty small", text: w("changesNone") }));
            return;
        }
        try {
            const files = listIn(await api(`/shell/apps/${encodeURIComponent(id)}/revisions/${v.hash}`, { installation }), "files");
            if (request !== changesRequest)
                return;
            panel.replaceChildren(h("div", { class: "changes-head" }, h("h3", { text: w("changesIn", said(v.message)) }), h("div", { class: "muted small" }, timeEl(v.at), counts(v.added, v.removed))), files.length ? h("div", { class: "files" }, files.map(fileEl)) : h("p", { class: "empty small", text: w("changesNone") }));
        }
        catch (err) {
            if (request !== changesRequest)
                return;
            panel.replaceChildren(h("p", { class: "error-line", role: "alert", text: w("historyError") + errorMessage(err) }));
        }
    }
    // -------------------------------------------------------- lock, copy ---
    function renderHead() {
        const a = app();
        title.textContent = w("making", a.name);
        sub.textContent = a.copyOf ? w("aCopy", o.nameOf(a.copyOf)) : "";
        sub.hidden = !a.copyOf;
        const lockLabel = w(a.maker ? "makerLocked" : a.locked ? "locked" : "lock");
        lockButton.replaceChildren(icon(icons.lock));
        lockButton.setAttribute("aria-label", lockLabel);
        lockButton.setAttribute("aria-pressed", String(Boolean(a.locked)));
        lockButton.disabled = Boolean(a.maker);
        lockButton.title = a.maker ? w("makerLockedNote", a.name) : lockLabel;
        copyButton.replaceChildren(icon(icons.copy));
        copyButton.setAttribute("aria-label", w("makeCopy"));
        copyButton.title = w("makeCopyOf", a.name);
        copyButton.disabled = Boolean(a.locked);
        if (storageButton)
            storageButton.title = w("storageOf", a.name);
        frame.title = w("previewOf", a.name);
        bar.setAttribute("aria-label", w("previewOf", a.name));
    }
    function failed(prefix, err) {
        headError.textContent = prefix + errorMessage(err);
        headError.hidden = false;
    }
    lockButton.addEventListener("click", () => {
        headError.hidden = true;
        lockButton.disabled = true;
        api(`/shell/apps/${encodeURIComponent(id)}/lock`, { method: "PUT", installation, body: { locked: !locked() } })
            .then(() => o.appsChanged())
            .catch((err) => failed(w("lockError"), err))
            .finally(() => {
            lockButton.disabled = Boolean(app().maker);
        });
    });
    copyButton.addEventListener("click", () => {
        headError.hidden = true;
        copyButton.disabled = true;
        api(`/shell/apps/${encodeURIComponent(id)}/copy`, { method: "POST", installation, body: { name: w("copyName", app().name) } })
            .then(async (got) => {
            await o.appsChanged();
            const newId = isRecord(got) ? text(got.id) : "";
            if (newId)
                o.openCopy(newId);
        })
            .catch((err) => failed(w("copyError"), err))
            .finally(() => {
            copyButton.disabled = locked();
        });
    });
    // An agent may be turned on or off in the settings while this is kept.
    let started = false;
    function syncAgent() {
        const on = o.agent && o.ask();
        const chat = tabButtons.get("chat");
        if (chat && chat.hidden === on) {
            chat.hidden = !on;
            frameBox.querySelector(".preview-empty")?.replaceWith(starterPreview(app().name, undefined, on));
        }
        if (!on && tab === "chat")
            showTab("files");
        if (!on || started)
            return;
        started = true;
        conversation?.start();
    }
    side.append(head, tablist, ...panels.values());
    const el = h("section", { class: "maker", "aria-labelledby": title.id }, view, side);
    renderHead();
    showTab(tab);
    syncPreview();
    if (!frame.hidden)
        reload();
    syncAgent();
    let shownLocked = locked();
    return {
        el,
        dispose() {
            conversation?.dispose();
            el.remove();
        },
        shown() {
            renderHead();
            syncPreview();
            syncAgent();
            if (started && o.ask())
                conversation?.shown();
            if (shownLocked !== locked()) {
                shownLocked = locked();
                conversation?.refresh();
                if (tab === "files")
                    files?.();
                if (tab === "history")
                    renderVersions(panels.get("history") ?? h("div"));
            }
            refreshTimes(side);
        },
        changed() {
            selected = "";
            reload();
            if (tab === "changes")
                void loadChanges();
            else if (tab === "files")
                files?.();
            else
                void loadVersions();
        },
    };
}
