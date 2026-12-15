// Local app mounts. The shell still decides what the authenticated app owns,
// what it may import and which calls need a person's approval.
import { connect as rooms } from "./rooms.js";
import { connect as wires } from "./wires.js";
function component(value) {
    return typeof value === "string" && !!value && value !== "." && value !== ".." && !/[/\\\0]/.test(value);
}
/** Open mounts by their app-local aliases. HTTP operations return Response,
 * including the document's ETag, 412 conflicts and a turn's event stream. */
export function resources(token, mounts) {
    const origin = location.origin;
    const app = /^http:\/\/([a-z0-9][a-z0-9-]{0,62})(?:\.[a-z0-9-]+)?\.localhost(?::\d+)?$/.exec(origin)?.[1];
    if (!app || typeof token !== "string" || !token || /\s/.test(token))
        throw new Error("local app token required");
    const controller = new AbortController();
    const { signal } = controller;
    function active() {
        signal.throwIfAborted();
        if (location.origin !== origin)
            throw new Error("app origin changed");
    }
    function request(path, method = "GET", body = null, headers = {}) {
        active();
        return fetch(origin + path, {
            method, body, signal, mode: "same-origin", credentials: "omit", redirect: "error", referrerPolicy: "strict-origin",
            headers: { Authorization: "Bearer " + token, ...headers },
        });
    }
    // Share concurrent opens. A failed connection may be retried, and a
    // connection that finishes after close is immediately released.
    function connection(start, close) {
        let pending;
        return () => pending ??= start().then(client => {
            if (signal.aborted) {
                close(client);
                signal.throwIfAborted();
            }
            signal.addEventListener("abort", () => close(client), { once: true });
            return client;
        }, err => {
            pending = undefined;
            throw err;
        });
    }
    const bindings = [];
    const subjects = connection(() => wires(token, bindings), client => client.close());
    const json = { "Content-Type": "application/json" };
    function document() {
        const path = "/shell/apps/" + app + "/state";
        return {
            read: () => request(path),
            write(value, etag) {
                const body = JSON.stringify(value);
                if (body === undefined || typeof etag !== "string" || !etag)
                    throw new Error("document and ETag required");
                return request(path, "PUT", body, { ...json, "If-Match": etag });
            },
        };
    }
    function folder(name) {
        if (!component(name) || [...name].length > 128)
            throw new Error("invalid folder name");
        const root = "/shell/folders/" + app + "/" + encodeURIComponent(name);
        const file = (op, path) => {
            if (!(op === "list" && path === "") && !path.split("/").every(component))
                throw new Error("invalid folder path");
            return root + "?" + new URLSearchParams({ op, path });
        };
        return {
            list: (path = "") => request(file("list", path)),
            read: (path) => request(file("read", path)),
            write: (path, data) => request(file("write", path), "POST", data),
            mkdir: (path) => request(file("mkdir", path), "POST"),
            remove: () => request(root, "DELETE"),
        };
    }
    function subject(target) {
        const binding = { name: target.name };
        if (target.export !== undefined)
            binding.export = target.export;
        if (target.from !== undefined)
            binding.from = target.from;
        if (target.resource !== undefined)
            binding.resource = target.resource;
        const id = bindings.push(binding);
        return async () => {
            const client = await subjects();
            return {
                read: () => client.read(id),
                send(bytes, flags) {
                    if (binding.from || /[*>]/.test(binding.name))
                        throw new Error("read-only subject");
                    return client.send(id, bytes, flags);
                },
            };
        };
    }
    function agent(tool, instance) {
        if (typeof tool !== "string" || !tool)
            throw new Error("tool name required");
        if (instance !== undefined && (typeof instance !== "string" || !instance))
            throw new Error("invalid connector instance");
        return {
            turn(runtime, prompt) {
                if ((runtime !== "claude-code" && runtime !== "codex") || typeof prompt !== "string" || !prompt.trim()) {
                    throw new Error("runtime and prompt required");
                }
                const body = JSON.stringify({ app, runtime, prompt, tools: [{ name: tool, instance, mode: "ask" }] });
                return request("/shell/turns", "POST", body, { ...json, Accept: "text/event-stream" });
            },
        };
    }
    const table = new Map();
    for (const [name, target] of Object.entries(mounts)) {
        switch (target.kind) {
            case "document":
                table.set(name, document);
                break;
            case "room":
                table.set(name, connection(rooms, client => client.end()));
                break;
            case "subject":
                table.set(name, subject(target));
                break;
            case "folder":
                table.set(name, folder.bind(null, target.folder));
                break;
            case "service":
            case "graph":
                table.set(name, agent.bind(null, target.tool, target.instance));
                break;
            default: throw new Error("unknown mount type");
        }
    }
    return {
        async open(name) {
            active();
            const open = table.get(name);
            if (!open)
                throw new Error("unknown mount");
            return await open();
        },
        close() { controller.abort(); },
    };
}
