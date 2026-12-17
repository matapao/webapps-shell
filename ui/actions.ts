// A page offers only the operations its developer wires to the same handlers as its controls.
// This module is also served on the app's origin. No DOM selectors, tokens or shell APIs cross the port.
export interface Action {
  name: string;
  description: string;
  fields: string[];
}

export type Arguments = Record<string, string>;
export type Operation = Action & { run: (input: Arguments) => Promise<unknown> };

// Keep page actions distinct from tool names reserved by the shell (work.go).
const reserved = new Set(["permission", "ask_user", "review_network", "graph_result", "read_app", "deploy_app",
  "app_api", "list_apps", "install_app", "list_connectors", "add_connector"]);
const valid = (s: unknown): s is string => typeof s === "string" && /^[a-z][a-z0-9_]{0,47}$/.test(s) &&
  s !== "constructor" && s !== "prototype";
const plain = (v: unknown): v is Record<string, unknown> => !!v && typeof v === "object" &&
  (Object.getPrototypeOf(v) === Object.prototype || Object.getPrototypeOf(v) === null);

// Reject credential-shaped fields and values before showing a proposal or a result.
// An app handler is still responsible for returning only the data it describes.
const privateField = /authorization|password|passwd|secret|token|api[_-]?key|private[_-]?key|cookie|credential/i;
const privateAssignment = new RegExp("(?:" + privateField.source + ")['\"]?\\s*[:=]\\s*\\S", "i");
const privateText = /bearer\s+[^\s",]+|\/\/[^\s/@?#]+@|sk-[a-z0-9_-]{16,}|-----BEGIN [A-Z ]*PRIVATE KEY-----|ghp_[a-z0-9]{30,}|AKIA[0-9A-Z]{16}|xox[abp]-[a-z0-9-]{10,}/i;

// Match textutil.RedactBasic. Even a plain word may encode a user:password pair.
function basicAuth(text: string): boolean {
  for (const match of text.matchAll(/\b(?:basic\s+)+([^\s",]+)/gi)) {
    const word = match[1]!.replace(/[.!?;)']+$/, "");
    if (!/^[A-Za-z][a-z]{0,29}$/.test(word)) return true;
    // Decode the complete bytes even if the final base64 group is truncated.
    if (atob(word.length % 4 === 1 ? word.slice(0, -1) : word).includes(":")) return true;
  }
  return false;
}

export function reviewable(value: unknown, depth = 0): boolean {
  if (depth > 24) return false;
  if (typeof value === "string") {
    if (privateText.test(value) || privateAssignment.test(value) || basicAuth(value)) return false;
    if (!/^\s*[\[{"]/.test(value)) return true;
    let decoded: unknown;
    try { decoded = JSON.parse(value); } catch { return true; }
    return reviewable(decoded, depth + 1);
  }
  if (!value || typeof value !== "object") return true;
  return Object.entries(value).every(([key, v]) => !privateField.test(key) && reviewable(v, depth + 1));
}

/** Keep the schema small enough to present as a normal form. Every field is required. */
export function definitions(rows: unknown): Action[] {
  const names = new Set<string>();
  if (!Array.isArray(rows) || rows.length === 0 || rows.length > 64) throw new Error("Invalid action list");
  return Array.from(rows, (row: Partial<Action>) => {
    if (!plain(row) || Object.keys(row).length !== 3 || !valid(row.name) || reserved.has(row.name) ||
        names.has(row.name) || privateField.test(row.name) || !reviewable(row.description) || typeof row.description !== "string" || !row.description.trim() ||
        row.description.length > 400 || /[\p{Cc}\p{Bidi_Control}\u200b\u2028\u2029]/u.test(row.description) ||
        !Array.isArray(row.fields) || row.fields.length > 12 || ![...row.fields].every((key) => valid(key) && !privateField.test(key)) ||
        new Set(row.fields).size !== row.fields.length) {
      throw new Error("Invalid action");
    }
    names.add(row.name);
    return { name: row.name, description: row.description, fields: [...row.fields] };
  });
}

export function validInput(action: Action, args: unknown): args is Arguments {
  if (!plain(args) || Object.keys(args).length !== action.fields.length) return false;
  return action.fields.every((key) => Object.hasOwn(args, key) && typeof args[key] === "string" &&
    args[key].length <= 16384 && !/[\u0000-\u0008\u000b-\u001f\u007f-\u009f\p{Bidi_Control}]/u.test(args[key]));
}

/** One dispatcher for a form and for a reviewed request. No lookup on the window or on an object prototype. */
export function registry(operations: readonly Operation[]) {
  const actions = definitions(operations.map(({ name, description, fields }) => ({ name, description, fields })));
  if (operations.some(({ run }) => typeof run !== "function")) throw new Error("Invalid action handler");
  const routes = new Map(operations.map(({ name, run }) => [name, run]));
  return {
    actions,
    async invoke(name: string, input: unknown) {
      const spec = actions.find((op) => op.name === name);
      const run = routes.get(name);
      if (!spec || !run || !validInput(spec, input)) throw new Error("Invalid action or fields");
      return run(input);
    },
  };
}

export const ready = "webapps.actions.ready";
export const connect = "webapps.actions.connect";

/** Called by an installed app after its UI is ready. A paired device or a public page has no owner control port. */
export function registerActions(operations: readonly Operation[]): () => void {
  const owner = window.parent;
  if (owner === window || owner !== window.top || location.protocol !== "http:" || !location.hostname.endsWith(".localhost")) {
    return () => {};
  }
  const parentOrigin = location.ancestorOrigins?.[0];
  const hosts = ["127.0.0.1", "localhost", "[::1]"]
    .map((host) => "http://" + host + (location.port ? ":" + location.port : ""))
    .filter((origin) => parentOrigin === undefined || parentOrigin === origin);
  if (!hosts.length) return () => {};
  const { actions, invoke } = registry(operations);
  let port: MessagePort | undefined;
  function accept(e: MessageEvent) {
    if (e.data !== connect || e.source !== owner || !hosts.includes(e.origin) || e.ports.length !== 1) return;
    const p = e.ports[0]!;
    port?.close();
    port = p;
    let last = 0;
    p.onmessage = async ({ data }) => {
      if (p !== port || !data || !Number.isSafeInteger(data.id) || data.id <= last) return;
      last = data.id;
      try {
        const value = JSON.stringify(await invoke(data.name, data.args) ?? null);
        if (value.length > 65536) throw new Error("Result too large");
        if (p === port) p.postMessage({ id: data.id, value });
      } catch {
        if (p === port) p.postMessage({ id: data.id, error: true });
      }
    };
    p.postMessage({ actions });
  }
  // Focus changes between two app documents don't bubble to their parent.
  // The shell checks its own active frame, never an app-supplied destination.
  function focusChanged() { port?.postMessage({ focusChanged: true }); }
  function close() {
    window.removeEventListener("message", accept);
    window.removeEventListener("pagehide", close);
    window.removeEventListener("focus", focusChanged);
    window.removeEventListener("blur", focusChanged);
    port?.postMessage({ closed: true });
    port?.close();
    port = undefined;
  }
  window.addEventListener("message", accept);
  window.addEventListener("pagehide", close);
  window.addEventListener("focus", focusChanged);
  window.addEventListener("blur", focusChanged);
  for (const target of hosts) owner.postMessage(ready, target);
  return close;
}
