// The owner's right-hand panel. Its overview contains routing metadata. Each attached
// app has its own conversation, a closed list of operations and a separate message port.
import { api, isRecord, listIn, profileKey, stream, text } from "./api.js";
import { connect, definitions, ready, reviewable, validInput } from "./actions.js";
import { Conversation, conversationDom, emptyConversation } from "./chat.js";
import { byId as $, h, icon, refreshTimes, timeEl } from "./dom.js";
import { icons } from "./icons.js";
import { w } from "./words.js";
function appName(app) {
    const name = app.name.replace(/[\p{Cc}\p{Bidi_Control}\u200b\u2028\u2029]/gu, "").trim();
    return name && name !== app.id ? name + " · " + app.id : app.id;
}
/** Capture the values at display time. No later change to a proposal can add or replace a field. */
export function actionFields(action, proposal) {
    if (proposal) {
        const values = Object.fromEntries(action.fields.map((key) => [key, proposal[key]]));
        const el = h("dl", {}, action.fields.map((key) => [
            h("dt", { text: key.replaceAll("_", " ") }), h("dd", {}, h("pre", { text: values[key] })),
        ]));
        return { el, read: () => values };
    }
    const inputs = action.fields.map(() => h("textarea", { rows: 2, maxlength: 16384 }));
    const el = h("div", {}, inputs.map((input, i) => h("label", {}, action.fields[i].replaceAll("_", " "), input)));
    return { el, read: () => Object.fromEntries(inputs.map((field, i) => [action.fields[i], field.value])) };
}
/** ask says whether an agent is on. With none, the panel shows only what waits for the person and what works. */
export function setupWork(appFor, stopped, ask, open, close) {
    const drawer = $("chat-drawer", HTMLDialogElement);
    const home = $("pane-chat");
    const stage = $("stage");
    const targets = new Map();
    const activity = h("button", { type: "button", class: "work-activity", "aria-controls": "work-feed" });
    const actions = h("button", { type: "button", text: w("actions"), hidden: true, "aria-controls": "work-form" });
    const feed = h("div", { id: "work-feed", hidden: true });
    const runs = h("div", { class: "work-runs" });
    const review = h("form", { id: "work-form", hidden: true, tabindex: -1, "aria-label": w("actions") });
    const title = $("chat-title");
    const toolbar = h("div", { class: "work-bar" }, title, actions, activity, $("chat-close"));
    drawer.prepend(toolbar, review, feed);
    feed.append($("held"), h("h3", { text: w("processing") }), runs);
    const quick = h("button", { id: "open-work", type: "button", "aria-expanded": "false",
        "aria-haspopup": "dialog", "aria-controls": drawer.id }, icon(icons.assistant));
    const dismiss = h("button", { class: "button", type: "submit", text: w("cancel") });
    const picker = h("dialog", { id: "work-picker", class: "make-dialog", "aria-labelledby": "work-pick-title" }, h("form", { method: "dialog" }, h("h2", { id: "work-pick-title", text: w("pickWorkApp") }), dismiss));
    const pick = h("button", { id: "pick-work", type: "button", hidden: true, "aria-haspopup": "dialog",
        "aria-controls": picker.id }, icon(icons.assistant), w("chat"));
    stage.append(pick, picker);
    let launcher;
    let selected;
    let serial = 0;
    let cancel;
    let requests = 0;
    let running = 0;
    const rows = new Map();
    let polling;
    function current(t) {
        const app = appFor(t.app.id);
        return !stopped() && targets.get(t.app.id) === t && stage.contains(t.frame) && t.frame.isConnected &&
            t.frame.matches("iframe.app-frame") && !t.frame.closest("[hidden]") &&
            t.frame.dataset.app === t.app.id && t.frame.src === t.src &&
            !!app && t.app.url === app.url && t.app.installation === app.installation && t.app.build === app.build;
    }
    function badge() {
        activity.textContent = w("activity") + (requests + running ? " " + (requests + running) : "");
        activity.classList.toggle("waiting", requests > 0);
        quick.classList.toggle("waiting", requests > 0);
        quick.title = w("chat") + (launcher ? " · " + appName(launcher.app) : "");
        quick.setAttribute("aria-label", quick.title + (requests ? ", " + w("waiting", String(requests)) : ""));
    }
    // Only a single pane is implicit. In a split the browser identifies the
    // focused cross-origin frame, even when its document has the actual focus.
    const slots = () => stage.querySelectorAll(":scope > .slot:not([hidden])");
    function focused(panes = slots()) {
        if (!ask())
            return;
        const frame = panes.length === 1 ? panes[0]?.querySelector("iframe.app-frame")
            : document.activeElement === quick ? launcher?.frame : document.activeElement;
        if (!(frame instanceof HTMLIFrameElement))
            return;
        const t = targets.get(frame.dataset.app ?? "");
        return t?.frame === frame && t.actions.length && current(t) ? t : undefined;
    }
    function syncLauncher() {
        if (drawer.open)
            return;
        const panes = slots();
        const t = focused(panes);
        // A split never implies a destination, even with just one registration.
        pick.hidden = !ask() || !!t || panes.length < 2 || !Array.from(targets.values()).some(target => target.actions.length && current(target));
        if (pick.hidden && picker.open)
            picker.close();
        if (t === launcher)
            return;
        launcher = t;
        if (t)
            t.frame.after(quick);
        else
            quick.remove();
        badge();
    }
    // A child can signal focus while its parent's frame is already queued.
    // Let that paint finish before reading activeElement again.
    let focusPending = false;
    function frameFocus() {
        if (focusPending)
            return;
        syncLauncher();
        focusPending = true;
        requestAnimationFrame(() => {
            focusPending = false;
            requestAnimationFrame(syncLauncher);
        });
    }
    stage.addEventListener("focusin", syncLauncher);
    window.addEventListener("blur", frameFocus);
    function closeForm() {
        cancel?.();
        cancel = undefined;
        review.onsubmit = null;
        review.hidden = true;
        review.replaceChildren();
        actions.setAttribute("aria-expanded", "false");
    }
    // Both a hand-filled form and a proposed operation take this route. The person sees
    // all fields before the first byte reaches the frame. Never forward a name from a reply.
    async function invoke(t, action, args, signal) {
        if (!current(t) || !validInput(action, args) || !reviewable(args) || t.pending.size)
            throw new Error(w("actionUnavailable"));
        // Another window can replace or republish the installation while a form is open.
        // The last UI poll alone cannot establish that this is still the reviewed code.
        const app = listIn(await api("/shell/apps", signal ? { signal } : {}), "apps").find((a) => a.id === t.app.id);
        if (signal?.aborted || !current(t) || !app || app.installation !== t.app.installation || app.build !== t.app.build ||
            app.url !== t.app.url || t.pending.size)
            throw new Error(w("actionUnavailable"));
        const id = ++serial;
        return new Promise((resolve, reject) => {
            const timeout = setTimeout(() => t.pending.get(id)?.(), 30000);
            t.pending.set(id, (value) => {
                clearTimeout(timeout);
                t.pending.delete(id);
                if (!current(t) || !value)
                    reject(new Error(w("checkResult")));
                else
                    resolve(value);
            });
            try {
                t.channel.postMessage({ id, name: action.name, args });
            }
            catch {
                t.pending.get(id)?.();
            }
        });
    }
    function form(t, proposal) {
        if (proposal?.signal.aborted || !current(t) || selected !== t || !drawer.open || !feed.hidden || !review.hidden)
            return Promise.reject(new Error(w("actionUnavailable")));
        return new Promise((resolve, reject) => {
            const picker = h("select", { "aria-label": w("actions") }, t.actions.map((a) => h("option", { value: a.name, text: a.name.replaceAll("_", " ") })));
            if (proposal) {
                picker.value = proposal.action.name;
                picker.disabled = true;
            }
            const fields = h("div", {});
            const submit = h("button", { type: "submit", class: "button primary", text: w(proposal ? "allow" : "runAction") });
            const dismiss = h("button", { class: "button", type: "button", text: w("cancel"), onclick: () => { closeForm(); actions.focus(); } });
            const result = h("pre", { role: "status", hidden: true, tabindex: 0 });
            const controls = h("div", { class: "dialog-actions" }, dismiss, submit);
            const render = () => {
                const op = proposal?.action ?? t.actions.find((a) => a.name === picker.value);
                const inputs = actionFields(op, proposal?.args);
                fields.replaceChildren(h("p", { dir: "auto", text: op.description }), inputs.el);
                result.hidden = true;
                review.onsubmit = async (e) => {
                    e.preventDefault();
                    if (proposal?.signal.aborted || submit.disabled || selected !== t || !current(t) || !drawer.open || review.hidden)
                        return;
                    const args = inputs.read();
                    submit.disabled = picker.disabled = true;
                    // After approval the action may already have run. Closing the drawer
                    // must not change its answer to "declined" or close a newer form.
                    if (proposal)
                        cancel = undefined;
                    try {
                        const value = await invoke(t, op, args, proposal?.signal);
                        if (proposal) {
                            resolve(value);
                            if (controls.isConnected) {
                                closeForm();
                                t.root?.querySelector("textarea")?.focus();
                            }
                        }
                        else if (controls.isConnected) {
                            result.textContent = JSON.stringify(JSON.parse(value), null, 2).replace(/\p{Bidi_Control}/gu, "");
                            result.hidden = false;
                        }
                    }
                    catch {
                        if (proposal)
                            reject(new Error(w("checkResult")));
                        if (!controls.isConnected)
                            return;
                        result.textContent = w("checkResult");
                        result.hidden = false;
                    }
                    finally {
                        if (!proposal && controls.isConnected) {
                            submit.disabled = picker.disabled = false;
                            picker.focus();
                        }
                    }
                };
                submit.disabled = false;
            };
            if (!proposal)
                picker.onchange = render;
            if (proposal) {
                cancel = () => reject(new Error(w("actionDeclined")));
                proposal.signal.addEventListener("abort", () => {
                    if (controls.isConnected)
                        closeForm();
                }, { once: true });
            }
            else
                resolve("");
            render();
            review.replaceChildren(h("strong", { text: appName(t.app) }), picker, fields, controls, result);
            review.hidden = false;
            actions.setAttribute("aria-expanded", "true");
            (proposal ? review : picker).focus();
            review.scrollTop = 0;
        });
    }
    function attach(t) {
        const functions = t.actions.map((action) => ({
            name: action.name, description: action.description,
            input: { type: "object", additionalProperties: false, required: action.fields,
                properties: Object.fromEntries(action.fields.map((k) => [k, { type: "string", maxLength: 16384 }])) },
            run: (args, signal) => signal && validInput(action, args) && reviewable(args) ? form(t, { action, args, signal }) : Promise.reject(new Error(w("actionUnavailable"))),
        }));
        const { id, installation = "", build = "" } = t.app;
        const key = profileKey("work-" + id + ":" + installation + ":" + build);
        const { root, els } = conversationDom(key);
        t.root = root;
        drawer.append(root);
        t.chat = new Conversation(els, {
            key, body: { app: id, folder: "work-chat", installation }, functions, isStopped: () => !current(t),
            onDone: () => { if (selected === t && cancel)
                closeForm(); },
            empty: () => {
                const intro = emptyConversation(t.app.name, w("appActionsHint"));
                intro.append(h("button", { type: "button", class: "button", text: w("actions"), onclick: () => {
                        if (review.hidden)
                            actions.click();
                        else
                            review.querySelector("select")?.focus();
                    } }));
                return intro;
            },
        });
        t.chat.start();
    }
    function select(t, showFeed = false) {
        if (t && (!current(t) || !t.actions.length))
            return close();
        showFeed ||= !ask();
        closeForm();
        if (!showFeed)
            stopRows();
        if (selected?.root)
            selected.root.hidden = true;
        selected = t;
        title.textContent = t ? appName(t.app) : w(ask() ? "chat" : "activity");
        activity.hidden = !ask();
        home.hidden = !!t || showFeed;
        feed.hidden = !showFeed;
        actions.hidden = !t || showFeed;
        activity.setAttribute("aria-pressed", String(showFeed));
        if (t && !showFeed) {
            if (!t.chat)
                attach(t);
            if (t.root)
                t.root.hidden = false;
            t.chat?.shown();
        }
        if (showFeed)
            void refresh();
    }
    function release(t) {
        if (targets.get(t.app.id) !== t)
            return;
        targets.delete(t.app.id);
        if (picker.open && t.choice === document.activeElement)
            dismiss.focus();
        t.choice?.remove();
        if (t === selected)
            close();
        t.channel.close();
        t.chat?.dispose();
        t.root?.remove();
        for (const reply of t.pending.values())
            reply();
        syncLauncher();
    }
    function bind(frame, app, origin) {
        const old = targets.get(app.id);
        if (old)
            release(old);
        const { port1, port2 } = new MessageChannel();
        const t = { frame, src: frame.src, app: { ...app }, channel: port1, actions: [], pending: new Map() };
        targets.set(app.id, t);
        port1.onmessage = ({ data }) => {
            if (!current(t) || !isRecord(data))
                return release(t);
            if (data.closed === true)
                return release(t);
            if (!t.actions.length) {
                if (Object.keys(data).length !== 1)
                    return release(t);
                try {
                    t.actions = definitions(data.actions);
                }
                catch {
                    return release(t);
                }
                t.choice = h("button", { class: "button", type: "button", dir: "auto", text: appName(t.app),
                    dataset: { app: t.app.id }, onclick: () => {
                        if (!picker.open || drawer.open || !current(t))
                            return;
                        picker.close();
                        select(t);
                        open();
                    } });
                dismiss.before(t.choice);
                syncLauncher();
            }
            else if (data.focusChanged === true) {
                frameFocus();
            }
            else if (typeof data.id === "number" && t.pending.has(data.id)) {
                const value = text(data.value);
                let ok = Object.keys(data).length === 2 && !!value && value.length <= 65536;
                if (ok) {
                    try {
                        ok = reviewable(JSON.parse(value));
                    }
                    catch {
                        ok = false;
                    }
                }
                t.pending.get(data.id)?.(ok ? value : undefined);
            }
        };
        port1.onmessageerror = () => release(t);
        frame.contentWindow?.postMessage(connect, origin, [port2]);
    }
    window.addEventListener("message", (event) => {
        if (event.data !== ready || !event.source || stopped())
            return;
        for (const frame of stage.querySelectorAll("iframe.app-frame")) {
            if (frame.contentWindow !== event.source || frame.closest("[hidden]"))
                continue;
            const app = appFor(frame.dataset.app ?? "");
            if (!app || app.id !== frame.dataset.app || event.origin === location.origin || event.origin === "null" ||
                new URL(frame.src, location.href).origin !== event.origin || new URL(app.url, location.href).origin !== event.origin)
                return;
            // Reloading preserves the WindowProxy, but the new document needs its own port.
            bind(frame, app, event.origin);
            return;
        }
    });
    // Each expanded row owns one reader. A fresh expansion replays the
    // events that arrived while the row was collapsed.
    function workRow(t) {
        const project = t.app === "shell" && t.folder?.startsWith("make:") ? t.folder.slice(5) : "";
        const app = appFor(t.app);
        const from = project ? w("creator") : t.app === "shell" ? "WebApps" : app ? appName(app) : t.app;
        const runtime = t.runtime === "claude-code" ? "Claude Code" : t.runtime === "codex" ? "Codex" : "";
        const place = t.folder === "work-chat" || t.folder === "chat" ? w("conversation") : t.folder;
        const to = [project || t.label || place, t.destination, runtime].filter(Boolean).join(" · ");
        const output = h("div", { class: "work-output", hidden: true });
        const status = h("span", {});
        const button = h("button", { type: "button", dataset: { id: t.turn }, "aria-expanded": "false" }, h("strong", { dir: "auto", text: from }), h("span", { dir: "auto", text: to }), status, timeEl(t.startedAt));
        let reader;
        function update(record) {
            status.textContent = w(!record.endedAt ? "working" : record.cancelled ? "stopped" : record.failed ? "didntFinish" : "done");
        }
        function stop() {
            reader?.abort();
            output.replaceChildren();
            output.hidden = true;
            button.setAttribute("aria-expanded", "false");
        }
        button.onclick = () => {
            if (!output.hidden)
                return stop();
            if (!drawer.open || feed.hidden || !button.isConnected || stopped())
                return;
            button.setAttribute("aria-expanded", "true");
            output.hidden = false;
            const { signal } = reader = new AbortController();
            void stream("/shell/turns?turn=" + encodeURIComponent(t.turn), {
                signal, onEvent: ({ event, data }) => {
                    if (signal.aborted || !isRecord(data))
                        return;
                    if (event === "done")
                        update({ endedAt: "now", failed: !data.ok, cancelled: !!data.cancelled });
                    const line = event === "done" ? text(data.text) || text(data.error) : event === "activity" ? text(data.text) : "";
                    if (line)
                        output.append(h("p", { dir: "auto", text: reviewable(line) ? line : w("privateResult") }));
                },
            }).catch(() => { if (!signal.aborted)
                output.append(h("p", { text: w("actionUnavailable") })); });
        };
        return { el: h("div", {}, button, output), stop, update };
    }
    function stopRows() {
        for (const row of rows.values())
            row.stop();
        rows.clear();
        runs.replaceChildren();
    }
    async function refresh() {
        for (const t of targets.values())
            if (!current(t))
                release(t);
        syncLauncher();
        if (!drawer.open || polling || stopped())
            return;
        const request = polling = new AbortController();
        try {
            const got = await api("/shell/turns", { signal: request.signal });
            if (request.signal.aborted || !drawer.open || stopped())
                return;
            const list = listIn(got, "turns").reverse().filter((t) => t.app === "shell" || (appFor(t.app)?.installation ?? "") === (t.installation ?? ""));
            running = list.filter((t) => !t.endedAt).length;
            badge();
            if (feed.hidden)
                return;
            const live = new Set(list.map((t) => t.turn));
            for (const [id, row] of rows) {
                if (live.has(id))
                    continue;
                row.stop();
                row.el.remove();
                rows.delete(id);
            }
            runs.querySelector(".muted")?.remove();
            list.forEach((t, i) => {
                let row = rows.get(t.turn);
                if (!row)
                    rows.set(t.turn, row = workRow(t));
                row.update(t);
                const at = runs.children.item(i);
                if (at !== row.el)
                    runs.insertBefore(row.el, at);
            });
            refreshTimes(runs);
            if (!list.length)
                runs.append(h("p", { class: "muted", text: w("noWork") }));
        }
        catch {
            if (!request.signal.aborted && !rows.size)
                runs.replaceChildren(h("p", { class: "muted", text: w("actionUnavailable") }));
        }
        finally {
            if (request === polling)
                polling = undefined;
        }
    }
    pick.onclick = () => {
        syncLauncher();
        if (!pick.hidden && !drawer.open)
            picker.showModal();
    };
    picker.onclick = e => { if (e.target === picker)
        picker.close(); };
    quick.onclick = () => {
        if (!launcher || drawer.open || focused() !== launcher)
            return;
        select(launcher);
        quick.setAttribute("aria-expanded", "true");
        open();
    };
    activity.onclick = () => select(selected, !!feed.hidden);
    actions.onclick = () => {
        if (selected && review.hidden)
            void form(selected).catch(() => { });
        else
            closeForm();
    };
    badge();
    select();
    return {
        refresh,
        pending(n) { requests = n; badge(); },
        /** The agents were turned on or off. */
        agentsChanged() { if (!drawer.open)
            select(); syncLauncher(); },
        close() {
            polling?.abort();
            polling = undefined;
            if (selected && current(selected))
                (launcher === selected ? quick : pick).focus({ preventScroll: true });
            quick.setAttribute("aria-expanded", "false");
            select();
            syncLauncher();
        },
        shown() {
            void refresh();
            if (!feed.hidden)
                (ask() ? activity : $("chat-close")).focus();
            else if (selected?.root?.querySelector("form[hidden]"))
                actions.focus();
            else
                (selected?.root?.querySelector("textarea") ?? $("chat-input")).focus();
        },
    };
}
