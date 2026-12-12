// What an app's page imports, as `import { offer } from "/.webapps/offers.js"`, to do what its app offers agents
// (app.json "offers") while it is open: here, or on another device. Each call comes with the arguments an agent gave
// it, as the tool's inputSchema says, and what the handler returns is the tool's result: text as it is, anything else
// as JSON (an object is its structured content too). A thrown error is the tool's error. It knows no app: what a tool
// does is the app's.
const PATH = "/.webapps/offers";
const handlers = new Map();
let source = null;
/** Do the offer of that name while this page is open; the function returned stops it. */
export function offer(name, handler) {
    handlers.set(name, handler);
    if (!source) {
        source = new EventSource(PATH);
        source.addEventListener("call", (e) => {
            void answer(JSON.parse(e.data));
        });
    }
    return () => {
        if (handlers.get(name) === handler)
            handlers.delete(name);
    };
}
async function answer(call) {
    var _a, _b;
    const handler = handlers.get(call.offer);
    let body;
    if (!handler)
        body = { id: call.id, error: "This page doesn't do " + call.offer + " now." };
    else {
        try {
            body = { id: call.id, result: (_b = (await handler((_a = call.arguments) !== null && _a !== void 0 ? _a : {}))) !== null && _b !== void 0 ? _b : null };
        }
        catch (err) {
            body = { id: call.id, error: err instanceof Error ? err.message : String(err) };
        }
    }
    await fetch(PATH, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
}
