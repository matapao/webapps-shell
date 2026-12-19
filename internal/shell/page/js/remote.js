// Other devices, as a computer's Wi-Fi and Bluetooth settings show theirs: a
// switch for each way they reach this computer (directly, on its network or
// a VPN's; or through the hub, once joined), with its state (also in the top
// bar); the devices paired, each with the apps it reaches (every one, or those
// chosen), asking to connect (approve or decline), connected, or last seen,
// each to change or forget; and adding one: the apps it reaches, then a
// one-time code (as a QR and as letters). What the shell has is pushed here as
// it changes (one event stream), never asked for again.
import { api, errorMessage, errorStatus, installationsOf, listIn, objectOf, stream } from "./api.js";
import { byId as $, download, h, icon, refreshTimes, timeEl, grantButtons, appLabel } from "./dom.js";
import { icons } from "./icons.js";
import { w } from "./words.js";
let last = { joined: false };
let listening = null;
let switchingHub;
/** An AI chat just added: its address, shown here once, until the person is done with it. */
let made = null;
let creating = false;
const drafts = new Map();
const saving = new Set();
const assistantPath = "/shell/remote/assistants";
const connectPath = assistantPath + "/connect";
async function addAssistant(label, byAddress = false) {
    if (creating || made)
        return;
    creating = true;
    try {
        const result = await api(byAddress ? assistantPath : connectPath, { method: "POST", body: { label } });
        // Sign-in state comes on the device stream. A legacy address is shown once.
        if (byAddress) {
            const got = objectOf(result);
            if (got?.id && got.url)
                made = { id: got.id, url: got.url };
        }
        showError();
    }
    catch (err) {
        showError(errorMessage(err));
    }
    finally {
        creating = false;
        render(last);
    }
}
function copyAddress(url, pairing = false) {
    const button = h("button", { type: "button", class: pairing ? "button" : "button primary", text: w(pairing ? "copyPair" : "aiCopy"),
        onclick: async () => {
            try {
                await navigator.clipboard.writeText(url);
                button.textContent = w("aiCopied");
            }
            catch {
                if (pairing) {
                    const field = h("input", { type: "text", value: url, readonly: true, "aria-label": w("copyPair") });
                    button.replaceWith(field);
                    field.select();
                }
                else
                    button.textContent = w("aiCopyByHand");
            }
        } });
    return button;
}
// Update only the countdown so selecting the address or typing in another
// control is uninterrupted. Clear the code locally even if the stream stops.
let ticking = 0;
function connectionBox(c, left) {
    if (c.signed)
        return h("div", { class: "remote-code ai-address" }, h("strong", { text: w("aiConnectSigned") }));
    if (!left)
        return h("div", { class: "remote-code ai-address" }, h("span", { class: "muted small", text: w("aiConnectClosed") }));
    const time = (s) => w("aiConnectOpen") + " " + Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0");
    const clock = h("span", { class: "muted small", text: time(left) });
    ticking = window.setInterval(() => {
        const seconds = remaining(c);
        if (seconds)
            clock.textContent = time(seconds);
        else
            render(last);
    }, 1000);
    return h("div", { class: "remote-code ai-address", dataset: { connecting: "1" } }, h("span", { class: "muted small", text: w("aiConnectHelp") }), h("code", { class: "ai-url", text: c.url }), h("strong", { class: "ai-code", text: c.code }), clock, h("span", { class: "remote-device-actions" }, copyAddress(c.url), h("button", { type: "button", class: "button", text: w("aiConnectCancel"),
        onclick: () => void act(connectPath, "DELETE") })));
}
function remaining(c) {
    if (!c?.code || c.signed)
        return 0;
    return Math.max(0, Math.ceil((Date.parse(c.until) - Date.now()) / 1000)) || 0;
}
/** Both a device and an AI chat show a code. Keep the input tied to the exact request on screen. */
function confirmation(label, name, dataset, approve, decline) {
    const code = h("input", { type: "text", class: "remote-confirm", inputmode: "numeric", autocomplete: "off", maxlength: 7,
        placeholder: "000 000", "aria-label": w(label) + " · " + name, dataset });
    const submit = () => approve(code.value);
    code.addEventListener("keydown", (e) => {
        if (e.key === "Enter" && !e.isComposing)
            submit();
    });
    return h("span", { class: "remote-device-actions" }, code, h("button", { type: "button", class: "button primary", text: w("remoteApprove"), "aria-label": w("remoteApprove") + " " + name, onclick: submit }), h("button", { type: "button", class: "button", text: w("remoteDecline"), "aria-label": w("remoteDecline") + " " + name, onclick: decline }));
}
/** What the chat may do: change the apps chosen, and make new ones. It never reads or changes an app's data. */
function chatApps(a, apps) {
    if (!a.approved && !a.asked)
        return null;
    const draft = a.approved ? undefined : drafts.get(a.id);
    const manage = draft?.manage ?? a.manage ?? [];
    const create = draft?.create ?? a.create ?? false;
    const busy = saving.has(a.id);
    const change = async (patch) => {
        if (saving.has(a.id))
            return;
        const next = { manage, create, ...patch };
        if (!a.approved) {
            drafts.set(a.id, next);
            render(last);
            return;
        }
        saving.add(a.id);
        render(last);
        await act(assistantPath + "/" + encodeURIComponent(a.id) + "/apps", "POST", { version: a.version, ...next });
        saving.delete(a.id);
        render(last);
    };
    return h("div", { class: "conn-use", role: "group", "aria-label": a.label + " · " + w("aiManage") }, h("p", { class: "muted small", text: w("aiManage") }), grantButtons(apps, manage, (next) => void change({ manage: next }), busy), h("button", { type: "button", class: "conn-chip", disabled: busy, "aria-pressed": String(create),
        text: w("aiCreate"), onclick: () => void change({ create: !create }) }));
}
function assistantRow(a, apps) {
    const path = assistantPath + "/" + encodeURIComponent(a.id);
    let status;
    if (a.approved)
        status = a.seen ? [w("aiLastUsed"), " ", timeEl(a.seen)] : [w("aiApproved")];
    else if (a.asked)
        status = [w("aiEnterCode")];
    else
        status = [w("aiNotUsed")];
    return h("li", { class: "remote-device" + (!a.approved && a.asked ? " waiting" : ""), dataset: { row: "ai:" + a.id + ":" + a.version } }, h("span", { class: "remote-device-text" }, h("strong", { text: a.label, title: a.client ?? "" }), h("span", { class: "muted small remote-device-status" }, status), chatApps(a, apps)), !a.approved && a.asked
        ? confirmation("aiCodeLabel", a.label, { key: "ai:" + a.id + ":" + a.version }, (code) => void act(path + "/approve", "POST", { code, version: a.version, ...drafts.get(a.id) }), () => void act(path, "DELETE"))
        : h("span", { class: "remote-device-actions" }, h("button", { type: "button", class: "button", text: w("aiRemove"), "aria-label": w("aiRemove") + " " + a.label, onclick: () => void act(path, "DELETE") })));
}
/** The AI chats: the address of one just added (once), each one, and adding one. */
function renderAssistants(r) {
    window.clearInterval(ticking);
    const left = remaining(r.connecting);
    const box = $("remote-ai");
    box.hidden = !(r.joined && r.on && r.ai);
    if (box.hidden) {
        box.replaceChildren();
        return;
    }
    const list = r.assistants ?? [];
    if (made) {
        if (list.some((a) => a.id === made?.id))
            made.listed = true;
        else if (made.listed)
            made = null; // only a previously listed chat can have been removed
    }
    for (const id of drafts.keys())
        if (!list.some((a) => a.id === id && !a.approved))
            drafts.delete(id);
    const label = h("input", { type: "text", maxlength: 40, placeholder: "Claude", "aria-label": w("aiName"), dataset: { key: "ai-label" } });
    const add = () => void addAssistant(label.value);
    label.addEventListener("keydown", (e) => {
        if (e.key === "Enter" && !e.isComposing)
            add();
    });
    const shownAddress = made
        ? h("div", { class: "remote-code ai-address" }, h("span", null, h("strong", { text: w("aiPasteTitle") }), h("code", { class: "ai-url", text: made.url }), h("span", { class: "muted small", text: w("aiPaste") }), h("span", { class: "remote-device-actions" }, copyAddress(made.url), h("button", { type: "button", class: "button", text: w("aiDone"), onclick: () => {
                made = null;
                render(last);
            } }))))
        : null;
    const expanded = box.querySelector("details")?.open;
    box.replaceChildren(...[
        h("h3", { text: w("aiTitle"), tabindex: -1 }),
        h("p", { class: "muted small", text: w("aiHelp") }),
        r.connecting ? connectionBox(r.connecting, left) : null,
        shownAddress,
        list.length ? h("ul", { class: "remote-devices" }, list.map((a) => assistantRow(a, r.apps ?? []))) : h("p", { class: "muted small", text: w("aiNone") }),
        made || left
            ? null
            : h("div", { class: "remote-device-actions ai-add" }, label, h("button", { type: "button", class: "button primary", text: w("aiConnect"), onclick: add })),
        made || left || r.wrappedRelay
            ? null
            : h("details", { class: "ai-by-address", open: expanded }, h("summary", { class: "muted small", text: w("aiByAddress") }), h("button", { type: "button", class: "button", text: w("aiAdd"), onclick: () => void addAssistant(label.value, true) })),
    ].filter((p) => p !== null));
}
/** What went wrong last, shown in the settings and the menu until the next change goes through. */
const errors = { change: "", stream: "" };
/** The error line: its words, or hidden. */
function showError(message = "", source = "change") {
    errors[source] = message;
    const text = errors.stream || errors.change;
    $("remote-error").textContent = text;
    $("remote-error").hidden = !text;
    const line = document.querySelector("#remote-menu .error-line");
    if (line) {
        line.textContent = text;
        line.hidden = !text;
    }
}
/** A change the person makes; what it changed comes back on the stream. */
async function act(path, method, body) {
    try {
        await api(path, { method, body });
        if (method === "DELETE" && made && path === assistantPath + "/" + encodeURIComponent(made.id)) {
            made = null;
            render(last);
        }
        showError();
    }
    catch (err) {
        showError(errorMessage(err));
        render(last); // a switch the person flipped goes back as the shell has it
    }
}
let step = null;
function guestWay(r) {
    return !!(r.on || (r.direct && r.directTLS));
}
// Different saves may have the same title. Show the same identifier as the owner sees.
function guestName(id, title) {
    return id.slice(0, 8) + " · " + title;
}
/** Only show titles and identifiers. Never preselect a view. */
async function guestOptions(select, hint) {
    try {
        const views = listIn(await api("/shell/webviews"), "views");
        for (const view of views) {
            if (view?.id && view.title)
                select.append(h("option", { value: view.id, text: guestName(view.id, view.title),
                    dataset: { title: view.title } }));
        }
        if (select.options.length > 1)
            select.disabled = false;
        else
            hint.textContent = w("guestEmpty");
    }
    catch {
        hint.textContent = w("guestUnavailable");
    }
}
/** A device's apps, as the person chooses them: every one, or those checked; and whether it may change them. */
function scopePicker(apps, editing) {
    const name = "scope-" + Math.random().toString(36).slice(2);
    const allBox = h("input", { type: "radio", name, checked: !!editing?.all });
    const someBox = h("input", { type: "radio", name, checked: !!editing && !editing.all });
    const guest = h("input", { type: "radio", name, value: "guest" });
    const views = h("select", { disabled: true, "aria-label": w("guestPick") }, h("option", { value: "", text: w("guestPick") }));
    const hint = h("p", { class: "muted small", role: "status", text: w("guestHelp") });
    const options = h("div", { class: "scope-guest", hidden: true }, views, hint);
    const chosen = editing?.apps ?? [];
    const checks = apps.map((a) => h("input", { type: "checkbox", value: a.id, checked: chosen.includes(a.id), "aria-label": appLabel(a) }));
    const list = h("ul", { class: "scope-apps" }, apps.map((a, i) => h("li", null, h("label", { class: "scope-app" }, checks[i] ?? null, h("span", { text: appLabel(a) })))));
    const editBox = h("input", { type: "checkbox", checked: !!editing?.edit });
    const edit = h("label", { class: "scope-edit" }, editBox, h("span", {}, h("strong", { text: w("scopeEdit") }), h("span", { class: "muted small", text: w("scopeEditHelp") })));
    const el = h("div", { class: "scope-body" }, h("fieldset", { class: "scope" }, h("legend", { text: w("scopeQuestion") }), !editing && h("label", { class: "scope-choice" }, guest, h("span", { text: w("scopeGuest") })), !editing && options, h("label", { class: "scope-choice" }, someBox, h("span", { text: w("scopeChosen") })), list, h("label", { class: "scope-choice" }, allBox, h("span", { text: w("scopeAll") }))), edit);
    let requested = false;
    const sync = () => {
        list.hidden = !someBox.checked;
        edit.hidden = !allBox.checked && !someBox.checked;
        options.hidden = !guest.checked;
        if (!guest.checked)
            return;
        editBox.checked = false;
        if (!guestWay(last))
            hint.textContent = w("guestTLS");
        else if (!requested) {
            requested = true;
            void guestOptions(views, hint);
        }
    };
    for (const radio of [allBox, someBox, guest])
        radio.onchange = sync;
    sync();
    return {
        el,
        value: () => {
            if (guest.checked) {
                if (!guestWay(last))
                    return w("guestTLS");
                const title = views.selectedOptions[0]?.dataset.title;
                if (views.disabled || !views.value || !title)
                    return w("guestPick");
                return { guestView: views.value, guestTitle: title };
            }
            if (allBox.checked)
                return { all: true, apps: [], edit: editBox.checked };
            if (!someBox.checked)
                return w("scopeQuestion");
            const picked = checks.filter((c) => c.checked).map((c) => c.value);
            return picked.length ? { all: false, apps: picked, edit: editBox.checked } : w("scopeNone");
        },
    };
}
/** Keep each fingerprint together with the QR codes that use it. */
function pairing(c, way) {
    const direct = way === "direct";
    const root = direct ? c.directRoot : c.root;
    const certificate = direct ? c.directCert : undefined;
    return h("div", { class: "remote-code" }, h("span", { class: "small" }, h("strong", { text: w(direct ? "codeDirect" : "codeRelay") }), root && h("span", { text: w(direct ? "directTrust" : "codeRoot") }), root && h("code", { text: "SHA-256 " + root.toUpperCase().replace(/.{4}/g, "$& ").trimEnd() }), certificate && h("button", { type: "button", class: "button", text: w("directDownload"),
        onclick: () => download(certificate, "WebApps.cer") }), c.links.filter((l) => l.way === way).map((l) => h("figure", { class: "remote-qr" }, h("img", { src: l.qr, alt: w("pairQR"), width: 200, height: 200 }), !direct && last.wrappedRelay ? copyAddress(l.link, true) : null))));
}
function showStep(next, changed = false) {
    step = next;
    const dialog = $("device-dialog", HTMLDialogElement);
    if (!next) {
        if (dialog.open)
            dialog.close();
        return;
    }
    const error = h("p", { class: "error-line", id: "device-dialog-error", role: "alert", hidden: true });
    const fail = (text) => {
        error.textContent = text;
        error.hidden = false;
    };
    const apps = last.apps ?? [];
    let body;
    if (next.kind === "code") {
        const c = next.code;
        const ways = [...new Set(c.links.map((link) => link.way))];
        body = [
            h("h2", { id: "device-dialog-title", text: w("scopeAddTitle"), tabindex: -1, autofocus: true, "aria-describedby": "device-scope" }),
            h("p", { id: "device-scope", text: scopeSummary(c.scope, ways, c) }),
            h("p", { class: "muted small", text: w(c.scope.guestView ? "guestHelp" : "scopeEditHelp") }),
            ...ways.map((way) => pairing(c, way)),
            ...(!last.wrappedRelay || ways.includes("direct") ? [h("code", { class: "remote-letters", text: c.code })] : []),
            h("p", { class: "muted small" }, w(last.wrappedRelay && ways.includes("relay") ? "scanLink" : "remoteScan"), " ", timeEl(c.until), "."),
            h("div", { class: "dialog-actions" }, h("button", { type: "button", class: "button primary", text: w("done"), onclick: () => showStep(null) })),
        ];
    }
    else {
        const editing = next.kind === "edit" ? next.device : null;
        if (editing?.guestView)
            return showStep(null);
        const picker = scopePicker(apps, editing);
        const go = async () => {
            if (step !== next || save.disabled || !save.isConnected)
                return;
            const scope = picker.value();
            if (typeof scope === "string")
                return fail(scope);
            save.disabled = true;
            try {
                if (editing) {
                    if ("guestView" in scope)
                        return fail(w("scopeChanged"));
                    await api("/shell/remote/devices/" + encodeURIComponent(editing.id), { method: "PUT", body: { ...scope, revision: editing.revision } });
                    if (step === next)
                        showStep(null);
                }
                else {
                    const c = await requestCode(scope, apps);
                    if (c && step === next)
                        showStep({ kind: "code", code: c });
                }
            }
            catch (err) {
                if (step === next)
                    fail(errorMessage(err));
            }
            finally {
                save.disabled = false;
            }
        };
        const save = h("button", { type: "button", class: "button primary", text: editing ? w("save") : w("scopeShowCode"), onclick: () => void go() });
        if (changed)
            fail(w("scopeChanged"));
        body = [
            h("h2", { id: "device-dialog-title", text: editing ? w("scopeEditTitle", nameOf(editing)) : w("scopeAddTitle"),
                tabindex: -1, "aria-describedby": changed ? error.id : null }),
            picker.el,
            error,
            h("div", { class: "dialog-actions" }, h("button", { type: "button", class: "button", text: w("cancel"), onclick: () => showStep(null) }), save),
        ];
    }
    dialog.replaceChildren(h("div", { class: "device-dialog-body" }, ...body));
    if (!dialog.open)
        dialog.showModal();
    else
        $("device-dialog-title").focus();
}
async function requestCode(scope, apps) {
    const guest = "guestView" in scope;
    if (guest && (!scope.guestView || !scope.guestTitle))
        throw new Error(w("guestUnavailable"));
    if (guest && !guestWay(last))
        throw new Error(w("guestTLS"));
    const body = guest ? { guestView: scope.guestView } : { ...scope, installations: installationsOf(apps, scope.apps) };
    const got = objectOf(await api("/shell/remote/code", { method: "POST", body }));
    if (!got)
        return null;
    const { directCert, ...code } = got;
    if (guest) {
        if (code.scope?.guestView !== scope.guestView || code.scope.all || code.scope.edit || code.scope.apps?.length) {
            throw new Error(w("scopeChanged"));
        }
        if (!code.links.length || code.links.some(l => !l.link.startsWith("https://")))
            throw new Error(w("guestTLS"));
        code.scope = scope;
    }
    const direct = code.links.filter((l) => l.way === "direct");
    if (!direct.length)
        return code;
    if (!last.directTLS && !directCert && !code.directRoot && direct.every((l) => l.link.startsWith("http://")))
        return code;
    // A direct HTTPS code must have only HTTPS links and the matching certificate.
    if (!direct.every((l) => l.link.startsWith("https://")))
        throw new Error(w("directInvalid"));
    try {
        const bytes = Uint8Array.from(atob(directCert ?? ""), (c) => c.charCodeAt(0));
        const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", bytes));
        const hex = Array.from(digest, (b) => b.toString(16).padStart(2, "0")).join("");
        if (bytes.length && hex === code.directRoot?.toLowerCase()) {
            return { ...code, directCert: new Blob([bytes], { type: "application/pkix-cert" }) };
        }
    }
    catch { /* malformed or unverifiable certificate */ }
    throw new Error(w("directInvalid"));
}
/** A code for a device that opens the apps given: one that may change them is the person's own choice, in the dialog. */
export async function showDeviceCode(scope, apps = last.apps ?? []) {
    const c = await requestCode({ all: scope.all, apps: scope.apps, edit: false }, apps);
    if (!c)
        throw new Error("The computer gave no code.");
    showStep({ kind: "code", code: c });
}
/** Share the selected view only. Its title is for display and never grants access. */
export async function showGuestCode(id, title) {
    const c = await requestCode({ guestView: id, guestTitle: title }, []);
    if (!c)
        throw new Error(w("guestUnavailable"));
    showStep({ kind: "code", code: c });
}
/** Starts adding a device: from the settings, or the top bar's menu. */
function addDevice() {
    showStep({ kind: "add" });
}
/** A device's name: what the person called it. */
function nameOf(d) {
    return d.label || w("remoteUnknown");
}
/** Approve and Decline for a device asking to connect: approving takes the code the device shows. */
function decide(d) {
    const path = "/shell/remote/devices/" + encodeURIComponent(d.id);
    const decline = () => void act(path, "DELETE", { revision: d.revision });
    if (d.guestView && (!d.guestTitle || d.all || d.edit || d.apps?.length)) {
        return h("button", { type: "button", class: "button", text: w("remoteDecline"), onclick: decline });
    }
    return confirmation("remoteCodeLabel", deviceLabel(d), { device: d.id + ":" + d.revision }, (code) => void act(path + "/approve", "POST", { code, revision: d.revision }), decline);
}
/** The same access is shown at pairing, quick approval and in Settings. */
function scopeSummary(d, ways, code) {
    const directTLS = code ? !!code.directCert : last.directTLS;
    const routes = ways.map((way) => way === "direct"
        ? w(directTLS ? "deviceDirectTLS" : "deviceDirect")
        : w(code?.root || last.sealedRelay ? "deviceRelaySealed" : "deviceRelay"));
    if (d.guestView)
        return [...routes, w("scopeGuest"), guestName(d.guestView, d.guestTitle || w("guestUnavailable"))].join(" · ");
    const names = new Map((last.apps ?? []).map((a) => [a.id, appLabel(a)]));
    const apps = d.all ? w("scopeAll") : (d.apps ?? []).map((id) => names.get(id) ?? id).join(", ");
    return [...routes, apps || w("deviceNoApps"), w(d.edit ? "deviceEdits" : "deviceNoEdit")].join(" · ");
}
function deviceSummary(d) {
    return scopeSummary(d, [d.direct ? "direct" : "relay"]);
}
function deviceLabel(d) {
    return d.guestView ? nameOf(d) + " · " + deviceSummary(d) : nameOf(d);
}
function deviceRow(d) {
    const path = "/shell/remote/devices/" + encodeURIComponent(d.id);
    let status;
    if (!d.approved)
        status = [w("remoteEnterCode")];
    else if (d.connected)
        status = [h("span", { class: "remote-dot", "aria-hidden": "true" }), w("remoteLive")];
    else if (d.seen)
        status = [w("remoteSeen"), " ", timeEl(d.seen)];
    else
        status = [w("remoteNotSeen")];
    return h("li", { class: "remote-device" + (d.approved ? "" : " waiting") + (d.connected ? " live" : ""), dataset: { row: d.id + ":" + d.revision } }, h("span", { class: "remote-device-text" }, h("strong", { text: nameOf(d) }), h("span", { class: "muted small", text: deviceSummary(d) }), h("span", { class: "muted small remote-device-status" }, status)), d.approved
        ? h("span", { class: "remote-device-actions" }, !d.guestView && h("button", { type: "button", class: "button", text: w("changeApps"), "aria-label": w("changeApps") + " · " + nameOf(d), onclick: () => showStep({ kind: "edit", device: d }) }), h("button", { type: "button", class: "button", text: w("remoteForget"), "aria-label": w("remoteForget") + " · " + deviceLabel(d),
            onclick: () => void act(path, "DELETE", { revision: d.revision }) }))
        : decide(d));
}
/** Devices reach this computer some way now: directly, or through the hub. */
function anyWay(r) {
    return r.direct === true || r.on === true;
}
/** The state the top bar and the menu show: on, connecting to the hub (and no other way on), or off. */
function stateOf(r) {
    if (r.direct || (r.on && r.connected))
        return "on";
    return r.on ? "connecting" : "off";
}
function stateWords(r) {
    const state = stateOf(r);
    return state === "off" ? w("remoteStatusOff") : state === "on" ? w("remoteStatusOn") : w("remoteStatusOffline");
}
/** There are devices to show: the direct way is there to turn on, or the hub is joined. */
function present(r) {
    return r.direct !== undefined || r.joined;
}
function directStatus(r) {
    if (r.direct)
        return w(r.directTLS ? "directOn" : "directLegacy");
    return w("directOff") + " " + w(r.directTLS === false ? "directUpgrade" : "directOn");
}
function switchDirect(on) {
    if (on && last.directTLS === false && !confirm(w("directUpgrade"))) {
        render(last);
        return;
    }
    void act("/shell/remote/direct", "PUT", { on });
}
// Joining can publish several updates before the switch request completes.
async function switchHub(on) {
    if (switchingHub !== undefined || !(last.joined || last.canJoin))
        return;
    const reconnect = on ? last.reconnect : undefined;
    if (reconnect && !confirm(w("remoteReconnectAsk"))) {
        render(last);
        return;
    }
    switchingHub = on;
    showError();
    render(last);
    try {
        await api("/shell/remote", { method: "PUT", body: { on, reconnect } });
    }
    catch {
        showError(w("remoteHubFailed"));
    }
    finally {
        switchingHub = undefined;
        render(last);
    }
}
/** A switch of the menu's: its words, checked or not, and what flipping it does. */
function menuSwitch(key, label, sub, checked, flip, disabled = false) {
    return h("label", { class: "remote-menu-switch" }, h("span", null, h("strong", { text: label }), sub ? h("span", { class: "muted small", text: sub }) : null), h("input", { type: "checkbox", role: "switch", checked, disabled, "data-key": key, onchange: (e) => flip(e.target.checked) }));
}
/** The top bar's menu, as a computer's Wi-Fi menu: the switches, devices asking to connect, those connected, and adding one. */
function renderMenu(r) {
    const menu = $("remote-menu");
    if (!present(r)) {
        menu.replaceChildren();
        return;
    }
    const devices = r.devices ?? [];
    const relay = switchingHub !== undefined ? w(switchingHub ? "remoteJoining" : "remoteDisconnecting")
        : r.reconnect ? w("remoteReconnect")
            : !r.on ? w("remoteSwitchedOff") : r.connected ? w("remoteStatusOn") : w("remoteStatusOffline");
    const asking = devices.filter((d) => !d.approved);
    const live = devices.filter((d) => d.approved && d.connected);
    const error = errors.stream || errors.change;
    const parts = [
        menuSwitch("direct", w("directSwitch"), directStatus(r), r.direct === true, switchDirect),
        r.joined || r.reconnect
            ? menuSwitch("on", w(r.sealedRelay ? "remoteSwitchSealed" : "remoteSwitch"), relay.split(": ").pop() ?? "", switchingHub ?? r.on === true, switchHub, switchingHub !== undefined)
            : null,
        asking.length
            ? h("section", null, h("h3", { text: w("remoteAsking") }), asking.map((d) => h("div", { class: "remote-menu-device asking", dataset: { row: d.id + ":" + d.revision } }, h("span", null, h("strong", { text: nameOf(d) }), h("span", { class: "muted small", text: deviceSummary(d) }), h("span", { class: "muted small", text: w("remoteEnterCode") })), decide(d))))
            : null,
        live.length
            ? h("section", null, h("h3", { text: w("remoteLive") }), live.map((d) => h("div", { class: "remote-menu-device" }, h("span", null, h("strong", null, h("span", { class: "remote-dot", "aria-hidden": "true" }), nameOf(d)), h("span", { class: "muted small", text: deviceSummary(d) })))))
            : null,
        h("p", { class: "error-line", role: "alert", text: error, hidden: !error }),
        h("div", { class: "remote-menu-foot" }, anyWay(r)
            ? h("button", { type: "button", class: "button", text: w("remoteAdd"), onclick: () => {
                    menu.hidePopover();
                    addDevice();
                } })
            : null, h("a", { class: "remote-menu-link", href: "#settings", text: w("remoteMenuSettings"), onclick: () => menu.hidePopover() })),
    ];
    menu.replaceChildren(...parts.filter((p) => p !== null));
}
/** Opens the menu under its sign in the top bar, its right edge with the sign's. */
function placeMenu() {
    const at = $("to-remote").getBoundingClientRect();
    const menu = $("remote-menu");
    menu.style.top = `${at.bottom + 8}px`;
    menu.style.right = `${Math.max(8, window.innerWidth - Math.max(348, at.right))}px`;
}
/** The top bar's sign of it, as a computer's Wi-Fi: on and connected, connecting, or off; and devices asking to connect. */
function renderStatus(r) {
    const pill = $("to-remote");
    pill.hidden = !(r.joined || r.direct || r.reconnect);
    if (pill.hidden)
        return;
    const state = stateOf(r);
    const label = stateWords(r);
    pill.className = "pill remote-pill " + state;
    pill.title = label;
    const asking = (r.devices ?? []).filter((d) => !d.approved).length
        + (r.on ? (r.assistants ?? []).filter((a) => a.asked && !a.approved).length : 0);
    pill.setAttribute("aria-label", asking ? label + " · " + w("remoteAsking") + " " + asking : label);
    pill.replaceChildren(icon(state === "off" ? icons.remoteOff : icons.remote), h("span", { class: "badge", "aria-hidden": "true", text: String(asking), hidden: asking === 0 }));
}
function render(r) {
    const appsChanged = JSON.stringify(last.apps) !== JSON.stringify(r.apps);
    const guestChanged = guestWay(last) !== guestWay(r);
    if (appsChanged)
        drafts.clear();
    for (const a of r.assistants ?? []) {
        if (last.assistants?.find((old) => old.id === a.id)?.version !== a.version)
            drafts.delete(a.id);
    }
    last = r;
    // A code the person is typing stays as it is, and what has the keyboard keeps it, whatever comes.
    const typed = new Map();
    for (const el of document.querySelectorAll("input.remote-confirm")) {
        if (el.value)
            typed.set(keyOf(el), el.value);
    }
    const active = document.activeElement;
    const region = active?.closest("#remote-menu, #remote-devices, #remote-ai");
    const focused = region && active instanceof HTMLElement ? keyOf(active) : "";
    for (const el of document.querySelectorAll("#remote-ai input")) {
        if (el.value)
            typed.set(keyOf(el), el.value);
    }
    renderStatus(r);
    renderMenu(r);
    $("remote-direct-row").hidden = r.direct === undefined;
    renderAssistants(r);
    $("remote-direct", HTMLInputElement).checked = r.direct === true;
    $("remote-direct-status").textContent = directStatus(r);
    // The hub's switch, there to see either way: greyed until it is set up.
    const usable = r.joined || r.canJoin === true;
    $("remote-master").hidden = r.direct === undefined && !usable;
    $("remote-master").classList.toggle("disabled", !usable);
    $("remote-on", HTMLInputElement).disabled = !usable || switchingHub !== undefined;
    $("remote-on", HTMLInputElement).checked = switchingHub ?? r.on === true;
    $("remote-on-label").textContent = w(r.sealedRelay ? "remoteSwitchSealed" : "remoteSwitch");
    $("remote-status").textContent = switchingHub !== undefined ? w(switchingHub ? "remoteJoining" : "remoteDisconnecting")
        : r.reconnect ? w("remoteReconnect")
            : !r.joined ? w(r.canJoin ? "remoteCanJoin" : "remoteNotJoined")
                : !r.on ? w("remoteSwitchedOff") : !r.connected ? w("remoteOffline")
                    : w(r.wrappedRelay ? "remoteConnectedWrapped" : r.sealedRelay ? "remoteConnectedSealed" : "remoteConnected");
    const devices = r.devices ?? [];
    $("remote-devices-card").hidden = !present(r);
    $("remote-add", HTMLButtonElement).disabled = !anyWay(r);
    $("remote-devices").replaceChildren(...(devices.length ? devices.map(deviceRow) : [h("li", { class: "muted small remote-none", text: w("remoteNone") })]));
    // The code shown goes once used or ended; a device being changed, once forgotten.
    if (step?.kind === "code" && r.code !== step.code.code)
        showStep(null);
    if (step?.kind === "edit") {
        const prior = step.device;
        const fresh = devices.find((d) => d.id === prior.id);
        if (!fresh || fresh.guestView)
            showStep(null);
        else if (appsChanged || prior.revision !== fresh.revision || prior.all !== fresh.all || prior.edit !== fresh.edit ||
            JSON.stringify(prior.apps) !== JSON.stringify(fresh.apps)) {
            // The save itself can refresh this picker before its response arrives.
            // Only closing and reopening starts a different edit.
            step.device = fresh;
            showStep(step, true);
        }
    }
    else if ((appsChanged || guestChanged) && step?.kind === "add")
        showStep({ kind: "add" }, true);
    for (const el of document.querySelectorAll("input.remote-confirm, #remote-ai input"))
        el.value = typed.get(keyOf(el)) ?? "";
    if (region && focused && !step) {
        const controls = region.querySelectorAll("input, button:enabled, a, summary, h3[tabindex]");
        const next = [...controls].find(el => keyOf(el) === focused);
        const fallback = region.id === "remote-menu" ? $("to-remote")
            : region.id === "remote-devices" ? $("remote-add") : region.querySelector("h3");
        (next ?? fallback)?.focus();
        if (next instanceof HTMLInputElement && active instanceof HTMLInputElement && active.selectionStart !== null) {
            next.setSelectionRange(active.selectionStart, active.selectionEnd, active.selectionDirection ?? undefined);
        }
    }
}
/** A refresh must never move a code or a focused approval to another request. */
function keyOf(el) {
    const where = el.closest("#remote-menu") ? "menu:" : "page:";
    if (el instanceof HTMLInputElement)
        return where + (el.dataset["key"] ?? "device:" + el.dataset["device"]);
    return JSON.stringify([el.closest("[data-row]")?.dataset.row, el.tagName, el.className, el.textContent]);
}
/** Hears the shell's other devices while the page shows; again a moment after the stream breaks. */
async function listen() {
    if (listening || document.visibilityState !== "visible")
        return;
    const ctl = new AbortController();
    listening = ctl;
    let wait = 1000;
    while (!ctl.signal.aborted) {
        try {
            await stream("/shell/remote/events", {
                signal: ctl.signal,
                onEvent: (ev) => {
                    if (ctl.signal.aborted)
                        return;
                    const got = objectOf(ev.data);
                    if (!got)
                        return;
                    wait = 1000;
                    showError(got.saveFailed ? w("remoteSaveFailed") : "", "stream");
                    render({ ...got, apps: listIn(got, "apps"), devices: listIn(got, "devices"), assistants: listIn(got, "assistants") });
                },
            });
            if (!present(last))
                break; // no devices at all: one answer, and nothing to hear until the shell starts again
        }
        catch (err) {
            if (ctl.signal.aborted || errorStatus(err) === 401)
                break;
            showError(w("remoteError") + errorMessage(err), "stream");
        }
        await new Promise((done) => setTimeout(done, wait));
        wait = Math.min(wait * 2, 30000);
    }
    if (listening === ctl)
        listening = null;
}
/** Its words, its switch, and hearing it while the page shows. */
export function setupRemote() {
    $("remote-title").textContent = w("remoteTitle");
    $("remote-direct-label").textContent = w("directSwitch");
    $("remote-devices-title").textContent = w("devicesTitle");
    $("remote-add").textContent = w("remoteAdd");
    $("remote-add").addEventListener("click", addDevice);
    const dialog = $("device-dialog", HTMLDialogElement);
    dialog.addEventListener("close", () => {
        if (!dialog.open)
            step = null;
    });
    $("remote-status").setAttribute("aria-live", "polite");
    $("remote-on").addEventListener("change", (e) => void switchHub(e.target.checked));
    $("remote-direct").addEventListener("change", (e) => switchDirect(e.target.checked));
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible")
            void listen();
        else {
            listening?.abort();
            listening = null;
        }
    });
    $("remote-menu").addEventListener("beforetoggle", (e) => {
        if (e.newState === "open")
            placeMenu();
    });
    setInterval(() => {
        refreshTimes($("remote-devices"));
        refreshTimes($("remote-ai"));
    }, 30000); // "last seen" ages
    void listen();
}
