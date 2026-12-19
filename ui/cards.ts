// The owner sees a combined queue. App origins see only their own calls.
// Every decision still names one server-issued ID and its reviewed digest.

import { w } from "./words.js";
import { api, apiResponse, errorMessage, errorStatus, exactReviewNumbers, listIn, objectOf, parseReview } from "./api.js";
import { byId as $, h, icon, timeEl, refreshTimes, timestamp } from "./dom.js";
import { icons } from "./icons.js";

/** Which box a call waits in: before it is sent, or before its answer is delivered. */
type Box = "outbox" | "inbox";
type Status = "pending" | "approved" | "rejected";

/** Something the shell noticed about a call or its answer (gates.Flag). */
interface Flag {
  code?: string;
  count?: number;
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
  borrowed?: boolean;
  box: Box;
  call: string;
  node: string;
  status: Status;
  auditFailed?: boolean;
  created: string;
  request: CallRequest | null;
  content?: Received;
  flags?: Flag[];
  app?: string;
  folder?: string;
  turn?: string;
}

type Scope = "identical" | "tool-reads" | "tool";
type Decide = (path: string, body: Record<string, unknown>) => () => Promise<void>;

const POLL_MS = 2000;

type Word = Parameters<typeof w>[0];
const ALWAYS: Record<Box, ReadonlyArray<readonly [scope: Scope, label: Word, hint: Word]>> = {
  outbox: [
    ["identical", "cardSameRequest", "cardSameRequestHint"],
    ["tool-reads", "cardLookups", "cardLookupsHint"],
    ["tool", "cardAllRequests", "cardAllRequestsHint"],
  ],
  inbox: [
    ["identical", "cardSameAnswer", "cardSameAnswerHint"],
    ["tool-reads", "cardReadAnswers", "cardReadAnswersHint"],
    ["tool", "cardAllAnswers", "cardAllAnswersHint"],
  ],
};

function actionOf(req: Partial<CallRequest>, box: Box): string {
  if (req.discover) return w("cardDiscover");
  if (req.action === "Send for processing") return w("cardProcess");
  switch (req.effect) {
    case "read": return w("cardRead");
    case "write": return w("cardWrite");
    case "destructive write": return w("cardDelete");
    default: return req.action || w(box === "inbox" ? "cardAnswer" : "kindCall");
  }
}

function flagWords(f: Flag, service = ""): string {
  const n = String(f.count ?? 0);
  switch (f.code) {
    case "instruction": return w("cardInstruction");
    case "secret": return w("cardSecret");
    case "service-error": return w("cardServiceError");
    case "links": return w("cardLinks", n);
    case "emails": return w("cardEmails", n);
    case "long": return w("cardLong", n);
    case "sending-secret": return w("cardSendingSecret", service);
    case "sending-emails": return w("cardSendingEmails", service).replace("{n}", n);
    case "destructive": return w("cardDestructive", service);
    default: return f.text;
  }
}

interface BoxesOptions {
  /** Whether the chat is on screen. */
  visible: () => boolean;
  /** How many calls wait across the installation. */
  onPending: (n: number) => void;
  /** What the panel they show in is called now. */
  title: () => string;
  isStopped: () => boolean;
}

interface Boxes {
  poll: () => Promise<void>;
  /** The page shows another view: the chat may have come on screen. */
  viewChanged: () => void;
}

export function setupBoxes({ visible, onPending, title, isStopped }: BoxesOptions): Boxes {
  let pending: BoxItem[] = [];
  let busy = false;
  let timer = 0;
  let decisions = 0;
  let auditWarning = "";
  const cache = new Map<string, { sig: string; el: HTMLElement }>();
  const working = new Set<string>(); // ids with a decision on its way

  function showError(problem = ""): void {
    const line = $("held-error");
    const message = [auditWarning, problem].filter(Boolean).join(" ");
    if (line.textContent !== message) line.textContent = message;
    line.hidden = !message;
  }

  // One listener for the whole list. Individual cards come and go between polls.
  document.addEventListener("pointerdown", (e) => {
    for (const menu of $("held-cards").querySelectorAll<HTMLDetailsElement>("details.menu[open]")) {
      if (!(e.target instanceof Node) || !menu.contains(e.target)) menu.open = false;
    }
  });

  async function poll(): Promise<void> {
    if (busy || isStopped()) return;
    clearTimeout(timer);
    if (document.visibilityState === "visible") {
      busy = true;
      const before = decisions;
      try {
        const res = await apiResponse("/boxes");
        const got = parseReview(await res.text());
        if (before === decisions) {
          pending = listIn<BoxItem>(got).filter((it) => it.status === "pending").sort(byCreated);
          showError();
        }
      } catch (err) {
        if (before === decisions) {
          pending = [];
          cache.clear();
          $("held-cards").replaceChildren();
          if (errorStatus(err) !== 401) showError(w("cardReadFailed") + errorMessage(err));
        }
      } finally {
        busy = false;
      }
      if (before !== decisions) return poll(); // Discard a snapshot from before a decision.
      update();
    }
    timer = setTimeout(poll, POLL_MS);
  }

  function update(): void {
    const n = pending.length;
    const label = w("waiting", String(n));
    $("held").setAttribute("aria-label", label);
    const heading = $("held").querySelector(".decided-head");
    if (heading) heading.textContent = label;
    const badge = $("badge-chat");
    badge.hidden = n === 0;
    badge.textContent = n > 99 ? "99+" : String(n);
    const link = $("to-chat");
    link.setAttribute("aria-label", n ? `${title()}, ${label}` : title());
    if (visible()) render();
    onPending(n);
  }

  function render(): void {
    const seen = new Set<string>();
    const els = pending.map((it) => {
      seen.add(it.id);
      const sig = signature(it);
      const had = cache.get(it.id);
      const el = had?.sig === sig ? had.el : card(it);
      el.inert = working.has(it.id);
      cache.set(it.id, { sig, el });
      return el;
    });
    reconcile($("held-cards"), els);
    for (const id of cache.keys()) if (!seen.has(id)) cache.delete(id);
    $("held").hidden = pending.length === 0 && $("held-error").hidden;
    refreshTimes($("held"));
  }

  function signature(it: BoxItem): string {
    return JSON.stringify([it.box, it.app, it.node, it.created, it.borrowed, it.request?.effect, it.request?.digest, it.content?.digest, it.flags]);
  }

  // ----------------------------------------------------------- a card ---

  function card(it: BoxItem): HTMLElement {
    const box = it.box;
    const req: Partial<CallRequest> = it.request || {};
    const flags = Array.isArray(it.flags) ? it.flags : [];
    const errLine = h("p", { class: "error-line small", role: "alert", hidden: true });

    const source = it.app && it.app !== "shell" ? [it.app, it.folder].filter(Boolean).join(" / ") : "WebApps";
    const service = req.service || req.client || it.node;
    const direction = (box === "outbox" ? [source, service] : [service, source]).join(" → ");
    const head = h(
      "header",
      { class: "card-head" },
      h(
        "div",
        { class: "card-what" },
        h("span", { class: "action action-" + effectClass(req), text: actionOf(req, box) }),
        h("span", { class: "dot", "aria-hidden": "true", text: "·" }),
        h("span", { class: "service", text: req.service || req.client || "" }),
      ),
      timeEl(it.created),
    );

    const summary = req.discover ? w("cardDiscoverHint", req.service) : req.summary || req.title || req.node || it.node;
    const flagList = flags.length
      ? h(
          "ul",
          { class: "flags" + (box === "inbox" ? " prominent" : "") },
          flags.map((f) =>
            h("li", { class: "flag " + (f.level === "warn" ? "warn" : "info") }, icon(f.level === "warn" ? icons.warn : icons.info, "flag-icon"), h("span", { text: flagWords(f, req.service) }), f.match && f.code !== "secret" ? h("q", { class: "match", text: f.match }) : null),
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
      where ? h("span", {}, h("span", { class: "k", text: w("kindApp") + " " }), where) : null,
      req.askedBy ? h("span", {}, h("span", { class: "k", text: w("cardAskedBy") + " " }), req.askedBy) : null,
      it.node ? h("span", {}, h("span", { class: "k", text: w("cardTool") + " " }), h("code", { text: it.node })) : null,
      chain ? h("span", { title: w("cardChainHint") }, h("span", { class: "k", text: w("cardChain") + " " }), chain) : null,
    ].filter(Boolean);

    const exact = h(
      "details",
      { class: "exact" },
      h("summary", { text: w(box === "inbox" ? "cardAsked" : "cardSending") }),
      req.line ? h("pre", { class: "payload", text: req.line }) : null,
      req.payload ? h("pre", { class: "payload", text: JSON.stringify(req.payload, null, 2) }) : null,
      h(
        "p",
        { class: "muted small" },
        [req.kind && w("cardKind", req.kind), req.client && w("cardClient", req.client),
          req.effect && w("cardEffect", actionOf({ effect: req.effect }, box)), req.digest && w("cardDigest", String(req.digest).slice(0, 12))]
          .filter(Boolean)
          .join(" · "),
      ),
    );

    const el = h(
      "article",
      { class: `card ${it.status} ${box}`, "aria-label": `${actionOf(req, box)} ${req.service || ""}: ${summary || ""}`.trim() },
      h("p", { class: "card-route", dir: "ltr" }, w(box === "outbox" ? "queueOut" : "queueIn"), " · ", h("bdi", { text: direction })),
      head,
      summary ? h("p", { class: "summary", text: summary }) : null,
      box === "inbox" ? flagList : null,
      fields,
      box === "outbox" ? flagList : null,
      content,
      meta.length ? h("div", { class: "card-meta small" }, meta) : null,
      !exactReviewNumbers && req.payload ? h("p", { class: "error-line", role: "alert", text: w("reviewNumbers") }) : null,
      exact,
    );

    el.append(actions(it, errLine), errLine);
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
        h("span", { text: w(c.isError ? "cardError" : "cardAnswer") }),
        h("span", { class: "muted", text: w("cardCharacters", (c.chars ?? text.length).toLocaleString()) + (c.json ? " · JSON" : "") }),
      ),
      h("pre", { class: "content-text", tabindex: "0", text }),
    );
  }

  // --------------------------------------------------------- decisions ---

  function actions(it: BoxItem, errLine: HTMLElement): HTMLElement {
    const box = it.box;
    const row = h("div", { class: "card-actions" });
    const decide: Decide = (path, body) => async () => {
      if (working.has(it.id) || !row.isConnected) return;
      const next = Math.max(0, pending.findIndex((x) => x.id === it.id));
      working.add(it.id);
      const article = row.closest("article");
      if (article) article.inert = true;
      errLine.hidden = true;
      try {
        const digest = it.content?.digest ?? it.request?.digest;
        const got = await api(`/boxes/${encodeURIComponent(it.id)}/${path}`, { method: "POST", body: { digest, ...body } });
        const fresh = objectOf<BoxItem>(got); // the item as it is now
        if (fresh?.id === it.id && (fresh.status === "approved" || fresh.status === "rejected")) {
          auditWarning = fresh.auditFailed ? w("cardAuditFailed") : "";
          showError();
          decisions++;
          pending = pending.filter((x) => x.id !== it.id);
        }
      } catch (err) {
        errLine.textContent = w("cardDecideFailed") + errorMessage(err);
        errLine.hidden = false;
      } finally {
        working.delete(it.id);
        if (article) article.inert = false;
      }
      update();
      refocus(next);
      void poll();
    };

    const approve = h("button", { class: "button primary", type: "button", onclick: decide("approve", {}) }, w(box === "outbox" ? "remoteApprove" : "cardDeliver"));
    approve.dataset.primary = "1";
    const reject = h("button", { class: "button", type: "button", onclick: decide("reject", {}) }, w(box === "outbox" ? "remoteDecline" : "cardWithhold"));
    row.append(approve, reject);

    if (box === "inbox" && it.content && !it.request?.discover) {
      const editor = h("div", { class: "editor", hidden: true });
      const area = h("textarea", { class: "edit-text", rows: 8, "aria-label": w("cardInstead"), spellcheck: "false" });
      area.value = it.content.text || "";
      const deliverEdited = h(
        "button",
        { class: "button primary", type: "button", onclick: () => decide("approve", { text: area.value })() },
        w("cardEditedDeliver"),
      );
      const cancel = h("button", { class: "button", type: "button", onclick: () => toggleEdit(false) }, w("cancel"));
      editor.append(area, h("div", { class: "card-actions" }, deliverEdited, cancel));
      const edit = h("button", { class: "button", type: "button", "aria-expanded": "false", onclick: () => toggleEdit(true) }, w("cardEdit"));
      const menu = it.borrowed ? null : alwaysMenu(it, decide);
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
    if (!it.borrowed) row.append(alwaysMenu(it, decide));
    return row;
  }

  function alwaysMenu(it: BoxItem, decide: Decide): HTMLDetailsElement {
    const warned = (it.flags || []).some((f) => f.level === "warn");
    const list = h(
      "div",
      { class: "menu-list", role: "menu", "aria-label": w("cardAlways") },
      ALWAYS[it.box].filter(([scope]) => scope !== "tool-reads" || it.request?.effect === "read").map(([scope, label, hint]) =>
        h(
          "button",
          {
            class: "menu-item",
            type: "button",
            role: "menuitem",
            tabindex: -1,
            onclick: () => {
              details.open = false;
              void decide("always", { scope })();
            },
          },
          h("span", { class: "menu-label", text: w(label) }),
          h("span", { class: "menu-hint", text: w(hint) }),
        ),
      ),
      warned && it.box === "inbox" ? h("p", { class: "menu-foot", text: w("cardWarned") }) : null,
    );
    const summary = h("summary", { class: "button", "aria-haspopup": "menu" }, w("cardAlways"));
    const details = h("details", { class: "menu" }, summary, list);
    const btns = [...list.querySelectorAll("button")];
    details.addEventListener("toggle", () => {
      if (details.open && !list.contains(document.activeElement)) btns[0]?.focus();
    });
    details.addEventListener("focusout", (e) => {
      if (e.relatedTarget instanceof Node && !details.contains(e.relatedTarget)) details.open = false;
    });
    details.addEventListener("keydown", (e) => {
      if (details.open && (e.key === "Escape" || e.key === "Tab")) {
        if (e.key === "Escape") e.preventDefault();
        details.open = false;
        summary.focus();
        return;
      }
      const i = btns.findIndex((b) => b === document.activeElement);
      const next = e.key === "ArrowDown" ? btns[i + 1] ?? btns[0]
        : e.key === "ArrowUp" ? btns[i - 1] ?? btns.at(-1)
        : details.open && e.key === "Home" ? btns[0] : details.open && e.key === "End" ? btns.at(-1) : null;
      if (!next) return;
      e.preventDefault();
      details.open = true;
      next.focus();
    });
    return details;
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

function byCreated(a: BoxItem, b: BoxItem): number {
  return timestamp(a.created) - timestamp(b.created);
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
