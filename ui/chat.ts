// A conversation with the person's own Claude Code or Codex, as they set it up, kept in sessionStorage, each
// message a turn (POST /shell/turns, read as a stream): the assistant's, and each app's maker's. Claude Code's own
// permission questions come as calls of the turn's "permission" function, asked here and answered with the
// person's word; the page's own functions (what the assistant may do in this window) are answered by the page.

import { w } from "./words.js";
import { api, errorMessage, errorStatus, exactReviewNumbers, isRecord, listIn, parseReview, profileKey, stream, text, type StreamEvent } from "./api.js";
import { byId as $, h, icon, timeEl, refreshTimes, withCode } from "./dom.js";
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
  stopping?: boolean;
  replies?: PageReply[];
  runtime: string;
}

interface PageReply {
  id: string;
  result?: string;
  error?: string;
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
interface TurnEnd {
  ok?: boolean;
  cancelled?: boolean;
  text?: string;
  error?: string;
  session?: string;
  /** A maker's turn that changed its app: the revision it made. */
  revision?: string;
}

type OnEvent = (ev: StreamEvent) => void;
type Open = (onEvent: OnEvent, signal: AbortSignal) => Promise<void>;

/** A conversation's elements: the chat's own in the page, or a maker's (conversationDom). */
interface ConvEls {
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

interface ConvOptions {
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
}

// ------------------------------------------------------------ runtimes ---

let runtimes: Runtime[] = []; // from GET /shell/runtimes
let runtimesError = "";
let runtimesAt = 0;
let loadingRuntimes = false;
const conversations = new Set<Conversation>();

const nameOf = (id: string | undefined): string => runtimes.find((r) => r.runtime === id)?.name || (id === "codex" ? "Codex" : "Claude Code");
const ready = (r: Runtime | undefined): boolean => Boolean(r?.runtime && r.installed && r.signedIn);

async function loadRuntimes(): Promise<void> {
  if (loadingRuntimes) return;
  loadingRuntimes = true;
  try {
    const got = await api("/shell/runtimes");
    runtimes = listIn<Runtime>(got, "runtimes");
    runtimesError = "";
  } catch (err) {
    if (errorStatus(err) === 401) return;
    runtimesError = errorMessage(err);
  } finally {
    loadingRuntimes = false;
  }
  runtimesAt = Date.now();
  for (const c of conversations) c.runtimesChanged();
}

/** How a turn's done event says it ended. */
function endOf(d: Record<string, unknown>): TurnEnd {
  return { ok: Boolean(d.ok), cancelled: Boolean(d.cancelled), text: text(d.text), error: text(d.error), session: text(d.session), revision: text(d.revision) };
}

/** A turn's stream from after its event `after`, to attach to it again. */
function reattach(turn: string, after: string): Open {
  return (onEvent, signal) => stream(`/shell/turns?turn=${encodeURIComponent(turn)}&after=${encodeURIComponent(after)}`, { onEvent, signal });
}

// -------------------------------------------------------- conversation ---

function forget(key: string): void {
  try {
    sessionStorage.removeItem(key);
  } catch {
    // Browser storage is unavailable.
  }
}

export function forgetConversation(key: string): void {
  forget(key);
  forget(key + "/messages");
}

export class Conversation {
  private state: ConvState;
  private readonly answering = new Set<string>();
  private busy = false;
  private disconnected = false;
  private readonly retryButton: HTMLButtonElement;
  private reader?: AbortController;
  private readonly els: ConvEls;
  private readonly o: ConvOptions;
  private painted = 0;
  private savedMessages = 0;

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
    this.retryButton = h("button", { type: "button", class: "button", text: w("retry"), hidden: true, onclick: () => void this.retry() });
    els.status.append(this.retryButton);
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
    this.updateComposer();
    if (runtimes.length) this.runtimesChanged();
    else void loadRuntimes();
    const r = this.state.running;
    if (r && r.turn) {
      void this.follow(reattach(r.turn, r.lastId || "0"));
      for (const reply of r.replies ?? []) void this.deliver(r, reply);
      if (r.stopping) void this.sendStop(r);
    } else if (r) {
      this.finish({ ok: false, error: w("notStarted") });
    }
  }

  /** It came on screen: the agents looked at again when a while has passed, and the times aged. */
  shown(): void {
    if (Date.now() - runtimesAt > 15000) void loadRuntimes();
    refreshTimes(this.els.messages);
    this.updateComposer();
  }

  /** A maker for a retired installation must never resume or save another message. */
  dispose(): void {
    conversations.delete(this);
    this.reader?.abort();
    this.state.running = null;
    forgetConversation(this.o.key);
  }

  private load(): ConvState {
    try {
      const key = this.o.key;
      const stored = parseReview(sessionStorage.getItem(key) || "null");
      const s = isRecord(stored) ? stored : {};
      // Older versions saved the message history with the turn. Migrate it on the next save.
      const messages: unknown = s.messages ?? JSON.parse(sessionStorage.getItem(key + "/messages") || "[]");
      if (Array.isArray(messages)) {
        this.savedMessages = s.messages ? -1 : messages.length;
        return { runtime: "", sessions: {}, running: null, asks: [], ...s, messages } as ConvState;
      }
    } catch {
      // start afresh
    }
    return { runtime: "", sessions: {}, messages: [], running: null, asks: [] };
  }

  /** The replay cursor and any pending replies must fit together even in a long conversation. */
  private save(): boolean {
    if (!conversations.has(this)) return false;
    const { messages, ...checkpoint } = this.state;
    const key = this.o.key;
    try {
      sessionStorage.setItem(key, JSON.stringify(checkpoint));
    } catch {
      // Never resume an older cursor after a call we couldn't record.
      forget(key);
      return false;
    }
    if (messages.length !== this.savedMessages) {
      try {
        sessionStorage.setItem(key + "/messages", JSON.stringify(messages));
      } catch {
        // The rest of this history lasts as long as the page.
      }
      this.savedMessages = messages.length;
    }
    return true;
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
    picker.replaceChildren();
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
    note.replaceChildren();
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
  add(role: Role, msg: string, extra: { runtime?: string } = {}): void {
    this.state.messages.push({ role, text: msg, at: new Date().toISOString(), ...extra });
    this.save();
    this.renderMessages();
  }

  private renderMessages(): void {
    const list = this.els.messages;
    const atBottom = list.scrollHeight - list.scrollTop - list.clientHeight < 40;
    const { messages } = this.state;
    if (!messages.length) list.replaceChildren(this.o.empty());
    else if (!this.painted) list.replaceChildren();
    else for (const item of list.querySelectorAll(".ask-card")) item.remove();
    for (const m of messages.slice(this.painted)) {
      const names: Record<Role, string> = { user: w("you"), agent: nameOf(m.runtime), error: w("didntFinish"), note: "" };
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
    this.painted = messages.length;
    for (const a of this.state.asks) list.append(this.askCard(a));
    if (atBottom || this.busy || this.state.asks.length) list.scrollTop = list.scrollHeight;
  }

  /** The agent's permission question, answered here: Allow or Deny. */
  private askCard(a: Ask): HTMLElement {
    const title = h("p", { class: "ask-title", text: w("wantsToUse", nameOf(a.runtime)).replace("{tool}", () => a.tool) });
    title.id = `ask-${this.o.key}-${a.id}`;
    // The server redacts secrets and retains the original. Review the entire remaining input.
    const detail = JSON.stringify(a.input, null, 2);
    const disabled = this.answering.has(a.id);
    return h(
      "div",
      { class: "ask-card", role: "group", "aria-labelledby": title.id },
      title,
      !exactReviewNumbers && detail ? h("p", { class: "error-line", role: "alert", text: w("reviewNumbers") }) : null,
      detail ? h("pre", { class: "ask-detail", text: detail }) : null,
      h(
        "div",
        { class: "ask-actions" },
        h("button", { type: "button", disabled, class: "button primary", text: w("allow"), onclick: () => void this.answerAsk(a, true) }),
        h("button", { type: "button", disabled, class: "button", text: w("deny"), onclick: () => void this.answerAsk(a, false) }),
      ),
    );
  }

  private async answerAsk(a: Ask, allow: boolean): Promise<void> {
    const running = this.state.running;
    if (!running || this.answering.has(a.id) || !this.state.asks.includes(a) || this.o.isStopped()) return;
    this.answering.add(a.id);
    this.renderMessages();
    const result = allow ? { behavior: "allow" } : { behavior: "deny", message: "The person said no." };
    let gone = false;
    let problem: string | undefined;
    try {
      await api("/shell/turns/answer", { method: "POST", body: { id: a.id, result } });
    } catch (err) {
      if (errorStatus(err) === 404) gone = true;
      else problem = errorMessage(err);
    }
    this.answering.delete(a.id);
    if (this.state.running !== running || this.o.isStopped()) return;
    if (problem !== undefined) return this.add("error", problem, { runtime: a.runtime });
    this.state.asks = this.state.asks.filter((x) => x !== a);
    if (!gone) return this.add("note", w(allow ? "allowed" : "denied", a.tool), { runtime: a.runtime });
    this.renderMessages();
    this.save();
  }

  /** Keep one answer per call across disconnects. Never repeat a handler's side effects. */
  private async answerPage(running: Running, id: string, name: string, args: Record<string, unknown>): Promise<void> {
    const replies = running.replies ??= [];
    if (replies.some((r) => r.id === id)) return;
    const reply: PageReply = { id, error: "The page reloaded while handling this call." };
    replies.push(reply);
    if (!this.save()) {
      reply.error = "The browser couldn't save this call. No action was taken.";
      return this.deliver(running, reply);
    }
    try {
      const fn = this.o.functions?.find((f) => f.name === name);
      if (!fn) throw new Error("This window has no function " + name);
      reply.result = await fn.run(args);
      delete reply.error;
    } catch (err) {
      reply.error = errorMessage(err);
    }
    this.save();
    await this.deliver(running, reply);
  }

  private async deliver(running: Running, reply: PageReply): Promise<void> {
    let delay = 500;
    while (this.state.running === running && !this.o.isStopped()) {
      try {
        await api("/shell/turns/answer", { method: "POST", body: reply });
        break;
      } catch (err) {
        if (this.state.running !== running || this.o.isStopped()) return;
        if (errorStatus(err) === 404) break; // already answered or the call ended
        if (errorStatus(err) > 0 && errorStatus(err) < 500 && errorStatus(err) !== 429) {
          this.add("error", errorMessage(err));
          return;
        }
        await new Promise<void>((resolve) => setTimeout(resolve, delay));
        delay = Math.min(delay * 2, 10000);
      }
    }
    if (this.state.running !== running) return;
    running.replies = (running.replies ?? []).filter((r) => r !== reply);
    this.save();
  }

  private status(msg: string): void {
    this.els.status.hidden = !msg;
    this.els.statusText.textContent = msg || "";
  }

  private canSend(): boolean {
    return !this.busy && !this.o.isStopped() && !this.o.blocked?.() && !runtimesError &&
      ready(runtimes.find((r) => r.runtime === this.state.runtime)) && !!this.els.input.value.trim();
  }

  private updateComposer(): void {
    const { send, stop, input, newButton, picker } = this.els;
    const cur = runtimes.find((r) => r.runtime === this.state.runtime);
    send.hidden = this.busy;
    stop.hidden = !this.busy;
    this.retryButton.hidden = !this.disconnected;
    stop.disabled = Boolean(this.state.running?.stopping);
    send.disabled = !this.canSend();
    input.disabled = Boolean(this.o.blocked?.());
    input.placeholder = !ready(cur) ? w("pickReady") : w("askAgent", nameOf(this.state.runtime));
    newButton.disabled = this.busy;
    for (const radio of picker.querySelectorAll("input")) radio.disabled = this.busy;
  }

  private setBusy(on: boolean): void {
    this.busy = on;
    if (!on) this.status("");
    this.updateComposer();
  }

  // ------------------------------------------------------------- turns ---

  private async send(): Promise<void> {
    if (!this.canSend()) return;
    const input = this.els.input;
    const prompt = input.value.trim();
    const runtime = this.state.runtime;
    input.value = "";
    this.autosize();
    this.add("user", prompt, { runtime });
    // keep: the turn goes on when this page reloads, and the page attaches to it again.
    const body: Record<string, unknown> = { app: "shell", ...this.o.body, runtime, prompt, keep: true };
    const session = this.state.sessions[runtime];
    if (session) body.session = session;
    if (this.o.functions?.length) body.functions = this.o.functions.map(({ name, description, input }) => ({ name, description, input }));
    this.state.running = { turn: "", lastId: "", runtime };
    this.save();
    await this.follow((onEvent, signal) => stream("/shell/turns", { body, onEvent, signal }));
  }

  private async retry(): Promise<void> {
    const r = this.state.running;
    if (this.disconnected && r?.turn) await this.follow(reattach(r.turn, r.lastId || "0"));
  }

  /** Reads one turn's stream until its done event, attaching again if it drops. */
  private async follow(open: Open): Promise<void> {
    const active = this.state.running;
    if (!active) return;
    const { signal } = this.reader = new AbortController();
    this.disconnected = false;
    this.setBusy(true);
    this.status(w(active.turn ? "reconnecting" : "starting"));
    let finished = false;
    let attempts = 0;
    const onEvent: OnEvent = (ev) => {
      const running = this.state.running;
      if (finished || running !== active) return;
      if (ev.id && (!/^[1-9]\d*$/.test(ev.id) || !Number.isSafeInteger(Number(ev.id)))) throw new Error("Invalid turn event ID");
      if (ev.id && Number(ev.id) <= Number(running.lastId)) return;
      const d = ev.data;
      if (!isRecord(d)) throw new Error("Invalid turn event");
      if (ev.id) {
        running.lastId = ev.id;
        attempts = 0;
      }
      switch (ev.event) {
        case "turn":
          running.turn = text(d.turn) || running.turn;
          if (running.stopping) void this.sendStop(running);
          else this.status(w("working"));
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
            void this.answerPage(running, id, text(d.name), args);
            return; // answerPage records this event together with its pending reply.
          }
          break;
        }
        case "done":
          finished = true;
          this.finish(endOf(d));
          return;
      }
      this.save();
    };

    let current = open;
    while (!finished && this.state.running === active && !signal.aborted) {
      try {
        await current(onEvent, signal);
      } catch (err) {
        if (finished || signal.aborted || this.state.running !== active) return;
        const known = Boolean(this.state.running?.turn);
        const code = errorStatus(err);
        // The shell refused the turn, or no longer keeps it: nothing to attach to.
        if (code === 404 || (code !== 0 && !known)) {
          finished = true;
          this.finish({ ok: false, error: code === 404 && known ? w("turnGone") : errorMessage(err) });
          break;
        }
      }
      if (finished || this.o.isStopped() || signal.aborted || this.state.running !== active) break;
      // The stream ended without done: attach to the turn again from the last event.
      const turn = this.state.running?.turn;
      if (!turn) {
        this.finish({ ok: false, error: w("notStarted") });
        return;
      }
      if (attempts >= 4) {
        // A kept turn outlives its readers. The cursor, replies and permission
        // cards still belong to it, and Stop must still address that same turn.
        this.disconnected = true;
        this.status(w("lostConnection"));
        this.updateComposer();
        return;
      }
      attempts++;
      this.status(w("reconnecting"));
      await new Promise<void>((resolve) => setTimeout(resolve, 600 * attempts));
      current = reattach(turn, this.state.running?.lastId || "0");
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
    this.setBusy(false);
    this.o.onDone?.(d);
  }

  private async stop(): Promise<void> {
    const running = this.state.running;
    if (!this.busy || !running || running.stopping) return;
    // Kept turns survive reader disconnect. Queue Stop until the stream gives us its ID.
    running.stopping = true;
    this.save();
    this.status(w("stopping"));
    this.updateComposer();
    if (running.turn) await this.sendStop(running);
  }

  private async sendStop(running: Running): Promise<void> {
    try {
      await api("/shell/turns/stop", { method: "POST", body: { turn: running.turn } });
      // Only the turn's done event confirms cancellation.
      if (this.state.running === running && this.disconnected) void this.retry();
    } catch (err) {
      if (this.state.running !== running) return;
      running.stopping = false;
      this.save();
      this.updateComposer();
      if (this.disconnected && errorStatus(err) === 404) return void this.retry();
      this.status(w("cantStop") + errorMessage(err));
    }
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
function chatEmpty(): HTMLElement {
  return h("div", { class: "chat-empty" }, h("p", { text: w("chatEmptyOwn") }),
    h("p", { class: "muted small", text: w("chatEmptyOwnMore") }));
}

interface ChatOptions {
  isStopped: () => boolean;
  /** What the assistant may do in the window. */
  functions: readonly PageFunction[];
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
    { key: profileKey("chat"), body: { folder: "chat" }, empty: () => chatEmpty(), isStopped: opts.isStopped, functions: opts.functions },
  );
}
