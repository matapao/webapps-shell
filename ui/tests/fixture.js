// Loaded in place of the shell module. Run through interface.mjs.
const locale = location.search.slice(1);
Object.defineProperty(navigator, "languages", { value: [locale] });
const { w, lang } = await import("/shell/js/words.js");
const { setupRemote, showDeviceCode } = await import("/shell/js/remote.js");
const { setupBoxes } = await import("/shell/js/cards.js");
const { showConnectors } = await import("/shell/js/connectors.js");
const { openAdd } = await import("/shell/js/catalogue.js");
const { makerKey } = await import("/shell/js/maker.js");
const query = (selector) => document.querySelector(selector);
function check(ok, why) {
  if (!ok) throw new Error(why);
}

// Wait on queued browser tasks, never on elapsed time.
async function until(condition, why) {
  for (let i = 0; i < 100; i++) {
    if (condition()) return;
    await new Promise((done) => {
      const { port1, port2 } = new MessageChannel();
      port1.onmessage = () => { port1.close(); port2.close(); done(); };
      port2.postMessage(1);
    });
  }
  throw new Error(why);
}

const json = (x, status = 200) => Response.json(x, { status });
const seat = locale !== "en";
const app = (id, installation) => ({ id, installation, name: id.toUpperCase(), url: "/frame?" + installation });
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
let cards = [];
window.fetch = async (path, { method, body } = {}) => {
  requests.push({ path, method, body: body ? JSON.parse(body) : null });
  switch (path) {
    case "/shell/seat": return json(seat ? { seat: "device", token: "fixture", edit: false } : {});
    case "/shell/apps": return json({ apps });
    case "/shell/name": return json({ name: "Fixture", named: true });
    case "/shell/views":
      if (method === "POST") views = [{ ...JSON.parse(body), id: "v" }];
      return json({ views });
    case "/shell/views/v":
      if (method === "DELETE") views = [];
      return json({});
    case "/shell/remote/events": return new Response(events);
    case "/shell/remote/code": return json({ scope: JSON.parse(body),
      code: "demo", links: [{ way: "relay", link: "fixture", qr: "/shell/icon.svg" }] });
    case "/shell/connectors": return json({ apps: apps.map((a) => ({ ...a, own: [], uses: [], services: [], reaches: [] })), connectors: [
      { app: "_you", id: "demo", enabled: true, kind: "mcp", revision: 4, tools: [], headers: [] },
    ] });
    case "/shell/connectors/_you/demo/disable": return setting.promise;
    case "/shell/offers": return offer.promise;
    case "/shell/offers/current": return json({ error: "conflict" }, 409);
    case "/shell/catalogue": return json(null);
    case "/boxes": return json(cards);
    default: return json({});
  }
};

async function device() {
  if (seat) setupRemote();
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
  query("#remote-ai .primary").click();
  const approval = body("/shell/remote/assistants/chat/approve");
  check(approval.version === 2 && !approval.manage?.length, "stale chat approval draft");
  await showDeviceCode({ all: false, apps: ["a"] });
  const pairing = body("/shell/remote/code");
  check(pairing.installations.a === "first" && !pairing.installations.b && !pairing.edit, "stale pairing target");
  check(query("#device-dialog").textContent.includes("A (a)"), "selected apps absent at pairing");
  query("#device-dialog .primary").click();
  await showDeviceCode({ all: true, apps: [] });
  const code = query("#device-dialog").textContent;
  check([w("scopeAll"), w("deviceRelay"), w("deviceNoEdit")].every((s) => code.includes(s)), "incomplete QR scope");
  query("#device-dialog .primary").click();
  push(state(["b"], 3, false));
  await until(() => query("#remote-menu .asking"), "no quick approval");
  for (const selector of ["#remote-menu .asking", "#remote-devices .waiting"]) {
    const text = query(selector).textContent;
    check([w("deviceDirect"), "B (b)", w("deviceNoEdit")].every((s) => text.includes(s)), "approval omitted scope");
  }
  query("#remote-menu .asking .primary").click();
  check(body("/shell/remote/devices/d/approve").revision === 3, "unversioned device approval");
}

async function connector() {
  setting = Promise.withResolvers();
  const root = query("#connectors");
  await showConnectors(root);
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
    request: { effect: "read", action: "Look up", digest: "a" }, flags: [{ level: "warn", code: "secret" }],
    content: box === "inbox" ? { text: "demo", digest: "b" } : undefined,
  }));
  const boxes = setupBoxes({ visible: () => true, onPending() {}, isStopped: () => false });
  await boxes.poll();
  const shown = query("#held").textContent;
  for (const key of ["remoteApprove", "cardDeliver", "remoteDecline", "cardWithhold", "cardEditedDeliver", "cardEdit",
    "cancel", "cardAlways", "cardWarned", "cardRead", "cardSecret", "cardSameRequest", "cardLookups",
    "cardAllRequests", "cardSameAnswer", "cardReadAnswers", "cardAllAnswers"]) {
    check(shown.includes(w(key)), "missing translated action " + key);
  }
  if (locale !== "en") check(!/Always allow|This exact|Look up|Deliver edited/.test(shown), "mixed language approval");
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
  } else {
    const key = makerKey("a", "first");
    sessionStorage.setItem(key, JSON.stringify({ messages: [{ role: "user", text: "old message" }] }));
    location.hash = "make=a";
    await until(() => query(".maker .messages")?.textContent.includes("old message"), "maker not loaded");
    const old = query(".maker-frame");
    apps[0] = app("a", "replacement");
    window.dispatchEvent(new Event("focus"));
    await until(() => query(".maker-frame")?.src.includes("replacement"), "frame retained previous URL");
    check(!old.isConnected && !sessionStorage.getItem(key) && !query(".maker .messages").textContent.includes("old message"),
      "previous installation's maker retained");
  }
}

const result = document.createElement("pre");
result.id = "result";
try {
  check(lang === locale, "wrong language");
  sessionStorage.setItem("webapps-shell-token", "fixture");
  localStorage.setItem("webapps-shell-tour", '"done"');
  await import("/shell/js/shell.js");
  await until(() => query('[data-app="a"]'), "home not ready");
  await device();
  await connector();
  await catalogue();
  await approvals();
  await layoutOrReplacement();
  result.textContent = "passed";
} catch (error) {
  result.textContent = String(error.stack || error);
}
document.body.replaceChildren(result);
