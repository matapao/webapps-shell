// Only the local shell can pair another browser. No app, public home or
// remote device receives a pairing key or can redeem a browser ticket.
import { browserAccess, profileKey, redeemLaunch, text } from "./api.js";
import { byId as $, h } from "./dom.js";
import { w } from "./words.js";
function remember(value) {
    try {
        if (value)
            localStorage.setItem(profileKey("browser"), value);
        else
            localStorage.removeItem(profileKey("browser"));
    }
    catch { /* A private window can still use its current session. */ }
}
export async function openLocalBrowser() {
    if (window.top !== window || window.opener || (document.referrer && new URL(document.referrer).origin !== location.origin))
        return false;
    let key = "";
    try {
        key = localStorage.getItem(profileKey("browser")) || "";
    }
    catch { /* Private window. */ }
    const panel = $("no-token");
    try {
        let reply = key ? await browserAccess({ op: "resume", browser: key }) : null;
        if (!reply) {
            if (key)
                remember("");
            reply = await browserAccess({ op: "start" });
        }
        const code = text(reply?.code);
        const pending = text(reply?.pending);
        if (pending && /^\d{8}$/.test(code)) {
            $("no-token-title").textContent = w("browserTitle");
            $("no-token-why").textContent = w("browserHow");
            $("no-token-how").replaceChildren(h("strong", { id: "browser-code", text: code.slice(0, 4) + " " + code.slice(4) }));
            panel.hidden = false;
            const deadline = Date.now() + 300_000;
            do {
                await new Promise((resolve) => setTimeout(resolve, 1500));
                reply = await browserAccess({ op: "poll", pending });
            } while (reply?.waiting && Date.now() < deadline);
        }
        if (!text(reply?.ticket) || !(await redeemLaunch(text(reply?.ticket))))
            throw new Error();
        if (text(reply?.browser))
            remember(text(reply?.browser));
        panel.hidden = true;
        return true;
    }
    catch {
        if (panel.hidden)
            return false;
        $("no-token-why").textContent = w("browserError");
        $("no-token-how").replaceChildren(h("button", { type: "button", class: "button", text: w("retry"), onclick: () => location.reload() }));
        return false;
    }
}
export function setupBrowsers() {
    const input = h("input", { type: "text", id: "pair-code", required: true, inputmode: "numeric", pattern: "[0-9]{4} ?[0-9]{4}",
        maxlength: 9, autocomplete: "off", placeholder: "0000 0000", "aria-describedby": "pair-help" });
    const allow = h("button", { type: "submit", class: "button primary", text: w("browserAllow") });
    const forget = h("button", { type: "button", class: "button", text: w("browserForget") });
    const status = h("span", { class: "muted small", role: "status" });
    const form = h("form", { class: "name-row" }, h("span", {}, h("label", { for: input.id }, h("strong", { text: w("browserCode") })), h("span", { id: "pair-help", class: "muted", text: w("browserAccess") })), h("span", { class: "name-field" }, input, allow, forget), status);
    $("remote-title").closest("section")?.before(h("section", { class: "settings-block", "aria-labelledby": "pair-title" }, h("header", { class: "settings-head" }, h("h2", { id: "pair-title", text: w("browserTitle") })), form));
    async function submit(clear) {
        if (allow.disabled || (clear && !confirm(w("browserConfirm"))))
            return;
        allow.disabled = forget.disabled = true;
        status.textContent = "";
        try {
            const result = await browserAccess(clear ? { op: "forget" } : { op: "approve", code: input.value.replace(" ", "") });
            if (result?.ok !== true) {
                status.textContent = w("browserInvalid");
                input.select();
                return;
            }
            if (clear)
                remember("");
            input.value = "";
            status.textContent = w(clear ? "browserForgot" : "browserPaired");
        }
        catch {
            status.textContent = w("browserError");
        }
        finally {
            allow.disabled = forget.disabled = false;
        }
    }
    form.onsubmit = (e) => { e.preventDefault(); void submit(false); };
    forget.onclick = () => void submit(true);
}
