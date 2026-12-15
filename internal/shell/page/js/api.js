// The shell's API: the token, authorised requests, and Server-Sent Events read
// from a fetch (EventSource cannot POST or send headers).
const TOKEN_KEY = "webapps-shell-token";
/** Remove the launch credential before any network request. Keep the app or offer to open. */
export async function takeToken() {
    const params = new URLSearchParams(location.hash.slice(1));
    const launch = params.get("launch");
    const fresh = params.get("token");
    if (launch || fresh) {
        params.delete("launch");
        params.delete("token");
        const rest = params.toString();
        history.replaceState(null, "", location.pathname + location.search + (rest ? "#" + rest : ""));
        if (launch) {
            try {
                const res = await fetch("/shell/launch", {
                    method: "POST", redirect: "error", cache: "no-store", headers: { Authorization: "Bearer " + launch },
                });
                if (!res.ok)
                    return "";
                const got = await res.json();
                if (!isRecord(got) || !text(got.token))
                    return "";
                useToken(text(got.token));
            }
            catch {
                return "";
            }
        }
        else if (fresh)
            useToken(fresh);
    }
    return sessionStorage.getItem(TOKEN_KEY) || "";
}
// A tab the person opens from this one (Cmd or Ctrl and click, the browser's
// "Open in new tab") starts without the token: the fragment that brought it
// here is gone, and a new tab has a session of its own. It asks the shell's
// other tabs in this browser for it, over a channel only this origin's pages
// share (no app's page, each on an origin of its own, can hear it), and keeps
// it for its own session as the first tab did.
const PEERS = "webapps-shell-token";
/** Answers the shell's other tabs that ask for the token, while this one holds it. */
export function answerPeers() {
    if (typeof BroadcastChannel === "undefined")
        return;
    const ch = new BroadcastChannel(PEERS);
    ch.onmessage = (e) => {
        const held = token();
        if (isRecord(e.data) && e.data["ask"] === true && held)
            ch.postMessage({ token: held });
    };
}
/** The token from another tab of the shell, or "" when none answers within `wait` ms. */
export function askPeers(wait = 500) {
    if (typeof BroadcastChannel === "undefined")
        return Promise.resolve("");
    return new Promise((resolve) => {
        const ch = new BroadcastChannel(PEERS);
        const done = (tok) => {
            clearTimeout(timer);
            ch.close();
            if (tok)
                sessionStorage.setItem(TOKEN_KEY, tok);
            resolve(tok);
        };
        const timer = setTimeout(() => done(""), wait);
        ch.onmessage = (e) => {
            if (isRecord(e.data) && typeof e.data["token"] === "string" && e.data["token"])
                done(e.data["token"]);
        };
        ch.postMessage({ ask: true });
    });
}
/** Keeps tok as this tab's token: a device's, which its home gives its own page alone (/shell/seat). */
export function useToken(tok) {
    sessionStorage.setItem(TOKEN_KEY, tok);
}
export function token() {
    return sessionStorage.getItem(TOKEN_KEY) || "";
}
export function forgetToken() {
    sessionStorage.removeItem(TOKEN_KEY);
}
/** Thrown for a non-2xx answer; `status` is the HTTP status. */
export class ApiError extends Error {
    status;
    constructor(status, message) {
        super(message);
        this.status = status;
    }
}
/** The HTTP status of an ApiError, 0 for anything else thrown. */
export function errorStatus(err) {
    return err instanceof ApiError ? err.status : 0;
}
/** What went wrong, in words, whatever was thrown. */
export function errorMessage(err) {
    return err instanceof Error ? err.message : String(err);
}
/** A JSON object: not null, not an array. */
export function isRecord(v) {
    return typeof v === "object" && v !== null && !Array.isArray(v);
}
/** A string, or "" for anything else. */
export function text(v) {
    return typeof v === "string" ? v : "";
}
// The shell's API sends the shapes its Go types declare (internal/shell,
// internal/gates and internal/graph). Once an answer is known to be the object
// or the list it should be, listIn and objectOf read it as that type.
/** The list at got[key] (got itself, with no key), or [] when there is none. */
export function listIn(got, key) {
    let list = got;
    if (key !== undefined)
        list = isRecord(got) ? got[key] : undefined;
    return Array.isArray(list) ? list : [];
}
/** got as the object T, or null when it is no object. */
export function objectOf(got) {
    return isRecord(got) ? got : null;
}
/** Bind a grant to the installations that were shown when the person chose the apps. */
export function installationsOf(apps, chosen) {
    const selected = new Set(chosen);
    return Object.fromEntries(apps.flatMap((a) => selected.has(a.id) && a.installation ? [[a.id, a.installation]] : []));
}
const unauthorisedListeners = new Set();
export function onUnauthorised(fn) {
    unauthorisedListeners.add(fn);
}
function headers(extra = {}) {
    return { Authorization: "Bearer " + token(), ...extra };
}
async function failure(res) {
    let message = res.status + " " + res.statusText;
    try {
        const body = await res.text();
        if (body) {
            try {
                const parsed = JSON.parse(body);
                message = isRecord(parsed) ? parsed.error || parsed.message || body : body;
            }
            catch {
                message = body;
            }
        }
    }
    catch {
        // keep the status line
    }
    if (res.status === 401)
        unauthorisedListeners.forEach((fn) => fn());
    return new ApiError(res.status, String(message).trim());
}
/** The request a call sends: its method, headers and JSON body. */
function request(method, body, signal, extra) {
    const init = { method, headers: headers(extra), cache: "no-store", redirect: "error" };
    if (signal)
        init.signal = signal;
    if (body !== undefined) {
        init.headers["Content-Type"] = "application/json";
        init.body = JSON.stringify(body);
    }
    return init;
}
/** GET or POST JSON; resolves to the parsed body (or null for an empty one). */
export async function api(path, { method = "GET", body, signal, installation } = {}) {
    const check = installation === undefined ? undefined : { "X-WebApps-Installation": installation };
    const res = await fetch(path, request(method, body, signal, check));
    if (!res.ok)
        throw await failure(res);
    const answer = await res.text();
    return answer ? JSON.parse(answer) : null;
}
/**
 * Opens an event stream (POST with a JSON body, or GET without one) and calls
 * onEvent({event, id, data}) for each event, data parsed as JSON when it is.
 * Resolves when the stream ends.
 */
export async function stream(path, { body, signal, onEvent }) {
    const init = request(body === undefined ? "GET" : "POST", body, signal, { Accept: "text/event-stream" });
    const res = await fetch(path, init);
    if (!res.ok)
        throw await failure(res);
    if (!res.body)
        throw new ApiError(0, "The answer has no body to read.");
    const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
    let buffer = "";
    let event = { event: "message", id: "", data: [] };
    const dispatch = () => {
        if (event.data.length) {
            const raw = event.data.join("\n");
            let data = raw;
            try {
                data = JSON.parse(raw);
            }
            catch {
                // plain text data
            }
            onEvent({ event: event.event, id: event.id, data });
        }
        event = { event: "message", id: "", data: [] };
    };
    for (;;) {
        const { value, done } = await reader.read();
        if (done)
            break;
        buffer += value;
        let nl;
        while ((nl = buffer.search(/\r\n|\r|\n/)) !== -1) {
            if (buffer[nl] === "\r" && nl === buffer.length - 1)
                break; // a \n may follow in the next chunk
            const line = buffer.slice(0, nl);
            buffer = buffer.slice(nl + (buffer.startsWith("\r\n", nl) ? 2 : 1));
            if (line === "") {
                dispatch();
                continue;
            }
            if (line.startsWith(":"))
                continue; // a comment, often a keep-alive
            const colon = line.indexOf(":");
            const field = colon === -1 ? line : line.slice(0, colon);
            let val = colon === -1 ? "" : line.slice(colon + 1);
            if (val.startsWith(" "))
                val = val.slice(1);
            if (field === "event")
                event.event = val;
            else if (field === "data")
                event.data.push(val);
            else if (field === "id")
                event.id = val;
        }
    }
    dispatch();
}
