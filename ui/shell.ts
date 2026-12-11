// The shell's page: its icons (home), one app or the chat filling the page, a
// split of them, and the settings, each at an address of its own (layout.ts),
// so the browser's history, tabs, windows and bookmarks do the rest.

import { w, lang } from "./words.js";
import { setupRemote } from "./remote.js";
import { api, errorMessage, errorStatus, listIn, takeToken, forgetToken, onUnauthorised, askPeers, answerPeers } from "./api.js";
import { byId as $, h, icon, clear, timeEl, refreshTimes } from "./dom.js";
import { icons } from "./icons.js";
import { setupChat, chatShown } from "./chat.js";
import { setupBoxes } from "./cards.js";
import { CHAT, hashOf, viewOf, type View } from "./layout.js";
import { setupStage, type Stage } from "./stage.js";

/** An installed app (shell.AppInfo). */
interface App {
  id: string;
  name: string;
  version?: string;
  icon?: string;
  url: string;
}

/** Something that happened in the shell (shell.activity). */
interface ActivityItem {
  at: string;
  kind: string; // turn | decision | call
  app?: string;
  folder?: string;
  text: string;
}

const prefs = {
  /** The preference saved under key, or undefined when there is none. */
  get(key: string): unknown {
    try {
      const v = localStorage.getItem("webapps-shell-" + key);
      return v === null ? undefined : (JSON.parse(v) as unknown);
    } catch {
      return undefined;
    }
  },
  set(key: string, value: unknown): void {
    try {
      localStorage.setItem("webapps-shell-" + key, JSON.stringify(value));
    } catch {
      // private mode: preferences last for this page only
    }
  },
};

// ------------------------------------------------------------------ token ---

let stopped = false;
/** A public home: the apps a web server offers anyone, and nothing of a person's (no chat, settings or sign-in). */
let publicMode = false;

function showNoToken(): void {
  stopped = true;
  stage?.hide();
  $("home").hidden = true;
  $("settings").hidden = true;
  $("no-token").hidden = false;
}

// ---------------------------------------------------------------- views ---

let apps: App[] = [];
let appsLoaded = false;
let view: View = { kind: "home" };
let stage: Stage | null = null;
const viewListeners: Array<() => void> = [];

/** Goes to a view: a new entry in the browser's history, or (replace) this one changed, as a dragged line does. */
function go(v: View, replace = false): void {
  const hash = hashOf(v);
  const url = location.pathname + location.search + (hash ? "#" + hash : "");
  if (url !== location.pathname + location.search + location.hash) {
    if (replace) history.replaceState(null, "", url);
    else history.pushState(null, "", url);
  }
  route();
}

function route(): void {
  if (stopped) return;
  let v = viewOf(location.hash);
  if (publicMode && v.kind === "settings") v = { kind: "home" };
  if (v.kind === "panes") {
    const known = v.panes.filter((k) => (k === CHAT ? !publicMode : apps.some((a) => a.id === k)));
    if (known.length < v.panes.length) {
      if (!appsLoaded) return; // the list hasn't arrived yet
      // An app that is no longer installed: the rest of the view, or the icons.
      v = known.length ? { ...v, panes: known, sizes: [] } : { kind: "home" };
      go(viewOf(hashOf(v)), true);
      return;
    }
  }
  view = v;
  $("home").hidden = v.kind !== "home";
  $("settings").hidden = v.kind !== "settings";
  if (v.kind === "panes") stage?.show(v);
  else stage?.hide();
  if (v.kind === "settings") {
    $("split-on", HTMLInputElement).checked = splitOn();
    $("name-input", HTMLInputElement).value = shellName;
    $("name-saved").textContent = "";
  }
  setTitle();
  for (const fn of viewListeners) fn();
}

/** The tab's title and icon: the app's own when one app fills the page. */
/** What the person calls the shell on this computer (/shell/name), and whether they have named it yet. */
let shellName = "WebApps";
let named = true;

function showName(): void {
  $("home-title").textContent = shellName;
  $("welcome").hidden = named;
  $("welcome-keep").textContent = w("keep", shellName);
  setTitle();
}

async function loadName(): Promise<void> {
  try {
    const got = (await api("/shell/name")) as { name?: unknown; named?: unknown } | null;
    if (typeof got?.name === "string" && got.name) shellName = got.name;
    named = got?.named !== false;
    $("welcome-name", HTMLInputElement).value = shellName;
  } catch {
    // The name stays WebApps until it can be read.
  }
  showName();
}

/** Names it, and says in errorEl why its icon on the computer didn't take the name, if it didn't. */
async function putName(name: string, errorEl: HTMLElement): Promise<boolean> {
  errorEl.hidden = true;
  try {
    const got = (await api("/shell/name", { method: "PUT", body: { name } })) as { name?: unknown; error?: unknown } | null;
    if (typeof got?.name === "string") shellName = got.name;
    named = true;
    if (typeof got?.error === "string" && got.error) {
      errorEl.textContent = w("renameFailed") + got.error;
      errorEl.hidden = false;
    }
    showName();
    return true;
  } catch (err) {
    errorEl.textContent = w("renameFailed") + errorMessage(err);
    errorEl.hidden = false;
    return false;
  }
}

async function saveName(): Promise<void> {
  const input = $("name-input", HTMLInputElement);
  $("name-saved").textContent = "";
  if (await putName(input.value, $("name-error"))) {
    input.value = shellName;
    $("name-saved").textContent = w("saved");
  }
}

function setTitle(): void {
  let base = shellName;
  let favicon = "/shell/icon.svg";
  if (view.kind === "settings") base = w("settings");
  else if (view.kind === "panes") {
    const panes = view.panes;
    base = panes.map((k) => (k === CHAT ? "Chat" : apps.find((a) => a.id === k)?.name || k)).join(" · ");
    const only = panes.length === 1 ? apps.find((a) => a.id === panes[0]) : undefined;
    if (only?.icon) favicon = only.icon;
  }
  document.title = pendingTotal ? `(${pendingTotal}) ${base}` : base;
  const link = $("favicon", HTMLLinkElement);
  if (link.getAttribute("href") !== favicon) link.href = favicon;
}

let pendingTotal = 0;
function setPendingTotal(n: number): void {
  pendingTotal = n;
  stage?.attention(n > 0);
  setTitle();
}

const splitOn = (): boolean => prefs.get("split") === true;

// ----------------------------------------------------------------- home ---

function tileFor(app: App): HTMLElement {
  const letter = h("span", { class: "app-letter", text: (app.name || app.id || "?").trim().charAt(0).toUpperCase() });
  letter.style.setProperty("--hue", String(hue(app.id)));
  const art = h("span", { class: "app-art", "aria-hidden": "true" }, letter);
  if (app.icon) {
    const img = h("img", { src: app.icon, alt: "", width: 64, height: 64, loading: "lazy", draggable: "false" });
    img.addEventListener("load", () => art.classList.add("has-image"));
    img.addEventListener("error", () => img.remove());
    art.prepend(img);
  }
  return art;
}

function hue(s: string): number {
  let n = 0;
  for (const c of String(s)) n = (n * 31 + c.charCodeAt(0)) % 360;
  return n;
}

function renderApps(): void {
  const grid = $("app-grid");
  clear(grid);
  for (const app of apps) {
    // A plain link: a click opens the app in this tab, Cmd or Ctrl and click (or the middle button) in a new one,
    // and the browser's own menu offers a new window, copying the address, and the rest.
    const link = h(
      "a",
      { class: "app-tile", href: "#app=" + encodeURIComponent(app.id), title: app.version ? `${app.name} ${app.version}` : app.name },
      tileFor(app),
      h("span", { class: "app-name", text: app.name || app.id }),
    );
    grid.append(h("li", {}, link));
  }
  $("apps-empty").hidden = apps.length > 0;
}

/** The address changed: its view, and back on the home from elsewhere, the apps as they are now (one an agent installed
 *  meanwhile too). route() alone never loads them, as loadApps() routes once they arrive. */
function navigate(): void {
  const from = view.kind;
  route();
  if (view.kind === "home" && from !== "home" && appsLoaded) void loadApps();
}

async function loadApps(): Promise<void> {
  try {
    const got = await api(publicMode ? "/shell/public" : "/shell/apps");
    apps = listIn<App>(got, "apps");
    appsLoaded = true;
    $("apps-error").hidden = true;
  } catch (err) {
    if (errorStatus(err) === 401) return;
    $("apps-error").textContent = w("appsError") + errorMessage(err);
    $("apps-error").hidden = false;
  }
  renderApps();
  route();
}

// -------------------------------------------------------------- activity ---

const KIND_LABEL: Record<string, string> = { turn: w("kindTurn"), decision: w("kindDecision"), call: w("kindCall"), app: w("kindApp") };
let activityTimer = 0;
let activityBusy = false;

async function pollActivity(): Promise<void> {
  clearTimeout(activityTimer);
  if (stopped || view.kind !== "settings" || document.visibilityState !== "visible") return;
  if (!activityBusy) {
    activityBusy = true;
    try {
      const got = await api("/shell/activity");
      renderActivity(listIn<ActivityItem>(got, "items"));
      $("activity-error").hidden = true;
    } catch (err) {
      if (errorStatus(err) !== 401) {
        $("activity-error").textContent = "Couldn't read the activity: " + errorMessage(err);
        $("activity-error").hidden = false;
      }
    } finally {
      activityBusy = false;
    }
  }
  activityTimer = setTimeout(pollActivity, 3000);
}

let activitySig = "";
function renderActivity(items: readonly ActivityItem[]): void {
  const sorted = [...items].sort((a, b) => ms(b.at) - ms(a.at));
  const sig = JSON.stringify(sorted);
  const list = $("activity-list");
  if (sig !== activitySig) {
    activitySig = sig;
    clear(list);
    for (const it of sorted) {
      const where = [it.app, it.folder].filter(Boolean).join(" / ");
      list.append(
        h(
          "li",
          { class: "activity-item kind-" + (it.kind || "other") },
          h("span", { class: "activity-dot", "aria-hidden": "true" }),
          h(
            "div",
            { class: "activity-body" },
            h("div", { class: "activity-text", text: it.text || "" }),
            h(
              "div",
              { class: "activity-meta" },
              h("span", { class: "kind", text: KIND_LABEL[it.kind] || it.kind || "" }),
              where ? h("span", { class: "where", text: where }) : null,
              timeEl(it.at),
            ),
          ),
        ),
      );
    }
  } else refreshTimes(list);
  $("activity-empty").hidden = sorted.length > 0;
  $("activity-updated").textContent = w("activityEvery");
}

function ms(iso: string): number {
  const t = Date.parse(iso);
  return Number.isNaN(t) ? 0 : t;
}

// ----------------------------------------------------------------- start ---

async function start(): Promise<void> {
  onUnauthorised(() => {
    forgetToken();
    showNoToken();
  });
  // A tab opened from another (Cmd or Ctrl and click) asks that one for the token.
  const tok = takeToken() || (await askPeers());
  if (!tok && (await startPublic())) return;
  if (!tok) {
    showNoToken();
    // The shell's own address with its token, given to this tab after all (webapps-shell open): start again with it.
    window.addEventListener("hashchange", () => {
      if (new URLSearchParams(location.hash.slice(1)).has("token")) location.reload();
    });
    return;
  }
  answerPeers();
  setupRemote();

  document.documentElement.lang = lang;
  $("to-chat-label").textContent = w("chat");
  $("to-settings-label").textContent = w("settings");
  $("settings-home-label").textContent = w("apps");
  $("settings-title").textContent = w("settings");
  $("apps-title").textContent = w("apps");
  for (const [id, key] of [
    ["name-title", "nameTitle"], ["name-label", "nameLabel"], ["name-help", "nameHelp"], ["name-save", "save"],
    ["split-title", "splitTitle"], ["split-label", "splitLabel"], ["split-help", "splitHelp"],
    ["activity-title", "activity"], ["activity-empty", "activityNone"],
  ] as const) $(id).textContent = w(key);
  $("apps-none").textContent = w("appsNone");
  const [before, after] = w("appsHow").split("{name}");
  $("apps-how").replaceChildren(before ?? "", h("code", { text: "webapps-shell install <folder>" }), after ?? "");
  $("welcome-title").textContent = w("welcome");
  $("welcome-text").textContent = w("nameIt");
  $("welcome-save").textContent = w("save");
  $("to-chat").prepend(icon(icons.chat));
  $("to-settings").prepend(icon(icons.settings));
  $("settings-home").prepend(icon(icons.grid));
  $("welcome").addEventListener("submit", (e) => {
    e.preventDefault();
    void putName($("welcome-name", HTMLInputElement).value, $("welcome-error"));
  });
  $("welcome-keep").addEventListener("click", () => void putName(shellName, $("welcome-error")));
  $("split-on").addEventListener("change", () => {
    prefs.set("split", $("split-on", HTMLInputElement).checked);
  });
  $("name-form").addEventListener("submit", (e) => {
    e.preventDefault();
    void saveName();
  });

  stage = setupStage({ apps: () => apps, splitOn, go });
  const chatVisible = (): boolean => !stopped && !!stage?.hasChat() && document.visibilityState === "visible";
  const boxes = setupBoxes({ visible: chatVisible, onPending: setPendingTotal, isStopped: () => stopped });
  const chat = setupChat({ isStopped: () => stopped });
  viewListeners.push(() => {
    void pollActivity();
    boxes.viewChanged();
    if (chatVisible()) chatShown();
  });
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") {
      void pollActivity();
      void boxes.poll();
    }
  });
  window.addEventListener("hashchange", navigate);
  window.addEventListener("popstate", navigate);
  window.addEventListener("focus", () => {
    if (view.kind === "home") void loadApps();
  });

  route();
  void loadName().then(() => {
    if (view.kind === "settings") $("name-input", HTMLInputElement).value = shellName;
  });
  void loadApps();
  void boxes.poll();
  chat.start();
}

/** A public home, when this is one (/shell/public answers): its apps' icons, each opening on the stage. */
async function startPublic(): Promise<boolean> {
  let got: unknown;
  try {
    const res = await fetch("/shell/public", { credentials: "omit" });
    if (!res.ok) return false;
    got = await res.json();
  } catch {
    return false;
  }
  publicMode = true;
  document.documentElement.lang = lang;
  for (const id of ["to-chat", "to-settings", "to-remote", "welcome"]) $(id).hidden = true;
  const name = (got as { name?: unknown }).name;
  if (typeof name === "string" && name) shellName = name;
  $("home-title").textContent = shellName;
  $("apps-title").textContent = w("apps");
  $("apps-none").textContent = w("appsNone");
  stage = setupStage({ apps: () => apps, splitOn: () => false, go, chat: false });
  apps = listIn<App>(got, "apps");
  appsLoaded = true;
  renderApps();
  window.addEventListener("hashchange", route);
  window.addEventListener("popstate", route);
  route();
  return true;
}

void start();
