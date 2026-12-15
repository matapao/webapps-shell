// An app's maker, a pane of the stage like any app: the app as it is now fills it, and on its right a panel
// holds the conversation with the person's own agent, which works in the app's own folder, what a version
// changed in the app's files, and the app's versions, each to go back to. Every turn that changed the app is
// a version (the shell's revisions); the app reloads as one ends. WebApps shapes nothing of the app: what it
// is and looks like is the person's and their agent's.

import { w } from "./words.js";
import { api, errorMessage, isRecord, listIn, text } from "./api.js";
import { h, icon, clear, timeEl, refreshTimes, fullTime } from "./dom.js";
import { icons } from "./icons.js";
import { Conversation, conversationDom } from "./chat.js";

/** An app as the maker needs it (the shell's apps, with what the shell keeps of each). */
export interface MakerApp {
  id: string;
  installation?: string;
  name: string;
  url: string;
  locked?: boolean;
  maker?: boolean;
  copyOf?: string;
}

interface Revision {
  hash: string;
  message: string;
  at: string;
  files: number;
  added: number;
  removed: number;
}

interface FileChange {
  path: string;
  from?: string;
  status: "added" | "removed" | "changed";
  added: number;
  removed: number;
  binary?: boolean;
  patch?: string;
}

export interface MakerOptions {
  /** Devices may manage versions, but never start or resume an agent. */
  agent: boolean;
  /** The app, as the shell said last. */
  app: () => MakerApp | undefined;
  /** An app's name by its id. */
  nameOf: (id: string) => string;
  isStopped: () => boolean;
  /** The apps changed here (a lock, a copy, a version): read them again. */
  appsChanged: () => Promise<void>;
  /** Opens a view by its address's fragment. */
  open: (hash: string) => void;
  /** Opens where the app is kept besides this computer: this computer's alone, so none on a device. */
  storage?: () => void;
  /** Saves the app as a file to send (catalogue.ts): this computer's alone, as storage is. */
  share?: () => Promise<void>;
}

export interface Maker {
  el: HTMLElement;
  dispose: () => void;
  /** It came on screen, or its app changed. */
  shown: () => void;
  /** Its app's files changed under it: the app and its versions are loaded anew. */
  changed: () => void;
}

const WIDTHS = [
  { key: "full", word: "widthFull", px: 0 },
  { key: "tablet", word: "widthTablet", px: 820 },
  { key: "phone", word: "widthPhone", px: 390 },
] as const;

const TABS = [
  { key: "chat", word: "chat" },
  { key: "changes", word: "tabChanges" },
  { key: "history", word: "tabHistory" },
] as const;
type Tab = (typeof TABS)[number]["key"];

let makers = 0;

export function makerKey(id: string, installation = ""): string {
  return "webapps-shell-make-" + id + (installation ? ":" + installation : "");
}

export function makeMaker(id: string, o: MakerOptions): Maker {
  const n = ++makers;
  const uid = (part: string): string => `maker-${n}-${part}`;
  const app = (): MakerApp => o.app() ?? { id, name: id, url: "about:blank" };
  const installation = app().installation ?? "";
  const locked = (): boolean => Boolean(app().locked);
  let loads = 0;
  let tab: Tab = o.agent ? "chat" : "history";
  let selected = ""; // the version whose changes show; "" the newest
  let versions: Revision[] = [];

  // ------------------------------------------------------------ the app ---

  const frame = h("iframe", { class: "maker-frame" });
  const frameBox = h("div", { class: "maker-frame-box" }, frame);
  /** The app loaded again: its address with a query of its own, so even the same address loads anew. */
  function reload(): void {
    const url = app().url;
    const at = url.indexOf("#");
    const base = at < 0 ? url : url.slice(0, at);
    frame.src = base + (base.includes("?") ? "&" : "?") + "v=" + ++loads + (at < 0 ? "" : url.slice(at));
  }

  const widths = h("div", { class: "segmented", role: "radiogroup", "aria-label": w("previewWidth") });
  for (const wd of WIDTHS) {
    const rid = uid("w-" + wd.key);
    widths.append(
      h("input", {
        type: "radio",
        name: uid("width"),
        id: rid,
        checked: wd.key === "full",
        onchange: () => {
          frameBox.style.setProperty("--frame-w", wd.px ? wd.px + "px" : "100%");
          frameBox.classList.toggle("framed", wd.px > 0);
        },
      }),
      h("label", { for: rid, text: w(wd.word) }),
    );
  }
  const side = h("aside", { class: "maker-side", id: uid("side"), "aria-label": w("panel") });
  const panelButton = h("button", { class: "icon-button", type: "button", "aria-controls": side.id, "aria-expanded": "true", title: w("panel"), "aria-label": w("panel") }, icon(icons.panel));
  panelButton.addEventListener("click", () => {
    const open = side.hidden;
    side.hidden = !open;
    panelButton.setAttribute("aria-expanded", String(open));
  });
  const bar = h(
    "div",
    { class: "maker-bar", role: "toolbar", "aria-label": w("previewOf", app().name) },
    widths,
    h("button", { class: "icon-button", type: "button", title: w("reload"), "aria-label": w("reload"), onclick: reload }, icon(icons.reload)),
    h("span", { class: "maker-bar-gap" }),
    panelButton,
  );
  const view = h("div", { class: "maker-view" }, bar, frameBox);

  // ---------------------------------------------------------- the panel ---

  const title = h("h2", { class: "maker-title", id: uid("title") });
  const sub = h("p", { class: "maker-sub muted small" });
  const lockButton = h("button", { class: "button", type: "button" });
  const copyButton = h("button", { class: "button", type: "button" });
  const storage = o.storage;
  const storageButton = storage
    ? h("button", { class: "button", type: "button", onclick: storage }, icon(icons.storage), w("storage"))
    : null;
  const headError = h("p", { class: "error-line", role: "alert", hidden: true });
  const share = o.share;
  const shareButton = share
    ? h("button", { class: "button", type: "button", title: w("shareOf", app().name), onclick: () => {
        void share().catch((err: unknown) => {
          headError.textContent = errorMessage(err);
          headError.hidden = false;
        });
      } }, icon(icons.share), w("share"))
    : null;
  const head = h("header", { class: "maker-head" }, h("div", { class: "maker-names" }, title, sub), h("div", { class: "maker-actions" }, lockButton, copyButton, storageButton, shareButton), headError);

  const tabButtons = new Map<Tab, HTMLButtonElement>();
  const panels = new Map<Tab, HTMLElement>();
  const tablist = h("div", { class: "maker-tabs", role: "tablist", "aria-labelledby": title.id });
  const tabs = TABS.filter((t) => o.agent || t.key !== "chat");
  for (const t of tabs) {
    const b = h("button", { class: "maker-tab", type: "button", role: "tab", id: uid("tab-" + t.key), "aria-controls": uid("panel-" + t.key), text: w(t.word) });
    b.addEventListener("click", () => showTab(t.key));
    b.addEventListener("keydown", (e) => {
      const i = tabs.findIndex((x) => x.key === t.key);
      let to = -1;
      if (e.key === "ArrowRight") to = (i + 1) % tabs.length;
      else if (e.key === "ArrowLeft") to = (i - 1 + tabs.length) % tabs.length;
      else if (e.key === "Home") to = 0;
      else if (e.key === "End") to = tabs.length - 1;
      const next = tabs[to];
      if (!next) return;
      e.preventDefault();
      showTab(next.key);
      tabButtons.get(next.key)?.focus();
    });
    tabButtons.set(t.key, b);
    tablist.append(b);
    panels.set(t.key, h("div", { class: "maker-panel panel-" + t.key, role: "tabpanel", id: uid("panel-" + t.key), "aria-labelledby": b.id, tabindex: t.key === "chat" ? null : "0" }));
  }

  function showTab(t: Tab): void {
    tab = t;
    for (const [key, b] of tabButtons) {
      b.setAttribute("aria-selected", String(key === t));
      b.tabIndex = key === t ? 0 : -1;
    }
    for (const [key, p] of panels) p.hidden = key !== t;
    if (t === "history") void loadVersions();
    if (t === "changes") void loadChanges();
  }

  // The conversation: the person's agent, working in the app's own folder.
  const conv = conversationDom(uid("conv"));
  const conversation: Conversation | null = o.agent ? new Conversation(conv.els, {
    key: makerKey(id, installation),
    body: { make: id, installation },
    isStopped: o.isStopped,
    blocked: () => {
      if (app().maker) return w("makerLockedNote", app().name);
      return locked() ? w("lockedNote", app().name) : "";
    },
    empty: () => h("div", { class: "chat-empty" }, h("p", { text: w("makeEmpty", app().name) }), h("p", { class: "muted small", text: w("makeEmptyMore") })),
    onDone: (end) => {
      // Whatever the turn did, the app as it is now.
      reload();
      if (!end.revision) return;
      conversation?.add("note", w("keptVersion"));
      selected = "";
      void o.appsChanged();
      if (tab === "history") void loadVersions();
      if (tab === "changes") void loadChanges();
    },
  }) : null;
  panels.get("chat")?.append(conv.root);

  // ----------------------------------------------------------- versions ---

  /** A version's line as the person reads it: the shell's own (revisions.go) in the page's words, theirs as written. */
  function said(message: string): string {
    const m = /^(Made|Installed|A copy of|Back to:|From the folder:) (.+)$/s.exec(message);
    if (message === "As it was") return w("vAsWas");
    if (message === "Before going back") return w("vBeforeBack");
    if (!m) return message;
    const rest = m[2] ?? "";
    if (m[1] === "Made") return w("vMade", rest);
    if (m[1] === "Installed") return w("vInstalled", rest);
    if (m[1] === "A copy of") return w("aCopy", rest);
    if (m[1] === "From the folder:") return w("vFromFolder", fullTime(rest));
    return w("vBack", said(rest));
  }

  async function loadVersions(): Promise<Revision[]> {
    const panel = panels.get("history");
    try {
      versions = listIn<Revision>(await api(`/shell/apps/${encodeURIComponent(id)}/revisions`), "revisions");
      if (panel) renderVersions(panel);
    } catch (err) {
      if (panel) panel.replaceChildren(h("p", { class: "error-line", role: "alert", text: w("historyError") + errorMessage(err) }));
    }
    return versions;
  }

  function counts(added: number, removed: number): HTMLElement {
    const label = w("linesAddedRemoved").replace("{added}", String(added)).replace("{removed}", String(removed));
    return h("span", { class: "counts", title: label }, h("span", { class: "visually-hidden", text: label }), h("span", { class: "plus", "aria-hidden": "true", text: "+" + added }), h("span", { class: "minus", "aria-hidden": "true", text: "−" + removed }));
  }

  function renderVersions(panel: HTMLElement): void {
    clear(panel);
    if (!versions.length) {
      panel.append(h("p", { class: "empty small", text: w("historyNone") }));
      return;
    }
    const list = h("ol", { class: "versions" });
    versions.forEach((v, i) => {
      const goBack = h("button", { class: "button", type: "button", text: w("goBack"), disabled: i === 0 || locked() });
      goBack.addEventListener("click", () => void back(v, goBack));
      list.append(
        h(
          "li",
          { class: "version" + (i === 0 ? " current" : "") },
          h("div", { class: "version-text" }, h("strong", { text: said(v.message) }), i === 0 ? h("span", { class: "tag", text: w("now") }) : null),
          h("div", { class: "version-meta muted small" }, timeEl(v.at), counts(v.added, v.removed)),
          h(
            "div",
            { class: "version-actions" },
            h("button", {
              class: "button",
              type: "button",
              text: w("seeChanges"),
              onclick: () => {
                selected = v.hash;
                showTab("changes");
                tabButtons.get("changes")?.focus();
              },
            }),
            goBack,
          ),
        ),
      );
    });
    panel.append(list);
  }

  async function back(v: Revision, button: HTMLButtonElement): Promise<void> {
    button.disabled = true;
    try {
      await api(`/shell/apps/${encodeURIComponent(id)}/restore`, { method: "POST", installation, body: { hash: v.hash } });
      selected = "";
      reload();
      await loadVersions();
      void o.appsChanged();
    } catch (err) {
      button.disabled = false;
      panels.get("history")?.prepend(h("p", { class: "error-line", role: "alert", text: w("goBackError") + errorMessage(err) }));
    }
  }

  // ------------------------------------------------------------ changes ---

  async function loadChanges(): Promise<void> {
    const panel = panels.get("changes");
    if (!panel) return;
    if (!selected || !versions.length) await loadVersions();
    const v = versions.find((x) => x.hash === selected) ?? versions[0];
    if (!v) {
      panel.replaceChildren(h("p", { class: "empty small", text: w("changesNone") }));
      return;
    }
    try {
      const files = listIn<FileChange>(await api(`/shell/apps/${encodeURIComponent(id)}/revisions/${v.hash}`), "files");
      panel.replaceChildren(
        h("div", { class: "changes-head" }, h("h3", { text: w("changesIn", said(v.message)) }), h("div", { class: "muted small" }, timeEl(v.at), counts(v.added, v.removed))),
        files.length ? h("div", { class: "files" }, files.map(fileEl)) : h("p", { class: "empty small", text: w("changesNone") }),
      );
    } catch (err) {
      panel.replaceChildren(h("p", { class: "error-line", role: "alert", text: w("historyError") + errorMessage(err) }));
    }
  }

  const STATUS_WORD = { added: "fileAdded", removed: "fileRemoved", changed: "fileChanged" } as const;

  function fileEl(f: FileChange): HTMLElement {
    const summary = h(
      "summary",
      { class: "file-sum" },
      h("span", { class: "file-status status-" + f.status, text: w(STATUS_WORD[f.status]) }),
      h("span", { class: "file-path", text: f.path }),
      f.from ? h("span", { class: "muted small", text: w("fileFrom", f.from) }) : null,
      counts(f.added, f.removed),
    );
    const body = f.binary ? h("p", { class: "muted small file-note", text: w("fileBinary") }) : diffEl(f.patch || "");
    return h("details", { class: "file", open: f.added + f.removed <= 400 }, summary, body);
  }

  /** A unified diff, its lines marked as added, removed or kept; each keeps its + or − too. */
  function diffEl(patch: string): HTMLElement {
    const lines = patch.replace(/\n$/, "").split("\n");
    const start = lines.findIndex((l) => l.startsWith("@@"));
    const pre = h("pre", { class: "diff" });
    for (const line of start < 0 ? [] : lines.slice(start)) {
      let cls = "ctx";
      if (line.startsWith("@@")) cls = "hunk";
      else if (line.startsWith("+")) cls = "add";
      else if (line.startsWith("-")) cls = "del";
      pre.append(h("span", { class: "diff-line " + cls, text: line + "\n" }));
    }
    return pre;
  }

  // -------------------------------------------------------- lock, copy ---

  function renderHead(): void {
    const a = app();
    title.textContent = w("making", a.name);
    sub.textContent = a.copyOf ? w("aCopy", o.nameOf(a.copyOf)) : "";
    sub.hidden = !a.copyOf;
    clear(lockButton);
    lockButton.append(icon(icons.lock), w(a.maker ? "makerLocked" : a.locked ? "locked" : "lock"));
    lockButton.setAttribute("aria-pressed", String(Boolean(a.locked)));
    lockButton.disabled = Boolean(a.maker);
    lockButton.title = a.maker ? w("makerLockedNote", a.name) : "";
    clear(copyButton);
    copyButton.append(icon(icons.copy), w("makeCopy"));
    copyButton.title = w("makeCopyOf", a.name);
    copyButton.disabled = Boolean(a.locked);
    if (storageButton) storageButton.title = w("storageOf", a.name);
    frame.title = w("previewOf", a.name);
    bar.setAttribute("aria-label", w("previewOf", a.name));
  }

  function failed(prefix: string, err: unknown): void {
    headError.textContent = prefix + errorMessage(err);
    headError.hidden = false;
  }

  lockButton.addEventListener("click", () => {
    headError.hidden = true;
    lockButton.disabled = true;
    api(`/shell/apps/${encodeURIComponent(id)}/lock`, { method: "PUT", installation, body: { locked: !locked() } })
      .then(() => o.appsChanged())
      .catch((err: unknown) => failed(w("lockError"), err))
      .finally(() => {
        lockButton.disabled = Boolean(app().maker);
      });
  });
  copyButton.addEventListener("click", () => {
    headError.hidden = true;
    copyButton.disabled = true;
    api(`/shell/apps/${encodeURIComponent(id)}/copy`, { method: "POST", installation, body: { name: w("copyName", app().name) } })
      .then(async (got) => {
        await o.appsChanged();
        const newId = isRecord(got) ? text(got.id) : "";
        if (newId) o.open("make=" + encodeURIComponent(newId));
      })
      .catch((err: unknown) => failed(w("copyError"), err))
      .finally(() => {
        copyButton.disabled = locked();
      });
  });

  side.append(head, tablist, ...panels.values());
  const el = h("section", { class: "maker", "aria-labelledby": title.id }, view, side);
  renderHead();
  showTab(tab);
  reload();
  conversation?.start();

  let shownLocked = locked();
  return {
    el,
    dispose() {
      conversation?.dispose();
      el.remove();
    },
    shown() {
      renderHead();
      conversation?.shown();
      if (shownLocked !== locked()) {
        shownLocked = locked();
        conversation?.refresh();
        if (tab === "history") renderVersions(panels.get("history") ?? h("div"));
      }
      refreshTimes(side);
    },
    changed() {
      reload();
      void loadVersions();
    },
  };
}
