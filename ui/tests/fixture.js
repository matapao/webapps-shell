// Loaded in place of the shell module. Run through interface.mjs.
const [locale, role] = location.search.slice(1).split("&");
if (role === "pwa") Object.defineProperty(navigator, "standalone", { value: true });
const rawJSON = JSON.rawJSON;
if (role === "legacy") {
  const parse = JSON.parse;
  JSON.parse = (s, reviver) => parse(s, reviver && ((key, value) => reviver(key, value)));
  delete JSON.rawJSON;
}
Object.defineProperty(navigator, "languages", { value: [locale] });
const { w, lang } = await import("/shell/js/words.js");
const { showDeviceCode } = await import("/shell/js/remote.js");
const { setupBoxes } = await import("/shell/js/cards.js");
const { showConnectors } = await import("/shell/js/connectors.js");
const { openAdd } = await import("/shell/js/catalogue.js");
const { makerKey } = await import("/shell/js/maker.js");
const { openStorage } = await import("/shell/js/storage.js");
const { Conversation, conversationDom } = await import("/shell/js/chat.js");
const query = (selector) => document.querySelector(selector);
function check(ok, why) {
  if (!ok) throw new Error(why);
}

// Wait on queued browser tasks, never on elapsed time.
function nextTask() {
  return new Promise((done) => {
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = () => { port1.close(); port2.close(); done(); };
    port2.postMessage(1);
  });
}

async function until(condition, why) {
  for (let i = 0; i < 100; i++) {
    if (condition()) return;
    await nextTask();
  }
  throw new Error(why);
}

const json = (x, status = 200) => Response.json(x, { status });
const seat = role === "seat";
const profile = "0123456789abcdef0123456789abcdef";
const prefix = "webapps-shell-" + (role === "legacy" || seat ? "" : profile + "-");
const channels = [];
window.BroadcastChannel = class extends BroadcastChannel {
  constructor(name) { super(name); channels.push(name); }
};
let edit = false;
const app = (id, installation) => ({ id, installation, build: "original", name: id.toUpperCase(), url: "/frame?" + installation });
let apps = [app("a", "first"), app("b", "second")];
let views = [];
const requests = [];
const body = (path, method = "POST") => requests.find((r) => r.path === path && r.method === method)?.body;
let push;
const events = new ReadableStream({ start(c) {
  push = (data) => c.enqueue(new TextEncoder().encode("data: " + JSON.stringify(data) + "\n\n"));
} });
let offer;
let setting;
let discovery = {};
let cards = [];
let deciding;
let savingDevice;
let directCert;
let directLink;
let renaming;
const older = Promise.withResolvers();
let reaches = ["fixture.invalid"];
const storagePath = "/shell/apps/a/storage";
window.fetch = async (path, { method, body, headers } = {}) => {
  requests.push({ path, method, headers, body: body ? JSON.parse(body) : null });
  switch (path) {
    case "/shell/seat":
      if (seat) return json({ seat: "device", token: "fixture", edit });
      if (role === "legacy") return new Response(null, { status: 404 });
      if (role === "offline") throw new Error("offline");
      return new Response(null, { status: 204, headers: { "X-WebApps-Profile": profile } });
    case "/shell/apps": return json(seat ? { apps, edit } : { apps });
    case "/shell/name": return method === "PUT" ? renaming?.promise ?? json({ name: "New", error: "icon failed" }) : json({ name: "Fixture", named: seat });
    case "/shell/runtimes": return json({ runtimes: [
      { runtime: "codex", name: "Codex", installed: true, signedIn: false, login: "codex login" },
    ] });
    case "/shell/activity": return json({ items: [
      { at: "2026-01-01", kind: "app", text: "first" },
      { at: "2026-01-02", kind: "turn", text: "second" },
    ] });
    case storagePath: return json({ folder: "/current", kept: [
      { name: "legacy", here: true, foreign: true, appName: "Old app", at: "2026-01-01" },
      { name: "local", here: true, at: "2026-01-02" },
    ] });
    case storagePath + "/review": return json({ name: "Old app", reaches, digest: "reviewed" });
    case storagePath + "/back": return json({ revision: "new", id: "copy" });
    case "/shell/apps/a/revisions": return json({ revisions: [
      { hash: "new", message: "latest" }, { hash: "old", message: "older" },
    ] });
    case "/shell/apps/a/revisions/old": return older.promise;
    case "/shell/apps/a/revisions/new": return json({ files: [] });
    case "/shell/views":
      if (method === "POST") views = [{ ...JSON.parse(body), id: "v" }];
      return json({ views });
    case "/shell/views/v":
      if (method === "DELETE") views = [];
      return json({});
    case "/shell/remote/events": return new Response(events);
    case "/shell/remote/devices/d": return savingDevice?.promise ?? json({});
    case "/shell/remote/devices/d/approve": return json({ error: "refused" }, 409);
    case "/shell/remote/code": {
      const scope = JSON.parse(body);
      const links = [{ way: "relay", link: "fixture", qr: "/shell/icon.svg" }];
      if (directLink) links.push({ way: "direct", link: directLink, qr: "/shell/icon.svg" });
      return json({ scope, root: scope.all ? "ab1290ef".repeat(8) : undefined, code: "demo", links, directCert,
        directRoot: directCert && "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" });
    }
    case "/shell/remote/assistants": return json({ id: "fallback", url: "https://example.invalid/legacy" });
    case "/shell/connectors": return json({ apps: apps.map((a) => ({ ...a, own: [], uses: [], services: [], reaches: [] })), connectors: [
      { app: "_you", id: "demo", enabled: true, kind: "mcp", revision: 4, tools: [], headers: [], grant: "code", ...discovery },
    ] });
    case "/shell/connectors/_you/demo/rediscover":
      discovery = { discovering: true };
      return json({});
    case "/shell/connectors/_you/demo/disable": return setting.promise;
    case "/shell/connectors/_you/demo/signin": return json({ url: "https://fixture.invalid/signin" });
    case "/shell/offers": return offer.promise;
    case "/shell/offers/current": return json({ error: "conflict" }, 409);
    case "/shell/catalogue": return json(null);
    case "/boxes": return cards ? json(cards) : json({ error: "offline" }, 503);
    case "/boxes/inbox/approve": return deciding.promise;
    default: return json({});
  }
};

async function device() {
  const state = (ids, revision, approved = true) => ({
    apps, devices: [{ id: "d", label: "Device", direct: true, apps: ids, revision, approved }],
    direct: true, joined: true, on: true, ai: true,
    assistants: [{ id: "chat", label: "Chat", version: revision, asked: true }],
  });
  push(state(["a", "b"], 1));
  await until(() => query("#remote-devices button"), "no device");
  query("#remote-devices button").click();
  query("#remote-ai .conn-chip").click();
  push(state(["b"], 2));
  await until(() => query("#device-dialog .error-line").textContent === w("scopeChanged"), "picker was stale");
  query("#device-dialog .scope-edit input").click();
  query("#device-dialog .primary").click();
  await until(() => !query("#device-dialog").open, "scope not saved");
  const update = body("/shell/remote/devices/d", "PUT");
  check(update.revision === 2 && update.edit && update.apps.join() === "b", "restored stale access");
  savingDevice = Promise.withResolvers();
  query("#remote-devices button").click();
  const oldSave = query("#device-dialog .primary");
  oldSave.click();
  query("#device-dialog .dialog-actions button").click();
  query("#remote-devices button").click();
  savingDevice.resolve(json({}));
  await until(() => !oldSave.disabled, "save still pending");
  check(query("#device-dialog").open, "old save closed a new device editor");
  query("#device-dialog .dialog-actions button").click();
  query("#remote-ai .primary").click();
  const approval = body("/shell/remote/assistants/chat/approve");
  check(approval.version === 2 && !approval.manage?.length, "stale chat approval draft");
  savingDevice = Promise.withResolvers();
  query("#remote-devices button").click();
  const save = query("#device-dialog .primary");
  save.click();
  push(state(["b"], 3));
  await until(() => !save.isConnected, "missing device refresh before save response");
  savingDevice.resolve(new Response(null, { status: 204 }));
  await until(() => !query("#device-dialog").open, "own device refresh left the editor open");
  await showDeviceCode({ all: false, apps: ["a"] });
  const pairing = body("/shell/remote/code");
  check(pairing.installations.a === "first" && !pairing.installations.b && !pairing.edit, "stale pairing target");
  check(query("#device-dialog").textContent.includes("A (a)"), "selected apps absent at pairing");
  check(!query("#device-dialog").textContent.includes(w("codeRoot")), "no certificate to install");
  check(query("#device-dialog").textContent.includes(w("deviceRelay")), "missing relay operator warning");
  query("#device-dialog .primary").click();
  await showDeviceCode({ all: true, apps: [] });
  const code = query("#device-dialog").textContent;
  check([w("scopeAll"), w("deviceRelaySealed"), w("deviceNoEdit")].every((s) => code.includes(s)), "incomplete QR scope");
  check(code.includes(w("codeRoot")) && code.includes("AB12 90EF ".repeat(8).trim()), "missing certificate fingerprint");
  query("#device-dialog .primary").click();
  push(state(["b"], 3, false));
  await until(() => query("#remote-menu .asking"), "no quick approval");
  for (const selector of ["#remote-menu .asking", "#remote-devices .waiting"]) {
    const text = query(selector).textContent;
    check([w("deviceDirect"), "B (b)", w("deviceNoEdit")].every((s) => text.includes(s)), "approval omitted scope");
  }
  query("#remote-menu .asking input").dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true }));
  check(!body("/shell/remote/devices/d/approve"), "submitted an unfinished code");
  query("#remote-menu .asking .primary").click();
  check(body("/shell/remote/devices/d/approve").revision === 3, "unversioned device approval");
  await until(() => query("#remote-error").textContent.includes("refused"), "no approval error");
  push(state(["b"], 4, false));
  await until(() => query("#remote-menu .asking input").dataset.device === "d:4", "no device refresh");
  check(query("#remote-error").textContent.includes("refused"), "device refresh cleared the failed decision");
}

async function directPairing() {
  const status = () => query("#remote-direct-status").textContent;
  const dialog = query("#device-dialog");
  const scope = { all: true, apps: [] };
  check(status() === w("directLegacy") && query("#remote-on-label").textContent === w("remoteSwitch"), "missing legacy warning");
  directLink = "http://127.0.0.1/pair";
  await showDeviceCode(scope);
  check(dialog.textContent.includes(w("deviceDirect")) && !dialog.querySelector(".remote-code button"), "legacy device needs no certificate");
  dialog.querySelector(".primary").click();
  push({ direct: false, directTLS: false, joined: true });
  await until(() => status().includes(w("directUpgrade")), "missing upgrade warning");
  const confirm = window.confirm;
  let prompt;
  window.confirm = (text) => { prompt = text; return false; };
  query("#remote-direct").click();
  check(prompt === w("directUpgrade") && !query("#remote-direct").checked && !body("/shell/remote/direct", "PUT"),
    "cancelled re-pairing changed direct access");
  window.confirm = () => true;
  query('#remote-menu [data-key="direct"]').click();
  window.confirm = confirm;
  check(body("/shell/remote/direct", "PUT")?.on, "no HTTPS upgrade");
  push({ direct: true, directTLS: true, joined: true, sealedRelay: true, on: true, connected: true, ai: true,
    devices: [{ id: "d", label: "Device", all: true, revision: 1, approved: false }] });
  await until(() => status() === w("directOn"), "incorrect HTTPS status");
  check(query("#remote-on-label").textContent === w("remoteSwitchSealed") &&
    query("#remote-status").textContent === w("remoteConnectedSealed") &&
    query("#remote-menu .asking").textContent.includes(w("deviceRelaySealed")), "incorrect sealed relay status");

  async function refused(why) {
    const error = await showDeviceCode(scope).catch((err) => err.message);
    check(!dialog.open && error === w("directInvalid"), why);
  }
  await refused("silently fell back to HTTP");
  directLink = "https://127.0.0.1/pair";
  await refused("accepted a missing certificate");
  directCert = btoa("abc");
  await showDeviceCode(scope);
  const [relay, direct] = dialog.querySelectorAll(".remote-code");
  check(dialog.textContent.includes(w("deviceDirectTLS")) && direct.querySelector("img").alt === directLink &&
    direct.textContent.includes(w("directTrust")) && direct.textContent.includes("BA78 16BF") &&
    relay.textContent.includes(w("codeRoot")) && relay.textContent.includes("AB12 90EF") && !relay.querySelector("button"),
    "mixed up the direct and relay certificates");
  const click = HTMLAnchorElement.prototype.click;
  let file;
  HTMLAnchorElement.prototype.click = function () { file = this; };
  dialog.querySelector(".remote-code button").click();
  HTMLAnchorElement.prototype.click = click;
  check(file?.download === "WebApps.cer" && file.href.startsWith("blob:"), "no local certificate download");
  dialog.querySelector(".primary").click();
  directCert = btoa("wrong");
  await refused("accepted a mismatched certificate");
  directCert = undefined;
  directLink = undefined;
}

async function chatSignIn() {
  const path = "/shell/remote/assistants/connect";
  const label = query("#remote-ai .ai-add input");
  label.value = "Chat";
  label.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true }));
  check(!body(path), "unfinished label opened sign-in");
  label.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter" }));
  check(body(path)?.label === "Chat" && !body("/shell/remote/assistants"), "Enter opened a legacy address");
  const state = { direct: true, joined: true, on: true, ai: true };
  const connecting = { url: "https://example.invalid/mcp", code: "123 456", until: new Date(Date.now() + 300000).toISOString() };
  push({ ...state, connecting });
  await until(() => query("#remote-ai .ai-code"), "missing sign-in code");
  check(query("#remote-ai .ai-url").textContent === connecting.url && !query("#remote-ai .ai-add"), "unexpected sign-in address");
  query("#remote-ai [data-connecting] button:last-child").click();
  check(requests.some(r => r.path === path && r.method === "DELETE"), "did not close sign-in");
  push({ ...state, connecting: { ...connecting, until: new Date(0).toISOString() } });
  await until(() => query("#remote-ai .ai-add") && !query("#remote-ai .ai-code"), "expired sign-in still open");
  query("#remote-ai .ai-by-address button").click();
  check(body("/shell/remote/assistants"), "legacy address unavailable");
  await until(() => query("#remote-ai .ai-url")?.textContent === "https://example.invalid/legacy", "legacy address missing");
}

async function connector() {
  setting = Promise.withResolvers();
  const root = query("#connectors");
  await showConnectors(root);
  const retry = () => [...root.querySelectorAll(".conn-actions button")].find((button) => button.textContent === w("retry"));
  check(!retry(), "retry offered without a discovery failure");
  discovery = { discoveryFailed: true };
  await showConnectors(root);
  check(retry(), "missing discovery retry");
  retry().click();
  check(body("/shell/connectors/_you/demo/rediscover")?.revision === 4, "unversioned discovery retry");
  await until(() => !root.inert && !retry() && root.textContent.includes(w("connFinding")), "retry did not refresh discovery");
  discovery = {};
  const toggle = () => root.querySelector('input[role="switch"]');
  toggle().click();
  toggle().click();
  const changes = requests.filter((r) => r.path.endsWith("/disable"));
  check(changes.length === 1 && changes[0].body.revision === 4, "duplicate or unversioned disable");
  setting.resolve(json({ error: "failed" }, 409));
  await until(() => root.querySelector(".error-line").textContent.includes("failed"), "connector failure hidden");
  check(toggle().checked, "connector falsely shown off");
  await until(() => !root.inert, "connector stayed busy");
  root.querySelector(".conn-chip").click();
  const grant = body("/shell/connectors/_you/demo/apps");
  check(grant.revision === 4 && grant.apps.join() === "a" && grant.installations.a === "first" && !grant.installations.b,
    "connector grant did not identify the selected installation");
  await until(() => !root.inert, "grant stayed busy");
  const open = window.open;
  window.open = () => null;
  try {
    root.querySelector(".conn-actions button").click();
    await until(() => root.querySelector(".conn-actions a")?.href === "https://fixture.invalid/signin", "blocked sign-in has no fallback");
  } finally {
    window.open = open;
  }
}

async function catalogue() {
  const options = { appsChanged: async () => {}, open() {} };
  const ask = () => {
    offer = Promise.withResolvers();
    openAdd(options, { add: "https://example.invalid" });
    return (id, installed) => offer.resolve(json({ offer: { id, reaches: [], app: app("a", "new"), installed } }));
  };
  const go = () => query(".add-dialog .dialog-actions .primary");
  const late = ask();
  query(".add-dialog").close();
  late("late");
  await until(() => requests.some((r) => r.path.endsWith("/late") && r.method === "DELETE"), "late offer retained");
  ask()("locked", { same: true, version: "2", locked: true });
  await until(go, "missing locked preview");
  check(go().disabled && go().textContent !== w("addUpdate"), "locked downgrade offered");
  ask()("current", { same: true, update: true, version: "1" });
  await until(() => go()?.textContent === w("addUpdate"), "missing eligible update");
  check(requests.some((r) => r.path.endsWith("/locked") && r.method === "DELETE"), "superseded offer retained");
  const old = go();
  offer = Promise.withResolvers();
  old.click();
  await until(() => requests.filter((r) => r.path === "/shell/offers").length === 4, "preview not refreshed");
  offer.resolve(json({ offer: { id: "fresh", reaches: [], app: app("b", "new") } }));
  await until(go, "fresh preview missing");
  old.click();
  check(requests.filter((r) => r.path.endsWith("/current")).length === 1, "offer reused");
  query(".add-dialog").close();
}

async function approvals() {
  cards = ["inbox", "outbox"].map((box) => ({
    id: box, box, status: "pending", created: "2026-01-01", node: "fixture",
    request: { effect: "read", action: "Look up", digest: "a", payload: { ref: rawJSON("9007199254740993") } },
    flags: [{ level: "warn", code: "secret" }],
    content: box === "inbox" ? { text: "demo", digest: "b" } : undefined,
  }));
  let open = true;
  const boxes = setupBoxes({ visible: () => open, onPending() {}, isStopped: () => false });
  await boxes.poll();
  const shown = query("#held").textContent;
  if (role === "legacy") check(shown.includes(w("reviewNumbers")), "rounded request number without warning");
  else check(shown.includes("9007199254740993"), "rounded request number");
  for (const key of ["remoteApprove", "cardDeliver", "remoteDecline", "cardWithhold", "cardEditedDeliver", "cardEdit",
    "cancel", "cardAlways", "cardWarned", "cardRead", "cardSecret", "cardSameRequest", "cardLookups",
    "cardAllRequests", "cardSameAnswer", "cardReadAnswers", "cardAllAnswers"]) {
    check(shown.includes(w(key)), "missing translated action " + key);
  }
  if (locale !== "en") check(!/Always allow|This exact|Look up|Deliver edited/.test(shown), "mixed language approval");
  const menu = query("#held .menu");
  menu.open = true;
  const escape = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
  menu.querySelector("button").dispatchEvent(escape);
  check(!menu.open && escape.defaultPrevented, "Escape closes the whole drawer from a menu");

  for (const effect of ["write", "destructive write"]) {
    for (const item of cards) item.request.effect = effect;
    await boxes.poll();
    const text = query("#held").textContent;
    check(!text.includes(w("cardLookups")) && !text.includes(w("cardReadAnswers")), "read-only rule offered for " + effect);
    check(text.includes(w("cardAllRequests")), "all requests option lost");
  }
  const pending = cards;
  cards = null;
  open = false;
  await boxes.poll();
  open = true;
  boxes.viewChanged();
  check(!query("#held").hidden && !query("#held-error").hidden && !query("#held button"), "failed poll hidden or stale");
  cards = [];
  await boxes.poll();
  check(query("#held").hidden && query("#held-error").hidden, "poll error stuck");
  cards = pending;
  await boxes.poll();
  const edit = query("#held .edit-text");
  edit.value = "reviewed";
  deciding = Promise.withResolvers();
  query("#held .editor .primary").click();
  await boxes.poll();
  deciding.resolve(json({ error: "refused" }, 409));
  await until(() => query("#held .inbox .error-line:last-child")?.textContent.includes("refused"), "decision error lost during poll");
  check(edit.isConnected && edit.value === "reviewed" && body("/boxes/inbox/approve").text === "reviewed", "editor lost");
  deciding = Promise.withResolvers();
  query("#held .editor .primary").click();
  cards = [];
  deciding.resolve(json({ id: "inbox", status: "approved", auditFailed: true }));
  await until(() => !edit.isConnected, "decided card left visible");
  await boxes.poll();
  check(!query("#held").hidden && !query("#held-error").hidden && query("#held-error").textContent === w("cardAuditFailed"),
    "lost the warning about an unsaved decision");
  open = false;
}

async function storage() {
  let copied;
  openStorage("a", "A", "first", (copy) => { copied = copy; });
  await until(() => query("#storage-path"), "storage missing");
  const other = query("#storage-path");
  other.value = "   ";
  query(".storage-form").requestSubmit();
  check(!body(storagePath, "PUT") && !query(".storage-form .error-line").hidden, "blank folder disables backups");
  const copy = query(".storage-kept-list button");
  check(copy.textContent === w("storageCopy"), "different installation looks like ordinary restore");
  copy.click();
  await until(() => query(".storage-review")?.textContent.includes("fixture.invalid"), "missing service review");
  check(!body(storagePath + "/back"), "copied without confirmation");
  query(".storage-dialog .storage-review .primary").click();
  await until(() => copied && query(".storage-form") && !query(".storage-review"), "copy not completed");
  const request = requests.find((r) => r.path === storagePath + "/back");
  check(request.body.copy === "reviewed" && request.body.name === "legacy" && request.headers["X-WebApps-Installation"] === "first", "unbound copy");
  reaches = [];
  query(".storage-kept-list button").click();
  await until(() => query(".storage-review")?.textContent.includes(w("addReachesNone")), "empty service list not shown");
  query(".storage-review button:not(.primary)").click();
  await until(() => query(".storage-form"), "could not cancel review");
  query(".storage-kept-list li:last-child button").click();
  await until(() => copied === false && query(".storage-dialog[open]").textContent.includes(w("storageBackDone")), "ordinary restore failed");
  const restores = requests.filter((r) => r.path === storagePath + "/back");
  check(restores.length === 2 && restores[1].body.name === "local" && !restores[1].body.copy, "unexpected copy");
  query('.storage-form input[value=""]').click();
  query(".storage-form").requestSubmit();
  check(body(storagePath, "PUT")?.folder === "", "explicit local-only choice lost");
  query(".storage-form").closest("dialog").close();
}

async function composer() {
  const input = query("#chat-input");
  input.value = "draft";
  input.dispatchEvent(new Event("input"));
  input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter" }));
  query("#composer").requestSubmit();
  check(query("#chat-send").disabled && !body("/shell/turns") && input.value === "draft", "unready send discarded draft");
  const key = "quota-test";
  const running = { turn: "test", lastId: "1", runtime: "codex" };
  sessionStorage.setItem(key, JSON.stringify({ running, messages: [] }));
  let calls = 0;
  const create = () => new Conversation(conversationDom(key).els, {
    key, body: {}, empty: () => document.createElement("p"), isStopped: () => false,
    functions: [{ name: "save", run: async () => { calls++; return "done"; } }],
  });
  const chat = create();
  const ask = chat.askCard({ id: "permission", tool: "fixture", input: { amount: 2 } });
  check(ask.textContent.includes(w("reviewNumbers")) === (role === "legacy"), "wrong permission number warning");
  const set = Storage.prototype.setItem;
  Storage.prototype.setItem = () => { throw new DOMException("full", "QuotaExceededError"); };
  try {
    chat.state.running.lastId = "2";
    await chat.answerPage(chat.state.running, "write", "save", {});
  } finally {
    Storage.prototype.setItem = set;
  }
  const reloaded = create();
  check(!reloaded.state.running && !calls && body("/shell/turns/answer").error, "unsafe replay after quota failure");
  chat.dispose();
  reloaded.dispose();

  sessionStorage.setItem(key, JSON.stringify({ running, messages: [{ role: "user", text: "history" }] }));
  const limited = create();
  Storage.prototype.setItem = function (name, value) {
    if (name === key + "/messages") throw new DOMException("full", "QuotaExceededError");
    set.call(this, name, value);
  };
  try {
    limited.state.running.lastId = "3";
    await limited.answerPage(limited.state.running, "recorded", "save", {});
  } finally {
    Storage.prototype.setItem = set;
  }
  const resumed = create();
  check(calls === 1 && resumed.state.running?.lastId === "3" && !resumed.state.running.replies?.length, "history blocked the checkpoint");
  limited.dispose();
  resumed.dispose();
}

async function welcome() {
  query("#welcome-keep").click();
  await until(() => query("#welcome").hidden, "name not saved");
  check(!query("#welcome-error").closest("[hidden]") && query("#welcome-error").textContent.includes("icon failed"), "rename error hidden");
  const code = query("#apps-how code");
  check(code.nextSibling?.textContent.trim() && !query("#apps-how").textContent.includes("{code}"), "installation hint in wrong order");
  query("#to-edit").click();
  query("#to-make").click();
  check(query("#make-dialog").open, "Make an app did not open");
  const name = query("#make-name");
  name.value = "🚀".repeat(60);
  name.dispatchEvent(new Event("input"));
  check(name.checkValidity() && (name.maxLength === -1 || name.maxLength >= 120), "valid name rejected");
  name.value = "ø".repeat(61);
  name.dispatchEvent(new Event("input"));
  check(!name.checkValidity(), "too-long name accepted");
  query("#make-cancel").click();
  query("#to-edit").click();
}

async function settings() {
  location.hash = "settings";
  await until(() => query(".activity-text"), "no activity");
  check(query(".activity-text").textContent === "second" && query(".activity-item .kind").textContent === w("kindTurn"),
    "wrong activity order or language");
  const input = query("#name-input");
  input.value = "X".repeat(61);
  input.dispatchEvent(new Event("input"));
  check(!input.checkValidity(), "long name accepted");
  location.hash = "";
  await until(() => !query("#home").hidden, "did not leave settings");
  location.hash = "settings";
  await until(() => !query("#settings").hidden, "did not return to settings");
  check(input.checkValidity() && input.value === "New", "invalid draft persisted across visits");
  renaming = Promise.withResolvers();
  input.value = "First edit";
  query("#name-form").requestSubmit();
  input.value = "Next edit";
  input.dispatchEvent(new Event("input"));
  renaming.resolve(json({ name: "First edit" }));
  await until(() => query("#home-title").textContent === "First edit", "name was not saved");
  check(input.value === "Next edit" && !query("#name-saved").textContent, "saved over a newer name");
  location.hash = "";
  await until(() => !query("#home").hidden, "did not close settings");
}

async function resize() {
  const seen = () => requests.filter((r) => r.path.endsWith("/seen")).length;
  const preview = query("#live-preview");
  check(!preview.checked, "live preview must start off");
  query("#to-preview").click();
  check(query("#preview-pop:popover-open .muted")?.getClientRects().length, "preview warning hidden");
  preview.click();
  check(query("#to-preview").getAttribute("aria-pressed") === "true", "preview status missing");
  location.hash = "split=cols&p=a,b";
  await until(() => query("#stage .line"), "no divider");
  check(!query("#preview-pop:popover-open"), "preview menu stayed over the apps");
  const first = seen();
  check(first === (seat ? 0 : 2), "wrong /seen count");
  const [a, b] = document.querySelectorAll("#stage .app-frame");
  const before = b.src;
  apps[0].build = "edited";
  window.dispatchEvent(new Event("focus"));
  await until(() => new URL(a.src).searchParams.has("v"), "preview missed the published change");
  check(b.isConnected && before === b.src, "preview refreshed the other app");
  preview.click();
  const divider = query("#stage .line");
  divider.focus();
  divider.dispatchEvent(new KeyboardEvent("keydown", { key: divider.classList.contains("line-v") ? "ArrowRight" : "ArrowDown" }));
  check(divider === document.activeElement && divider.getAttribute("aria-valuenow") === "52" && seen() === first, "resize navigated away");
  location.hash = "";
  await until(() => !query("#home").hidden, "home not restored");
}

async function layoutOrReplacement() {
  if (seat) {
    check(query("#to-edit").hidden, "Edit available to a read-only device");
    query("#to-split").click();
    query('[data-app="a"]').click();
    query('[data-app="b"]').click();
    [...document.querySelectorAll("#mode-bar .mode-actions > button")].find((button) => button.textContent === w("pickSave")).click();
    check(query("#view-dialog").open, "view name dialog missing");
    query("#view-name").value = "Together";
    query("#view-save").click();
    await until(() => query(".view-tile + button"), "no removal beside saved layout");
    query(".view-tile + button").click();
    await until(() => !query(".view-tile") && !views.length, "could not remove layout");
    edit = true;
    window.dispatchEvent(new Event("focus"));
    await until(() => !query("#to-edit").hidden, "device did not gain Edit");
    location.hash = "make=a";
    await until(() => query(".maker-frame"), "device could not open the editor");
    edit = false;
    window.dispatchEvent(new Event("focus"));
    await until(() => query("#to-edit").hidden && !query(".maker-frame") && !query("#home").hidden, "editor survived revocation");
  } else {
    const key = makerKey("a", "first");
    check(key === prefix + "make-a:first", "maker storage belongs to another profile");
    sessionStorage.setItem(key, JSON.stringify({ messages: [{ role: "user", text: "old message" }] }));
    location.hash = "make=a";
    await until(() => query(".maker .messages")?.textContent.includes("old message"), "maker not loaded");
    query('.maker-tab[id$="-history"]').click();
    await until(() => query(".version"), "no versions");
    query(".version:last-child button").click();
    query('.maker-tab[id$="-history"]').click();
    query(".version:first-child button").click();
    await until(() => query(".changes-head")?.textContent.includes("latest"), "no latest changes");
    for (const request of requests.filter(({ path }) => path.startsWith("/shell/apps/a/revisions")))
      check(request.headers["X-WebApps-Installation"] === "first", "editor history omitted its installation");
    older.resolve({ ok: true, text: async () => '{"files":[]}' });
    await nextTask();
    check(query(".changes-head").textContent.includes("latest"), "stale changes replaced current selection");
    const old = query(".maker-frame");
    apps[0] = app("a", "replacement");
    window.dispatchEvent(new Event("focus"));
    await until(() => query(".maker-frame")?.src.includes("replacement"), "frame retained previous URL");
    check(!old.isConnected && !sessionStorage.getItem(key) && !query(".maker .messages").textContent.includes("old message"),
      "previous installation's maker retained");
    apps[0] = { ...apps[0], url: "/frame?new-origin" };
    window.dispatchEvent(new Event("focus"));
    await until(() => query(".maker-frame")?.src.includes("new-origin"), "frame retained previous origin");
  }
}

async function installedWindow() {
  check(["#home .bar", "#settings .bar", "#chat-drawer"].every((s) =>
    parseFloat(getComputedStyle(query(s)).paddingTop) >= 48), "header controls under status bar");
  const edge = query(".stage-edge");
  const menu = query(".stage-nav");
  check(edge && !edge.getClientRects().length, "handle visible on overview");
  const open = async () => {
    query('[data-app="a"]').click();
    await until(() => query(".app-frame")?.contentDocument?.title === "fixture", "app did not load");
    check(query(".app-frame").getBoundingClientRect().top === 0, "stage inset twice");
    check(edge.getClientRects().length && !menu.open, "edge missing or menu open");
    return query(".app-frame").contentWindow;
  };
  const frame = await open();
  frame.history.pushState(null, "", "/frame?detail");
  edge.click();
  check(menu.open, "no navigation menu");
  query(".stage-back").click();
  await until(() => frame.location.search === "?first", "Back missed the app history");
  check(query("#home").hidden && !menu.open, "Back left the app");
  edge.click();
  query(".stage-back").click();
  await until(() => !query("#home").hidden, "Back missed the overview");
  const nested = await open();
  nested.history.pushState(null, "", "/frame?deep");
  edge.click();
  query(".stage-home").click();
  check(!query("#home").hidden && !menu.open && !query(".app-frame"), "All apps did not leave the app");
  location.hash = "split=rows&p=a,b";
  await until(() => document.querySelectorAll(".app-frame").length === 2, "no split");
  check(document.querySelectorAll(".stage-edge").length === 1, "one handle per app");
  edge.click();
  location.hash = "";
  await until(() => !query("#home").hidden && !menu.open, "navigation menu stranded");
}

async function exercise() {
  check(lang === locale, "wrong language");
  if (role === "display" || role === "steer" || role === "mobile") {
    const { exerciseSteering } = await import("/steer-fixture.js");
    return exerciseSteering(role === "steer", { query, check, until });
  }
  sessionStorage.setItem("webapps-shell-token", "previous");
  sessionStorage.setItem("webapps-shell-chat", JSON.stringify({
    sessions: { codex: "previous" }, messages: [{ role: "user", text: "previous" }],
    running: { runtime: "codex", turn: "previous", replies: [{ id: "previous", result: "previous" }] },
  }));
  sessionStorage.setItem(prefix + "token", "fixture");
  sessionStorage.setItem(prefix + "chat", JSON.stringify({ messages: [{ role: "user", text: "current" }] }));
  localStorage.setItem("webapps-shell-tour", '"done"');
  await import("/shell/js/shell.js");
  if (role === "offline") {
    await until(() => !query("#no-token").hidden, "used stored credentials without identifying the profile");
    check(requests.length === 1 && !channels.length, "replayed a session during a connection failure");
    return;
  }
  await until(() => query('[data-app="a"]'), "home not ready");
  check(getComputedStyle(query("#home")).backgroundImage.includes("radial-gradient"), "missing home wallpaper");
  check(!query("#steer-preview, #to-code, #dock a[download]"), "public controls in private home");
  check(!!query("#to-fullscreen") === (role !== "pwa"), "unexpected fullscreen controls");
  for (const control of document.querySelectorAll("#home-nav .pill:not([hidden])")) {
    check(control.title && control.getAttribute("aria-label") === control.title, "unnamed home control");
  }
  if (seat) {
    check(query("#dock").hidden && !query("#to-make, #to-add"), "device received the computer's dock");
  } else {
    check(!query("#dock").hidden && query("#dock #to-make") && query("#dock #to-add"), "missing app controls");
    query("#to-add").click();
    check(query(".add-dialog")?.open, "Add an app did not open");
    query(".add-dialog").close();
  }
  check(requests.find((r) => r.path === "/shell/apps")?.headers.Authorization === "Bearer fixture", "sent another profile's token");
  if (role === "pwa") return installedWindow();
  check(!query(".stage-edge"), "browser tab got a second Back button");
  if (!seat) {
    check(channels[0] === prefix + "token", "unscoped token channel");
    check(query("#messages").textContent.includes("current") && !requests.some((r) => r.path.startsWith("/shell/turns")),
      "restored another profile's conversation");
    await device();
    await directPairing();
    await chatSignIn();
    await connector();
    await catalogue();
    await approvals();
    await storage();
    await composer();
    await welcome();
    await settings();
  }
  await resize();
  await layoutOrReplacement();
}

const result = document.createElement("pre");
result.id = "result";
try {
  await exercise();
  result.textContent = "passed";
} catch (error) {
  result.textContent = String(error.stack || error);
}
document.body.replaceChildren(result);
