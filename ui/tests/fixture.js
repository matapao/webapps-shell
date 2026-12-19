// Loaded in place of the shell module. Run through interface.mjs.
const [locale, role] = location.search.slice(1).split("&");
// Keep load pending until both cross-origin renderers have finished. The
// parent's virtual clock can otherwise advance past their messages.
const loading = role === "work" ? new Image() : null;
if (loading) loading.src = "/work-pending";
const standalone = role === "pwa" || role === "seat-pwa" || role === "desktop";
if (standalone) Object.defineProperty(navigator, "standalone", { value: true });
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
const { actionFields } = await import("/shell/js/work.js");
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

// The shell queues the frame, but the loopback server supplies its document.
// The browser can finish all the queued tasks before the response arrives.
async function loadedApp(why) {
  await until(() => query("#stage .app-frame"), why);
  const frame = query("#stage .app-frame");
  if (frame.contentDocument?.title !== "fixture" || frame.contentDocument.readyState !== "complete") {
    await new Promise(resolve => frame.addEventListener("load", resolve, { once: true }));
  }
  check(frame.isConnected && frame.contentDocument?.title === "fixture", why);
  return frame;
}

const json = (x, status = 200) => Response.json(x, { status });
const seat = role === "seat" || role === "seat-pwa";
const profile = "0123456789abcdef0123456789abcdef";
const prefix = "webapps-shell-" + (role === "legacy" || seat ? "" : profile + "-");
const channels = [];
window.BroadcastChannel = class extends BroadcastChannel {
  constructor(name) { super(name); channels.push(name); }
};
let edit = false;
let offlineApp = role === "seat-pwa";
const app = (id, installation) => ({ id, installation, build: "original", name: id.toUpperCase(), url: "/frame?" + installation });
let apps = [app("a", "first"), app("b", "second")];
if (role === "seat-pwa") apps[1].url = location.origin + "/.webapps/open/b";
// WebApps as it is first opened: no app, no Creator and no agent.
const fresh = role === "fresh";
if (fresh) apps = [];
let parts = fresh ? { creator: false, agents: [] } : { creator: true, agents: ["claude-code", "codex"] };
let refusing;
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
let switchingHub;
let directCert;
let directLink;
let renaming;
let deleting;
let delayedAnswers;
let stopping;
const older = Promise.withResolvers();
let reaches = ["fixture.invalid"];
const storagePath = "/shell/apps/a/storage";
window.fetch = async (path, { method, body, headers } = {}) => {
  requests.push({ path, method, headers, body: body ? JSON.parse(body) : null });
  if (seat && method === "HEAD") {
    check(!headers?.Authorization && path.startsWith(location.origin + "/"), "unsafe app connection check");
    if (offlineApp) throw new TypeError("connection failed");
    return new Response(null, { status: 204 });
  }
  switch (path) {
    case "/shell/browser": {
      const data = JSON.parse(body);
      check(method === "POST" && headers["X-WebApps-Browser"] === "1", "missing browser guard");
      if (data.op === "resume") return json({}, 401);
      if (data.op === "start") return json({ pending: "private", code: "00001234" });
      if (data.op === "poll") {
        check(data.pending === "private" && query("#browser-code")?.textContent === "0000 1234", "wrong challenge");
        return json({ ticket: "single", browser: "remembered" });
      }
      check(headers.Authorization === "Bearer fixture", "missing pairing authority");
      if (data.op === "approve" && data.code !== "00001234") return json({}, 401);
      return json({ ok: true });
    }
    case "/shell/public": return json({}, 404);
    case "/shell/launch":
      check(headers.Authorization === "Bearer single", "wrong launch ticket");
      return json({ token: "fixture" });
    case "/shell/seat":
      if (seat) return json({ seat: "device", token: "fixture", edit });
      if (role === "legacy") return new Response(null, { status: 404 });
      if (role === "offline") throw new Error("offline");
      return new Response(null, { status: 204, headers: { "X-WebApps-Profile": profile } });
    case "/shell/webviews": return json({ views: [] });
    case "/shell/apps": return json(seat ? { apps, edit } : { apps, parts });
    case "/shell/parts": {
      if (refusing) return json({ error: refusing }, 409);
      const { creator = parts.creator, agents = {} } = JSON.parse(body);
      parts = { creator, agents: [...parts.agents.filter((name) => !(name in agents)), ...Object.keys(agents).filter((name) => agents[name])] };
      return json(parts);
    }
    case "/shell/apps/c": return deleting.promise;
    case "/shell/turns": return json({ turns: [] });
    case "/shell/turns/answer":
      if (delayedAnswers) await delayedAnswers.promise;
      return new Response(null, { status: 204 });
    case "/shell/turns/stop": return stopping.promise;
    case "/shell/name": return method === "PUT" ? renaming?.promise ?? json({ name: "New", error: "icon failed" }) : json({ name: "Fixture", named: seat || fresh });
    case "/shell/runtimes": return json({ runtimes: fresh ? [
      { runtime: "claude-code", name: "Claude Code", installed: true, signedIn: true, on: parts.agents.includes("claude-code") },
      { runtime: "codex", name: "Codex", installed: false, signedIn: false },
    ] : [
      { on: true, runtime: "codex", name: "Codex", installed: true, signedIn: false, login: "codex login" },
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
    case "/shell/apps/b/source?path=index.html": return json({ fingerprint: "starter", paths: ["index.html", "app.json"], text: "<body></body>" });
    case "/shell/apps/b/source": return json({ error: "stale" }, 409);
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
    case "/shell/remote": return switchingHub.promise;
    case "/shell/remote/devices/d": return savingDevice?.promise ?? json({});
    case "/shell/remote/devices/d/approve": return json({ error: "refused" }, 409);
    case "/shell/remote/code": {
      const scope = JSON.parse(body);
      const links = [{ way: "relay", link: "fixture", qr: "/shell/icon.svg" }];
      if (directLink) links.push({ way: "direct", link: directLink, qr: "/shell/icon.svg?direct" });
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

async function hubSwitch() {
  const on = query("#remote-on"), status = query("#remote-status"), error = query("#remote-error");
  const menu = () => query('#remote-menu [data-key="on"]');
  const changes = () => requests.filter(r => r.path === "/shell/remote" && r.method === "PUT").map(r => r.body.on);
  const ready = { direct: false, joined: false, canJoin: true, sealedRelay: true };
  push({ direct: false, joined: false });
  await until(() => on.disabled && status.textContent === w("remoteNotJoined"), "missing unconfigured hub hint");
  check(!status.textContent.includes("webapps-shell"), "settings required a command");
  push(ready);
  await until(() => !on.disabled && status.textContent === w("remoteCanJoin"), "hub switch unavailable");
  check(!query("#remote-master").hidden && query("#remote-on-label").textContent === w("remoteSwitchSealed"),
    "missing privacy information before joining");
  switchingHub = Promise.withResolvers();
  on.click();
  push({ ...ready, direct: true });
  await until(() => query("#remote-direct").checked, "missing update during enrollment");
  on.click();
  check(on.disabled && on.checked && status.textContent === w("remoteJoining") && changes().length === 1,
    "state update permitted a duplicate join");
  switchingHub.resolve(json({ error: "private connection detail" }, 502));
  await until(() => !on.disabled && !on.checked, "could not retry enrollment");
  check(!error.hidden && error.textContent === w("remoteHubFailed"), "missing safe hub error");
  switchingHub = Promise.withResolvers();
  on.click();
  const joined = { direct: true, joined: true, sealedRelay: true };
  push({ ...joined, on: true, connected: true });
  await until(() => menu(), "joined hub missing from menu");
  menu().click();
  check(on.disabled && menu().disabled && changes().length === 2, "menu bypassed pending switch");
  switchingHub.resolve(new Response(null, { status: 204 }));
  await until(() => !on.disabled && status.textContent === w("remoteConnectedSealed"), "hub retry failed");
  check(error.hidden && on.checked && menu().checked, "hub did not reflect successful enrollment");
  switchingHub = Promise.withResolvers();
  menu().click();
  check(on.disabled && !on.checked && status.textContent === w("remoteDisconnecting"), "disconnect not reflected");
  push({ ...joined, on: false });
  switchingHub.resolve(new Response(null, { status: 204 }));
  await until(() => !on.disabled && status.textContent === w("remoteSwitchedOff"), "hub did not turn off");
  check(changes().join() === "true,true,false" && query("#remote-direct").checked, "unexpected switch changes");

  push({ ...ready, reconnect: "updated" });
  await until(() => status.textContent === w("remoteReconnect") && menu(), "missing hub update");
  const confirm = window.confirm;
  let message;
  window.confirm = text => { message = text; return false; };
  menu().click();
  check(message === w("remoteReconnectAsk") && !on.checked && !menu().checked && changes().length === 3,
    "cancelled hub update changed remote access");
  window.confirm = () => true;
  switchingHub = Promise.withResolvers();
  on.click();
  window.confirm = confirm;
  check(on.disabled && requests.at(-1).body.reconnect === "updated", "missing confirmation for this hub update");
  push({ ...joined, on: true, connected: true, wrappedRelay: true });
  switchingHub.resolve(new Response(null, { status: 204 }));
  await until(() => status.textContent === w("remoteConnectedWrapped") && !on.disabled, "hub did not reconnect");
}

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
  check(dialog.textContent.includes(w("deviceDirectTLS")) && direct.querySelector("img").alt === w("pairQR") &&
    direct.querySelector("img").src.endsWith("/shell/icon.svg?direct") && relay.querySelector("img").src.endsWith("/shell/icon.svg") &&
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
  push({ joined: true, on: true, connected: true, sealedRelay: true, wrappedRelay: true, ai: true });
  await until(() => query("#remote-status").textContent === w("remoteConnectedWrapped"), "missing wrapped status");
  await showDeviceCode({ all: false, apps: ["a"] });
  check(!dialog.querySelector(".remote-letters") && dialog.textContent.includes(w("scanLink")) &&
    dialog.querySelector(".remote-qr button")?.textContent === w("copyPair") &&
    dialog.querySelector(".remote-qr img").alt === w("pairQR") && !dialog.textContent.includes("fixture"),
    "wrapped pairing exposed the link, showed a local code or omitted the copy action");
  dialog.querySelector(".primary").click();
  push({ direct: true, directTLS: true, joined: true, sealedRelay: true, on: true, connected: true, ai: true });
  await until(() => query("#remote-status").textContent === w("remoteConnectedSealed"), "sealed mode did not return");
  await guestPairing();
}

async function guestPairing() {
  const { showGuestCode } = await import("/shell/js/remote.js");
  const first = "a".repeat(32), second = "b".repeat(32), shared = "c".repeat(32);
  const title = "Weekend", detail = "private task detail";
  const original = window.fetch;
  const codes = [];
  let mixed = false, legacy = false;
  window.fetch = async (path, init) => {
    if (path === "/shell/webviews") return json({ views: [first, second, shared].map(id =>
      ({ id, title: id === shared ? "Notes" : title, items: [{ name: "Task", detail }] })) });
    if (path !== "/shell/remote/code") return original(path, init);
    const request = JSON.parse(init.body);
    codes.push(request);
    return json({ scope: { ...request, all: mixed, apps: null, edit: false }, code: "demo",
      links: [{ way: legacy ? "direct" : "relay", link: legacy ? "http://127.0.0.1/pair" : "https://example.invalid/pair", qr: "/shell/icon.svg" }] });
  };
  const dialog = query("#device-dialog");
  const submit = () => dialog.querySelector(".primary").click();
  try {
    query("#remote-add").click();
    check(!dialog.querySelector("input:checked"), "new device inherited grants");
    const radios = dialog.querySelectorAll('[type="radio"]');
    radios[radios.length - 1].click();
    dialog.querySelector(".scope-edit input").click();
    dialog.querySelector('[value="guest"]').click();
    const select = dialog.querySelector(".scope-guest select");
    await until(() => !select.disabled, "no saved WebViews");
    check(!select.value && select.options[1].text !== select.options[2].text && !dialog.textContent.includes(detail),
      "ambiguous, preselected or overexposed WebView");
    submit();
    check(!codes.length && dialog.querySelector(".error-line").textContent === w("guestPick"), "empty guest choice sent");
    select.value = second;
    submit();
    await until(() => dialog.querySelector("#device-scope"), "guest pairing code missing");
    check(JSON.stringify(codes[0]) === JSON.stringify({ guestView: second }), "guest code included app access");
    check([w("scopeGuest"), title, second.slice(0, 8)].every(s => dialog.textContent.includes(s)) &&
      !dialog.textContent.includes(w("scopeEditHelp")), "guest code omitted its scope");
    submit();
    await showGuestCode(shared, "Notes");
    check(codes[1].guestView === shared && dialog.textContent.includes("Notes"), "Share opened another WebView");
    submit();
    mixed = true;
    check(await showGuestCode(shared, "Notes").catch(e => e.message) === w("scopeChanged") && !dialog.open, "guest code allowed all apps");
    mixed = false;
    legacy = true;
    check(await showGuestCode(shared, "Notes").catch(e => e.message) === w("guestTLS") && !dialog.open, "guest used plain HTTP");
  } finally {
    window.fetch = original;
  }
  const guest = { id: "guest", label: "Tablet", revision: 1, guestView: second, guestTitle: title };
  const state = { joined: true, on: true, connected: true, ai: true };
  push({ ...state, devices: [{ ...guest, approved: false }] });
  await until(() => query('#remote-devices [data-row="guest:1"]'), "missing guest request");
  for (const where of ["#remote-devices .waiting", "#remote-menu .asking"]) {
    check([w("scopeGuest"), title, second.slice(0, 8)].every(s => query(where).textContent.includes(s)), "guest approval omitted its scope");
  }
  push({ ...state, devices: [{ ...guest, approved: true, revision: 2 }] });
  await until(() => query('#remote-devices [data-row="guest:2"]'), "missing approved guest");
  const buttons = document.querySelectorAll("#remote-devices button");
  check(buttons.length === 1 && buttons[0].textContent === w("remoteForget") && buttons[0].ariaLabel.includes(title),
    "guest could be upgraded or revoked without identifying the view");
  buttons[0].click();
  check(body("/shell/remote/devices/guest", "DELETE")?.revision === 2, "unversioned guest revocation");
}

async function chatSignIn() {
  const path = "/shell/remote/assistants/connect";
  const label = query("#remote-ai .ai-add input");
  label.value = "Chat";
  label.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true }));
  check(!body(path), "unfinished label opened sign-in");
  label.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter" }));
  check(body(path)?.label === "Chat" && !body("/shell/remote/assistants"), "Enter opened a legacy address");
  const first = { id: "first", label: "First chat", version: 2, approved: true, manage: ["a"], create: true };
  const state = { direct: true, joined: true, on: true, ai: true, apps, assistants: [first] };
  const connecting = { url: "https://example.invalid/mcp", code: "123 456", until: new Date(Date.now() + 300000).toISOString() };
  push({ ...state, connecting });
  await until(() => query("#remote-ai .ai-code"), "missing sign-in code");
  check(query("#remote-ai .ai-url").textContent === connecting.url && !query("#remote-ai .ai-add"), "unexpected sign-in address");
  query("#remote-ai [data-connecting] button:last-child").click();
  check(requests.some(r => r.path === path && r.method === "DELETE"), "did not close sign-in");
  push({ ...state, connecting: { ...connecting, until: new Date(0).toISOString() } });
  await until(() => query("#remote-ai .ai-add") && !query("#remote-ai .ai-code"), "expired sign-in still open");
  query("#remote-ai .ai-add input").value = "Second chat";
  query("#remote-ai .ai-add button").click();
  const second = requests.find(r => r.path === path && r.body?.label === "Second chat");
  check(second && !second.body.manage?.length && !second.body.create, "new chat requested existing grants");
  push({ ...state, connecting: { ...connecting, code: "654 321" } });
  await until(() => query("#remote-ai .ai-code")?.textContent === "654 321", "missing second code");
  const accepted = { url: connecting.url, until: connecting.until, signed: true };
  push({ ...state, connecting: accepted });
  await until(() => query("#remote-ai .ai-address strong")?.textContent === w("aiConnectSigned"), "missing code acknowledgement");
  const firstGrant = () => query('#remote-ai [data-row="ai:first:2"] .conn-chips [aria-pressed=true]');
  check(firstGrant() && !query("#remote-ai .ai-code"), "code acceptance changed an existing chat or kept its code");
  push({ ...state, connecting: accepted, assistants: [first, { id: "second", label: "Second chat", version: 1, approved: true }] });
  const row = () => query('#remote-ai [data-row="ai:second:1"]');
  await until(row, "new chat missing after sign-in");
  check(firstGrant() && row().querySelectorAll(".conn-chip[aria-pressed=false]").length === apps.length + 1,
    "new chat inherited app or creation rights");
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
  const boxes = setupBoxes({ visible: () => open, onPending() {}, title: () => w("chat"), isStopped: () => false });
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
  await permissionHistory(create, key);
  for (const runtime of ["codex", "claude-code"]) await dialogue(runtime);
  await providerPicker();
}

async function providerPicker() {
  // A fresh runtime cache keeps the signed-out composer above unchanged.
  const { Conversation } = await import("/shell/js/chat.js?providers");
  const { profileKey } = await import("/shell/js/api.js");
  const preference = profileKey("runtime"), previous = localStorage.getItem(preference);
  const original = window.fetch, key = "provider-test";
  let root, els, chat, request, output, body, turns = 0;
  window.fetch = async (path, init) => {
    if (path === "/shell/runtimes") return json({ runtimes: [
      { on: true, runtime: "codex", name: "Codex", installed: true, signedIn: true },
      { on: true, runtime: "claude-code", name: "Claude Code", installed: true, signedIn: true },
    ] });
    if (path !== "/shell/turns") return original(path, init);
    turns++;
    request = JSON.parse(init.body);
    return new Response(new ReadableStream({ start(controller) { output = controller; } }));
  };
  const selected = () => els.picker.querySelector("input:checked");
  const open = async (target, restored) => {
    chat?.dispose();
    root?.remove();
    if (restored) sessionStorage.setItem(key, JSON.stringify(restored));
    body = target;
    ({ root, els } = conversationDom(key));
    chat = new Conversation(els, { key, body, isStopped: () => false, empty: () => document.createElement("p") });
    document.body.append(root);
    chat.start();
    await until(() => els.picker.querySelectorAll("input:enabled").length === 2, "missing provider choices");
    check(!root.querySelector(".team-switch") && els.picker.querySelectorAll("input:checked").length === 1 &&
      els.picker.getAttribute("aria-label") === w("agent"), "expected a single provider picker");
  };
  const choose = runtime => {
    const radio = els.picker.querySelector('[value="' + runtime + '"]');
    radio.focus();
    radio.click();
    check(selected().value === runtime && document.activeElement === selected() && localStorage.getItem(preference) === runtime,
      "provider switch lost selection or keyboard focus");
  };
  const emit = (event, data) => output.enqueue(new TextEncoder().encode("event: " + event + "\ndata: " + JSON.stringify(data) + "\n\n"));
  const run = async (runtime, before, after, children = false) => {
    const count = turns, replies = () => els.messages.querySelectorAll(".msg.agent");
    const prior = replies().length, name = runtime === "codex" ? "Codex" : "Claude Code";
    check(selected().value === runtime && els.input.placeholder === w("askAgent", name), "lost provider preference");
    els.input.value = "Help";
    els.input.dispatchEvent(new Event("input"));
    els.send.click();
    check(turns === count + 1 && request.runtime === runtime && !("helper" in request) && request.session === before &&
      request.app === (body.app || "shell") && request.make === body.make && request.installation === body.installation &&
      request.keep === !body.app && !!request.reviewNetwork === !body.app, "wrong provider, session or target");
    check(!els.picker.querySelector("input:enabled") && els.newButton.disabled, "picker changed during a turn");
    emit("turn", { turn: key });
    if (children) {
      const update = runtime === "codex" ? { event: "item.completed", name: "collab_tool_call", kind: "tool" }
        : { event: "system", name: "task_notification", kind: "status" };
      const agents = activeAgents => emit("progress", { ...update, state: "completed", details: { agent: true }, activeAgents });
      agents(2);
      await until(() => els.statusText.textContent.includes(w("agentsRunning", "2")), "missing native agent count");
      check(els.messages.textContent.includes(w("agentsRunning", "2")), "missing native agent progress");
      agents(1);
      await until(() => els.statusText.textContent.includes(w("oneAgentRunning")), "stale native agent count");
      agents(0);
      await until(() => !els.statusText.textContent.includes(w("oneAgentRunning")), "completed agent still running");
    }
    emit("progress", { kind: "message", text: "Ready." });
    emit("done", { ok: true, text: "Ready.", session: after });
    output.close();
    await until(() => !els.newButton.disabled && !selected().disabled, "provider remained locked");
    check(replies().length === prior + 1 && replies()[prior].querySelector(".msg-meta").textContent.includes(name),
      "reply duplicated or attributed to a different provider");
  };
  try {
    localStorage.removeItem(preference);
    const assistant = { folder: "chat" };
    await open(assistant, { both: true, runtime: "claude-code", sessions: { "claude-code": "a", codex: "b" } });
    await run("claude-code", "a", "a1", true);
    choose("codex");
    await run("codex", "b", "b1", true);
    choose("claude-code");
    await run("claude-code", "a1", "a2");
    const saved = JSON.parse(sessionStorage.getItem(key));
    check(!("both" in saved), "retained a retired provider setting");
    saved.messages = JSON.parse(sessionStorage.getItem(key + "/messages"));

    await open({ app: "a", folder: "work-chat", installation: "first" });
    await run("claude-code");
    check(!sessionStorage.getItem(key) && !sessionStorage.getItem(key + "/messages"), "live app conversation persisted");

    await open({ make: "b", installation: "second" });
    await run("claude-code", undefined, "project");
    choose("codex");
    await run("codex", undefined, "other");
    els.newButton.click();
    check(!els.messages.querySelector(".msg.agent"), "new conversation retained messages");
    await run("codex");

    // Reload the previous Assistant with a different default now set by Creator.
    await open(assistant, saved);
    await run("claude-code", "a2");
    choose("codex");
    await run("codex", "b1");
  } finally {
    window.fetch = original;
    chat?.dispose();
    root?.remove();
    if (previous === null) localStorage.removeItem(preference);
    else localStorage.setItem(preference, previous);
  }
}

async function permissionHistory(create, key) {
  sessionStorage.setItem(key, JSON.stringify({ running: { turn: "review", runtime: "claude-code" }, messages: [] }));
  const chat = create(), list = chat.els.messages, start = requests.length;
  const root = list.parentElement;
  document.body.append(root);
  const review = (tool, input) => chat.askCard({ id: "review", runtime: "claude-code", tool, input });
  const command = review("Bash", { command: "echo ok", description: "Test", timeout: 90000 });
  check(!command.querySelector("details").open && command.textContent.includes("90 s") &&
    command.querySelector(".primary").textContent === w("allowOnce"), "ordinary command review");
  const files = [{ path: "index.html", text: "example" }, { path: "js/app.js", text: "" }];
  const save = review("mcp__webapps__deploy_app", { app: "demo", files });
  check([...save.querySelectorAll(".ask-path")].map((el) => el.textContent).join() === "index.html,js/app.js", "missing edit targets");
  const remove = review("mcp__webapps__deploy_app", { app: "demo", files, remove: ["old.js"] });
  check(remove.textContent.includes("old.js") && !remove.querySelector("details:not([open])"), "hidden file deletion");
  const end = Promise.withResolvers();
  let emit;
  const stream = chat.follow((send) => { emit = send; return end.promise; });
  emit({ event: "turn", data: { turn: "review", callReceipts: true } });
  const ask = (id) => {
    const input = { command: "echo '<b>review-only-" + id + "</b>'\necho done", token: "[redacted]" };
    emit({ event: "call", data: { id, name: "permission", arguments: { tool_name: "Bash", input } } });
    const card = list.querySelector(".ask-card:last-child"), command = card.querySelector(".ask-command");
    check(command?.textContent === input.command && command.checkVisibility() && !command.querySelector("b"), "command hidden or changed");
    check(JSON.stringify(JSON.parse(card.querySelector(".ask-detail").textContent)) === JSON.stringify(input), "wrong permission details");
    return card;
  };
  const decide = async (card, allow) => {
    const decision = card.querySelector(allow ? ".ask-actions .primary" : ".ask-actions button:nth-of-type(2)");
    check(!decision.disabled, "permission not available");
    decision.click();
    await nextTask();
    check(card.isConnected && decision.disabled, "permission settled before its receipt");
    emit({ event: "call_end", data: { id: card.dataset.ask, state: allow ? "allowed" : "denied" } });
    await until(() => !card.isConnected, "permission still pending");
  };
  const first = ask("a"), more = first.querySelector(".ask-detail").closest("details");
  check(more.open, "unexpected command field hidden");
  const button = first.querySelector(".ask-actions .primary");
  button.focus();
  const second = ask("b");
  check(first.isConnected && more.open && document.activeElement === button, "another ask interrupted review");
  await decide(second, true);
  check(first.isConnected && more.open && document.activeElement === button, "a decision replaced another pending card");
  await decide(first, true);
  await decide(ask("c"), false);
  const answers = requests.slice(start).filter((r) => r.path === "/shell/turns/answer").map((r) => r.body);
  check(answers.map(({ id, result }) => id + ":" + result.behavior).join() === "b:allow,a:allow,c:deny", "crossed permission answers");
  const history = (messages, groups) => {
    const all = messages.querySelectorAll("details.ask-history");
    check(all.length === groups && !messages.querySelector(".msg.note"), "wrong decision groups");
    const summary = all[0].querySelector("summary").textContent;
    const rows = [...all[0].querySelectorAll("li")];
    check(summary.includes("2") && summary.includes("1") && rows.length === 3 &&
      ["allowed", "allowed", "denied"].every((action, i) => rows[i].textContent.includes(w(action, "Bash"))), "wrong decision counts");
    if (groups === 2) check(all[1].querySelectorAll("li").length === 2 && all[1].textContent.includes(w("denied", "Bash")), "lost later denial");
  };
  history(list, 1);
  chat.add("user", "**Keep this literal**");
  const pending = ask("d"), beforeStop = requests.length;
  stopping = Promise.withResolvers();
  chat.els.stop.click();
  const arriving = ask("e");
  for (const card of [pending, arriving]) {
    card.querySelector(".primary").click();
    check(!card.querySelector("button:enabled"), "permission enabled during Stop");
  }
  check(chat.els.statusText.textContent === w("stopping") && requests[beforeStop]?.path === "/shell/turns/stop" &&
    requests.slice(beforeStop).every((r) => r.path !== "/shell/turns/answer"),
    "late request interrupted Stop");
  stopping.resolve(json({ error: "stop failed" }, 503));
  await until(() => !chat.els.stop.disabled && root.textContent.includes("stop failed"), "failed Stop hidden");
  await decide(pending, false);
  await decide(arriving, false);
  const text = "**Result** with `code`\n\n- item\n\n```js\nconst n = 1;\n```\n\n[link](https://example.invalid) <img> <script></script>";
  emit({ event: "done", data: { ok: true, text } });
  end.resolve();
  await stream;
  const agent = list.querySelector(".msg.agent");
  check(["strong", "ul li", "pre"].every((tag) => agent.querySelector(tag)) && agent.querySelector("code")?.textContent === "code" &&
    !agent.querySelector("a, img, script") && !list.querySelector(".msg.user strong"), "unsafe or missing message formatting");
  const saved = sessionStorage.getItem(key + "/messages");
  check(!saved.includes("review-only") && !saved.includes("[redacted]"), "stored a permission input in history");
  const resumed = create();
  resumed.renderMessages();
  history(resumed.els.messages, 2);
  resumed.add("note", w("allowed", "Edit"), { runtime: "claude-code" });
  resumed.add("note", w("allowed", "Read"), { runtime: "claude-code" });
  resumed.add("note", w("appSaved", "Demo"));
  check(resumed.els.messages.querySelector(".ask-history:last-of-type ol")?.childElementCount === 2 &&
    resumed.els.messages.lastElementChild.matches(".msg.note"), "older approvals hid a separate save confirmation");
  root.remove();
  chat.dispose();
  resumed.dispose();
}

async function dialogue(runtime) {
  const key = "questions-" + runtime, claude = runtime === "claude-code";
  sessionStorage.setItem(key, JSON.stringify({ runtime, running: { turn: key, runtime, lastId: "0" } }));
  const { root, els } = conversationDom(key);
  root.style.cssText = "position:fixed;inset:0 auto auto 0;width:min(420px,100%);height:380px";
  document.body.append(root);
  const options = { key, body: {}, isStopped: () => false, empty: () => document.createElement("p") };
  const chat = new Conversation(els, options);
  const end = Promise.withResolvers(), start = requests.length;
  let send, cursor = 0;
  const stream = chat.follow((emit) => { send = emit; return end.promise; });
  const emit = (event, data) => send({ event, id: String(++cursor), data });
  emit("turn", { turn: key, callReceipts: true });
  const progress = (kind, event, fields) => emit("progress", { kind, event, at: "2026-01-01T00:00:00Z", state: "completed", ...fields });
  const message = (id, text) => progress("message", claude ? "assistant" : "item.completed", { id, text });
  const ask = (id, args, native = false) => {
    emit("call", { id, name: native ? "permission" : "ask_user",
      arguments: native ? { tool_name: "AskUserQuestion", input: args } : args });
    const card = root.querySelector('.question-card.ask-card[data-ask="' + id + '"]');
    check(card && !card.querySelector("img") && card.querySelector(".primary").textContent === w("answerQuestion"),
      runtime + " question missing or rendered as a permission");
    return card;
  };
  const reply = async (card, skip = false) => {
    card.querySelector(skip ? '.ask-actions button[type="button"]' : ".ask-actions .primary").click();
    emit("call_end", { id: card.dataset.ask, state: skip ? "skipped" : "answered" });
    await until(() => !card.isConnected, runtime + " answer not accepted");
  };

  const long = "Reviewing a long timer description. ".repeat(80) + "\nSecond line <img>";
  message("first", long);
  check(els.messages.querySelector(".msg.agent .msg-text")?.textContent === long, "truncated live reply");
  els.messages.scrollTop = 0;
  const first = ask("a", { question: "What to time?", options: ["Tea", "Dinner"], multiple: true });
  const jump = root.querySelector(".jump-request");
  check(jump?.checkVisibility(), "missing shortcut to the question");
  jump.click();
  check(first.contains(document.activeElement), "shortcut did not focus the pending question");
  const checked = first.querySelector("input[type=checkbox]"), draft = first.querySelector("textarea");
  first.querySelector(".primary").click();
  check(document.activeElement === draft && draft.getAttribute("aria-invalid") === "true" &&
    document.getElementById(draft.getAttribute("aria-describedby"))?.textContent === w("answerRequired"), "missing blank answer feedback");
  checked.click();
  check(!draft.hasAttribute("aria-describedby") && draft.validity.valid, "error persisted after choosing an answer");
  draft.focus();
  draft.value = "Cake <img>";
  draft.dispatchEvent(new Event("input", { bubbles: true }));
  const second = ask("b", claude ? { questions: [
    { question: "Sound?", header: "Timer", options: [{ label: "Bell", description: "Ring once" }, { label: "Chime" }] },
    { question: "Colors?", options: [{ label: "Blue" }, { label: "Teal" }], multiSelect: true },
  ] } : { question: "Sound?", options: ["Bell", "Chime"] }, claude);
  progress("tool", claude ? "assistant" : "item.started",
    { id: "read", state: "started", name: "read_app", details: { path: "index.html" } });
  check(document.activeElement === draft && root.querySelector(".progress-row")?.textContent.includes("index.html"),
    "progress interrupted the pending answer");
  second.querySelector("input[type=radio]").click();
  for (const choice of second.querySelectorAll("input[type=checkbox]")) choice.click();
  // The runtime can receive the answer and finish before the POST returns.
  delayedAnswers = Promise.withResolvers();
  await reply(second);
  check(first.isConnected && draft.value === "Cake <img>" && checked.checked && jump.checkVisibility(), "second answer reset the first card");
  await reply(first);
  check(!jump.checkVisibility(), "request shortcut still visible without questions");
  const skip = ask("c", claude ? { questions: [
    { question: "Anything else?", options: [{ label: "A" }, { label: "B" }] },
  ] } : { question: "Anything else?" }, claude);
  await reply(skip, true);
  ask("d", { question: "Timed out?" });
  emit("call_end", { id: "d", state: "expired" });
  check(!jump.checkVisibility(), "expired question still waiting");
  const answers = requests.slice(start).filter((r) => r.path === "/shell/turns/answer").map((r) => r.body);
  check(answers.map((a) => a.id).join() === "b,a,c" && answers[1].result === "Tea, Cake <img>", "crossed question answers");
  const sound = answers[0].result;
  if (claude) {
    check(sound.behavior === "allow" && !sound.updatedInput && sound.answers["Sound?"] === "Bell" &&
      sound.answers["Colors?"] === "Blue, Teal" && answers[2].result.behavior === "deny", "wrong native answers");
  } else check(sound === "Bell" && answers[2].error && !answers[2].result, "wrong shared answers");

  for (const allow of [true, false]) {
    const id = "net-" + allow;
    progress("tool", "start", { id, name: "deploy_app", state: "started" });
    emit("call", { id, name: "review_network", arguments: { app: "timer", addresses: [{ method: "POST", host: "api.example.test" }] } });
    const card = root.querySelector(".network-review");
    check(els.statusText.textContent.includes(w("approvalNeeded")) && card?.dataset.ask === id && card.textContent.includes(w("networkReview", "timer")) &&
      card.textContent.includes("https://api.example.test") && card.querySelector(".primary").textContent === w("networkApprove"),
      "persistent access shown as an ordinary request");
    const decision = card.querySelector(allow ? ".primary" : "button:not(.primary)");
    const context = decision.getAttribute("aria-describedby")?.split(" ").map((id) => document.getElementById(id)?.textContent);
    check(context?.some((text) => text?.includes("POST") && text.includes("api.example.test")), "approval lacks the network destination");
    decision.focus();
    decision.click();
    const answer = requests.at(-1);
    check(answer.path === "/shell/turns/answer" && answer.body.id === id && answer.body.result === allow,
      "network answer was not a boolean");
    emit("call_end", { id, state: allow ? "allowed" : "denied" });
    check(document.activeElement === els.input, "approval receipt lost the keyboard");
    progress("tool", "end", { id, name: "deploy_app", state: allow ? "completed" : "failed" });
    check(!card.isConnected && els.messages.textContent.includes(w(allow ? "networkAllowed" : "networkDenied", "timer")),
      "network decision not recorded");
  }

  const final = claude ? ["Timer ready.", "Enjoy your tea."] : ["Timer ready."];
  for (const block of final) message("last", block);
  emit("done", { ok: true, text: final.join("\n\n"), durationMs: 12000 });
  end.resolve();
  await stream;
  const verify = (list) => {
    const history = list.querySelectorAll(".question-history");
    const replies = [...list.querySelectorAll(".question-answer")].map((el) => el.textContent);
    const expected = claude ? ["Bell", "Blue, Teal", "Tea, Cake <img>"] : ["Bell", "Tea, Cake <img>"];
    check(history.length === 4 && history[0].textContent.includes("Sound?") && history[1].textContent.includes("What to time?") &&
      history[2].textContent.includes(w("questionSkipped")) && history[3].textContent.includes(w("requestEnded")) &&
      replies.length === expected.length && expected.every((text, i) => replies[i].endsWith(text)) &&
      !list.querySelector("img, .ask-card"), "lost or unsafe question history");
    check(list.lastElementChild.textContent.includes("0:12"), "missing elapsed time");
    for (const receipt of list.querySelectorAll('.progress-row[data-kind="network"]')) {
      check(receipt.nextElementSibling?.dataset.kind === "tool", "save appeared before network review");
    }
    const messages = [...list.querySelectorAll(".msg.agent .msg-text")].map((el) => el.textContent);
    check(messages.length === final.length + 1 && messages[0] === long && final.every((text, i) => messages[i + 1] === text),
      "lost or duplicated agent reply");
  };
  verify(els.messages);
  delayedAnswers.resolve();
  delayedAnswers = undefined;
  await nextTask();
  verify(els.messages);
  const resumed = new Conversation(conversationDom(key).els, options);
  resumed.renderMessages();
  verify(resumed.els.messages);
  chat.dispose();
  resumed.dispose();
  root.remove();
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
  const old = location.hash;
  divider.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter" }));
  const range = query("dialog.split-tools[open] .split-size input");
  check(range?.value === "52" && range.getAttribute("aria-label") === divider.getAttribute("aria-label"), "wrong split range");
  range.value = "68";
  range.dispatchEvent(new Event("input"));
  check(divider.getAttribute("aria-valuenow") === "68" && location.hash === old, "slider navigated while dragging");
  range.dispatchEvent(new Event("change"));
  query(".split-close").click();
  check(location.hash !== old && document.activeElement === divider && seen() === first, "slider did not commit and restore focus");
  location.hash = "";
  await until(() => !query("#home").hidden, "home not restored");
}

async function assistantPanel() {
  const open = query("#to-chat");
  open.click();
  const drawer = query("#chat-drawer");
  await until(() => drawer.matches(":modal"), "Assistant did not open");
  check(document.activeElement === query("#chat-input") && drawer.querySelector(".conv .composer") &&
    !drawer.querySelector('[href="#create"], .creator-start, .maker'), "Assistant and Creator mixed");
  const rect = drawer.getBoundingClientRect();
  check(innerWidth - rect.right <= 20 && (innerWidth <= 660 || rect.left > 70), "Assistant left the right edge");
  const form = query("#work-form");
  const action = { name: "note", fields: ["task_id", "text"] };
  const manual = actionFields(action);
  const note = "\nFirst line\n" + "x".repeat(15000) + "\n  <last>  ";
  const inputs = manual.el.querySelectorAll("textarea");
  inputs[0].value = "one";
  inputs[1].value = note;
  const args = manual.read();
  const proposal = actionFields(action, args);
  args.text = "changed";
  form.replaceChildren(proposal.el);
  form.hidden = false;
  const last = form.querySelector("dd:last-child pre");
  check(!form.querySelector("textarea") && form.querySelector("dt").textContent === "task id" &&
    last.textContent === note && proposal.read().text === note && proposal.read().task_id === "one", "action review omitted or changed input");
  check(last.clientHeight > 0 && last.scrollHeight <= last.clientHeight + 1 && form.scrollHeight > form.clientHeight &&
    form.scrollWidth <= form.clientWidth + 1, "action review clipped values or scrolled inside a field");
  form.hidden = true;
  form.replaceChildren();
  query("#chat-close").click();
  await until(() => !drawer.open && document.activeElement === open, "Assistant did not return focus");
}

async function focusedWork() {
  const frame = (id) => query('iframe.app-frame[data-app="' + id + '"]');
  const launcher = (id) => frame(id)?.parentElement.querySelector("#open-work");
  const drawer = query("#chat-drawer");
  // Local tasks can all finish before the other renderer replies over
  // its port. Observe the resulting UI, including changes of focus target.
  function changed(condition, why) {
    if (condition()) return;
    return new Promise((resolve, reject) => {
      const observer = new MutationObserver(() => {
        if (!condition()) return;
        observer.disconnect();
        clearTimeout(deadline);
        resolve();
      });
      const deadline = setTimeout(() => {
        observer.disconnect();
        reject(new Error(why));
      }, 5000);
      observer.observe(document.body, { childList: true, subtree: true, attributes: true, characterData: true });
    });
  }
  function open(hash, id) {
    return new Promise((resolve) => {
      function ready(e) {
        const app = frame(id);
        if (!app || e.data !== "webapps.actions.ready" || e.source !== app.contentWindow ||
          e.origin !== new URL(app.src).origin) return;
        window.removeEventListener("message", ready);
        resolve();
      }
      window.addEventListener("message", ready);
      location.hash = hash;
    });
  }
  await open("app=a", "a");
  await changed(() => launcher("a"), "single app actions unavailable");
  const pick = query("#pick-work");
  const choice = (id) => query('#work-picker[open] button[data-app="' + id + '"]');
  check(pick.hidden, "single app asked for a destination");
  // Focus the child window, not the iframe element. A change between child
  // windows does not dispatch a focusin event to the parent.
  frame("a").contentWindow.focus();
  await open("split=cols&p=a,b", "b");
  check(launcher("a"), "background registration stole the launcher");
  query("#stage .line").focus();
  await changed(() => !pick.hidden, "no Assistant in an unfocused split");
  pick.focus();
  pick.click();
  await changed(() => choice("a") && choice("b"), "registered split apps missing from picker");
  check(!drawer.open && !query("#open-work"), "split chose a destination without a click");
  choice("a").click();
  check(drawer.open && query("#chat-title").textContent.includes("A") && query("#pane-chat").hidden,
    "picker opened the wrong conversation");
  const conversationA = drawer.querySelector(":scope > .conv:not([hidden])");
  query(".work-bar [aria-controls=work-form]").click();
  query("#work-form [type=submit]").click();
  await changed(() => query("#work-form [role=status]")?.textContent === '"a.localhost"', "picker crossed apps");
  query("#chat-close").click();
  check(document.activeElement === pick && !query("#open-work"), "picker lost focus or chose another app");
  frame("b").contentWindow.focus();
  await changed(() => launcher("b"), "launcher did not follow focus");
  launcher("b").focus();
  launcher("b").click();
  check(drawer.open && query("#chat-title").textContent.includes("B") && query("#pane-chat").hidden &&
    !query(".work-target"), "app drawer offered another destination");
  check(conversationA.hidden && drawer.querySelector(":scope > .conv:not([hidden])") &&
    !query("#work-form").textContent, "a different app inherited the previous conversation or result");
  query(".work-bar [aria-controls=work-form]").click();
  query("#work-form [type=submit]").click();
  await changed(() => query("#work-form [role=status]")?.textContent === '"b.localhost"', "wrong app handled the action");
  query("#chat-close").click();
  check(document.activeElement === launcher("b"), "launcher did not regain focus");
  launcher("b").click();
  frame("b").contentWindow.postMessage("retire", new URL(frame("b").src).origin);
  await changed(() => !drawer.open && !query("#open-work"), "retired app left the drawer or switched to another app");
  for (let i = 0; i < 3; i++) {
    frame("a").contentWindow.focus();
    await changed(() => launcher("a"), "other app lost its registration");
    frame("b").contentWindow.focus();
    await changed(() => !query("#open-work"), "unregistered app offered the other app's actions");
  }
  pick.click();
  check(choice("a") && !choice("b") && !drawer.open, "the remaining app was selected implicitly");
  const stale = choice("a");
  frame("a").contentWindow.postMessage("retire", new URL(frame("a").src).origin);
  await changed(() => !query("#work-picker[open]") && pick.hidden, "empty picker stayed open");
  stale.click();
  check(!drawer.open && !query("#open-work"), "a stale choice reopened the retired app");
  check(!body("/shell/turns"), "opening an app drawer started an agent");
}

async function blankStarter() {
  apps[1].starter = true;
  window.dispatchEvent(new Event("focus"));
  await until(() => query('[data-app="b"]'), "no second app");
  location.hash = "app=b";
  await until(() => query(".starter .preview-empty button"), "reopened draft showed an empty page");
  check(!query(".app-frame") && query(".preview-empty").textContent.includes(w("draftHint")), "draft without explanation");
  query(".starter button").click();
  await until(() => query(".maker .preview-empty") && query(".maker-frame").hidden, "draft did not open in Creator");
  check(query(".maker-tab[aria-selected=true]").textContent === w("conversation") &&
    !query(".maker .messages").textContent.includes("current") && query("#messages").textContent.includes("current"), "mixed chat histories");
  query('.maker-tab[id$="-files"]').click();
  const editor = query(".panel-files textarea");
  await until(() => editor.value === "<body></body>", "no starter file");
  const bodyText = "<h1>Hello</h1>" + " ".repeat(20000);
  editor.value = bodyText;
  editor.dispatchEvent(new Event("input"));
  query('.maker-tab[id$="-chat"]').click();
  query('.maker-tab[id$="-files"]').click();
  check(editor.value === bodyText, "draft lost when switching tabs");
  query(".panel-files .primary").click();
  await until(() => query(".panel-files [role=status]").textContent === w("fileConflict"), "stale save not reported");
  const sent = requests.find((r) => r.path === "/shell/apps/b/source");
  check(sent.headers["X-WebApps-Installation"] === "second" && sent.body.fingerprint === "starter" &&
    sent.body.edits.files[0].text === bodyText && editor.value === bodyText, "stale save lost text or identity");
  query('.maker-tab[id$="-chat"]').click();
  delete apps[1].starter;
  window.dispatchEvent(new Event("focus"));
  await until(() => !query(".preview-empty") && !query(".maker-frame").hidden, "draft hid a saved page");
  query(".maker .close-pane").click();
  await until(() => document.activeElement === query("#to-creator"), "Creator did not return focus");
}

async function creatorSplit() {
  query("button#to-creator").click();
  await until(() => location.hash === "#create" && query("#stage .creator-start"), "home did not open Creator");
  check(!query("#stage iframe") && document.activeElement === query(".creator-new"), "standalone Creator opened an app or lost focus");
  // Even a single installation can run beside its own editor.
  const installed = apps;
  apps = [installed[1]];
  location.hash = "";
  await until(() => !query("#home").hidden && !query('#app-grid [data-app="a"]') && query('#app-grid [data-app="b"]'), "single app not loaded");
  const split = query("#to-split");
  check(!split.disabled && !split.hidden, "one installation could not open Creator beside it");
  split.click();
  const creator = query("button#pick-creator");
  check(creator && !creator.hasAttribute("data-app") && creator.getAttribute("aria-pressed") === "false", "Creator presented as an installed app");
  creator.click();
  check(query("#pick-creator").getAttribute("aria-pressed") === "true" && query("#mode-bar button.primary").disabled,
    "Creator alone enabled a split");
  query('#app-grid [data-app="b"]').click();
  query("#mode-bar button.primary").click();
  const game = await loadedApp("app missing from Creator split"), page = game.contentDocument;
  check(query("#stage .creator-start"), "Creator did not open alongside the app");
  const panes = () => new URLSearchParams(location.hash.slice(1)).get("p");
  check(panes() === ":create,b" && query("#stage .creator-start .creator-new:enabled") &&
    document.querySelectorAll("#stage iframe").length === 1 && !requests.some((r) => decodeURIComponent(r.path).includes(":create")),
    "Creator missing actions or treated as an app");
  query(".creator-new").click();
  check(query("#make-dialog").open, "Creator did not offer a new app");
  query("#make-cancel").click();
  check(!query("#make-dialog").open && panes() === ":create,b" && game.contentDocument === page, "cancelling left the split");
  query('.creator-start .creator-edit[data-edit="b"]').click();
  await until(() => query("#stage .maker .maker-frame"), "Creator did not open the editor");
  check(panes() === ":make=b,b" && !query(".creator-start") && new URL(query(".maker-frame").src).searchParams.has("second") &&
    query("#stage .app-frame") === game && game.contentDocument === page, "editing replaced or reloaded the running app");
  apps = installed;
  location.hash = "";
  await until(() => !query("#home").hidden && query('#app-grid [data-app="a"]'), "apps not restored after Creator");
}

async function freshHome() {
  const shows = (selector) => !!query(selector)?.getClientRects().length;
  const asked = () => requests.some((r) => r.path === "/shell/runtimes");
  const refresh = () => window.dispatchEvent(new Event("focus"));
  const poll = () => document.dispatchEvent(new Event("visibilitychange"));
  await until(() => shows("#apps-empty"), "new home not ready");
  check(!shows("#to-chat") && !shows("#to-make") && !shows("#to-view") && !query("#to-creator") && shows("#to-add"), "a part shows before it is turned on");
  check(query("#apps-how").textContent === w("addFirst"), "the empty home names something that isn't there");
  // The tour names only what is there.
  const steps = [];
  for (let next = query("#tour .primary"); next?.isConnected && shows("#tour"); next = query("#tour .primary")) {
    steps.push(query("#tour-title").textContent + ": " + query("#tour-text").textContent);
    next.click();
  }
  check(steps.join("\n") === [w("addTitle") + ": " + w("addFirst"), w("tourEditTitle") + ": " + w("deleteHint"),
    w("tourSettingsTitle") + ": " + w("tourSettingsMore")].join("\n"), "tour: " + steps.join("\n"));
  for (const hash of ["create", "chat"]) {
    location.hash = hash;
    await nextTask();
    check(shows("#home") && !query(".creator-start") && !query("#chat-drawer").open, hash + " opened by its address");
  }
  // What waits for the person shows without an agent.
  cards = [{ id: "held", box: "outbox", status: "pending", created: "2026-01-01", node: "fixture",
    request: { effect: "write", action: "Send", digest: "a", payload: {} }, flags: [] }];
  poll();
  await until(() => shows("#to-chat"), "a waiting request was hidden");
  check(query("#to-chat").title === w("activity") && query("#to-chat").getAttribute("aria-label").startsWith(w("activity")), "named an assistant that is off");
  query("#to-chat").click();
  await until(() => query("#chat-drawer").matches(":modal"), "waiting request did not open");
  await until(() => shows("#held-cards > *"), "waiting request missing from its panel");
  check(!shows("#composer") && !shows(".work-activity") && query("#chat-title").textContent === w("activity"), "a conversation without an agent");
  cards = [];
  poll();
  await until(() => query("#badge-chat").hidden, "the decided request still waits");
  check(query("#chat-drawer").open, "the panel closed by itself");
  // It goes back in the history, which the browser does in its own time: no number of queued tasks waits for that.
  const went = new Promise((done) => window.addEventListener("popstate", done, { once: true }));
  query("#chat-close").click();
  await went;
  await until(() => !query("#chat-drawer").open && !shows("#to-chat") && document.activeElement === query("#to-settings"), "the panel did not go with its last request");
  check(!asked(), "looked for agents before the settings opened");
  // Creator, in the settings.
  const back = async (hash, selector) => {
    location.hash = hash;
    await until(() => shows(selector), "no " + selector);
  };
  await back("settings", "#part-codex");
  check(!query("#part-creator").checked && !query("#part-claude-code").checked && !query("#part-claude-code").disabled, "wrong switches");
  check(query("#part-codex").disabled && query("#part-codex-about").textContent === w("partMissing", "Codex"), "offered an agent that isn't here");
  query("#part-creator").click();
  await until(() => query("#part-creator").checked && !query("#part-creator").disabled, "Creator stayed off");
  check(JSON.stringify(body("/shell/parts", "PUT")) === '{"creator":true}', "another part was changed");
  apps = [app("a", "first")];
  await back("", "#to-creator");
  check(shows("#to-make") && shows("#to-view") && !shows("#to-chat"), "Creator did not show by itself");
  refresh();
  await until(() => query('[data-app="a"]'), "app missing");
  await back("make=a", ".panel-files");
  const tab = (name) => query('.maker-tab[id*="tab-' + name + '"]');
  check(!shows("#" + tab("chat").id) && tab("files").getAttribute("aria-selected") === "true", "Creator opened on a conversation without an agent");
  tab("files").dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }));
  check(document.activeElement === tab("history"), "the keys went to a hidden tab");
  // The agent the person has. The other one isn't offered.
  await back("settings", "#part-claude-code");
  await until(() => !query("#part-claude-code").disabled, "agent unavailable");
  refusing = "Claude Code is working";
  query("#part-claude-code").click();
  await until(() => !query("#parts-error").hidden, "a refusal went unseen");
  check(query("#parts-error").textContent === refusing && !query("#part-claude-code").checked && !parts.agents.length, "a refused change shows as made");
  refusing = "";
  query("#part-claude-code").click();
  await until(() => parts.agents.length && query("#part-claude-code").checked && !query("#part-claude-code").disabled, "agent stayed off");
  check(query("#parts-error").hidden, "an old error stayed");
  await back("make=a", ".maker-tabs");
  check(shows("#" + tab("chat").id), "the conversation stayed hidden with an agent on");
  await back("", "#to-chat");
  check(query("#to-chat").title === w("chat"), "the assistant kept the other name");
  query("#to-chat").click();
  await until(() => shows("#composer") && query("#runtime-picker input"), "no assistant");
  check(document.querySelectorAll("#runtime-picker input").length === 1 && query("#runtime-picker input").value === "claude-code", "offered an agent that is off");
  query("#chat-close").click();
  // Off in another window: gone here as well.
  parts = { creator: false, agents: [] };
  refresh();
  await until(() => !shows("#to-chat") && !query("#to-creator") && !shows("#to-make"), "a part stayed after it was turned off");
  query("#to-edit").click();
  check(query('[data-app="a"]').getAttribute("href") === "#app=a" && query("#delete-tile-a") && !query(".edit-mark") &&
    query("#mode-bar").textContent.includes(w("deleteHint")), "Edit offers a change without Creator");
}

async function noCreator() {
  check(!query("#to-creator"), "non-owner received Creator on the home");
  query("#to-split").click();
  check(!query("#mode-bar").hidden && !query("#pick-creator"), "non-owner received Creator");
  location.hash = "split=cols&p=a,:create";
  await until(() => location.hash === "#app=a" && query("#stage .app-frame"), "non-owner retained a Creator route");
  check(!query("#stage .creator-start, #stage .maker") && document.querySelectorAll("#stage iframe").length === 1,
    "non-owner opened Creator by address");
}

async function deleteApp() {
  const target = { ...app("c", role === "legacy" ? undefined : "third"), name: "Locked C", locked: true };
  const key = makerKey(target.id, target.installation);
  const tile = () => query('#app-grid [data-app="c"]');
  const remove = () => tile()?.parentElement.querySelector("button.delete-app");
  const sent = () => requests.filter(r => r.path === "/shell/apps/c" && r.method === "DELETE");
  apps.push(target);
  window.dispatchEvent(new Event("focus"));
  await until(tile, "locked app missing");
  sessionStorage.setItem(key, JSON.stringify({ messages: [{ role: "user", text: "private draft" }] }));
  check(!query(".delete-app"), "delete outside Edit");
  query("#to-edit").click();
  const controls = document.querySelectorAll(".delete-app");
  check(controls.length === apps.length && [...controls].every(b => b.previousElementSibling?.matches(".app-tile[data-app]"))
    && remove()?.getAttribute("aria-label")?.includes(target.name), "delete missing or offered for a built-in");
  const open = () => {
    remove().click();
    const dialog = query("#delete-app-dialog[open]");
    check(dialog?.textContent.includes(target.name) && !dialog.querySelector("input"), "delete target unclear");
    const cancel = dialog.querySelector("button[type=button]");
    check(cancel && document.activeElement === cancel, "cancel was not focused");
    return { dialog, cancel, confirm: dialog.querySelector("button[type=submit]") };
  };
  open().cancel.click();
  check(!query("#delete-app-dialog[open]") && !sent().length && sessionStorage.getItem(key), "cancel deleted the app or chat");
  deleting = Promise.withResolvers();
  const stale = open();
  stale.confirm.click();
  stale.confirm.click();
  await until(() => sent().length, "delete not submitted");
  const [request] = sent();
  check(sent().length === 1 && request.headers["X-WebApps-Installation"] === (target.installation ?? "") &&
    request.body.build === target.build && request.body.confirm === true && Object.keys(request.body).length === 2,
    "duplicate or unscoped delete");
  deleting.resolve(json({ error: "private server detail" }, 409));
  await until(() => stale.dialog.querySelector("[role=alert]")?.textContent, "stale delete went unreported");
  check(stale.dialog.open && stale.confirm.disabled && !document.body.textContent.includes("private server detail") &&
    tile() && sessionStorage.getItem(key), "stale delete leaked details or removed the app or chat");
  stale.cancel.click();
  target.name = "Updated C";
  target.build = "updated";
  window.dispatchEvent(new Event("focus"));
  await until(() => tile()?.textContent.includes(target.name), "changed app not refreshed");
  deleting = Promise.withResolvers();
  open().confirm.click();
  await until(() => sent().length === 2, "fresh confirmation ignored");
  check(sent()[1].body.build === target.build, "delete retained stale build");
  apps.pop();
  if (role === "legacy") {
    deleting.resolve(json({ cleanupPending: true }, 202));
    await until(() => !tile() && query("#delete-app-dialog[open] [role=alert]")?.textContent, "cleanup warning missing");
    query("#delete-app-dialog button[type=button]").click();
  } else {
    deleting.resolve(new Response(null, { status: 204 }));
  }
  await until(() => !query("#delete-app-dialog[open]") && !tile(), "delete did not refresh the grid");
  check(!sessionStorage.getItem(key) && query('#app-grid [data-app="a"]'), "delete kept chat or removed another app");
  if (query("#to-edit").getAttribute("aria-pressed") === "true") query("#to-edit").click();
}

async function layoutOrReplacement() {
  if (seat) {
    check(query("#to-edit").hidden && !query(".delete-app"), "Edit available to a read-only device");
    query("#to-split").click();
    check(!query("#pick-creator"), "read-only device received Creator");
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
    query("#to-edit").click();
    check(query("#app-grid .edit-mark") && !query(".delete-app"), "editing device gained delete");
    query("#to-edit").click();
    await noCreator();
    location.hash = "make=a";
    await until(() => query(".maker-frame"), "device could not open the editor");
    check(!query(".panel-files, #open-work, .work-target, #work-feed"), "device gained owner actions");
    edit = false;
    window.dispatchEvent(new Event("focus"));
    await until(() => query("#to-edit").hidden && !query(".maker-frame") && !query("#home").hidden, "editor survived revocation");
  } else {
    await blankStarter();
    await creatorSplit();
    const key = makerKey("a", "first");
    check(key === prefix + "make-a:first", "maker storage belongs to another profile");
    sessionStorage.setItem(key, JSON.stringify({ messages: [{ role: "user", text: "old message" }] }));
    await deleteApp();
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

async function pairedWindow() {
  query('[data-app="b"]').click();
  await until(() => query(".app-opening button"), "failed connection did not offer Retry");
  check(!query(".app-frame") && query(".app-opening").textContent.includes(w("appUnreachable")), "failed launch was blank");
  offlineApp = false;
  query(".app-opening button").click();
  await until(() => query('.app-frame[data-app="b"]'), "device did not open the selected app");
  const frame = query(".app-frame");
  const edge = query(".stage-edge");
  const menu = query(".stage-nav");
  check(frame.src === apps[1].url && edge.getClientRects().length && !query(".stage-creator"), "wrong device controls");
  edge.click();
  const retry = menu.querySelector(".stage-retry");
  check(menu.open && retry?.getClientRects().length && retry.textContent === w("retry"), "no Retry on a blank app");
  retry.click();
  check(await loadedApp("Retry did not reopen the app") === frame, "Retry replaced the selected frame");
  check(!menu.open && frame.contentWindow.location.search === "?second", "Retry opened another app");
  edge.click();
  query(".stage-home").click();
  check(!query("#home").hidden && !menu.open && !query(".app-frame"), "device could not return to All apps");
  location.hash = "split=rows&p=a,b";
  await until(() => document.querySelectorAll(".app-frame").length === 2, "no device split");
  edge.click();
  check(menu.open && retry.hidden, "ambiguous Retry on a split");
}

async function installedWindow() {
  check(["#home .bar", "#settings .bar", "#chat-drawer"].every((s) =>
    parseFloat(getComputedStyle(query(s)).paddingTop) >= 48), "header controls under status bar");
  const edge = query(".stage-edge");
  const menu = query(".stage-nav");
  check(edge && !edge.getClientRects().length, "handle visible on overview");
  const open = async () => {
    query('[data-app="a"]').click();
    const frame = await loadedApp("app did not load");
    check(frame.getBoundingClientRect().top === 0, "stage inset twice");
    check(edge.getClientRects().length && !menu.open, "edge missing or menu open");
    return frame.contentWindow;
  };
  const frame = await open();
  frame.history.pushState(null, "", "/frame?detail");
  edge.click();
  check(menu.open && !query(".stage-retry"), "wrong owner navigation menu");
  query(".stage-back").click();
  await until(() => frame.location.search === "?first", "Back missed the app history");
  check(query("#home").hidden && !menu.open, "Back left the app");
  edge.click();
  query(".stage-back").click();
  await until(() => !query("#home").hidden, "Back missed the overview");
  const nested = await open();
  nested.history.pushState(null, "", "/frame?deep");
  const original = nested.document;
  edge.click();
  check(!query(".stage-creator").hidden, "no way to open Creator during play");
  query(".stage-creator").click();
  check(query(".creator-new") && query(".app-frame")?.contentDocument === original && !menu.open,
    "opening Creator restarted the app");
  query(".creator-start .close-pane").click();
  check(query(".app-frame")?.contentDocument === original && nested.location.search === "?deep", "closing Creator interrupted the app");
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
    await exerciseSteering(role === "steer", { query, check, until });
    if (role === "display") await noCreator();
    return;
  }
  sessionStorage.setItem("webapps-shell-token", "previous");
  sessionStorage.setItem("webapps-shell-chat", JSON.stringify({
    sessions: { codex: "previous" }, messages: [{ role: "user", text: "previous" }],
    running: { runtime: "codex", turn: "previous", replies: [{ id: "previous", result: "previous" }] },
  }));
  sessionStorage.setItem(prefix + "token", "fixture");
  sessionStorage.setItem(prefix + "chat", JSON.stringify({ messages: [{ role: "user", text: "current" }] }));
  if (!fresh) localStorage.setItem("webapps-shell-tour", '"done"');
  if (role === "pair") {
    sessionStorage.removeItem(prefix + "token");
    localStorage.setItem(prefix + "browser", "expired");
    const schedule = window.setTimeout;
    // Run the peer timeout and pairing poll as queued tasks.
    window.setTimeout = (fn, ms, ...args) => {
      if (ms !== 500 && ms !== 1500) return schedule(fn, ms, ...args);
      if (ms === 1500) window.setTimeout = schedule;
      void nextTask().then(() => fn(...args));
      return 0;
    };
  }
  if (role === "work") {
    for (const a of apps) a.url = `http://${a.id}.localhost:${location.port}/work-app`;
  }
  await import("/shell/js/shell.js");
  if (role === "offline") {
    await until(() => !query("#no-token").hidden, "used stored credentials without identifying the profile");
    check(requests.length === 1 && !channels.length, "replayed a session during a connection failure");
    return;
  }
  if (fresh) return freshHome();
  await until(() => query('[data-app="a"]'), "home not ready");
  check(getComputedStyle(query("#home")).backgroundImage.includes("radial-gradient"), "missing home wallpaper");
  check(!query("#steer-preview, #to-code, #dock a[download]"), "public controls in private home");
  check(!!query("#to-fullscreen") === !standalone, "unexpected fullscreen controls");
  for (const control of document.querySelectorAll("#home-nav .pill:not([hidden])")) {
    check(control.title && control.getAttribute("aria-label") === control.title, "unnamed home control");
  }
  if (seat) {
    check(query("#dock").hidden && !query("#to-make, #to-add, #to-creator"), "device received the computer's dock");
  } else {
    check(!query("#dock").hidden && query("#dock #to-make") && query("#dock #to-add"), "missing app controls");
    query("#to-add").click();
    check(query(".add-dialog")?.open, "Add an app did not open");
    query(".add-dialog").close();
  }
  check(requests.find((r) => r.path === "/shell/apps")?.headers.Authorization === "Bearer fixture", "sent another profile's token");
  if (role === "pair") {
    check(localStorage.getItem(prefix + "browser") === "remembered" && query("#no-token").hidden &&
      !location.hash && !JSON.stringify(localStorage).includes("single"), "unscoped or visible grant");
    check(requests.filter((r) => r.path === "/shell/browser").map((r) => r.body.op).join() === "resume,start,poll",
      "pairing sequence wrong");
    query("#to-settings").click();
    const field = query("#pair-code");
    await until(() => !query("#settings").hidden, "settings unavailable");
    const status = () => field.form.querySelector('[role=status]').textContent;
    field.value = "12345678";
    field.form.requestSubmit();
    await until(() => status() === w("browserInvalid"), "wrong code had no feedback");
    check(query("#no-token").hidden, "a wrong browser code logged out the owner");
    field.value = "0000 1234";
    field.form.requestSubmit();
    await until(() => status() === w("browserPaired"), "valid code not approved");
    window.confirm = () => true;
    field.form.querySelector('[type=button]').click();
    await until(() => status() === w("browserForgot"), "pairing not revoked");
    check(!localStorage.getItem(prefix + "browser"), "forgotten grant retained");
    return;
  }
  if (role === "seat-pwa") return pairedWindow();
  if (role === "pwa") return installedWindow();
  if (role === "desktop") {
    query('[data-app="a"]').click();
    const frame = await loadedApp("desktop app missing");
    const bar = query(".stage > .stage-controls");
    check(bar && bar.getBoundingClientRect().bottom === frame.getBoundingClientRect().top &&
      query(".stage-edge").hidden && bar.querySelector(".stage-home").offsetHeight >= 44, "overlapping desktop controls");
    frame.contentWindow.history.pushState(null, "", "/frame?detail");
    bar.querySelector(".stage-back").click();
    await until(() => frame.contentWindow.location.search === "?first", "desktop Back missed app history");
    bar.querySelector(".stage-creator").click();
    check(query(".creator-new") && query(".app-frame") === frame && query(".stage-creator").hidden, "Creator replaced active pane");
    bar.querySelector(".stage-home").click();
    check(!query("#home").hidden && !bar.getClientRects().length, "desktop did not go home");
    return;
  }
  if (role === "work") return focusedWork();
  check(!query(".stage-edge"), "browser tab got a second Back button");
  if (!seat) {
    check(channels[0] === prefix + "token", "unscoped token channel");
    check(query("#messages").textContent.includes("current") && !requests.some((r) => r.path.startsWith("/shell/turns")),
      "restored another profile's conversation");
    await hubSwitch();
    await device();
    await directPairing();
    await chatSignIn();
    await connector();
    await catalogue();
    await approvals();
    await storage();
    await assistantPanel();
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
loading?.removeAttribute("src");
