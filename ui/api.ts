// The shell's API: the token, authorised requests, and Server-Sent Events read
// from a fetch (EventSource cannot POST or send headers).

let prefix = "webapps-shell-";
let held: string | undefined;

export function wrappedHome(): boolean {
  return typeof location !== "undefined" && /^h[a-z2-7]{26}\./.test(location.hostname);
}

/** A paired Home must not send a request to the static host if it loses its worker. */
export function requireHomeWorker(): void {
  if (!wrappedHome()) return;
  const worker = navigator.serviceWorker?.controller?.scriptURL;
  if (!worker?.startsWith(location.origin + "/") || !/^\/sw-[\w-]{43}\.js$/.test(worker.slice(location.origin.length))) {
    throw new ApiError(0, "The secure connection ended.");
  }
}

/** A different data folder can later use the same home address. Choose the
 * profile before reading this tab's credentials or resuming any conversation. */
export function useProfile(id: string): void {
  prefix = "webapps-shell-" + id + "-";
  held = undefined;
}

export function profileKey(name: string): string {
  return prefix + name;
}

/** Remove the launch credential before any network request. Keep the app or offer to open. */
export async function takeToken(): Promise<string> {
  const params = new URLSearchParams(location.hash.slice(1));
  const launch = params.get("launch");
  const fresh = params.get("token");
  if (launch || fresh) {
    params.delete("launch");
    params.delete("token");
    const rest = params.toString();
    history.replaceState(null, "", location.pathname + location.search + (rest ? "#" + rest : ""));
    if (launch) return redeemLaunch(launch);
    if (fresh) useToken(fresh);
  }
  return token();
}

/** Exchange a one-time launch ticket without putting it in history or storage. */
export async function redeemLaunch(launch: string): Promise<string> {
  try {
    requireHomeWorker();
    const res = await fetch("/shell/launch", {
      method: "POST", redirect: "error", cache: "no-store", headers: { Authorization: "Bearer " + launch },
    });
    if (!res.ok) return "";
    const got: unknown = await res.json();
    if (!isRecord(got) || !text(got.token)) return "";
    useToken(text(got.token));
  } catch {
    return "";
  }
  return token();
}

/** These 401s can mean an expired code. They must not end the owner's session. */
export async function browserAccess(body: { op: "start" } | { op: "resume"; browser: string } |
  { op: "poll"; pending: string } | { op: "approve"; code: string } | { op: "forget" }) {
  const headers: Record<string, string> = { "Content-Type": "application/json", "X-WebApps-Browser": "1" };
  if (body.op === "approve" || body.op === "forget") headers.Authorization = "Bearer " + token();
  requireHomeWorker();
  const res = await fetch("/shell/browser", {
    method: "POST", credentials: "omit", redirect: "error", cache: "no-store", headers, body: JSON.stringify(body),
  });
  if (res.status === 401) return null;
  if (!res.ok) throw new ApiError(res.status, res.statusText);
  const got: unknown = await res.json();
  if (!isRecord(got)) throw new Error();
  return got;
}

// A tab the person opens from this one (Cmd or Ctrl and click, the browser's
// "Open in new tab") starts without the token: the fragment that brought it
// here is gone, and a new tab has a session of its own. It asks the shell's
// other tabs in this browser for it, over a channel only this origin's pages
// share (no app's page, each on an origin of its own, can hear it), and keeps
// it for its own session as the first tab did.
function peers(): BroadcastChannel | null {
  try {
    return new BroadcastChannel(profileKey("token"));
  } catch {
    return null; // unavailable or blocked by browser privacy settings
  }
}

/** Answers the shell's other tabs that ask for the token, while this one holds it. */
export function answerPeers(): void {
  const ch = peers();
  if (!ch) return;
  ch.onmessage = (e: MessageEvent) => {
    if (isRecord(e.data) && e.data["ask"] === true && token()) ch.postMessage({ token: token() });
  };
}

/** The token from another tab of the shell, or "" when none answers within `wait` ms. */
export function askPeers(wait = 500): Promise<string> {
  const ch = peers();
  if (!ch) return Promise.resolve("");
  return new Promise((resolve) => {
    const done = (tok: string): void => {
      clearTimeout(timer);
      ch.close();
      if (tok) useToken(tok);
      resolve(tok);
    };
    const timer = setTimeout(() => done(""), wait);
    ch.onmessage = (e: MessageEvent) => {
      if (isRecord(e.data) && typeof e.data["token"] === "string" && e.data["token"]) done(e.data["token"]);
    };
    ch.postMessage({ ask: true });
  });
}

/** Keeps tok as this tab's token: a device's, which its home gives its own page alone (/shell/seat). */
export function useToken(tok: string): void {
  held = tok;
  try {
    if (tok) sessionStorage.setItem(profileKey("token"), tok);
    else sessionStorage.removeItem(profileKey("token"));
  } catch {
    // This page can still use the token when browser storage is unavailable.
  }
}

function token(): string {
  try {
    return held ??= sessionStorage.getItem(profileKey("token")) || "";
  } catch {
    return "";
  }
}

/** Thrown for a non-2xx answer; `status` is the HTTP status. */
class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

/** The HTTP status of an ApiError, 0 for anything else thrown. */
export function errorStatus(err: unknown): number {
  return err instanceof ApiError ? err.status : 0;
}

/** What went wrong, in words, whatever was thrown. */
export function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

/** A JSON object: not null, not an array. */
export function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

/** A string, or "" for anything else. */
export function text(v: unknown): string {
  return typeof v === "string" ? v : "";
}

// The shell's API sends the shapes its Go types declare (internal/shell,
// internal/gates and internal/graph). Once an answer is known to be the object
// or the list it should be, listIn and objectOf read it as that type.

/** The list at got[key] (got itself, with no key), or [] when there is none. */
export function listIn<T extends object>(got: unknown, key?: string): T[] {
  let list = got;
  if (key !== undefined) list = isRecord(got) ? got[key] : undefined;
  return Array.isArray(list) ? (list as T[]) : [];
}

/** got as the object T, or null when it is no object. */
export function objectOf<T extends object>(got: unknown): T | null {
  return isRecord(got) ? (got as T) : null;
}

/** Bind a grant to the installations that were shown when the person chose the apps. */
export function installationsOf(apps: readonly { id: string; installation?: string }[], chosen: readonly string[]): Record<string, string> {
  const selected = new Set(chosen);
  return Object.fromEntries(apps.flatMap((a) => selected.has(a.id) && a.installation ? [[a.id, a.installation]] : []));
}

const unauthorisedListeners = new Set<() => void>();
export function onUnauthorised(fn: () => void): void {
  unauthorisedListeners.add(fn);
}

async function failure(res: Response): Promise<ApiError> {
  let message = "";
  try {
    const body = (await res.text()).trim();
    if (body) {
      try {
        const parsed: unknown = JSON.parse(body);
        message = isRecord(parsed) ? text(parsed.error).trim() || text(parsed.message).trim() : text(parsed).trim();
      } catch {
        if (!res.headers.get("Content-Type")?.includes("json")) message = body;
      }
    }
  } catch {
    // keep the status line
  }
  if (res.status === 401) unauthorisedListeners.forEach((fn) => fn());
  return new ApiError(res.status, message || (res.status + " " + res.statusText).trim());
}

interface ApiOptions {
  method?: string;
  body?: unknown;
  signal?: AbortSignal | undefined;
  accept?: string;
  /** The installation at which the person opened the editor, even for a legacy app (""). */
  installation?: string;
}

/** One authenticated request path for JSON, event streams and packages. */
export async function apiResponse(path: string, { method = "GET", body, signal, installation, accept }: ApiOptions = {}): Promise<Response> {
  const headers: Record<string, string> = { Authorization: "Bearer " + token() };
  const init: RequestInit = { method, headers, cache: "no-store", redirect: "error" };
  if (signal) init.signal = signal;
  if (accept) headers.Accept = accept;
  if (installation !== undefined) headers["X-WebApps-Installation"] = installation;
  if (body !== undefined) {
    headers["Content-Type"] = body instanceof Blob ? "application/octet-stream" : "application/json";
    init.body = body instanceof Blob ? body : JSON.stringify(body);
  }
  requireHomeWorker();
  const res = await fetch(path, init);
  if (!res.ok) throw await failure(res);
  return res;
}

/** Resolves to the parsed body, or null for an empty one. */
export async function api(path: string, options?: ApiOptions): Promise<unknown> {
  const res = await apiResponse(path, options);
  const answer = await res.text();
  return answer ? (JSON.parse(answer) as unknown) : null;
}

/** Keep the exact numbers in a request shown for review, including across JSON checkpoints. */
export function parseReview(raw: string): unknown {
  const { rawJSON } = JSON as JSON & { rawJSON?: (source: string) => unknown };
  return JSON.parse(raw, (_key, value: unknown, context?: { source?: string }) => {
    if (typeof value === "number" && context?.source && context.source !== String(value)) {
      return rawJSON?.(context.source) ?? context.source;
    }
    return value;
  });
}

// Older engines lack the reviver's source or JSON.rawJSON. Test both with
// the first positive integer that a JavaScript number cannot represent.
const sample = "9007199254740993";
export const exactReviewNumbers = JSON.stringify(parseReview(sample)) === sample;

/** One Server-Sent Event: its name, its id, and its data (parsed as JSON when it is). */
export interface StreamEvent {
  event: string;
  id: string;
  data: unknown;
}

interface StreamOptions {
  body?: unknown;
  signal?: AbortSignal;
  onEvent: (ev: StreamEvent) => void;
  onOpen?: () => void;
}

/**
 * Opens an event stream (POST with a JSON body, or GET without one) and calls
 * onEvent({event, id, data}) for each event, data parsed as JSON when it is.
 * Resolves when the stream ends.
 */
export async function stream(path: string, { body, signal, onEvent, onOpen }: StreamOptions): Promise<void> {
  const res = await apiResponse(path, { method: body === undefined ? "GET" : "POST", body, signal, accept: "text/event-stream" });
  if (!res.body) throw new ApiError(0, "The answer has no body to read.");
  onOpen?.();

  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  try {
    await readEvents(reader, onEvent);
  } finally {
    await reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}

async function readEvents(reader: ReadableStreamDefaultReader<string>, onEvent: StreamOptions["onEvent"]): Promise<void> {
  let buffer = "";
  let event: { event: string; id: string; data: string[] } = { event: "message", id: "", data: [] };
  const dispatch = (): void => {
    if (event.data.length) {
      const raw = event.data.join("\n");
      let data: unknown = raw;
      try {
        data = JSON.parse(raw);
        if (event.event === "call" && isRecord(data) && data.name === "permission") data = parseReview(raw);
      } catch {
        // plain text data
      }
      onEvent({ event: event.event, id: event.id, data });
    }
    event = { event: "message", id: "", data: [] };
  };
  for (;;) {
    const { value, done } = await reader.read();
    if (!done) buffer += value;
    let nl: number;
    while ((nl = buffer.search(/\r\n|\r|\n/)) !== -1) {
      if (!done && buffer[nl] === "\r" && nl === buffer.length - 1) break; // a \n may follow in the next chunk
      const line = buffer.slice(0, nl);
      buffer = buffer.slice(nl + (buffer.startsWith("\r\n", nl) ? 2 : 1));
      if (line === "") {
        dispatch();
        continue;
      }
      if (line.startsWith(":")) continue; // a comment, often a keep-alive
      const colon = line.indexOf(":");
      const field = colon === -1 ? line : line.slice(0, colon);
      let val = colon === -1 ? "" : line.slice(colon + 1);
      if (val.startsWith(" ")) val = val.slice(1);
      if (field === "event") event.event = val;
      else if (field === "data") event.data.push(val);
      else if (field === "id") event.id = val;
    }
    if (done) return; // Only a blank line commits an event. Replay a truncated one on reconnection.
  }
}
