// A chronological view of the runtime's display records. Only the shell can
// supply these records. All their strings, including filenames, are text.
import { isRecord, text } from "./api.js";
import { h } from "./dom.js";
import { w } from "./words.js";
const rows = (v) => Array.isArray(v) ? v.filter(isRecord) : [];
export function childCount(count) {
    return count === 1 ? w("oneAgentRunning") : w("agentsRunning", String(count));
}
export function elapsed(ms) {
    const seconds = Math.floor(Math.max(0, ms) / 1000);
    return Math.floor(seconds / 60) + ":" + String(seconds % 60).padStart(2, "0");
}
export function progressLabel(p, agent) {
    if (p.event === "display_limit")
        return w("stepLimit");
    if (p.event === "helper")
        return agent + " · " + w("helper");
    if (p.kind === "network")
        return text(p.name);
    if (p.kind === "plan")
        return w("stepPlan");
    if (p.kind === "error")
        return w("stepFailed");
    switch (p.name) {
        case "command_execution":
        case "Bash": return w("stepCommand");
        case "file_change": return w("stepFiles");
        case "read_app": return w("stepRead");
        case "deploy_app": return w("stepSave");
        case "list_apps": return w("stepList");
        case "web_search": return w("stepSearch");
        case "private_command": return w("stepBlocked");
        case "retry":
        case "api_retry": return w("stepRetry");
        case "collab_tool_call":
        case "task_started":
        case "task_progress":
        case "task_notification": return w(isRecord(p.details) && p.details.agent ? "stepAgent" : "stepTask");
        case "warning": return w("stepWarning");
        case "model_metadata_fallback": return w("stepFallback");
        case "AskUserQuestion":
        case "ask_user": return w("questionForYou");
        case "thread.started": return w("stepContext");
        case "turn.started":
        case "init": return agent;
        default: return text(p.name).replaceAll("_", " ") || text(p.event) || w("stepUpdate");
    }
}
/** Render the entire record on demand, even when its primary fields also appear inline. */
export function eventDetails(value, title = w("stepDetails")) {
    const details = h("details", { class: "event-detail" }, h("summary", { text: title }));
    details.ontoggle = () => {
        if (details.open && !details.querySelector("pre")) {
            details.append(h("pre", { tabindex: 0, text: JSON.stringify(value, null, 2) }));
        }
    };
    return details;
}
function duration(d) {
    if (typeof d.duration_ms === "number")
        return elapsed(d.duration_ms);
    if (typeof d.elapsed_time_seconds === "number")
        return elapsed(d.elapsed_time_seconds * 1000);
    return "";
}
export function progressRow(p, agent, start) {
    const d = { ...(isRecord(start?.details) && start.details), ...(isRecord(p.details) && p.details) };
    const failed = p.state === "failed";
    const state = p.state === "stopped" ? w("stopped") : failed ? w("stepFailed") : p.state === "completed" ? w("stepDone") :
        p.state === "started" ? w("stepStarted") : w("stepUpdate");
    const label = progressLabel(p, agent);
    // The status line already announces ordinary updates. Keep transcripts
    // navigable without reading tool output aloud as it streams in.
    const row = h("div", { class: "progress-row" + (failed ? " failed" : ""),
        "aria-live": failed || p.kind === "network" || p.event === "done" ? null : "off",
        dataset: { state: text(p.state), kind: text(p.kind) } });
    const details = eventDetails(start ? [start, p] : p);
    const values = [text(d.model), text(d.status), p.kind !== "network" && (text(d.app) || text(d.name)),
        text(d.tool), duration(d)].filter(Boolean);
    const summary = details.querySelector("summary");
    summary.title = w("stepDetails");
    summary.replaceChildren(h("strong", { text: label }));
    if (label !== state && p.state !== "updated" && p.name !== "thread.started" && p.kind !== "network") {
        summary.append(h("span", { text: state }));
    }
    if (d.agent && typeof p.activeAgents === "number" && p.activeAgents > 0) {
        summary.append(h("span", { text: childCount(p.activeAgents) }));
    }
    if (values.length)
        summary.append(h("span", { text: values.join(" · ") }));
    row.append(details);
    if (p.event === "helper" && failed)
        row.append(h("p", { text: w("helperFailure") }));
    if (text(p.text))
        row.append(h("p", { text: text(p.text) }));
    for (const key of ["command", "query", "path", "note"]) {
        if (text(d[key]))
            row.append(h("pre", { text: text(d[key]) }));
    }
    const output = text(d.output);
    if (output) {
        const pre = h("pre", { text: output });
        row.append(p.name === "deploy_app" || p.name === "read_app" || output.length > 300 || output.split("\n", 5).length > 4
            ? h("details", { class: "event-detail" }, h("summary", { text: w("stepOutput") }), pre) : pre);
    }
    const files = [...rows(d.changes), ...rows(d.files)];
    for (const f of files) {
        if (text(f.path))
            row.append(h("code", { text: [text(f.kind), text(f.path)].filter(Boolean).join(" · ") }));
    }
    if (Array.isArray(d.items)) {
        row.append(h("ul", { role: "list" }, rows(d.items).map((item) => h("li", {}, h("span", { role: "img", text: item.completed ? "✓" : "○", "aria-label": item.completed ? w("stepDone") : w("stepStarted") }), text(item.text)))));
    }
    const withheld = (obj) => Object.keys(obj).some((k) => k.startsWith("private_") && obj[k] === true);
    if (withheld(d) || files.some(withheld))
        row.append(h("small", { text: w(d.private_details ? "stepLimit" : "stepPrivate") }));
    return row;
}
/** Show a tool's result on the step that started it. Keep both events and
 * never replace a detail disclosure the person is already reading. */
export class Timeline {
    open = new Map();
    reset() { this.open.clear(); }
    append(list, before, p, agent) {
        const key = p.kind === "tool" ? text(p.id) : "";
        if (p.event === "helper")
            this.reset();
        if (key && (p.state === "completed" || p.state === "failed")) {
            const start = this.open.get(key);
            this.open.delete(key);
            if (start && start.step.name === p.name && !start.row.querySelector("[open], :focus")) {
                // A question or approval can have completed while the tool waited.
                // Keep its receipt before the result, including after a reload.
                start.row.remove();
                list.insertBefore(progressRow(p, agent, start.step), before);
                return;
            }
        }
        const row = list.insertBefore(progressRow(p, agent), before);
        if (key && p.state === "started")
            this.open.set(key, { step: p, row });
    }
}
