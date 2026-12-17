// Claude Code asks once per operation. The preview uses only the server's
// redacted input. Neither the preview nor the full details are sent back.
import { exactReviewNumbers, isRecord, text } from "./api.js";
import { h, timeEl } from "./dom.js";
import { w } from "./words.js";
// The previous UI saved its built-in tool decisions as plain notes.
const previous = new Map(["Read", "Write", "Edit", "Bash"].flatMap((tool) => [
    [w("allowed", tool), true], [w("denied", tool), false],
]));
export function previousDecision(note) {
    return previous.get(note);
}
const file = (name) => h("code", { class: "ask-path", dir: "ltr", text: name });
/** Tabbing between several pending requests must identify what each button decides. */
export function describeActions(card, id) {
    const context = card.querySelectorAll(".ask-title, .ask-path, .ask-command, .network-review > p, legend");
    const ids = Array.from(context, (el, i) => el.id ||= id + "-" + i);
    if (!ids.length)
        return;
    for (const button of card.querySelectorAll(".ask-actions button"))
        button.setAttribute("aria-describedby", ids.join(" "));
}
/** This is a persistent change to one app, distinct from allowing one invocation. */
export function networkCard(input, submit) {
    const args = isRecord(input) ? input : {};
    const app = text(args.app);
    const grants = Array.isArray(args.addresses) ? args.addresses : [];
    const valid = app && Array.isArray(args.addresses) && grants.every((g) => isRecord(g) && text(g.host) && (g.method === "GET" || g.method === "POST"));
    const title = w("networkReview", app);
    return h("section", { class: "ask-card network-review", tabindex: -1, "aria-label": title }, h("p", { class: "ask-title", text: title }), valid ? h("p", { text: w(grants.length ? "networkHelp" : "networkRemove") }) : reviewInput("", input), valid && grants.map((g) => file(g.method + "  https://" + g.host)), h("div", { class: "ask-actions" }, valid && h("button", { type: "button", class: "button primary", text: w("networkApprove"), onclick: () => submit(true) }), h("button", { type: "button", class: "button", text: w("deny"), onclick: () => submit(false) })));
}
export function permissionTitle(agent, tool) {
    const title = h("p", { class: "ask-title" });
    let action;
    switch (tool) {
        case "Bash":
            action = w("askRun");
            break;
        case "Read":
        case "mcp__webapps__read_app":
            action = w("askRead");
            break;
        case "Write":
            action = w("askWrite");
            break;
        case "Edit":
            action = w("askEdit");
            break;
        case "mcp__webapps__deploy_app":
            action = w("askDeploy");
            break;
        case "mcp__webapps__ask_user":
            action = w("askClarify");
            break;
        default:
            title.textContent = w("wantsToUse", agent).replace("{tool}", () => tool);
            return title;
    }
    const source = tool.startsWith("mcp__webapps__") ? "WebApps" : tool;
    title.append(h("span", { class: "muted small", text: agent + " · " + source }), action);
    return title;
}
/** Only shorten familiar requests. Extra options must be visible for review. */
function preview(tool, input) {
    if (!isRecord(input))
        return [];
    const only = (...keys) => Object.keys(input).every((k) => keys.includes(k));
    switch (tool) {
        case "Bash": {
            if (!text(input.command))
                break;
            const parts = [];
            const reason = text(input.description);
            if (reason)
                parts.push(h("p", { class: "muted", text: reason }));
            parts.push(h("pre", { class: "ask-command", dir: "ltr", tabindex: 0, text: text(input.command) }));
            if (input.timeout !== undefined) {
                const ms = input.timeout;
                if (typeof ms !== "number" || !Number.isSafeInteger(ms))
                    break;
                parts.push(h("span", { class: "muted small", text: w("askTimeout", ms % 1000 ? ms + " ms" : ms / 1000 + " s") }));
            }
            return parts;
        }
        case "Read":
        case "Write":
        case "Edit":
            if (!text(input.file_path))
                break;
            if (tool === "Read" && only("file_path") ||
                tool === "Write" && only("file_path", "content") ||
                tool === "Edit" && only("file_path", "old_string", "new_string", "replace_all") && !input.replace_all) {
                return [file(text(input.file_path))];
            }
            break;
        case "mcp__webapps__ask_user":
            if (text(input.question) && only("question", "options", "multiple"))
                return [h("p", { text: text(input.question) })];
            break;
        case "mcp__webapps__read_app":
            if (text(input.app) && only("app", "path")) {
                return [file([text(input.app), text(input.path)].filter(Boolean).join(" / "))];
            }
            break;
        case "mcp__webapps__deploy_app": {
            const target = text(input.app) || text(input.name);
            if (!target || !only("app", "name", "files", "remove", "note") ||
                !Array.isArray(input.files) || !input.files.length || input.files.length > 32 ||
                (input.remove !== undefined && (!Array.isArray(input.remove) || input.remove.length)))
                break;
            const paths = input.files.map((item) => isRecord(item) ? text(item.path) : "");
            if (paths.every(Boolean))
                return [h("bdi", { text: target }), ...paths.map(file)];
        }
    }
    return [];
}
export function reviewInput(tool, input) {
    const json = JSON.stringify(input, null, 2);
    if (!json)
        return [];
    const raw = h("pre", { class: "ask-detail", tabindex: 0, text: json });
    const fields = preview(tool, input);
    const extra = tool === "Bash" && isRecord(input) && Object.keys(input).some((k) => !["command", "description", "timeout"].includes(k));
    const review = fields.length ? [...fields, h("details", { class: "exact", open: extra }, h("summary", { text: w("askDetails") }), tool.startsWith("mcp__") && h("code", { text: tool }), raw)] : [raw];
    if (!exactReviewNumbers)
        review.unshift(h("p", { class: "error-line", role: "alert", text: w("reviewNumbers") }));
    return review;
}
/** Group adjacent decisions without changing the append-only conversation. */
export function appendDecision(list, before, message, at, allowed) {
    let previous = before ? before.previousElementSibling : list.lastElementChild;
    while (previous?.matches('.progress-row[data-kind="tool"]'))
        previous = previous.previousElementSibling;
    const group = previous instanceof HTMLDetailsElement && previous.classList.contains("ask-history")
        ? previous
        : list.insertBefore(h("details", { class: "ask-history" }, h("summary"), h("ol")), before);
    const rows = group.querySelector("ol");
    rows.append(h("li", {}, h("span", { text: message }), timeEl(at)));
    const denied = Number(group.dataset.denied ?? 0) + Number(!allowed);
    group.dataset.denied = String(denied);
    const permitted = rows.childElementCount - denied;
    group.querySelector("summary").textContent = [
        permitted && w("askAllowed", String(permitted)), denied && w("askDenied", String(denied)),
    ].filter(Boolean).join(" · ");
}
