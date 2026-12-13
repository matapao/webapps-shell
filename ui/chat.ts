// A conversation with the person's own Claude Code or Codex, as they set it up, kept in sessionStorage, each
// message a turn (POST /shell/turns, read as a stream): the assistant's, and each app's maker's. Claude Code's own
// permission questions come as calls of the turn's "permission" function, asked here and answered with the
// person's word; the page's own functions (what the assistant may do in this window) are answered by the page.

import { type ViewSpec, viewFrame } from "./appview.js";
import { w } from "./words.js";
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

type Role = "user" | "agent" | "error" | "note" | "view";

interface Message {
  role: Role;
  text: string;
  at: string;
  runtime?: string;
  /** A tool's result came with a view (MCP Apps): shown here. */
  view?: ViewSpec;
}

/** The turn being read: its id once the shell names it, and the last event read. */
interface Running {
  turn: string;
  lastId: string;
  runtime: string;
}

/** A permission question the agent waits on: the tool it wants to use, with what. */
interface Ask {
  id: string;
  tool: string;
  input: unknown;
  runtime: string;
}

interface ConvState {
  runtime: string;
  sessions: Record<string, string>;
  messages: Message[];
  running: Running | null;
  asks: Ask[];
}

/** How a turn ended: its done event, or the page's own word for why it stopped. */
export interface TurnEnd {
  ok?: boolean;
  cancelled?: boolean;
  text?: string;
  error?: string;
  session?: string;
  /** A maker's turn that changed its app: the revision it made. */
  revision?: string;
}

type OnEvent = (ev: StreamEvent) => void;
type Open = (signal: AbortSignal, onEvent: OnEvent) => Promise<void>;

/** A conversation's elements: the chat's own in the page, or a maker's (conversationDom). */
export interface ConvEls {
  picker: HTMLElement;
  newButton: HTMLButtonElement;
  note: HTMLElement;
  messages: HTMLElement;
  status: HTMLElement;
  statusText: HTMLElement;
  form: HTMLFormElement;
  input: HTMLTextAreaElement;
  send: HTMLButtonElement;
  stop: HTMLButtonElement;
}

/** A function the agent may call, which this page answers: what it does here, and its answer, for the agent. */
export interface PageFunction {
  name: string;
  description: string;
  input: Record<string, unknown>;
  run: (args: Record<string, unknown>) => Promise<string>;
}

export interface ConvOptions {
  /** Where it is kept in sessionStorage. */
  key: string;
  /** What its turns carry besides the runtime, the prompt and the session: the chat's folder, or the app a maker makes. */
  body: Readonly<Record<string, string>>;
  /** What it shows before its first message. */
  empty: () => HTMLElement;
  isStopped: () => boolean;
  /** Why it can't send now (a locked app), or "". */
  blocked?: () => string;
  onDone?: (end: TurnEnd) => void;
  /** What the agent may do in this window, as functions of its turns. */
  functions?: readonly PageFunction[];
  /** The graph's tools its turns get: what apps offer, each call through the gates. */
  tools?: () => readonly string[];
}

// ------------------------------------------------------------ runtimes ---

let runtimes: Runtime[] = []; // from GET /shell/runtimes
let runtimesError = "";
let runtimesAt = 0;
const conversations = new Set<Conversation>();

const nameOf = (id: string | undefined): string => runtimes.find((r) => r.runtime === id)?.name || (id === "codex" ? "Codex" : "Claude Code");
const ready = (r: Runtime | undefined): boolean => Boolean(r && r.installed && r.signedIn);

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
  for (const c of conversations) c.runtimesChanged();
}

/** A sentence with {code} in it, the code set as code. */
function withCode(sentence: string, code: string): (string | HTMLElement)[] {
  const [before = "", after = ""] = sentence.split("{code}");
  return [before, h("code", { text: code }), after];
}

/** A tool's name as the person reads it: an MCP server's tool without Claude Code's mcp__<server>__ before it. */
/** Makes list's children nodes, in order, moving none it keeps: those not in nodes go, the new ones go in around them. */
function keepInPlace(list: HTMLElement, nodes: Node[]): void {
  const keep = new Set(nodes);
  for (const c of [...list.childNodes]) if (!keep.has(c)) c.remove();
  let at: ChildNode | null = list.firstChild;
  for (const n of nodes) {
    if (n === at) at = at.nextSibling;
    else list.insertBefore(n, at);
  }
}

function toolName(tool: string): string {
  if (!tool.startsWith("mcp__")) return tool;
  const rest = tool.slice(5);
  const at = rest.indexOf("__");
  return at < 0 ? rest : rest.slice(at + 2);
}

/** What a tool would do, as the person reads it: a command, a file, or its input. */
function detailOf(input: unknown): string {
  if (isRecord(input)) {
    for (const key of ["command", "file_path", "path", "url", "query"]) {
      if (typeof input[key] === "string") return input[key];
    }
  }
  const all = JSON.stringify(input, null, 2) ?? "";
  return all.length > 1200 ? all.slice(0, 1200) + "…" : all;
}

/** How a turn's done event says it ended. */
function endOf(d: Record<string, unknown>): TurnEnd {
  return { ok: Boolean(d.ok), cancelled: Boolean(d.cancelled), text: text(d.text), error: text(d.error), session: text(d.session), revision: text(d.revision) };
}

/** A turn's stream from after its event `after`, to attach to it again. */
function reattach(turn: string, after: string): Open {
  return (signal, onEvent) => stream(`/shell/turns?turn=${encodeURIComponent(turn)}&after=${encodeURIComponent(after)}`, { signal, onEvent });
}

// -------------------------------------------------------- conversation ---

export class Conversation {
  private state: ConvState;
  private controller: AbortController | null = null; // aborts the open stream
  private busy = false;
  private readonly views = new WeakMap<Message, HTMLElement>(); // each view's message, made once
  private readonly els: ConvEls;
  private readonly o: ConvOptions;

  constructor(els: ConvEls, o: ConvOptions) {
    this.els = els;
    this.o = o;
    this.state = this.load();
    conversations.add(this);
    for (const [el, key] of [
      [els.newButton, "newConversation"],
      [els.send, "send"],
      [els.stop, "stop"],
    ] as const) {
      el.setAttribute("aria-label", w(key));
      el.title = w(key);
    }
    els.picker.setAttribute("aria-label", w("agent"));
    els.send.append(icon(icons.send));
    els.stop.append(icon(icons.stop));
    els.newButton.append(icon(icons.newChat));
    els.form.addEventListener("submit", (e) => {
      e.preventDefault();
      void this.send();
    });
    els.stop.addEventListener("click", () => void this.stop());
    els.newButton.addEventListener("click", () => {
      if (this.busy) return;
      this.state = { runtime: this.state.runtime, sessions: {}, messages: [], running: null, asks: [] };
      this.save();
      this.renderMessages();
      els.input.focus();
    });
    els.input.addEventListener("keydown", (e) => {
      if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
        e.preventDefault();
        void this.send();
      } else if (e.key === "Escape" && this.busy) {
        e.preventDefault();
        void this.stop();
      }
    });
    els.input.addEventListener("input", () => {
      this.autosize();
      this.updateComposer();
    });
  }

  /** Shows what it has, and attaches again to a turn that ran when the page reloaded. */
  start(): void {
    this.renderMessages();
    if (runtimes.length) this.runtimesChanged();
    else void loadRuntimes();
    const r = this.state.running;
    if (r && r.turn) {
      void this.follow(reattach(r.turn, r.lastId || "0"));
    } else if (r) {
      this.state.running = null;
      this.save();
    }
  }

  /** It came on screen: the agents looked at again when a while has passed, and the times aged. */
  shown(): void {
    if (Date.now() - runtimesAt > 15000) void loadRuntimes();
    refreshTimes(this.els.messages);
    this.updateComposer();
  }

  /** Whether a turn of it runs. */
  running(): boolean {
    return this.busy;
  }

  private load(): ConvState {
    try {
      const s: unknown = JSON.parse(sessionStorage.getItem(this.o.key) || "null");
      // The page's own conversation, as save() wrote it.
      if (isRecord(s) && Array.isArray(s.messages)) return { runtime: "", sessions: {}, running: null, asks: [], ...s } as unknown as ConvState;
    } catch {
      // start afresh
    }
    return { runtime: "", sessions: {}, messages: [], running: null, asks: [] };
  }

  private save(): void {
    try {
      sessionStorage.setItem(this.o.key, JSON.stringify(this.state));
    } catch {
      // storage full: the conversation lasts as long as the page
    }
  }

  runtimesChanged(): void {
    if (!this.state.runtime || !runtimes.some((r) => r.runtime === this.state.runtime)) {
      this.state.runtime = (runtimes.find(ready) || runtimes[0])?.runtime || "";
      this.save();
    }
    this.renderPicker();
  }

  private renderPicker(): void {
    const { picker, note } = this.els;
    clear(picker);
    for (const r of runtimes) {
      const id = `rt-${this.o.key}-${r.runtime}`;
      const input = h("input", {
        type: "radio",
        name: "runtime-" + this.o.key,
        id,
        value: r.runtime,
        checked: r.runtime === this.state.runtime,
        disabled: this.busy,
        onchange: () => {
          this.state.runtime = r.runtime;
          this.save();
          this.renderPicker();
        },
      });
      let mark: HTMLElement | null = null;
      if (!r.installed) mark = h("span", { class: "rt-mark off", text: w("notInstalledMark") });
      else if (!r.signedIn) mark = h("span", { class: "rt-mark warn", text: w("signInMark") });
      picker.append(input, h("label", { for: id, title: r.version ? `${r.name} ${r.version}` : r.name }, r.name, mark));
    }
    clear(note);
    const cur = runtimes.find((r) => r.runtime === this.state.runtime);
    note.className = "runtime-note";
    const blocked = this.o.blocked?.() ?? "";
    if (blocked) {
      note.append(blocked);
      note.classList.add("warn");
    } else if (runtimesError) {
      note.append(w("agentsError") + runtimesError);
      note.classList.add("bad");
    } else if (!runtimes.length) {
      note.append(w("noAgents"));
    } else if (cur && !cur.installed) {
      note.append(...withCode(w("notInstalled", cur.name), cur.install));
      note.classList.add("bad");
    } else if (cur && !cur.signedIn) {
      note.append(...withCode(w("notSignedIn", cur.name), cur.login));
      note.classList.add("warn");
    }
    note.hidden = !note.firstChild;
    this.updateComposer();
  }

  /** Something it hangs on changed (a lock): the note and the composer again. */
  refresh(): void {
    this.renderPicker();
  }

  // ---------------------------------------------------------- messages ---

  /** Adds a message of the page's own, as a note or an error. */
  add(role: Role, msg: string, extra: { runtime?: string; view?: ViewSpec } = {}): void {
    this.state.messages.push({ role, text: msg, at: new Date().toISOString(), ...extra });
    this.save();
    this.renderMessages();
  }

  private renderMessages(): void {
    const list = this.els.messages;
    const atBottom = list.scrollHeight - list.scrollTop - list.clientHeight < 40;
    const nodes: Node[] = [];
    if (!this.state.messages.length) nodes.push(this.o.empty());
    for (const m of this.state.messages) {
      if (m.role === "view" && m.view) {
        // A view is made once and stays where it is: a frame taken out of the page and put back starts over.
        let el = this.views.get(m);
        if (!el) {
          el = h("div", { class: "msg view" }, h("div", { class: "msg-meta" }, h("span", { text: m.text }), timeEl(m.at)),
            viewFrame(m.view, (said) => this.say(said)));
          this.views.set(m, el);
        }
        nodes.push(el);
        continue;
      }
      const names: Record<Role, string> = { user: w("you"), agent: nameOf(m.runtime), error: w("didntFinish"), note: "", view: "" };
      const who = names[m.role] ?? "";
      nodes.push(
        h(
          "div",
          { class: "msg " + m.role },
          who || m.at ? h("div", { class: "msg-meta" }, who ? h("span", { text: who }) : null, m.at ? timeEl(m.at) : null) : null,
          h("div", { class: "msg-text", text: m.text }),
        ),
      );
    }
    for (const a of this.state.asks) nodes.push(this.askCard(a));
    keepInPlace(list, nodes);
    if (atBottom || this.busy || this.state.asks.length) list.scrollTop = list.scrollHeight;
  }

  /** The agent's permission question, answered here: Allow or Deny. */
  private askCard(a: Ask): HTMLElement {
    const title = h("p", { class: "ask-title", text: w("wantsToUse", nameOf(a.runtime)).replace("{tool}", toolName(a.tool)) });
    title.id = `ask-${this.o.key}-${a.id}`;
    const detail = detailOf(a.input);
    return h(
      "div",
      { class: "ask-card", role: "group", "aria-labelledby": title.id },
      title,
      detail ? h("pre", { class: "ask-detail", text: detail }) : null,
      h(
        "div",
        { class: "ask-actions" },
        h("button", { type: "button", class: "button primary", text: w("allow"), onclick: () => void this.answerAsk(a, true) }),
        h("button", { type: "button", class: "button", text: w("deny"), onclick: () => void this.answerAsk(a, false) }),
      ),
    );
  }

  private async answerAsk(a: Ask, allow: boolean): Promise<void> {
    const result = allow ? { behavior: "allow", updatedInput: isRecord(a.input) ? a.input : {} } : { behavior: "deny", message: "The person said no." };
    this.state.asks = this.state.asks.filter((x) => x.id !== a.id);
    try {
      await api("/shell/turns/answer", { method: "POST", body: { id: a.id, result } });
      this.add("note", w(allow ? "allowed" : "denied", toolName(a.tool)), { runtime: a.runtime });
    } catch (err) {
      // The run ended, or the question was answered already: nothing waits on it.
      if (errorStatus(err) !== 404) this.add("error", errorMessage(err), { runtime: a.runtime });
      else this.renderMessages();
    }
    this.save();
  }

  private status(msg: string): void {
    this.els.status.hidden = !msg;
    this.els.statusText.textContent = msg || "";
  }

  private updateComposer(): void {
    const { send, stop, input, newButton, picker } = this.els;
    const cur = runtimes.find((r) => r.runtime === this.state.runtime);
    const blocked = Boolean(this.o.blocked?.()) || (runtimes.length > 0 && !ready(cur));
    send.hidden = this.busy;
    stop.hidden = !this.busy;
    send.disabled = blocked || !input.value.trim();
    input.disabled = Boolean(this.o.blocked?.());
    input.placeholder = runtimes.length > 0 && !ready(cur) ? w("pickReady") : w("askAgent", nameOf(this.state.runtime));
    newButton.disabled = this.busy;
    for (const radio of picker.querySelectorAll("input")) radio.disabled = this.busy;
  }

  private setBusy(on: boolean): void {
    this.busy = on;
    if (!on) this.status("");
    this.updateComposer();
  }

  // ------------------------------------------------------------- turns ---

  /** What a view says in the chat: in the composer, for the person to send or not. A view never speaks as them. */
  private say(said: string): void {
    this.els.input.value = said;
    this.autosize();
    this.updateComposer();
    this.els.input.focus();
  }

  private async send(): Promise<void> {
    const input = this.els.input;
    const prompt = input.value.trim();
    if (!prompt || this.busy || this.o.blocked?.()) return;
    const runtime = this.state.runtime;
    input.value = "";
    this.autosize();
    this.add("user", prompt, { runtime });
    // keep: the turn goes on when this page reloads, and the page attaches to it again.
    const body: Record<string, unknown> = { app: "shell", ...this.o.body, runtime, prompt, keep: true };
    const session = this.state.sessions[runtime];
    if (session) body.session = session;
    if (this.o.functions?.length) body.functions = this.o.functions.map(({ name, description, input }) => ({ name, description, input }));
    const tools = this.o.tools?.() ?? [];
    if (tools.length) body.tools = tools.map((name) => ({ name, mode: "ask" }));
    this.state.running = { turn: "", lastId: "", runtime };
    this.save();
    await this.follow((signal, onEvent) => stream("/shell/turns", { body, signal, onEvent }));
  }

  /** Reads one turn's stream until its done event, attaching again if it drops. */
  private async follow(open: Open): Promise<void> {
    this.setBusy(true);
    this.status(w("starting"));
    let finished = false;
    const onEvent: OnEvent = (ev) => {
      const running = this.state.running;
      if (finished || !running) return;
      if (ev.id) running.lastId = ev.id;
      const d = isRecord(ev.data) ? ev.data : {};
      switch (ev.event) {
        case "turn":
          running.turn = text(d.turn) || running.turn;
          this.status(w("working"));
          break;
        case "session": {
          const session = text(d.session);
          if (session) this.state.sessions[running.runtime] = session;
          break;
        }
        case "activity":
          if (text(d.text)) this.status(text(d.text));
          break;
        case "tool":
          if (text(d.name)) this.status(w("used", text(d.name)));
          if (isRecord(d.view) && typeof d.view.html === "string") {
            const view: ViewSpec = { tool: text(d.name), title: text(d.view.title), html: d.view.html,
              input: isRecord(d.arguments) ? d.arguments : {}, result: d.result };
            this.add("view", view.title || view.tool, { runtime: running.runtime, view });
          }
          break;
        case "ask":
          if (d.state === "started") this.status(w("asking", text(d.node) || w("anotherAgent")));
          break;
        case "call": {
          const id = text(d.id);
          const args = isRecord(d.arguments) ? d.arguments : {};
          if (id && d.name === "permission") {
            // Claude Code's own question: the person answers it here.
            if (!this.state.asks.some((a) => a.id === id)) this.state.asks.push({ id, tool: text(args.tool_name) || "?", input: args.input, runtime: running.runtime });
            this.renderMessages();
          } else if (id) {
            const fn = this.o.functions?.find((f) => f.name === d.name);
            const answer = fn
              ? fn.run(args).then((result) => ({ id, result }), (err: unknown) => ({ id, error: errorMessage(err) }))
              : Promise.resolve({ id, error: "This window has no function " + text(d.name) });
            void answer.then((body) => api("/shell/turns/answer", { method: "POST", body })).catch(() => {});
          }
          break;
        }
        case "done":
          finished = true;
          this.finish(endOf(d));
          break;
      }
      this.save();
    };

    let attempts = 0;
    let current = open;
    while (!finished) {
      const ctl = new AbortController();
      this.controller = ctl;
      try {
        await current(ctl.signal, onEvent);
      } catch (err) {
        if (ctl.signal.aborted) break;
        const known = Boolean(this.state.running?.turn);
        const code = errorStatus(err);
        // The shell refused the turn, or no longer keeps it: nothing to attach to.
        if (code === 404 || (code !== 0 && !known)) {
          finished = true;
          this.finish({ ok: false, error: code === 404 && known ? w("turnGone") : errorMessage(err) });
          break;
        }
      }
      if (finished || this.o.isStopped()) break;
      // The stream ended without done: attach to the turn again from the last event.
      const turn = this.state.running?.turn;
      if (!turn || attempts >= 4) {
        finished = true;
        // With no turn yet, the shell never had it: nothing started, and the person sends it again.
        this.finish({ ok: false, error: w(turn ? "lostConnection" : "notStarted") });
        break;
      }
      attempts++;
      this.status(w("reconnecting"));
      await new Promise<void>((resolve) => setTimeout(resolve, 600 * attempts));
      current = reattach(turn, this.state.running?.lastId || "0");
    }
    this.controller = null;
    if (!finished && !this.o.isStopped()) {
      this.finish({ ok: false, cancelled: true });
    }
  }

  private finish(d: TurnEnd): void {
    const runtime = this.state.running?.runtime || this.state.runtime;
    if (d.session) this.state.sessions[runtime] = d.session;
    this.state.running = null;
    this.state.asks = []; // the run is over: nothing waits on them
    if (d.cancelled) this.add("note", d.text ? w("stopped") + " " + d.text : w("stopped"), { runtime });
    else if (d.ok) this.add("agent", d.text || w("noAnswer"), { runtime });
    else this.add("error", d.error || d.text || w("didntFinish"), { runtime });
    this.save();
    this.setBusy(false);
    this.o.onDone?.(d);
  }

  private async stop(): Promise<void> {
    if (!this.busy) return;
    const turn = this.state.running?.turn;
    const button = this.els.stop;
    this.status(w("stopping"));
    button.disabled = true;
    try {
      if (turn) await api("/shell/turns/stop", { method: "POST", body: { turn } });
      else this.controller?.abort();
    } catch (err) {
      this.status(w("cantStop") + errorMessage(err));
    } finally {
      button.disabled = false;
    }
    // The turn's own done event ends it; if none comes, stop reading.
    const pending = this.state.running;
    setTimeout(() => {
      if (this.busy && this.state.running === pending) this.controller?.abort();
    }, 8000);
  }

  private autosize(): void {
    const input = this.els.input;
    input.style.height = "auto";
    input.style.height = Math.min(input.scrollHeight, 200) + "px";
  }
}

/** A conversation's elements, made for a place of its own (a maker's panel); key names its ids. */
export function conversationDom(key: string): { root: HTMLElement; els: ConvEls } {
  const inputId = "input-" + key;
  const els: ConvEls = {
    picker: h("div", { class: "segmented", role: "radiogroup" }),
    newButton: h("button", { class: "icon-button", type: "button" }),
    note: h("p", { class: "runtime-note", hidden: true }),
    messages: h("div", { class: "messages", role: "log", "aria-live": "polite", "aria-relevant": "additions" }),
    status: h("div", { class: "status-line", "aria-live": "polite", hidden: true }),
    statusText: h("span"),
    form: h("form", { class: "composer" }),
    input: h("textarea", { id: inputId, rows: 2, autocomplete: "off" }),
    send: h("button", { class: "send", type: "submit" }),
    stop: h("button", { class: "send stop", type: "button", hidden: true }),
  };
  els.status.append(h("span", { class: "pulse", "aria-hidden": "true" }), els.statusText);
  els.form.append(h("label", { class: "visually-hidden", for: inputId, text: w("message") }), els.input, els.send, els.stop);
  const root = h("div", { class: "conv" }, h("div", { class: "conv-head" }, els.picker, els.newButton), els.note, els.messages, els.status, els.form);
  return { root, els };
}

// ---------------------------------------------------------------- chat ---

/** The chat's empty conversation: what it is. */
function chatEmpty(device: boolean): HTMLElement {
  return h("div", { class: "chat-empty" }, h("p", { text: w(device ? "chatEmptyDevice" : "chatEmptyOwn") }),
    h("p", { class: "muted small", text: w("chatEmptyOwnMore") }));
}

export interface ChatOptions {
  isStopped: () => boolean;
  /** What the assistant may do in the window. */
  functions: readonly PageFunction[];
  /** What apps offer, by the graph's names. */
  tools?: () => readonly string[];
  /** On a device, whose assistant changes no setting. */
  device?: boolean;
}

/** The chat, in the page's own pane. */
export function setupChat(opts: ChatOptions): Conversation {
  $("chat-input-label").textContent = w("message");
  $("chat-title").textContent = w("chat");
  return new Conversation(
    {
      picker: $("runtime-picker"),
      newButton: $("chat-new", HTMLButtonElement),
      note: $("runtime-note"),
      messages: $("messages"),
      status: $("chat-status"),
      statusText: $("chat-status-text"),
      form: $("composer", HTMLFormElement),
      input: $("chat-input", HTMLTextAreaElement),
      send: $("chat-send", HTMLButtonElement),
      stop: $("chat-stop", HTMLButtonElement),
    },
    { key: "webapps-shell-chat", body: { folder: "chat" }, empty: () => chatEmpty(opts.device === true), isStopped: opts.isStopped, functions: opts.functions, ...(opts.tools ? { tools: opts.tools } : {}) },
  );
}
