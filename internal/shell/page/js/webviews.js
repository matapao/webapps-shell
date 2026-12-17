// A WebView is a document, never an app identity. Only the shell owns its controls.
// Even a generated document supplies no URL, markup, script, tool or storage key.
import { reviewable } from "./actions.js";
import { api, errorStatus, isRecord, listIn } from "./api.js";
import { h, icon } from "./dom.js";
import { icons } from "./icons.js";
import { lang, w } from "./words.js";
export const endpoint = "/shell/webviews";
function field(s, max) {
    if (typeof s !== "string" || !s.trim() || s.length > 2 * max || [...s].length > max ||
        /[\p{Cc}\p{Bidi_Control}\u200b\u2028\u2029]/u.test(s) || !reviewable(s))
        throw new Error(w("viewInvalid"));
    return s.trim();
}
export function content(raw) {
    if (!isRecord(raw) || Object.keys(raw).length !== 2 || !Array.isArray(raw.items) ||
        !raw.items.length || raw.items.length > 64)
        throw new Error(w("viewInvalid"));
    const items = raw.items.map((row) => {
        if (!isRecord(row) || Object.keys(row).length !== 2)
            throw new Error(w("viewInvalid"));
        return { name: field(row.name, 100), detail: field(row.detail, 600) };
    });
    return { title: field(raw.title, 80), items };
}
export function webView(raw) {
    if (!isRecord(raw) || typeof raw.id !== "string" || !/^[a-f0-9]{32}$/.test(raw.id))
        throw new Error(w("viewInvalid"));
    const { id, ...data } = raw;
    return { id, ...content(data) };
}
// Build HTML from text nodes only. The sandbox has an opaque origin and no
// exceptions, including scripts, same-origin, forms, links and new windows.
export function documentFrame(doc) {
    const frame = h("iframe", { class: "view-frame", title: doc.title, sandbox: "", referrerpolicy: "no-referrer" });
    const style = `:root{color-scheme:light dark;font:16px/1.5 system-ui,sans-serif;color:light-dark(#202538,#f5f7fa);background:light-dark(#fff,#191c25)}
body{margin:clamp(16px,6vw,56px) auto;padding:0 clamp(16px,5vw,48px);max-width:46rem;overflow-wrap:anywhere}
h1{font-size:clamp(22px,4vw,34px);line-height:1.15;letter-spacing:-.035em;margin:0 0 1em}
details{border-top:1px solid light-dark(#d9dce5,#4a5060)}summary{font-weight:600;cursor:pointer;padding:15px 4px}
summary:focus-visible{outline:3px solid light-dark(#3a4fbb,#b8caff)}p{margin:0 4px 20px}`;
    const body = h("main", {}, h("h1", { dir: "auto", text: doc.title }), doc.items.map(row => h("details", { open: true }, h("summary", { dir: "auto", text: row.name }), h("p", { dir: "auto", text: row.detail }))));
    frame.srcdoc = `<!doctype html><html lang="${lang}"><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'"><style>${style}</style>${body.outerHTML}</html>`;
    return frame;
}
export function showWebView(show) {
    const string = (maxLength) => ({ type: "string", minLength: 1, maxLength });
    return {
        name: "show_webview",
        description: "Show a temporary WebView in this window for a task, checklist or report. Plain text only. No credentials, URLs with private parameters, code or HTML. The person can save it or convert it to a local app.",
        input: { type: "object", additionalProperties: false, required: ["title", "items"], properties: {
                title: string(80), items: { type: "array", minItems: 1, maxItems: 64, items: {
                        type: "object", additionalProperties: false, required: ["name", "detail"], properties: { name: string(100), detail: string(600) },
                    } },
            } },
        run: async (args) => {
            show(content(args));
            return "Displayed in this window. Only the person can save, share or convert the WebView.";
        },
    };
}
/** Compose the same document by hand without starting a conversation. */
export function composeView(show) {
    const input = h("input", { required: true, maxlength: 80 });
    const rows = h("div", { class: "view-rows" });
    const more = h("button", { type: "button", class: "button", text: w("viewAddRow") });
    const add = () => {
        const name = h("input", { required: true, maxlength: 100 });
        const detail = h("input", { required: true, maxlength: 600 });
        const row = h("fieldset", {}, h("label", {}, w("viewHeading"), name), h("label", {}, w("viewDetail"), detail));
        if (rows.children.length)
            row.append(h("button", { type: "button", class: "icon-button", "aria-label": w("viewDropRow"),
                onclick: () => { row.remove(); more.disabled = false; more.focus(); } }, icon(icons.cross)));
        rows.append(row);
        more.disabled = rows.children.length >= 64;
        name.focus();
    };
    more.onclick = add;
    add();
    const error = h("p", { class: "error-line", role: "alert" });
    const form = h("form", {}, h("h2", { id: "view-new", text: w("newWebView") }), h("label", {}, w("viewDocTitle"), input), rows, more, error, h("div", { class: "dialog-actions" }, h("button", { type: "button", class: "button", text: w("cancel"), onclick: () => dialog.close() }), h("button", { type: "submit", class: "button primary", text: w("viewPreview") })));
    const dialog = h("dialog", { class: "make-dialog view-compose", "aria-labelledby": "view-new" }, form);
    form.onsubmit = e => {
        e.preventDefault();
        const items = Array.from(rows.children, row => {
            const [name, detail] = row.querySelectorAll("input");
            return { name: name?.value, detail: detail?.value };
        });
        try {
            const doc = content({ title: input.value, items });
            dialog.close();
            show(doc);
        }
        catch {
            error.textContent = w("viewInvalid");
        }
    };
    dialog.onclose = () => dialog.remove();
    document.body.append(dialog);
    dialog.showModal();
}
/** A guest never boots home, registers peers, or resolves a fragment. Clear
 * the document while hidden and fail closed on lost or revoked access. */
export function showGuest(id) {
    const host = h("main", { class: "web-view guest-view" });
    document.body.replaceChildren(host);
    let stopped = false;
    let timer = 0;
    let seq = 0;
    const clear = () => {
        ++seq;
        clearTimeout(timer);
        host.replaceChildren();
    };
    const poll = async () => {
        const n = ++seq;
        try {
            const got = listIn(await api(endpoint, { signal: AbortSignal.timeout(8000) }), "views");
            if (n !== seq)
                return;
            if (got.length !== 1 || got[0]?.id !== id)
                throw new Error();
            const doc = webView(got[0]);
            if (!host.querySelector("iframe"))
                host.replaceChildren(h("div", { class: "view-strip", text: w("viewGuest") }), documentFrame(doc));
        }
        catch (err) {
            if (n !== seq)
                return;
            host.replaceChildren(h("p", { role: "alert", text: w("viewGone") }));
            if ([401, 403, 404].includes(errorStatus(err)))
                stopped = true;
        }
        if (!stopped)
            timer = window.setTimeout(poll, 4000);
    };
    const refresh = () => { if (!stopped) {
        clear();
        if (!document.hidden)
            void poll();
    } };
    document.addEventListener("visibilitychange", refresh);
    window.addEventListener("pagehide", clear);
    window.addEventListener("pageshow", e => { if (e.persisted)
        refresh(); });
    refresh();
}
export function webViewPane(key, doc, host) {
    const { id, title, items } = doc;
    const temporary = id.startsWith("t");
    const error = h("p", { class: "error-line", role: "alert", hidden: true });
    const bar = h("div", { class: "view-strip" }, h("span", { class: "muted small", text: temporary ? w("viewTemporary") : "WebView · " + id.slice(0, 8) }));
    const panel = h("section", { class: "web-view", "aria-label": title }, bar, error, documentFrame(doc));
    let busy = false;
    function command(label, run, primary = false) {
        const button = h("button", { type: "button", class: primary ? "button primary" : "button", text: label });
        button.onclick = async () => {
            if (busy || !panel.isConnected)
                return;
            busy = true;
            error.hidden = true;
            bar.setAttribute("aria-busy", "true");
            try {
                await run();
            }
            catch (err) {
                const message = err instanceof Error ? err.message : "";
                error.textContent = [w("guestTLS"), w("guestUnavailable")].includes(message) ? message : w("viewFailed");
                error.hidden = false;
            }
            finally {
                busy = false;
                bar.removeAttribute("aria-busy");
            }
        };
        bar.append(button);
    }
    if (temporary)
        command(w("viewSave"), async () => {
            const saved = webView(await api(endpoint, { method: "POST", body: { title, items } }));
            host.saved(saved);
            host.remove(key);
        }, true);
    else
        command(w("viewShare"), () => host.share(id, title));
    command(w("viewConvert"), async () => {
        const got = await api(endpoint + "/convert", { method: "POST", body: { title, items } });
        if (!isRecord(got) || typeof got.id !== "string" || !/^task-[0-9a-f]{32}$/.test(got.id))
            throw new Error();
        await host.reload();
        if (panel.isConnected)
            host.change(key, got.id);
    });
    if (!temporary)
        command(w("viewDelete"), async () => {
            if (!confirm(w("viewRemoveAsk", title)))
                return;
            await api(endpoint + "/" + id, { method: "DELETE" });
            host.remove(key);
            host.change(key);
        });
    bar.append(h("button", { type: "button", class: "icon-button", "aria-label": w("close"), title: w("close"),
        onclick: () => {
            if (busy)
                return;
            if (temporary)
                host.remove(key);
            host.change(key);
        } }, icon(icons.cross)));
    return panel;
}
