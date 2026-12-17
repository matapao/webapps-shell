// A conversation with the person's own Claude Code or Codex, as they set it up, kept in sessionStorage, each
// message a turn (POST /shell/turns, read as a stream): the assistant's, and each app's maker's. Claude Code's own
// permission questions come as calls of the turn's "permission" function, asked here and answered with the
// person's word; the page's own functions (what the assistant may do in this window) are answered by the page.
import { w } from "./words.js";
import { api, errorMessage, errorStatus, isRecord, listIn, parseReview, profileKey, stream, text } from "./api.js";
import { byId as $, h, icon, timeEl, refreshTimes, withCode } from "./dom.js";
import { icons } from "./icons.js";
import { appendDecision, describeActions, networkCard, permissionTitle, previousDecision, reviewInput } from "./permissions.js";
import { replyText } from "./reply.js";
import { questionCard, questionHistory } from "./questions.js";
import { childCount, elapsed, eventDetails, progressLabel, Timeline } from "./progress.js";
// ------------------------------------------------------------ runtimes ---
let runtimes = []; // from GET /shell/runtimes
let runtimesError = "";
let runtimesAt = 0;
let loadingRuntimes = false;
const conversations = new Set();
const nameOf = (id) => runtimes.find((r) => r.runtime === id)?.name || (id === "codex" ? "Codex" : "Claude Code");
const ready = (r) => Boolean(r?.runtime && r.installed && r.signedIn);
async function loadRuntimes() {
    if (loadingRuntimes)
        return;
    loadingRuntimes = true;
    try {
        const got = await api("/shell/runtimes");
        runtimes = listIn(got, "runtimes");
        runtimesError = "";
    }
    catch (err) {
        if (errorStatus(err) === 401)
            return;
        runtimesError = errorMessage(err);
    }
    finally {
        loadingRuntimes = false;
    }
    runtimesAt = Date.now();
    for (const c of conversations)
        c.runtimesChanged();
}
/** How a turn's done event says it ended. */
function endOf(d) {
    return { ok: d.ok === true, cancelled: Boolean(d.cancelled), text: text(d.text), error: text(d.error),
        ...(typeof d.durationMs === "number" && { durationMs: d.durationMs }),
        session: text(d.session), revision: text(d.revision), savedApp: text(d.savedApp), savedBuild: text(d.savedBuild) };
}
/** A turn's stream from after its event `after`, to attach to it again. */
function reattach(turn, after) {
    return (onEvent, signal, onOpen) => stream(`/shell/turns?turn=${encodeURIComponent(turn)}&after=${encodeURIComponent(after)}`, { onEvent, signal, onOpen });
}
// -------------------------------------------------------- conversation ---
function forget(key) {
    try {
        sessionStorage.removeItem(key);
    }
    catch {
        // Browser storage is unavailable.
    }
}
export function forgetConversation(key) {
    forget(key);
    forget(key + "/messages");
}
function copyMessage(value) {
    const button = h("button", { type: "button", class: "icon-button copy-message", title: w("aiCopy"),
        "aria-label": w("aiCopy"), "aria-live": "polite" }, icon(icons.copy));
    button.onclick = async () => {
        try {
            await navigator.clipboard.writeText(value);
            button.textContent = w("aiCopied");
        }
        catch {
            button.textContent = w("copyManually");
        }
        button.setAttribute("aria-label", w("aiCopy") + " · " + button.textContent);
    };
    return button;
}
export class Conversation {
    state;
    answering = new Set();
    busy = false;
    disconnected = false;
    retryButton;
    requestButton;
    latest;
    both;
    clock = h("span", { class: "turn-clock", "aria-hidden": "true" });
    storageWarning = h("p", { class: "runtime-note warn", role: "alert", text: w("historyFull"), hidden: true });
    timer = 0;
    reader;
    proposals;
    els;
    o;
    painted = 0;
    timeline = new Timeline();
    savedMessages = 0;
    constructor(els, o) {
        this.els = els;
        this.o = o;
        this.state = this.load();
        conversations.add(this);
        for (const [el, key] of [
            [els.newButton, "newConversation"],
            [els.send, "send"],
            [els.stop, "stop"],
        ]) {
            el.setAttribute("aria-label", w(key));
            el.title = w(key);
        }
        els.picker.setAttribute("aria-label", w("agent"));
        els.note.id ||= "runtime-note-" + o.key;
        els.messages.setAttribute("aria-label", w("conversation"));
        els.messages.id ||= "messages-" + o.key;
        this.both = h("button", { class: "team-switch", type: "button", title: w("workTogether"),
            "aria-label": w("workTogether"), text: w("bothAgents"), hidden: true, onclick: () => {
                if (this.busy)
                    return;
                this.state.both = !this.state.both;
                this.save();
                this.renderPicker();
            } });
        els.picker.after(this.both);
        els.send.append(icon(icons.send));
        els.stop.append(icon(icons.stop));
        this.retryButton = h("button", { type: "button", class: "button", text: w("retry"), hidden: true, onclick: () => void this.retry() });
        this.requestButton = h("button", { type: "button", class: "button jump-request", text: w("seeRequest"),
            "aria-controls": els.messages.id, hidden: true, onclick: () => this.focusRequest() });
        els.status.append(this.clock, this.requestButton, this.retryButton);
        els.note.after(this.storageWarning);
        this.latest = h("button", { type: "button", class: "jump-latest", "aria-controls": els.messages.id,
            "aria-label": w("jumpLatest"), text: "↓ " + w("jumpLatest"), hidden: true, onclick: () => {
                els.messages.scrollTop = els.messages.scrollHeight;
                els.messages.focus({ preventScroll: true });
            } });
        els.messages.after(h("div", { class: "jump-place" }, this.latest));
        els.messages.addEventListener("scroll", () => { this.latest.hidden = this.nearEnd(); });
        els.messages.tabIndex = 0;
        els.newButton.append(icon(icons.newChat));
        const expand = h("button", { type: "button", class: "icon-button expand-chat" });
        const showWidth = (wide) => {
            expand.title = w(wide ? "restoreChat" : "expandChat");
            expand.setAttribute("aria-label", expand.title);
            expand.replaceChildren(icon(wide ? icons.exitFullscreen : icons.fullscreen));
        };
        showWidth(false);
        expand.onclick = () => {
            const panel = expand.closest(".chat-drawer, .maker-side");
            const follow = this.nearEnd();
            showWidth(!!panel?.classList.toggle("wide"));
            if (follow)
                els.messages.scrollTop = els.messages.scrollHeight;
        };
        els.newButton.before(expand);
        els.form.addEventListener("submit", (e) => {
            e.preventDefault();
            void this.send();
        });
        els.stop.addEventListener("click", () => void this.stop());
        els.newButton.addEventListener("click", () => {
            if (this.busy)
                return;
            this.state = { runtime: this.state.runtime, sessions: {}, messages: [], running: null, asks: [] };
            this.storageWarning.hidden = true;
            this.save();
            this.renderPicker();
            this.renderMessages();
            els.input.focus();
        });
        els.input.addEventListener("keydown", (e) => {
            if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
                e.preventDefault();
                void this.send();
            }
            else if (e.key === "Escape" && this.busy) {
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
    start() {
        this.renderMessages();
        this.updateComposer();
        if (runtimes.length)
            this.runtimesChanged();
        else
            void loadRuntimes();
        const r = this.state.running;
        if (r && r.turn) {
            void this.follow(reattach(r.turn, r.lastId || "0"));
            for (const reply of r.replies ?? [])
                void this.deliver(r, reply);
            if (r.stopping)
                void this.sendStop(r);
        }
        else if (r) {
            this.finish({ ok: false, error: w("notStarted") });
        }
    }
    /** It came on screen: the agents looked at again when a while has passed, and the times aged. */
    shown() {
        if (Date.now() - runtimesAt > 15000)
            void loadRuntimes();
        refreshTimes(this.els.messages);
        this.latest.hidden = this.nearEnd();
        this.updateComposer();
    }
    /** A maker for a retired installation must never resume or save another message. */
    dispose() {
        conversations.delete(this);
        this.reader?.abort();
        this.endProposals();
        window.clearInterval(this.timer);
        this.state.running = null;
        forgetConversation(this.o.key);
    }
    load() {
        // Page actions belong to this live document. Never replay them into a new port.
        if (this.o.body?.app)
            return { runtime: "", sessions: {}, messages: [], running: null, asks: [] };
        try {
            const key = this.o.key;
            const stored = parseReview(sessionStorage.getItem(key) || "null");
            const s = isRecord(stored) ? stored : {};
            // Older versions saved the message history with the turn. Migrate it on the next save.
            const messages = s.messages ?? JSON.parse(sessionStorage.getItem(key + "/messages") || "[]");
            if (Array.isArray(messages)) {
                this.savedMessages = s.messages ? -1 : messages.length;
                return { runtime: "", sessions: {}, running: null, asks: [], ...s, messages };
            }
        }
        catch {
            // start afresh
        }
        return { runtime: "", sessions: {}, messages: [], running: null, asks: [] };
    }
    /** The replay cursor and any pending replies must fit together even in a long conversation. */
    save() {
        if (!conversations.has(this))
            return false;
        if (this.o.body?.app)
            return true;
        const { messages, ...checkpoint } = this.state;
        const key = this.o.key;
        try {
            sessionStorage.setItem(key, JSON.stringify(checkpoint));
        }
        catch {
            // Never resume an older cursor after a call we couldn't record.
            forget(key);
            this.storageWarning.hidden = false;
            return false;
        }
        if (messages.length !== this.savedMessages) {
            try {
                sessionStorage.setItem(key + "/messages", JSON.stringify(messages));
            }
            catch {
                this.storageWarning.hidden = false;
            }
            this.savedMessages = messages.length;
        }
        return true;
    }
    runtimesChanged() {
        if (!this.state.runtime || !runtimes.some((r) => r.runtime === this.state.runtime)) {
            this.state.runtime = (runtimes.find(ready) || runtimes[0])?.runtime || "";
            this.save();
        }
        this.renderPicker();
    }
    renderPicker() {
        const { picker, note } = this.els;
        const focused = picker.contains(document.activeElement);
        this.both.hidden = !this.state.both && !this.partner();
        this.both.setAttribute("aria-pressed", String(!!this.state.both));
        picker.setAttribute("aria-label", w(this.state.both ? "coordinator" : "agent"));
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
            let mark = null;
            if (!r.installed)
                mark = h("span", { class: "rt-mark off", text: w("notInstalledMark") });
            else if (!r.signedIn)
                mark = h("span", { class: "rt-mark warn", text: w("signInMark") });
            picker.append(input, h("label", { for: id, title: r.version ? `${r.name} ${r.version}` : r.name }, r.name, mark));
        }
        note.replaceChildren();
        const cur = runtimes.find((r) => r.runtime === this.state.runtime);
        note.className = "runtime-note";
        const manual = !!this.o.body.app && !runtimes.some(ready) && !this.busy;
        picker.hidden = this.els.form.hidden = manual;
        const blocked = this.o.blocked?.() ?? "";
        if (blocked) {
            note.append(blocked);
            note.classList.add("warn");
        }
        else if (manual) {
            note.append(w("manualOnly"));
        }
        else if (runtimesError) {
            note.append(w("agentsError") + runtimesError);
            note.classList.add("bad");
        }
        else if (!runtimes.length) {
            note.append(w("noAgents"));
        }
        else if (cur && !cur.installed) {
            note.append(...withCode(w("notInstalled", cur.name), cur.install));
            note.classList.add("bad");
        }
        else if (cur && !cur.signedIn) {
            note.append(...withCode(w("notSignedIn", cur.name), cur.login));
            note.classList.add("warn");
        }
        else if (this.state.both) {
            note.append(this.partner() ? w("teamNote", nameOf(this.state.runtime)) : w("teamUnavailable"));
            if (!this.partner())
                note.classList.add("warn");
        }
        note.hidden = !note.firstChild;
        if (note.hidden)
            picker.removeAttribute("aria-describedby");
        else
            picker.setAttribute("aria-describedby", note.id);
        this.updateComposer();
        if (focused)
            picker.querySelector("input:checked")?.focus({ preventScroll: true });
    }
    /** Something it hangs on changed (a lock): the note and the composer again. */
    refresh() {
        this.renderPicker();
    }
    // ---------------------------------------------------------- messages ---
    add(role, msg, extra = {}) {
        this.state.messages.push({ role, text: msg, at: new Date().toISOString(), ...extra });
        this.save();
        this.renderMessages();
    }
    nearEnd() {
        const list = this.els.messages;
        return list.scrollHeight - list.scrollTop - list.clientHeight < 40;
    }
    // Focus the request itself so Enter cannot approve the next operation.
    focusRequest() {
        const { messages } = this.els;
        const card = messages.querySelector(".ask-card button:enabled")?.closest(".ask-card")
            ?? messages.querySelector(".ask-card");
        if (!card)
            return this.els.input.focus();
        card.focus({ preventScroll: true });
        card.scrollIntoView({ block: "start" });
    }
    renderMessages() {
        const list = this.els.messages;
        const atBottom = this.nearEnd();
        const { messages, asks } = this.state;
        // Keep unanswered cards in place while other requests arrive or finish.
        // Rebuilding one here would close its details and discard focus and scroll.
        const cards = new Map(Array.from(list.querySelectorAll(".ask-card"), (card) => [card.dataset.ask, card]));
        if (!messages.length && !asks.length)
            list.replaceChildren(this.o.empty());
        else if (!this.painted && !cards.size)
            list.replaceChildren();
        const before = list.querySelector(".ask-card");
        for (const m of messages.slice(this.painted)) {
            if (m.role === "user" || m.progress?.event === "done")
                this.timeline.reset();
            if (m.exchange) {
                list.insertBefore(questionHistory(nameOf(m.runtime), m.exchange), before);
                continue;
            }
            if (m.progress && m.role === "note") {
                this.timeline.append(list, before, m.progress, nameOf(m.runtime));
                continue;
            }
            const allowed = m.allowed ?? (m.runtime === "claude-code" ? previousDecision(m.text) : undefined);
            if (m.role === "note" && typeof allowed === "boolean") {
                appendDecision(list, before, m.text, m.at, allowed);
                continue;
            }
            const names = { user: w("you"), agent: nameOf(m.runtime), error: w("didntFinish"), note: "" };
            const who = names[m.role] ?? "";
            list.insertBefore(h("div", { class: "msg " + m.role }, who || m.at ? h("div", { class: "msg-meta" }, m.role === "agent" && icon(icons.assistant), who ? h("span", { text: who }) : null, m.progress?.helper === true && h("small", { text: w("helper") }), m.progress?.coordinator === true && h("small", { text: w("coordinator") }), m.at ? timeEl(m.at) : null, m.progress && eventDetails(m.progress), m.role === "agent" && copyMessage(m.text)) : null, h("div", { class: "msg-text" }, m.role === "agent" ? replyText(m.text) : m.text)), before);
        }
        this.painted = messages.length;
        for (const a of asks) {
            const card = cards.get(a.id) ?? this.askCard(a);
            if (!card.parentElement) {
                describeActions(card, `ask-${this.o.key}-${a.id}`);
                list.append(card);
            }
            const disabled = !!this.state.running?.stopping || this.answering.has(a.id);
            for (const control of card.querySelectorAll("button, input, textarea")) {
                // Disabling the focused control would otherwise drop focus onto the page.
                if (disabled && control === document.activeElement)
                    card.focus({ preventScroll: true });
                control.disabled = disabled;
            }
            cards.delete(a.id);
        }
        const focused = Array.from(cards.values()).some((card) => card.contains(document.activeElement));
        for (const card of cards.values())
            card.remove();
        if (focused)
            this.focusRequest();
        const reviewing = before && list.querySelector(".ask-card:focus-within, .ask-card details[open]");
        if (!reviewing && atBottom) {
            const last = list.lastElementChild;
            // Start long new replies at their first line so the reader can follow them.
            if (last && last.clientHeight > list.clientHeight && last.matches(".agent, .ask-card")) {
                list.scrollTop += last.getBoundingClientRect().top - list.getBoundingClientRect().top - 10;
            }
            else
                list.scrollTop = list.scrollHeight;
        }
        this.latest.hidden = this.nearEnd();
    }
    /** Allow or deny just this call. The server keeps the original input. */
    askCard(a) {
        if (a.network) {
            const card = networkCard(a.input, (allow) => void this.answerAsk(a, allow));
            card.dataset.ask = a.id;
            return card;
        }
        if (a.question) {
            const form = questionCard(a.input, a.question === "native", (answers) => void this.answerAsk(a, !!answers, answers));
            const card = form ?? h("div", { role: "group" }, reviewInput(a.tool, a.input), h("button", { class: "button", type: "button", text: w("skipQuestion"), onclick: () => void this.answerAsk(a, false, null) }));
            card.classList.add("ask-card");
            card.dataset.ask = a.id;
            card.tabIndex = -1;
            const label = nameOf(a.runtime) + " · " + w("questionForYou");
            card.setAttribute("aria-label", label);
            card.prepend(h("div", { class: "question-source", text: label }));
            return card;
        }
        const title = permissionTitle(nameOf(a.runtime), a.tool);
        title.id = `ask-${this.o.key}-${a.id}`;
        const disabled = this.answering.has(a.id);
        return h("div", { class: "ask-card", dataset: { ask: a.id }, role: "group", tabindex: -1, "aria-labelledby": title.id }, title, reviewInput(a.tool, a.input), h("div", { class: "ask-actions" }, h("button", { type: "button", disabled, class: "button primary", text: w("allowOnce"), onclick: () => void this.answerAsk(a, true) }), h("button", { type: "button", disabled, class: "button", text: w("deny"), onclick: () => void this.answerAsk(a, false) })));
    }
    async answerAsk(a, allow, answers) {
        const running = this.state.running;
        if (!running || running.stopping || this.answering.has(a.id) || !this.state.asks.includes(a) || this.o.isStopped())
            return;
        this.answering.add(a.id);
        if (a.question) {
            a.submitted = answers ?? null;
            this.save();
        }
        this.renderMessages();
        const result = allow ? { behavior: "allow", ...(a.question === "native" && { answers }) } :
            { behavior: "deny", message: "The person said no." };
        const response = a.network ? { result: allow } : a.question === "shared"
            ? answers ? { result: Object.values(answers)[0] } : { error: "Skipped" }
            : { result };
        let gone = false;
        let problem;
        try {
            await api("/shell/turns/answer", { method: "POST", body: { id: a.id, ...response } });
        }
        catch (err) {
            if (errorStatus(err) === 404)
                gone = true;
            else
                problem = errorMessage(err);
        }
        if (this.state.running !== running || !this.state.asks.includes(a) || this.o.isStopped())
            return;
        if (problem !== undefined) {
            this.answering.delete(a.id);
            return this.add("error", problem, { runtime: a.runtime });
        }
        // A call_end receipt is ordered before later dialogue and done, even on
        // replay or when the runtime finishes before this POST returns.
        if (running.callReceipts)
            return;
        if (gone)
            return this.settle(a, "expired");
        if (a.question)
            return this.settle(a, allow ? "answered" : "skipped");
        this.settle(a, allow ? "allowed" : "denied");
    }
    settle(a, state) {
        this.answering.delete(a.id);
        this.state.asks = this.state.asks.filter((x) => x !== a);
        if (!this.disconnected && !this.state.running?.stopping)
            this.status(w("working"));
        if (a.network) {
            const app = isRecord(a.input) ? text(a.input.app) : "";
            const label = state === "expired" ? w("requestEnded") : w(state === "allowed" ? "networkAllowed" : "networkDenied", app);
            return this.add("note", "", { runtime: a.runtime, progress: { name: label, event: "review_network",
                    kind: "network", state, details: a.input } });
        }
        if (a.question)
            return this.add("note", "", { runtime: a.runtime,
                exchange: { input: a.input, ...(state === "skipped" && { answers: null }),
                    ...(state === "answered" && { answers: a.submitted ?? {} }) } });
        if (state === "allowed" || state === "denied") {
            const allow = state === "allowed";
            return this.add("note", w(allow ? "allowed" : "denied", a.tool), { runtime: a.runtime, allowed: allow });
        }
        this.add("note", w("requestEnded"), { runtime: a.runtime });
    }
    endProposals(id) {
        if (!this.proposals)
            return;
        for (const [key, controller] of this.proposals) {
            if (id !== undefined && key !== id)
                continue;
            this.proposals.delete(key);
            controller.abort();
        }
    }
    /** Keep one answer per call across disconnects. Never repeat a handler's side effects. */
    async answerPage(running, id, name, args) {
        if (this.state.running !== running || running.stopping || this.o.isStopped())
            return;
        const replies = running.replies ??= [];
        if (replies.some((r) => r.id === id))
            return;
        const reply = { id, error: "The page reloaded while handling this call." };
        replies.push(reply);
        if (!this.save()) {
            reply.error = "The browser couldn't save this call. No action was taken.";
            return this.deliver(running, reply);
        }
        const proposal = this.o.body?.app ? new AbortController() : undefined;
        if (proposal)
            (this.proposals ??= new Map()).set(id, proposal);
        try {
            const fn = this.o.functions?.find((f) => f.name === name);
            if (!fn)
                throw new Error("This window has no function " + name);
            reply.result = await fn.run(args, proposal?.signal);
            delete reply.error;
        }
        catch (err) {
            reply.error = errorMessage(err);
        }
        finally {
            this.proposals?.delete(id);
        }
        if (proposal?.signal.aborted || this.state.running !== running || this.o.isStopped())
            return;
        this.save();
        await this.deliver(running, reply);
    }
    async deliver(running, reply) {
        let delay = 500;
        while (this.state.running === running && !this.o.isStopped()) {
            try {
                await api("/shell/turns/answer", { method: "POST", body: reply });
                break;
            }
            catch (err) {
                if (this.state.running !== running || this.o.isStopped())
                    return;
                if (errorStatus(err) === 404)
                    break; // already answered or the call ended
                if (errorStatus(err) > 0 && errorStatus(err) < 500 && errorStatus(err) !== 429) {
                    this.add("error", errorMessage(err));
                    return;
                }
                await new Promise((resolve) => setTimeout(resolve, delay));
                delay = Math.min(delay * 2, 10000);
            }
        }
        if (this.state.running !== running)
            return;
        running.replies = (running.replies ?? []).filter((r) => r !== reply);
        this.save();
    }
    status(msg, priority = false) {
        const { asks, running } = this.state;
        const waiting = asks.length > 0 && !this.disconnected && !running?.stopping;
        if (running?.stopping && !this.disconnected)
            msg = w("stopping");
        if (waiting && !priority) {
            msg = asks.length === 1 ? w(asks[0]?.question ? "answerNeeded" : "approvalNeeded") : w("waiting", String(asks.length));
        }
        if (msg && running && !priority && !running.stopping && !this.disconnected) {
            const runtime = running.advising ? running.helper : running.runtime;
            if (running.helper)
                msg = nameOf(runtime) + " · " + msg;
            if (running.activeAgents)
                msg += " · " + childCount(running.activeAgents);
        }
        if (!waiting && document.activeElement === this.requestButton)
            this.els.input.focus();
        this.requestButton.hidden = !waiting;
        this.els.status.classList.toggle("waiting", waiting);
        if (this.els.messages.id === "messages") {
            const open = document.getElementById("to-chat");
            open?.classList.toggle("needs-reply", waiting);
            if (waiting)
                open?.setAttribute("aria-describedby", this.els.statusText.id);
            else
                open?.removeAttribute("aria-describedby");
        }
        this.els.status.hidden = !msg;
        if (this.els.statusText.textContent !== msg)
            this.els.statusText.textContent = msg;
        if (!running?.startedAt || waiting) {
            window.clearInterval(this.timer);
            this.timer = 0;
            this.clock.textContent = "";
        }
        else if (!this.timer) {
            const start = Date.parse(running.startedAt);
            if (!Number.isFinite(start))
                return;
            const tick = () => { this.clock.textContent = elapsed(Date.now() - start); };
            tick();
            this.timer = window.setInterval(tick, 1000);
        }
    }
    partner() {
        if (this.o.body?.app)
            return "";
        return runtimes.find((r) => r.runtime !== this.state.runtime && ready(r))?.runtime || "";
    }
    canSend() {
        return !this.busy && !this.o.isStopped() && !this.o.blocked?.() && !runtimesError &&
            (!this.state.both || !!this.partner()) &&
            ready(runtimes.find((r) => r.runtime === this.state.runtime)) && !!this.els.input.value.trim();
    }
    updateComposer() {
        const { send, stop, input, newButton, picker } = this.els;
        const cur = runtimes.find((r) => r.runtime === this.state.runtime);
        const active = document.activeElement;
        if ((active === send && this.busy) || (active === stop && (!this.busy || this.state.running?.stopping)) ||
            (active === this.retryButton && !this.disconnected))
            input.focus();
        send.hidden = this.busy;
        stop.hidden = !this.busy;
        this.retryButton.hidden = !this.disconnected;
        stop.disabled = Boolean(this.state.running?.stopping);
        send.disabled = !this.canSend();
        input.disabled = Boolean(this.o.blocked?.());
        input.placeholder = !ready(cur) ? w("pickReady") : this.state.both ? w("teamSend") : w("askAgent", nameOf(this.state.runtime));
        this.both.disabled = this.busy;
        newButton.disabled = this.busy;
        for (const radio of picker.querySelectorAll("input"))
            radio.disabled = this.busy;
    }
    setBusy(on) {
        this.busy = on;
        if (!on)
            this.status("");
        this.updateComposer();
    }
    // ------------------------------------------------------------- turns ---
    appPrompt(runtime, prompt) {
        const previous = this.state.recent?.filter((pair) => pair.runtime === runtime);
        return previous?.length ? JSON.stringify({ previous, request: prompt }) : prompt;
    }
    async send() {
        if (!this.canSend())
            return;
        const input = this.els.input;
        const prompt = input.value.trim();
        const runtime = this.state.runtime;
        input.value = "";
        this.autosize();
        this.add("user", prompt, { runtime });
        // A scoped conversation ends with its page port. Home and Creator may reconnect.
        const helper = this.state.both ? this.partner() : "";
        const body = { app: "shell", ...this.o.body, runtime, prompt, keep: !this.o.body.app };
        if (this.o.body.app)
            body.prompt = this.appPrompt(runtime, prompt);
        else
            body.reviewNetwork = true;
        if (helper)
            body.helper = helper;
        const session = this.state.sessions[runtime];
        if (session && !this.o.body.app)
            body.session = session;
        if (this.o.functions?.length)
            body.functions = this.o.functions.map(({ name, description, input }) => ({ name, description, input }));
        this.state.running = { turn: "", lastId: "", runtime, helper, advising: !!helper };
        this.save();
        await this.follow((onEvent, signal) => stream("/shell/turns", { body, onEvent, signal }));
    }
    async retry() {
        const r = this.state.running;
        if (this.disconnected && r?.turn)
            await this.follow(reattach(r.turn, r.lastId || "0"));
    }
    /** Reads one turn's stream until its done event, attaching again if it drops. */
    async follow(open) {
        const active = this.state.running;
        if (!active)
            return;
        const { signal } = this.reader = new AbortController();
        this.disconnected = false;
        this.setBusy(true);
        this.status(w(active.turn ? "reconnecting" : "starting"), true);
        let finished = false;
        let attempts = 0;
        const onEvent = (ev) => {
            const running = this.state.running;
            if (finished || running !== active)
                return;
            if (ev.id && (!/^[1-9]\d*$/.test(ev.id) || !Number.isSafeInteger(Number(ev.id))))
                throw new Error("Invalid turn event ID");
            if (ev.id && Number(ev.id) <= Number(running.lastId))
                return;
            const d = ev.data;
            if (!isRecord(d))
                throw new Error("Invalid turn event");
            if (ev.id) {
                running.lastId = ev.id;
                attempts = 0;
            }
            switch (ev.event) {
                case "turn":
                    running.turn = text(d.turn) || running.turn;
                    running.startedAt = text(d.startedAt);
                    running.callReceipts = d.callReceipts === true;
                    running.helper = text(d.helper);
                    running.advising = !!running.helper;
                    if (running.stopping)
                        void this.sendStop(running);
                    else
                        this.status(w("working"));
                    break;
                case "session": {
                    const session = text(d.session);
                    if (session)
                        this.state.sessions[running.runtime] = session;
                    break;
                }
                case "progress": {
                    const at = text(d.at) || new Date().toISOString();
                    const advising = !!running.helper && d.helper === true && d.runtime === running.helper;
                    const runtime = advising ? running.helper : running.runtime;
                    running.advising = advising && !(d.event === "helper" && d.state !== "started");
                    if (d.event === "display_limit" || d.event === "helper")
                        running.activeAgents = 0;
                    else if (typeof d.activeAgents === "number")
                        running.activeAgents = d.activeAgents;
                    if (d.kind === "message" && text(d.text)) {
                        if (!advising && (!isRecord(d.details) || !d.details.parent_id))
                            running.lastReply = this.state.messages.length;
                        const { text: body, ...progress } = d;
                        if (running.helper && !advising)
                            progress.coordinator = true;
                        this.add("agent", text(body), { runtime, at, progress });
                    }
                    else {
                        this.add("note", "", { runtime, at, progress: d });
                    }
                    if (!running.stopping)
                        this.status(d.kind === "tool" && d.state === "started" ?
                            progressLabel(d, nameOf(runtime)) : w("working"));
                    return;
                }
                case "activity":
                    if (text(d.text))
                        this.add("note", text(d.text), { runtime: running.runtime });
                    return;
                case "tool":
                    if (text(d.name))
                        this.add("note", w("used", text(d.name)), { runtime: running.runtime });
                    break;
                case "ask":
                    this.add("note", "", { runtime: running.runtime, progress: { kind: "status", event: "ask", state: d.state,
                            name: w("asking", text(d.node) || w("anotherAgent")), text: text(d.question) || text(d.text) || text(d.error) } });
                    break;
                case "call": {
                    const id = text(d.id);
                    const args = isRecord(d.arguments) ? d.arguments : {};
                    if (id && (d.name === "permission" || d.name === "ask_user" || d.name === "review_network")) {
                        if (!this.state.asks.some((a) => a.id === id)) {
                            const shared = d.name === "ask_user";
                            const network = d.name === "review_network";
                            const tool = shared || network ? text(d.name) : text(args.tool_name) || "?";
                            const runtime = shared && running.helper && d.runtime === running.helper ? running.helper : running.runtime;
                            const ask = { id, tool, input: shared || network ? args : args.input, runtime, network };
                            if (shared)
                                ask.question = "shared";
                            else if (tool === "AskUserQuestion")
                                ask.question = "native";
                            this.state.asks.push(ask);
                        }
                        this.renderMessages();
                        this.status(w("working"));
                    }
                    else if (id) {
                        void this.answerPage(running, id, text(d.name), args);
                        return; // answerPage records this event together with its pending reply.
                    }
                    break;
                }
                case "call_end": {
                    this.endProposals(text(d.id));
                    const ask = this.state.asks.find((a) => a.id === d.id);
                    if (ask)
                        this.settle(ask, text(d.state));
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
                await current(onEvent, signal, () => {
                    if (this.state.running === active && !signal.aborted)
                        this.status(w("working"));
                });
            }
            catch (err) {
                if (finished || signal.aborted || this.state.running !== active)
                    return;
                const known = Boolean(this.state.running?.turn);
                const code = errorStatus(err);
                // The shell refused the turn, or no longer keeps it: nothing to attach to.
                if (code === 404 || (code !== 0 && !known)) {
                    finished = true;
                    this.finish({ ok: false, error: code === 404 && known ? w("turnGone") : errorMessage(err) });
                    break;
                }
            }
            if (finished || this.o.isStopped() || signal.aborted || this.state.running !== active)
                break;
            this.endProposals();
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
            this.status(w("reconnecting"), true);
            await new Promise((resolve) => setTimeout(resolve, 600 * attempts));
            current = reattach(turn, this.state.running?.lastId || "0");
        }
    }
    /** A result may repeat the last assistant block or all blocks of one Claude message. */
    repeatedFinal(index, value) {
        if (index === undefined)
            return false;
        const messages = this.state.messages;
        const last = messages[index];
        if (!last)
            return false;
        if (last.text === value)
            return true;
        const id = last.progress?.id;
        if (!id || last.runtime !== "claude-code")
            return false;
        let start = index;
        while (start > 0) {
            const prev = messages[start - 1];
            if (prev?.runtime !== last.runtime || prev?.role !== "agent" || prev.progress?.id !== id)
                break;
            start--;
        }
        const blocks = messages.slice(start, index + 1).map((m) => m.text);
        return ["", "\n", "\n\n"].some((sep) => blocks.join(sep) === value);
    }
    finish(d) {
        this.endProposals();
        const runtime = this.state.running?.runtime || this.state.runtime;
        const { lastReply, helper } = this.state.running ?? {};
        if (this.o.body?.app && d.ok && !d.cancelled && d.text) {
            const request = this.state.messages.findLast((m) => m.role === "user" && m.runtime === runtime)?.text;
            if (request) {
                const recent = this.state.recent ??= [];
                recent.push({ runtime, request, reply: d.text });
                while (recent.length > 6 || recent.reduce((n, p) => n + p.request.length + p.reply.length, 0) > 32768)
                    recent.shift();
            }
        }
        if (d.session)
            this.state.sessions[runtime] = d.session;
        this.state.running = null;
        const pending = this.state.asks;
        this.answering.clear();
        this.state.asks = []; // the run is over: nothing waits on them
        for (const a of pending) {
            if (a.question)
                this.add("note", "", { runtime: a.runtime, exchange: { input: a.input } });
            else
                this.add("note", a.tool + " · " + w("requestEnded"), { runtime: a.runtime });
        }
        if (d.text && !this.repeatedFinal(lastReply, d.text)) {
            this.add("agent", d.text, { runtime, ...(helper && { progress: { event: "done", coordinator: true } }) });
        }
        if (d.cancelled)
            this.add("note", w("stopped"), { runtime });
        else if (!d.ok)
            this.add("error", d.error || w("didntFinish"), { runtime });
        else if (!d.text && lastReply === undefined)
            this.add("agent", w("noAnswer"), { runtime });
        if (d.durationMs !== undefined)
            this.add("note", "", { runtime, progress: {
                    event: "done", kind: "status", name: nameOf(runtime), state: d.cancelled ? "stopped" : d.ok ? "completed" : "failed",
                    details: { duration_ms: d.durationMs },
                } });
        this.save();
        this.renderMessages();
        this.setBusy(false);
        this.o.onDone?.(d);
        if (d.ok && !d.cancelled && d.savedApp && d.savedBuild && this.o.onAppSaved) {
            const state = this.state;
            const reader = this.reader;
            void this.o.onAppSaved(d.savedApp).catch(() => undefined).then((app) => {
                // A later turn may have started and finished while the home refreshed.
                if (this.state !== state || this.reader !== reader || this.o.isStopped())
                    return;
                if (app?.name && app.id === d.savedApp && app.build === d.savedBuild)
                    this.add("note", w("appSaved", app.name));
            });
        }
    }
    async stop() {
        const running = this.state.running;
        if (!this.busy || !running || running.stopping)
            return;
        // Kept turns survive reader disconnect. Queue Stop until the stream gives us its ID.
        running.stopping = true;
        this.endProposals();
        this.save();
        this.renderMessages();
        this.status(w("stopping"));
        this.updateComposer();
        if (running.turn)
            await this.sendStop(running);
    }
    async sendStop(running) {
        try {
            await api("/shell/turns/stop", { method: "POST", body: { turn: running.turn } });
            // Only the turn's done event confirms cancellation.
            if (this.state.running === running && this.disconnected)
                void this.retry();
        }
        catch (err) {
            if (this.state.running !== running)
                return;
            running.stopping = false;
            this.save();
            this.renderMessages();
            this.updateComposer();
            if (this.disconnected && errorStatus(err) === 404)
                return void this.retry();
            const message = w("cantStop") + errorMessage(err);
            this.add("error", message);
            this.status(message, true);
        }
    }
    autosize() {
        const input = this.els.input;
        input.style.height = "auto";
        input.style.height = Math.min(input.scrollHeight, 200) + "px";
    }
}
/** The same controls for every conversation. Editors use a key for their own field IDs. */
export function conversationDom(key) {
    const inputId = key ? "input-" + key : "chat-input";
    const els = {
        picker: h("div", { class: "segmented", role: "radiogroup" }),
        newButton: h("button", { class: "icon-button", type: "button" }),
        note: h("p", { class: "runtime-note", hidden: true }),
        messages: h("div", { class: "messages", role: "log", "aria-live": "polite", "aria-relevant": "additions" }),
        status: h("div", { class: "status-line", hidden: true }),
        statusText: h("span", { role: "status", "aria-atomic": "true" }),
        form: h("form", { class: "composer" }),
        input: h("textarea", { id: inputId, rows: 2, autocomplete: "off" }),
        send: h("button", { class: "send", type: "submit" }),
        stop: h("button", { class: "send stop", type: "button", hidden: true }),
    };
    els.status.append(h("span", { class: "pulse", "aria-hidden": "true" }), els.statusText);
    els.form.append(h("label", { class: "visually-hidden", for: inputId, text: w("message") }), els.input, els.send, els.stop);
    const header = h("div", { class: "conv-head" }, els.picker, els.newButton);
    const root = h("div", { class: "conv" }, header, els.note, els.messages, els.status, els.form);
    return { root, header, els };
}
// ---------------------------------------------------------------- chat ---
/** The same welcome in the home overlay and an editor's side panel. */
export function emptyConversation(title, hint) {
    return h("div", { class: "chat-empty" }, icon(icons.assistant, "chat-emblem"), h("h3", { text: title }), h("p", { text: hint }));
}
function chatEmpty() {
    const intro = emptyConversation(w("chatIntro"), w("chatEmptyOwn"));
    intro.append(h("p", { class: "small", text: w("chatEmptyOwnMore") }));
    return intro;
}
/** The chat, in the page's own pane. */
export function setupChat(opts) {
    const { root, header, els } = conversationDom();
    root.id = "pane-chat";
    header.prepend(h("h2", { id: "chat-title", text: w("chat") }));
    header.append($("chat-close"));
    els.messages.after($("held"));
    els.picker.id = "runtime-picker";
    els.newButton.id = "chat-new";
    els.note.id = "runtime-note";
    els.messages.id = "messages";
    els.status.id = "chat-status";
    els.statusText.id = "chat-status-text";
    els.form.id = "composer";
    els.send.id = "chat-send";
    els.stop.id = "chat-stop";
    $("chat-drawer").append(root);
    return new Conversation(els, { key: profileKey("chat"), body: { folder: "chat" }, empty: chatEmpty, ...opts });
}
