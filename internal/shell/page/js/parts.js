// The parts of WebApps the person can do without, in the settings: Creator, and the agents on this computer
// that may work here. WebApps installs no agent, so one that isn't here, or isn't signed in, can't be turned on.
import { api, errorMessage, isRecord, listIn } from "./api.js";
import { byId as $, h, withCode } from "./dom.js";
import { w } from "./words.js";
/** The parts as the shell told them, or none. */
export function partsIn(got) {
    const p = isRecord(got) && isRecord(got.parts) ? got.parts : {};
    return { creator: p.creator === true, agents: Array.isArray(p.agents) && p.agents.length > 0 };
}
/** Their switches. What it returns reads them again, as the settings show. */
export function setupParts(now, changed) {
    const error = $("parts-error");
    const rows = $("parts");
    let request = 0;
    const change = async (body) => {
        error.hidden = true;
        for (const input of rows.querySelectorAll("input"))
            input.disabled = true;
        try {
            changed(partsIn({ parts: await api("/shell/parts", { method: "PUT", body }) }));
        }
        catch (err) {
            error.textContent = errorMessage(err);
            error.hidden = false;
        }
        await show();
    };
    const row = (id, on, usable, name, about, body) => {
        const input = h("input", { type: "checkbox", role: "switch", id, checked: on, disabled: !usable, "aria-describedby": id + "-about" });
        input.onchange = () => void change(body(input.checked));
        return h("label", { class: "switch-row" + (usable ? "" : " disabled") }, input, h("span", {}, h("strong", { text: name }), h("span", { class: "muted", id: id + "-about" }, about)));
    };
    async function show() {
        const mine = ++request;
        let agents = [];
        try {
            agents = listIn(await api("/shell/runtimes"), "runtimes");
        }
        catch (err) {
            if (mine !== request)
                return;
            error.textContent = w("agentsError") + errorMessage(err);
            error.hidden = false;
        }
        if (mine !== request)
            return;
        const focused = rows.contains(document.activeElement) ? document.activeElement?.id : "";
        rows.replaceChildren(row("part-creator", now().creator, true, w("creator"), [w("partCreator")], (creator) => ({ creator })), ...agents.map((a) => row("part-" + a.runtime, a.on === true, a.on === true || (a.installed && a.signedIn), a.name, !a.installed ? [w("partMissing", a.name)] : !a.signedIn ? withCode(w("partSignIn", a.name), a.login) : [w("partAgent", a.name)], (on) => ({ agents: { [a.runtime]: on } }))));
        if (focused)
            document.getElementById(focused)?.focus({ preventScroll: true });
    }
    return () => {
        error.hidden = true;
        return show();
    };
}
