// The sidebar's chat: one conversation with Claude Code or Codex, kept in
// sessionStorage, each message a turn (POST /shell/turns, read as a stream).

import { api, errorMessage, errorStatus, isRecord, listIn, stream, text, type StreamEvent } from "./api.js";
import { byId as $, h, icon, clear, timeEl, refreshTimes } from "./dom.js";
import { icons } from "./icons.js";

/** An agent the shell runs turns on, as it is here now (shell.runtimeStatus). */
interface Runtime {
  runtime: string; // claude-code | codex
  name: string;
  installed: boolean;
  signedIn: boolean;
  version?: string;
  program?: string;
  login: string;
  install: string;
  detail?: string;
}

type Role = "user" | "agent" | "error" | "note";

interface Message {
  role: Role;
  text: string;
  at: string;
  runtime?: string;
}

/** The turn being read: its id once the shell names it, and the last event read. */
interface Running {
  turn: string;
  lastId: string;
  runtime: string;
}

interface ChatState {
  runtime: string;
  sessions: Record<string, string>;
  messages: Message[];
  running: Running | null;
}

/** How a turn ended: its done event, or the page's own word for why it stopped. */
interface TurnEnd {
  ok?: boolean;
  cancelled?: boolean;
  text?: string;
  error?: string;
  session?: string;
}

type OnEvent = (ev: StreamEvent) => void;
type Open = (signal: AbortSignal, onEvent: OnEvent) => Promise<void>;

const KEY = "webapps-shell-chat";

let runtimes: Runtime[] = []; // from GET /shell/runtimes
let runtimesError = "";
let runtimesAt = 0;
let state = load();
let controller: AbortController | null = null; // aborts the open stream
let busy = false;
let isStopped = (): boolean => false;

function load(): ChatState {
  try {
    const s: unknown = JSON.parse(sessionStorage.getItem(KEY) || "null");
    // The page's own conversation, as save() wrote it.
    if (isRecord(s) && Array.isArray(s.messages)) return { runtime: "", sessions: {}, running: null, ...s } as ChatState;
  } catch {
    // start afresh
  }
  return { runtime: "", sessions: {}, messages: [], running: null };
}

function save(): void {
  try {
    sessionStorage.setItem(KEY, JSON.stringify(state));
  } catch {
    // storage full: the conversation lasts as long as the page
  }
}

const nameOf = (id: string | undefined): string => runtimes.find((r) => r.runtime === id)?.name || (id === "codex" ? "Codex" : "Claude Code");
const ready = (r: Runtime | undefined): boolean => Boolean(r && r.installed && r.signedIn);

// ------------------------------------------------------------ runtimes ---

async function loadRuntimes(): Promise<void> {
  try {
    const got = await api("/shell/runtimes");
    runtimes = listIn<Runtime>(got, "runtimes");
    runtimesError = "";
  } catch (err) {
    if (errorStatus(err) === 401) return;
    runtimesError = errorMessage(err);
  }
  runtimesAt = Date.now();
  if (!state.runtime || !runtimes.some((r) => r.runtime === state.runtime)) {
    state.runtime = (runtimes.find(ready) || runtimes[0])?.runtime || "";
    save();
  }
  renderPicker();
}

function renderPicker(): void {
  const picker = $("runtime-picker");
  clear(picker);
  for (const r of runtimes) {
    const id = "rt-" + r.runtime;
    const input = h("input", {
      type: "radio",
      name: "runtime",
      id,
      value: r.runtime,
      checked: r.runtime === state.runtime,
      disabled: busy,
      onchange: () => {
        state.runtime = r.runtime;
        save();
        renderPicker();
      },
    });
    let mark: HTMLElement | null = null;
    if (!r.installed) mark = h("span", { class: "rt-mark off", title: "Not installed", text: "not installed" });
    else if (!r.signedIn) mark = h("span", { class: "rt-mark warn", title: "Not signed in", text: "sign in" });
    picker.append(input, h("label", { for: id, title: r.version ? `${r.name} ${r.version}` : r.name }, r.name, mark));
  }
  const note = $("runtime-note");
  clear(note);
  const cur = runtimes.find((r) => r.runtime === state.runtime);
  note.className = "runtime-note";
  if (runtimesError) {
    note.append("Couldn't read the agents: " + runtimesError);
    note.classList.add("bad");
  } else if (!runtimes.length) {
    note.append("No agents are known to the shell.");
  } else if (cur && !cur.installed) {
    note.append(`${cur.name} isn't installed. Run `, h("code", { text: cur.install }), " in a terminal, then send again.");
    note.classList.add("bad");
  } else if (cur && !cur.signedIn) {
    note.append(`${cur.name} isn't signed in. Run `, h("code", { text: cur.login || "its login command" }), " in a terminal, then send again.");
    note.classList.add("warn");
  }
  note.hidden = !note.firstChild;
  updateComposer();
}

// ------------------------------------------------------------ messages ---

function add(role: Role, text: string, extra: { runtime?: string } = {}): void {
  state.messages.push({ role, text, at: new Date().toISOString(), ...extra });
  save();
  renderMessages();
}

function renderMessages(): void {
  const list = $("messages");
  const atBottom = list.scrollHeight - list.scrollTop - list.clientHeight < 40;
  clear(list);
  if (!state.messages.length) {
    list.append(
      h(
        "div",
        { class: "chat-empty" },
        h("p", { text: "Ask an agent on this computer." }),
        h("p", { class: "muted small", text: "Its calls to anything outside wait here for you, above the message box." }),
      ),
    );
  }
  for (const m of state.messages) {
    const names: Record<Role, string> = { user: "You", agent: nameOf(m.runtime), error: "Didn't finish", note: "" };
    const who = names[m.role] ?? "";
    list.append(
      h(
        "div",
        { class: "msg " + m.role },
        who || m.at ? h("div", { class: "msg-meta" }, who ? h("span", { text: who }) : null, m.at ? timeEl(m.at) : null) : null,
        h("div", { class: "msg-text", text: m.text }),
      ),
    );
  }
  if (atBottom || busy) list.scrollTop = list.scrollHeight;
}

function status(text: string): void {
  $("chat-status").hidden = !text;
  $("chat-status-text").textContent = text || "";
}

function updateComposer(): void {
  const cur = runtimes.find((r) => r.runtime === state.runtime);
  const blocked = runtimes.length > 0 && !ready(cur);
  const send = $("chat-send", HTMLButtonElement);
  const input = $("chat-input", HTMLTextAreaElement);
  send.hidden = busy;
  $("chat-stop").hidden = !busy;
  send.disabled = blocked || !input.value.trim();
  input.placeholder = blocked ? "Pick an agent that is ready" : `Ask ${nameOf(state.runtime)}…`;
  $("chat-new", HTMLButtonElement).disabled = busy;
  for (const radio of $("runtime-picker").querySelectorAll("input")) radio.disabled = busy;
}

function setBusy(on: boolean): void {
  busy = on;
  if (!on) status("");
  updateComposer();
}

// --------------------------------------------------------------- turns ---

/** A turn's stream from after its event `after`, to attach to it again. */
function reattach(turn: string, after: string): Open {
  return (signal, onEvent) => stream(`/shell/turns?turn=${encodeURIComponent(turn)}&after=${encodeURIComponent(after)}`, { signal, onEvent });
}

async function send(): Promise<void> {
  const input = $("chat-input", HTMLTextAreaElement);
  const prompt = input.value.trim();
  if (!prompt || busy) return;
  const runtime = state.runtime;
  input.value = "";
  autosize();
  add("user", prompt, { runtime });
  // keep: the turn goes on when this page reloads, and the page attaches to it again.
  const body: { app: string; folder: string; runtime: string; prompt: string; keep: boolean; session?: string } = { app: "shell", folder: "chat", runtime, prompt, keep: true };
  const session = state.sessions[runtime];
  if (session) body.session = session;
  state.running = { turn: "", lastId: "", runtime };
  save();
  await follow((signal, onEvent) => stream("/shell/turns", { body, signal, onEvent }));
}

/** How the turn's done event says it ended. */
function endOf(d: Record<string, unknown>): TurnEnd {
  return { ok: Boolean(d.ok), cancelled: Boolean(d.cancelled), text: text(d.text), error: text(d.error), session: text(d.session) };
}

/** Reads one turn's stream until its done event, attaching again if it drops. */
async function follow(open: Open): Promise<void> {
  setBusy(true);
  status("Starting…");
  let finished = false;
  const onEvent: OnEvent = (ev) => {
    const running = state.running;
    if (finished || !running) return;
    if (ev.id) running.lastId = ev.id;
    const d = isRecord(ev.data) ? ev.data : {};
    switch (ev.event) {
      case "turn":
        running.turn = text(d.turn) || running.turn;
        status("Working…");
        break;
      case "session": {
        const session = text(d.session);
        if (session) state.sessions[running.runtime] = session;
        break;
      }
      case "activity":
        if (text(d.text)) status(text(d.text));
        break;
      case "tool":
        if (text(d.name)) status("Used " + text(d.name));
        break;
      case "ask":
        if (d.state === "started") status(`Asking ${text(d.node) || "another agent"}…`);
        break;
      case "call":
        // The chat offers the agent no functions of its own.
        if (d.id) api("/shell/turns/answer", { method: "POST", body: { id: d.id, error: "The shell's chat has no function " + text(d.name) } }).catch(() => {});
        break;
      case "done":
        finished = true;
        finish(endOf(d));
        break;
    }
    save();
  };

  let attempts = 0;
  let current = open;
  while (!finished) {
    const ctl = new AbortController();
    controller = ctl;
    try {
      await current(ctl.signal, onEvent);
    } catch (err) {
      if (ctl.signal.aborted) break;
      const known = Boolean(state.running?.turn);
      const code = errorStatus(err);
      // The shell refused the turn, or no longer keeps it: nothing to attach to.
      if (code === 404 || (code !== 0 && !known)) {
        finished = true;
        finish({ ok: false, error: code === 404 && known ? "The turn is no longer kept by the shell." : errorMessage(err) });
        break;
      }
    }
    if (finished || isStopped()) break;
    // The stream ended without done: attach to the turn again from the last event.
    const turn = state.running?.turn;
    if (!turn || attempts >= 4) {
      finished = true;
      finish({ ok: false, error: "Lost the connection to the turn." });
      break;
    }
    attempts++;
    status("Reconnecting…");
    await new Promise<void>((resolve) => setTimeout(resolve, 600 * attempts));
    current = reattach(turn, state.running?.lastId || "0");
  }
  controller = null;
  if (!finished && !isStopped()) {
    finish({ ok: false, cancelled: true });
  }
}

function finish(d: TurnEnd): void {
  const runtime = state.running?.runtime || state.runtime;
  if (d.session) state.sessions[runtime] = d.session;
  state.running = null;
  if (d.cancelled) add("note", d.text ? "Stopped. " + d.text : "Stopped.", { runtime });
  else if (d.ok) add("agent", d.text || "(no answer)", { runtime });
  else add("error", d.error || d.text || "The turn failed.", { runtime });
  save();
  setBusy(false);
}

async function stop(): Promise<void> {
  if (!busy) return;
  const turn = state.running?.turn;
  const button = $("chat-stop", HTMLButtonElement);
  status("Stopping…");
  button.disabled = true;
  try {
    if (turn) await api("/shell/turns/stop", { method: "POST", body: { turn } });
    else controller?.abort();
  } catch (err) {
    status("Couldn't stop: " + errorMessage(err));
  } finally {
    button.disabled = false;
  }
  // The turn's own done event ends it; if none comes, stop reading.
  const pending = state.running;
  setTimeout(() => {
    if (busy && state.running === pending) controller?.abort();
  }, 8000);
}

// ---------------------------------------------------------------- setup ---

function autosize(): void {
  const input = $("chat-input");
  input.style.height = "auto";
  input.style.height = Math.min(input.scrollHeight, 200) + "px";
}

export function chatShown(): void {
  if (Date.now() - runtimesAt > 15000) void loadRuntimes();
  refreshTimes($("messages"));
}

export interface ChatOptions {
  isStopped: () => boolean;
}

export interface Chat {
  start: () => void;
}

export function setupChat(opts: ChatOptions): Chat {
  isStopped = opts.isStopped;
  $("chat-send").append(icon(icons.send));
  $("chat-stop").append(icon(icons.stop));
  $("chat-new").append(icon(icons.newChat));
  $("composer").addEventListener("submit", (e) => {
    e.preventDefault();
    void send();
  });
  $("chat-stop").addEventListener("click", stop);
  $("chat-new").addEventListener("click", () => {
    if (busy) return;
    state = { runtime: state.runtime, sessions: {}, messages: [], running: null };
    save();
    renderMessages();
    $("chat-input").focus();
  });
  const input = $("chat-input");
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      void send();
    } else if (e.key === "Escape" && busy) {
      e.preventDefault();
      void stop();
    }
  });
  input.addEventListener("input", () => {
    autosize();
    updateComposer();
  });
  return {
    start() {
      renderMessages();
      void loadRuntimes();
      // A turn that was running when the page reloaded: attach to it again.
      const r = state.running;
      if (r && r.turn) {
        void follow(reattach(r.turn, r.lastId || "0"));
      } else if (r) {
        state.running = null;
        save();
      }
    },
  };
}
