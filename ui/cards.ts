// What waits for the person in the shell itself: the calls of its own chat,
// and those no app made, waiting to be sent or delivered, as cards above the
// chat's composer. Calls using a borrowed tool need the person's decision here too.
// Polls GET /boxes and renders each pending one as a card.

import { w } from "./words.js";
import { api, errorMessage, errorStatus, listIn, objectOf } from "./api.js";
import { byId as $, h, icon, timeEl, refreshTimes } from "./dom.js";
import { icons } from "./icons.js";

/** Which box a call waits in: before it is sent, or before its answer is delivered. */
type Box = "outbox" | "inbox";
type Status = "pending" | "approved" | "rejected";

/** Something the shell noticed about a call or its answer (gates.Flag). */
interface Flag {
  level: string; // warn | info
  text: string;
  match?: string;
}

/** An answer waiting to be delivered (gates.Received). */
interface Received {
  isError?: boolean;
  text: string;
  chars: number;
  json?: boolean;
  digest: string;
}

/** One of a request's arguments, for people (graph.Field). */
interface Field {
  label: string;
  value: string;
  hint?: string;
}

/** What a call sends (graph.Request). */
interface CallRequest {
  node: string;
  title?: string;
  client: string;
  kind: string;
  line: string;
  payload: Record<string, unknown> | null;
  discover?: boolean;
  effect: string; // read | write | destructive write
  digest: string;
  service: string;
  action: string;
  summary?: string;
  fields?: Field[];
  askedBy?: string;
  chain?: string[];
}

/** A call in the outbox or the inbox (gates.BoxItem). */
interface BoxItem {
  id: string;
  personOnly?: boolean;
  box: Box;
  call: string;
  node: string;
  status: Status;
  decidedBy?: string;
  note?: string;
  edited?: boolean;
  created: string;
  decided?: string;
  request: CallRequest | null;
  content?: Received;
  flags?: Flag[];
  app?: string;
  folder?: string;
  turn?: string;
}

type Scope = "identical" | "tool-reads" | "tool";
type Decide = (path: string, body: Record<string, unknown>) => () => Promise<void>;

const BY = "person (shell)";
const POLL_MS = 2000;

const ALWAYS: Record<Box, ReadonlyArray<readonly [scope: Scope, label: string, hint: string]>> = {
  outbox: [
    ["identical", "This exact request", "Send it now, and send this same request again without asking."],
    ["tool-reads", "Look-ups with this tool", "Any request from this tool that only reads."],
    ["tool", "Anything with this tool", "Every request from this tool, writes included."],
  ],
  inbox: [
    ["identical", "This exact answer", "Deliver it now, and this same answer again; a changed answer is asked about."],
    ["tool-reads", "Answers to look-ups", "Answers to requests from this tool that only read."],
    ["tool", "Every answer from this tool", "Any answer from this tool."],
  ],
};

// The shell's own: its chat's turns, and calls no app made.
const own = (it: BoxItem): boolean => !it.app || it.app === "shell" || it.personOnly === true;

const STATUS_WORD: Record<Box, Partial<Record<Status, string>>> = {
  outbox: { approved: "Sent", rejected: "Declined" },
  inbox: { approved: "Delivered", rejected: "Withheld" },
};

export interface BoxesOptions {
  /** Whether the chat is on screen. */
  visible: () => boolean;
  /** How many of the shell's own calls wait. */
  onPending: (n: number) => void;
  isStopped: () => boolean;
}

export interface Boxes {
  poll: () => Promise<void>;
  /** The page shows another view: the chat may have come on screen. */
  viewChanged: () => void;
}

export function setupBoxes({ visible, onPending, isStopped }: BoxesOptions): Boxes {
  let items: BoxItem[] = [];
  let busy = false;
  let timer = 0;
  const cache = new Map<string, { sig: string; el: HTMLElement }>();
  const working = new Set<string>(); // ids with a decision on its way

  async function poll(): Promise<void> {
    clearTimeout(timer);
    if (isStopped()) return;
    if (document.visibilityState === "visible" && !busy) {
      busy = true;
      try {
        const got = await api("/boxes");
        items = Array.isArray(got) ? listIn<BoxItem>(got) : listIn<BoxItem>(got, "items");
        $("held-error").hidden = true;
      } catch (err) {
        items = [];
        cache.clear();
        $("held-cards").replaceChildren();
        if (errorStatus(err) !== 401) {
          $("held-error").textContent = "Couldn't read what waits: " + errorMessage(err);
          $("held-error").hidden = false;
        }
      } finally {
        busy = false;
      }
      update();
    }
    timer = setTimeout(poll, POLL_MS);
  }

  const waiting = (): BoxItem[] => items.filter((it) => own(it) && it.status === "pending").sort(byCreated);

  function update(): void {
    const n = waiting().length;
    const badge = $("badge-chat");
    badge.hidden = n === 0;
    badge.textContent = n > 99 ? "99+" : String(n);
    const link = $("to-chat");
    link.setAttribute("aria-label", n ? `${w("chat")}, ${w("waiting", String(n))}` : w("chat"));
    if (visible()) render();
    onPending(n);
  }

  function render(): void {
    const pending = waiting();
    const seen = new Set<string>();
    const els = pending.map((it) => {
      seen.add(it.id);
      const sig = signature(it);
      const had = cache.get(it.id);
      if (had && had.sig === sig) return had.el;
      const el = card(it);
      cache.set(it.id, { sig, el });
      return el;
    });
    reconcile($("held-cards"), els);
    for (const id of cache.keys()) if (!seen.has(id)) cache.delete(id);
    $("held").hidden = pending.length === 0;
    refreshTimes($("held"));
  }

  function signature(it: BoxItem): string {
    return JSON.stringify([it.status, it.app, it.node, it.created, it.personOnly, it.request?.digest, it.content?.digest, it.flags, working.has(it.id)]);
  }

  // ----------------------------------------------------------- a card ---

  function card(it: BoxItem): HTMLElement {
    const box = it.box;
    const req: Partial<CallRequest> = it.request || {};
    const pending = it.status === "pending";
    const flags = Array.isArray(it.flags) ? it.flags : [];
    const errLine = h("p", { class: "error-line small", role: "alert", hidden: true });

    const head = h(
      "header",
      { class: "card-head" },
      h(
        "div",
        { class: "card-what" },
        h("span", { class: "action action-" + effectClass(req), text: req.action || (box === "inbox" ? "Answer" : "Call") }),
        h("span", { class: "dot", "aria-hidden": "true", text: "·" }),
        h("span", { class: "service", text: req.service || req.client || "" }),
      ),
      timeEl(pending ? it.created : it.decided || it.created),
    );

    const summary = req.summary || req.title || req.node || it.node;
    const flagList = flags.length
      ? h(
          "ul",
          { class: "flags" + (box === "inbox" ? " prominent" : "") },
          flags.map((f) =>
            h("li", { class: "flag " + (f.level === "warn" ? "warn" : "info") }, icon(f.level === "warn" ? icons.warn : icons.info, "flag-icon"), h("span", { text: f.text }), f.match ? h("q", { class: "match", text: f.match }) : null),
          ),
        )
      : null;

    const fields = Array.isArray(req.fields) && req.fields.length
      ? h(
          "dl",
          { class: "fields" },
          req.fields.map((f) => [h("dt", { text: f.label, title: f.hint || null }), h("dd", { text: f.value })]),
        )
      : null;

    let content: HTMLElement | null = null;
    if (box === "inbox" && it.content) content = contentBlock(it.content);

    const where = [it.app, it.folder].filter(Boolean).join(" / ");
    const chain = Array.isArray(req.chain) && req.chain.length > 1 ? req.chain.join(" → ") : "";
    const meta = [
      where ? h("span", {}, h("span", { class: "k", text: "App " }), where) : null,
      req.askedBy ? h("span", {}, h("span", { class: "k", text: "Asked by " }), req.askedBy) : null,
      it.node ? h("span", {}, h("span", { class: "k", text: "Tool " }), h("code", { text: it.node })) : null,
      chain ? h("span", { title: "The calls this one is part of" }, h("span", { class: "k", text: "Chain " }), chain) : null,
    ].filter(Boolean);

    const exact = h(
      "details",
      { class: "exact" },
      h("summary", { text: box === "inbox" ? "What was asked, exactly" : "Exactly what is sent" }),
      req.line ? h("pre", { class: "payload", text: req.line }) : null,
      req.payload ? h("pre", { class: "payload", text: JSON.stringify(req.payload, null, 2) }) : null,
      h(
        "p",
        { class: "muted small" },
        [req.kind && `Kind ${req.kind}`, req.client && `client ${req.client}`, req.effect && `effect ${req.effect}`, req.digest && `digest ${String(req.digest).slice(0, 12)}`]
          .filter(Boolean)
          .join(" · "),
      ),
    );

    const el = h(
      "article",
      { class: `card ${it.status} ${box}`, "aria-label": `${req.action || ""} ${req.service || ""}: ${summary || ""}`.trim() },
      head,
      summary ? h("p", { class: "summary", text: summary }) : null,
      box === "inbox" ? flagList : null,
      fields,
      box === "outbox" ? flagList : null,
      content,
      meta.length ? h("div", { class: "card-meta small" }, meta) : null,
      exact,
    );

    if (pending) el.append(actions(it, errLine), errLine);
    else el.append(decidedLine(it));
    return el;
  }

  function contentBlock(c: Received): HTMLElement {
    // Keep the reviewed bytes visible. Parsing JSON here can round numbers or collapse repeated keys.
    const text = c.text || "";
    return h(
      "div",
      { class: "content" + (c.isError ? " is-error" : "") },
      h(
        "div",
        { class: "content-head small" },
        h("span", { text: c.isError ? "The answer is an error" : "The answer" }),
        h("span", { class: "muted", text: `${(c.chars ?? text.length).toLocaleString()} characters${c.json ? " · JSON" : ""}` }),
      ),
      h("pre", { class: "content-text", tabindex: "0", text }),
    );
  }

  function decidedLine(it: BoxItem): HTMLElement {
    const word = STATUS_WORD[it.box]?.[it.status] || it.status;
    return h(
      "footer",
      { class: "decided-line small" },
      icon(it.status === "approved" ? icons.check : icons.cross, "decided-icon"),
      h("span", {}, h("strong", { text: word }), it.edited ? " (edited)" : "", it.decidedBy ? ` by ${it.decidedBy}` : ""),
      it.note ? h("span", { class: "note", text: "“" + it.note + "”" }) : null,
    );
  }

  // --------------------------------------------------------- decisions ---

  function actions(it: BoxItem, errLine: HTMLElement): HTMLElement {
    const box = it.box;
    const isBusy = working.has(it.id);
    const row = h("div", { class: "card-actions" });
    const decide: Decide = (path, body) => async () => {
      if (working.has(it.id) || !row.isConnected) return;
      const next = nextFocusIndex(it);
      working.add(it.id);
      errLine.hidden = true;
      for (const b of row.querySelectorAll("button")) b.disabled = true;
      try {
        const digest = it.content?.digest ?? it.request?.digest;
        const got = await api(`/boxes/${encodeURIComponent(it.id)}/${path}`, { method: "POST", body: { by: BY, digest, ...body } });
        const fresh = objectOf<BoxItem>(got); // the item as it is now
        if (fresh && fresh.id) items = items.map((x) => (x.id === fresh.id ? fresh : x));
      } catch (err) {
        errLine.textContent = "Couldn't decide: " + errorMessage(err);
        errLine.hidden = false;
        for (const b of row.querySelectorAll("button")) b.disabled = false;
      } finally {
        working.delete(it.id);
      }
      update();
      refocus(next);
      void poll();
    };

    const approve = h("button", { class: "button primary", type: "button", disabled: isBusy, onclick: decide("approve", {}) }, box === "outbox" ? "Approve" : "Deliver");
    approve.dataset.primary = "1";
    const reject = h("button", { class: "button", type: "button", disabled: isBusy, onclick: decide("reject", {}) }, box === "outbox" ? "Decline" : "Withhold");
    row.append(approve, reject);

    if (box === "inbox" && it.content && !it.request?.discover) {
      const editor = h("div", { class: "editor", hidden: true });
      const area = h("textarea", { class: "edit-text", rows: 8, "aria-label": "The answer to deliver instead", spellcheck: "false" });
      area.value = it.content.text || "";
      const deliverEdited = h(
        "button",
        { class: "button primary", type: "button", onclick: () => decide("approve", { text: area.value })() },
        "Deliver edited",
      );
      const cancel = h("button", { class: "button", type: "button", onclick: () => toggleEdit(false) }, "Cancel");
      editor.append(area, h("div", { class: "card-actions" }, deliverEdited, cancel));
      const edit = h("button", { class: "button", type: "button", disabled: isBusy, "aria-expanded": "false", onclick: () => toggleEdit(Boolean(editor.hidden)) }, "Edit…");
      const menu = it.personOnly ? null : alwaysMenu(it, decide);
      function toggleEdit(on: boolean): void {
        editor.hidden = !on;
        edit.setAttribute("aria-expanded", String(on));
        approve.hidden = on;
        reject.hidden = on;
        edit.hidden = on;
        if (menu) menu.hidden = on;
        if (on) area.focus();
        else edit.focus();
      }
      row.append(edit);
      if (menu) row.append(menu);
      const wrap = h("div", { class: "card-decide" }, row, editor);
      return wrap;
    }
    if (!it.personOnly) row.append(alwaysMenu(it, decide));
    return row;
  }

  function alwaysMenu(it: BoxItem, decide: Decide): HTMLDetailsElement {
    const warned = (it.flags || []).some((f) => f.level === "warn");
    const list = h(
      "div",
      { class: "menu-list", role: "menu" },
      ALWAYS[it.box].map(([scope, label, hint]) =>
        h(
          "button",
          {
            class: "menu-item",
            type: "button",
            role: "menuitem",
            onclick: () => {
              details.open = false;
              void decide("always", { scope })();
            },
          },
          h("span", { class: "menu-label", text: label }),
          h("span", { class: "menu-hint", text: hint }),
        ),
      ),
      warned && it.box === "inbox" ? h("p", { class: "menu-foot", text: "Answers with a warning are always asked about." }) : null,
    );
    const details = h("details", { class: "menu" }, h("summary", { class: "button", "aria-haspopup": "menu" }, "Always allow…"), list);
    details.addEventListener("toggle", () => {
      if (details.open) {
        list.querySelector("button")?.focus();
        const close = (e: Event): void => {
          if (e instanceof KeyboardEvent && e.key !== "Escape") return;
          if (e.type === "pointerdown" && e.target instanceof Node && details.contains(e.target)) return;
          details.open = false;
          document.removeEventListener("pointerdown", close, true);
          document.removeEventListener("keydown", close, true);
          if (e.type === "keydown") details.querySelector("summary")?.focus();
        };
        document.addEventListener("pointerdown", close, true);
        document.addEventListener("keydown", close, true);
      }
    });
    list.addEventListener("keydown", (e) => {
      const btns = [...list.querySelectorAll("button")];
      const i = btns.findIndex((b) => b === document.activeElement);
      if (e.key === "ArrowDown") (btns[i + 1] || btns[0])?.focus();
      else if (e.key === "ArrowUp") (btns[i - 1] || btns[btns.length - 1])?.focus();
      else return;
      e.preventDefault();
    });
    return details;
  }

  function nextFocusIndex(it: BoxItem): number {
    return Math.max(0, waiting().findIndex((x) => x.id === it.id));
  }

  function refocus(index: number): void {
    if (!visible()) return;
    const active = document.activeElement;
    if (active && active !== document.body && document.contains(active)) return;
    const cards = $("held-cards").children;
    const target = cards[Math.min(index, cards.length - 1)];
    const btn = target?.querySelector<HTMLElement>("button[data-primary]");
    if (btn) btn.focus();
    else $("chat-input").focus();
  }

  return {
    poll,
    viewChanged() {
      if (visible()) render();
    },
  };
}

function ms(iso: string | undefined): number {
  const t = Date.parse(iso ?? "");
  return Number.isNaN(t) ? 0 : t;
}

function byCreated(a: BoxItem, b: BoxItem): number {
  return ms(a.created) - ms(b.created);
}

function effectClass(req: Partial<CallRequest>): string {
  if (req.discover) return "discover";
  if (req.effect === "destructive write") return "destructive";
  if (req.effect === "write") return "write";
  return "read";
}

/** Puts els into container in order, moving only what is out of place. */
function reconcile(container: Element, els: readonly Element[]): void {
  const want = new Set<Element>(els);
  for (const child of [...container.children]) if (!want.has(child)) child.remove();
  els.forEach((el, i) => {
    if (container.children[i] !== el) container.insertBefore(el, container.children[i] || null);
  });
}
