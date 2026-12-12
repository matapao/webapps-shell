// A view of MCP Apps (text/html;profile=mcp-app) that a tool's result came with, shown where the person reads it, as
// the extension's host: in a frame sandboxed to no origin of its own, with the extension's default Content Security
// Policy, spoken to over postMessage in JSON-RPC as the extension says (ui/initialize, then the tool's input and
// result; the view may call tools, open a link or say something in the chat). WebApps adds nothing to the view.
import { api, errorMessage } from "./api.js";
import { h } from "./dom.js";
const PROTOCOL = "2026-01-26";
// The extension's default when a view declares no CSP: nothing reached, its own inline script and style alone.
const CSP = "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
    "media-src 'self' data:; connect-src 'none'; object-src 'none'";
/** The view's document with the policy at its head, where a browser takes it. */
function withPolicy(html) {
    const meta = `<meta http-equiv="Content-Security-Policy" content="${CSP}">`;
    const head = /<head[^>]*>/i.exec(html);
    if (head)
        return html.slice(0, head.index + head[0].length) + meta + html.slice(head.index + head[0].length);
    const root = /<html[^>]*>/i.exec(html);
    if (root)
        return html.slice(0, root.index + root[0].length) + "<head>" + meta + "</head>" + html.slice(root.index + root[0].length);
    return meta + html;
}
/** The view in its frame; say is given what the view says in the chat as the person. */
export function viewFrame(v, say) {
    const frame = h("iframe", { class: "app-view", sandbox: "allow-scripts", title: v.title || v.tool });
    frame.srcdoc = withPolicy(v.html);
    const post = (m) => frame.contentWindow?.postMessage({ jsonrpc: "2.0", ...m }, "*");
    const reply = (id, result) => post({ id, result });
    const fail = (id, message, code = -32603) => post({ id, error: { code, message } });
    const onMessage = (e) => {
        if (!frame.isConnected) {
            window.removeEventListener("message", onMessage);
            return;
        }
        if (e.source !== frame.contentWindow || !e.data || typeof e.data !== "object")
            return;
        const m = e.data;
        if (m.jsonrpc !== "2.0" || typeof m.method !== "string")
            return;
        const p = m.params ?? {};
        const id = m.id;
        switch (m.method) {
            case "ui/initialize":
                if (id === undefined)
                    return;
                reply(id, {
                    protocolVersion: PROTOCOL,
                    hostInfo: { name: "WebApps", version: "1" },
                    hostCapabilities: { serverTools: {}, openLinks: {}, message: { text: {} } },
                    hostContext: {
                        theme: matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light",
                        displayMode: "inline", availableDisplayModes: ["inline"], locale: navigator.language,
                        toolInfo: { tool: { name: v.tool } },
                    },
                });
                return;
            case "ui/notifications/initialized":
                // Nothing goes to the view before it says it is ready.
                post({ method: "ui/notifications/tool-input", params: { arguments: v.input } });
                post({ method: "ui/notifications/tool-result", params: v.result ?? { content: [] } });
                return;
            case "ui/notifications/size-changed": {
                const height = Number(p.height);
                if (height > 0)
                    frame.style.height = Math.min(Math.ceil(height), 2000) + "px";
                return;
            }
            case "tools/call":
                if (id === undefined)
                    return;
                api("/shell/offers/call", { method: "POST", body: { name: p.name, arguments: p.arguments ?? {} } })
                    .then((res) => reply(id, res), (err) => fail(id, errorMessage(err)));
                return;
            case "ui/open-link": {
                if (id === undefined)
                    return;
                const url = typeof p.url === "string" ? p.url : "";
                if (/^https?:\/\//i.test(url))
                    window.open(url, "_blank", "noopener");
                reply(id, {});
                return;
            }
            case "ui/message": {
                if (id === undefined)
                    return;
                const c = p.content;
                const parts = Array.isArray(c) ? c : c ? [c] : [];
                const text = parts.filter((x) => x.type === "text").map((x) => x.text ?? "").join("\n");
                if (text && say)
                    say(text);
                reply(id, {});
                return;
            }
            case "ui/request-display-mode":
                if (id !== undefined)
                    reply(id, { mode: "inline" });
                return;
            case "ping":
            case "ui/update-model-context":
                if (id !== undefined)
                    reply(id, {});
                return;
            default:
                if (id !== undefined)
                    fail(id, "WebApps doesn't do " + m.method, -32601);
        }
    };
    window.addEventListener("message", onMessage);
    return frame;
}
