// Exercise the committed modules without a browser, network or agent.
import test from "node:test";
import assert from "node:assert/strict";
import { Rooms } from "../../internal/shell/page/js/rooms.js";
import { api, errorStatus, onUnauthorised, stream, takeToken, useToken } from "../../internal/shell/page/js/api.js";
import { LAYOUTS, arrange, hashOf, sizesFor, viewOf } from "../../internal/shell/page/js/layout.js";
import { Conversation } from "../../internal/shell/page/js/chat.js";
import { showWebView, webView } from "../../internal/shell/page/js/webviews.js";
import { assistantFunctions } from "../../internal/shell/page/js/assistant.js";
import { w } from "../../internal/shell/page/js/words.js";

globalThis.location = { pathname: "/apps/demo/", hash: "#token=test", search: "", origin: "http://127.0.0.1" };
const storage = new Map();
Object.defineProperty(globalThis, "sessionStorage", { value: {
  setItem: (key, value) => storage.set(key, value),
  getItem: (key) => storage.get(key),
} });

test("launch strips the ticket before exchange and keeps the offer", async (t) => {
  location.hash = "#launch=once&offer=demo";
  globalThis.history = { replaceState: (_state, _title, path) => { location.hash = "#" + path.split("#")[1]; } };
  t.mock.method(globalThis, "fetch", async (path, init) => {
    assert.equal(location.hash, "#offer=demo");
    assert.equal(path, "/shell/launch");
    assert.equal(init.redirect, "error");
    assert.equal(init.headers.Authorization, "Bearer once");
    return Response.json({ token: "session" });
  });
  assert.equal(await takeToken(), "session");
  assert.equal(w("makeCopyOf", "$&"), w("makeCopyOf", "example").replaceAll("example", () => "$&"));
  assert.ok(!w("makeCopyOf", "example").includes("{name}"));
});

test("an upload still authenticates without storage and reports an expired session", async (t) => {
  const file = new Blob(["test"]);
  let expired = 0;
  onUnauthorised(() => expired++);
  t.mock.method(sessionStorage, "setItem", () => { throw new Error("private mode"); });
  useToken("temporary");
  t.mock.method(globalThis, "fetch", async (_path, init) => {
    assert.equal(init.headers.Authorization, "Bearer temporary");
    assert.equal(init.headers["Content-Type"], "application/octet-stream");
    assert.equal(init.body, file);
    assert.equal(init.redirect, "error");
    return Response.json({ error: "expired" }, { status: 401 });
  });
  await assert.rejects(api("/upload", { method: "POST", body: file }), (err) => errorStatus(err) === 401);
  assert.equal(expired, 1);
});

test("a malformed error object never exposes unrelated response fields", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async () => Response.json({ details: "private" }, { status: 409, statusText: "Conflict" }));
  await assert.rejects(api("/local"), { message: "409 Conflict" });
  fetch.mock.mockImplementationOnce(async () => Response.json({ error: {}, message: "Try again" }, { status: 400 }));
  await assert.rejects(api("/local"), { message: "Try again" });
});

class Socket {
  static all = [];
  constructor() {
    Socket.all.push(this);
    this.readyState = WebSocket.OPEN;
  }
  close() {}
  send(data) { this.sent = typeof data === "string" ? JSON.parse(data) : data; }
  receive(data) { this.onmessage({ data: JSON.stringify(data) }); }
}

async function connect() {
  const rooms = new Rooms("ws://127.0.0.1", Socket);
  const start = rooms.start();
  const ws = Socket.all.at(-1);
  ws.onopen();
  await start;
  return { rooms, ws };
}

test("invalid recipients and channels never send, including bytes that would wrap to a broadcast", async () => {
  const { rooms, ws } = await connect();
  const bytes = Uint8Array.of(42);
  for (const to of [0, -1, 1.5, 254, 255, 256, NaN, Infinity, null, "", "1", "unknown"]) {
    assert.throws(() => rooms.sendBytes(bytes, { to }), /member/);
    assert.throws(() => rooms.send("private", { to }), /member/);
  }
  for (const channel of [-1, 256, 1.5, NaN, Infinity, null]) {
    assert.throws(() => rooms.sendBytes(bytes, { channel }), /channel/);
    assert.throws(() => rooms.send("private", { channel }), /channel/);
  }
  assert.equal(ws.sent, undefined);
  for (const [to, dest] of [["all", 0], [undefined, 0], ["leader", 255], [1, 1], [253, 253]]) {
    assert.ok(rooms.sendBytes(bytes, { channel: 255, to, droppable: true }));
    assert.deepEqual([...ws.sent], [255, dest, 1, 42]);
    rooms.send("message", { channel: 0, to });
    assert.equal(ws.sent.to, dest ? String(to) : undefined);
  }
  rooms.end();
});

test("room callbacks and page navigation do not interrupt the socket or pending replies", async (t) => {
  const rooms = new Rooms("ws://127.0.0.1", Socket);
  const seen = [];
  rooms.on("connection", () => { throw new Error("page listener"); });
  rooms.on("connection", (e) => seen.push(e.connected));
  const start = rooms.start();
  const ws = Socket.all.at(-1);
  const timer = t.mock.method(globalThis, "setTimeout", () => 1);
  ws.onopen();
  await start;
  const reply = rooms.open();
  const path = location.pathname;
  try {
    location.pathname = "/settings";
    ws.receive({ type: "webapps.room.opened", source: "/apps/demo/rooms", inreplyto: ws.sent.id, data: "opened" });
    assert.equal(await reply, "opened");
    ws.onclose({ code: 1006 });
    assert.deepEqual(seen, [true, false]);
    assert.ok(timer.mock.calls.some(({ arguments: [, ms] }) => ms === 250));
  } finally {
    location.pathname = path;
    rooms.end();
  }
});

test("a failed event handler cancels the underlying response", async (t) => {
  let cancelled = false;
  const events = new ReadableStream({
    start(c) { c.enqueue(new TextEncoder().encode("event: call\ndata: {}\n\n")); },
    cancel() { cancelled = true; },
  });
  t.mock.method(globalThis, "fetch", async () => new Response(events));
  await assert.rejects(stream("/local", { onEvent() { throw new Error("listener"); } }), /listener/);
  assert.ok(cancelled);
});

test("a broken stream only commits complete events, including split CRLF lines", async (t) => {
  const events = new ReadableStream({ start(c) {
    for (const chunk of ['id: 1\r', '\nevent: turn\r\ndata: {"turn":"one"}\r', '\n\r', '\nid: 2\nevent: done\ndata: {"ok":true}\n']) {
      c.enqueue(new TextEncoder().encode(chunk));
    }
    c.close();
  } });
  t.mock.method(globalThis, "fetch", async () => new Response(events));
  const seen = [];
  await stream("/local", { onEvent: (e) => seen.push(e) });
  assert.deepEqual(seen, [{ event: "turn", id: "1", data: { turn: "one" } }]);
});

test("permission inputs keep the numbers the person is asked about, including after reload", async (t) => {
  const input = '{"id":9007199254740993,"amount":1.234567890123456789,"large":1e400}';
  const data = `{"name":"permission","arguments":{"input":${input}}}`;
  t.mock.method(globalThis, "fetch", async () => new Response(`event: call\ndata: ${data}\n\n`));
  const chat = conversation();
  chat.o.key = "precision";
  await stream("/local", { onEvent: ({ data }) => chat.state.asks.push(data.arguments) });
  sessionStorage.setItem(chat.o.key, JSON.stringify(chat.state));
  assert.equal(JSON.stringify(chat.load().asks[0].input), input);
});

test("views reject ambiguous routes and invalid combinations instead of opening a different pane", () => {
  for (const hash of [
    "?app=a", "&app=a", "app=a&", "split=rows&&p=a,b", "split=grid&p=a,b&s=50," + "0".repeat(1000) + "50",
    "app=a&app=b", "app=a&split=rows&p=b,c", "app=a&settings", "split=cols&p=a,b&chat", "app=a&make=b",
    "split=bad&p=a,b", "split=cols&p=a,a", "split=cols&p=a", "split=cols&p=a,b,c,d,e", "app=:make=a",
    "app=:create", "make=:create", "create&app=a", "split=cols&p=:create,:create", "split=cols&p=a,:create=b",
    "split=cols&p=a,b&s=25,25", "split=main&p=a,b,c&s=60,90,90", "split=cols&p=a,,b", "app=Demo",
  ]) assert.deepEqual(viewOf(hash), { kind: "home" }, hash);
  assert.deepEqual(viewOf("#split=cols&p=a,:make=b").panes, ["a", ":make=b"]);
  assert.deepEqual(viewOf("#make=a").panes, [":make=a"]);
});

test("Creator has its own route, distinct from an installed app named create", () => {
  for (const [hash, panes] of [
    ["create", [":create"]], ["app=create", ["create"]], ["make=create", [":make=create"]],
    ["split=rows&p=create,:create", ["create", ":create"]], ["split=cols&p=:make=b,b", [":make=b", "b"]],
  ]) {
    const view = viewOf("#" + hash);
    assert.deepEqual(view.panes, panes, hash);
    assert.deepEqual(viewOf(hashOf(view)), view, hash);
  }
});

test("resized and bookmarked layouts cover the whole stage for one to four panes", () => {
  for (const layout of LAYOUTS) for (let n = 1; n <= 4; n++) {
    const panes = ["a", "b", "c", "d"].slice(0, n);
    const sizes = sizesFor(layout, n, []);
    const { lines } = arrange(layout, n, sizes);
    for (const moved of [sizes, ...lines.flatMap((l) => [-1, 35.36, 115].map(l.move))]) {
      const view = viewOf(hashOf({ kind: "panes", layout, panes, sizes: moved }));
      assert.deepEqual(view.panes, panes);
      const { rects } = arrange(view.layout, n, view.sizes);
      assert.ok(rects.every((r) => r.w >= 10 && r.h >= 10 && r.x + r.w <= 100.00001 && r.y + r.h <= 100.00001));
      assert.ok(Math.abs(rects.reduce((sum, r) => sum + r.w * r.h, 0) - 10000) < 1e-6, hashOf(view));
    }
  }
});

test("a peer message cannot answer a room request, and terminal events fire once", async () => {
  const { rooms, ws } = await connect();
  let messages = 0, closed = 0;
  rooms.on("message", () => messages++);
  rooms.on("closed", () => closed++);
  const pending = rooms.open();
  const inreplyto = ws.sent.id;
  ws.receive({ inreplyto, type: "webapps.room.message", data: "peer" });
  ws.receive({ inreplyto, type: "webapps.room.opened", source: "/apps/other/rooms", data: "other" });
  ws.receive({ inreplyto, type: "webapps.qrcode", source: "/apps/demo/rooms", data: "wrong type" });
  ws.receive({ inreplyto, type: "webapps.room.opened", source: "/apps/demo/rooms", data: "server" });
  assert.equal(await pending, "server");
  assert.equal(messages, 1);
  ws.receive({ type: "webapps.room.closed" });
  ws.onclose({ code: 4002 });
  assert.equal(closed, 1);
});

test("end cancels a queued room reconnect", async (t) => {
  const { rooms, ws } = await connect();
  const timeout = t.mock.method(globalThis, "setTimeout", () => 1);
  const clear = t.mock.method(globalThis, "clearTimeout", () => {});
  const previous = Socket.all.length;
  ws.onclose({ code: 1006 });
  rooms.end();
  assert.equal(clear.mock.callCount(), 1);
  timeout.mock.calls[0].arguments[0]();
  assert.equal(Socket.all.length, previous);
});

test("a queued reconnect cannot displace a manually reopened room socket", async (t) => {
  const { rooms, ws } = await connect();
  const timeout = t.mock.method(globalThis, "setTimeout", () => 1);
  ws.onclose({ code: 1006 });
  const restart = rooms.start();
  const current = Socket.all.at(-1);
  current.onopen();
  await restart;
  timeout.mock.calls[0].arguments[0]();
  await Promise.resolve();
  await Promise.resolve();
  rooms.send("new connection");
  assert.equal(current.sent.data, "new connection");
  rooms.end();
});

function conversation() {
  return Object.assign(Object.create(Conversation.prototype), {
    state: { running: { turn: "", runtime: "test" }, asks: [], sessions: {} },
    answering: new Set(), o: { isStopped: () => false },
    save() { return true; }, renderMessages() {}, add() {}, setBusy(on) { this.busy = on; },
    status() {}, updateComposer() {},
  });
}

const notes = { id: "notes", name: "Notes", build: "fresh" };
const savedNotes = { ok: true, savedApp: notes.id, savedBuild: notes.build };

test("only a confirmed Assistant save refreshes the home and names the saved app", async (t) => {
  const saved = t.mock.fn(async () => notes);
  for (const data of [
    { ok: true, text: "I saved Notes." },
    { ok: true, savedApp: "notes" },
    { ...savedNotes, ok: false },
    { ...savedNotes, cancelled: true },
    savedNotes,
  ]) {
    const chat = conversation();
    chat.add = t.mock.fn();
    chat.o.onAppSaved = saved;
    await chat.follow(async (hear) => hear({ event: "done", data }));
    const confirmed = data === savedNotes;
    assert.equal(chat.add.mock.callCount(), confirmed ? 2 : 1);
    if (confirmed) assert.deepEqual(chat.add.mock.calls[1].arguments, ["note", w("appSaved", "Notes")]);
  }
  assert.deepEqual(saved.mock.calls.map((c) => c.arguments), [["notes"]]);
});

test("a missing or replaced app and a failed refresh show no save note", async (t) => {
  for (const refresh of [
    async () => undefined,
    async () => ({ ...notes, build: "replaced" }),
    async () => { throw new Error("offline"); },
  ]) {
    const chat = conversation();
    chat.add = t.mock.fn();
    chat.o.onAppSaved = refresh;
    await chat.follow(async (hear) => hear({ event: "done", data: savedNotes }));
    assert.equal(chat.add.mock.callCount(), 1);
  }
});

test("a deferred save note cannot follow the next turn's failure", async (t) => {
  const chat = conversation();
  const refresh = Promise.withResolvers();
  chat.add = t.mock.fn();
  chat.o.onAppSaved = () => refresh.promise;
  await chat.follow(async (hear) => hear({ event: "done", data: savedNotes }));
  chat.state.running = { turn: "another", runtime: "test" };
  await chat.follow(async (hear) => hear({ event: "done", data: { ok: false, error: "Edit failed" } }));
  refresh.resolve(notes);
  await refresh.promise;
  await Promise.resolve();
  assert.deepEqual(chat.add.mock.calls.map((c) => c.arguments[0]), ["agent", "error"]);
});

test("show_apps can open an app saved earlier in the same turn", async (t) => {
  let apps = [];
  const loadApps = t.mock.fn(async () => { apps = [{ id: "notes", name: "Notes" }]; });
  const go = t.mock.fn();
  const show = assistantFunctions({ apps: () => apps, loadApps, go, current: () => viewOf("") }).find((fn) => fn.name === "show_apps");
  assert.equal(await show.run({ apps: ["notes"] }), "Showing Notes.");
  assert.deepEqual(go.mock.calls[0].arguments[0].panes, ["notes"]);
  await show.run({ apps: ["notes"] });
  assert.equal(loadApps.mock.callCount(), 1);
  await assert.rejects(show.run({ apps: ["unknown"] }), /No app has the id unknown/);
  assert.equal(go.mock.callCount(), 2);
});

test("a scoped follow-up carries only completed dialogue from this page and runtime", () => {
  const chat = conversation();
  chat.o.body = { app: "desk", folder: "work-chat" };
  chat.state.messages = [
    { role: "user", runtime: "test", text: "Pack an order" },
    { role: "note", runtime: "test", text: "Raw result" },
  ];
  chat.finish({ ok: true, text: "Order 146" });
  assert.deepEqual(JSON.parse(chat.appPrompt("test", "Which one?")), {
    previous: [{ runtime: "test", request: "Pack an order", reply: "Order 146" }], request: "Which one?",
  });
  assert.equal(chat.appPrompt("other", "Which one?"), "Which one?");
  assert.equal(conversation().appPrompt("test", "Which one?"), "Which one?");
  chat.state.running = { runtime: "test" };
  chat.finish({ ok: false, cancelled: true, text: "Aborted" });
  assert.equal(chat.state.recent.length, 1);
  chat.state.running = { runtime: "test" };
  chat.finish({ ok: true, text: "x".repeat(32769) });
  assert.equal(chat.appPrompt("test", "Next"), "Next");
});

test("the home opens the requested apps in a two-row split", async (t) => {
  const go = t.mock.fn();
  const tools = assistantFunctions({ apps: () => [notes, { id: "board", name: "Board" }], go, current: () => viewOf("") });
  const show = tools.find((fn) => fn.name === "show_apps");
  await show.run({ apps: ["board", "notes"], layout: "rows" });
  const view = go.mock.calls[0].arguments[0];
  assert.deepEqual(view.panes, ["board", "notes"]);
  assert.equal(view.layout, "rows");
});

test("show_apps refuses unsupported instructions without changing the window", async (t) => {
  const go = t.mock.fn();
  const tools = assistantFunctions({ go, current: () => viewOf("#chat"), apps: () => [notes, { id: "board" }] });
  const show = tools.find((fn) => fn.name === "show_apps");
  const apps = ["notes", "board"];
  for (const extra of [{ window: "new" }, { sizes: [72, 28] }]) {
    await assert.rejects(show.run({ apps, ...extra }), /only apps and layout/);
    await assert.rejects(tools.find(fn => fn.name === "save_together").run({ apps, name: "Desk", ...extra }), /only a name/);
    await assert.rejects(tools.find(fn => fn.name === "open_saved").run({ name: "Desk", ...extra }), /only a saved name/);
  }
  await assert.rejects(show.run({ apps, layout: "floating" }), /Choose a layout/);
  for (const ids of [["notes", "notes"], ["notes", null]]) {
    await assert.rejects(show.run({ apps: ids }), /distinct app ids/);
  }
  assert.equal(go.mock.callCount(), 0);
});

test("open_saved verifies every app after refresh and restores the saved divider", async (t) => {
  const go = t.mock.fn(), board = { id: "board", name: "Board" };
  const view = "split=cols&p=notes,board&s=72,28";
  let apps = [notes, board], installed = [notes];
  const tools = assistantFunctions({
    go, current: () => viewOf("#chat"), apps: () => apps, loadApps: async () => { apps = installed; },
    views: () => [{ name: "Studio", view }],
  });
  const open = tools.find((fn) => fn.name === "open_saved");
  await assert.rejects(open.run({ name: "Studio" }), /No app has the id board/);
  assert.equal(go.mock.callCount(), 0);
  installed = [notes, board];
  await open.run({ name: "studio" });
  assert.deepEqual(go.mock.calls[0].arguments[0], viewOf("#" + view));
});

test("a late Assistant action cannot enter or replace Creator", async (t) => {
  const go = t.mock.fn(), tour = t.mock.fn(), addDevice = t.mock.fn();
  let current = viewOf("#chat"), apps = [];
  const views = () => [{ name: "play", view: "app=notes" }, { name: "edit", view: "split=cols&p=notes,:make=notes" }];
  const tools = assistantFunctions({
    go, tour, addDevice, views, current: () => current, apps: () => apps,
    loadApps: async () => { apps = [{ id: "notes", name: "Notes" }]; },
  });
  const call = async (name, args) => tools.find((fn) => fn.name === name).run(args);
  await assert.rejects(call("open_saved", { name: "edit" }), /home screen/);
  const pending = call("show_apps", { apps: ["notes"] });
  current = viewOf("#split=cols&p=notes,:make=notes");
  await assert.rejects(pending, /Creator/);
  current = viewOf("#create");
  await assert.rejects(call("open_saved", { name: "play" }), /Creator/);
  await assert.rejects(call("show_tour"), /Creator/);
  await assert.rejects(call("add_device", { all: true }), /Creator/);
  for (const fn of [go, tour, addDevice]) assert.equal(fn.mock.callCount(), 0);
  current = viewOf("#chat");
  await call("open_saved", { name: "play" });
  assert.deepEqual(go.mock.calls[0].arguments[0], viewOf("#app=notes"));
});

test("Stop before the first event waits for the turn ID and cancellation", async (t) => {
  const chat = conversation();
  const fetch = t.mock.method(globalThis, "fetch", async () => new Response(null, { status: 204 }));
  await chat.follow(async (hear) => {
    await chat.stop();
    assert.equal(fetch.mock.callCount(), 0);
    hear({ event: "turn", data: { turn: "turn-1" } });
    assert.equal(fetch.mock.calls[0].arguments[0], "/shell/turns/stop");
    assert.equal(JSON.parse(fetch.mock.calls[0].arguments[1].body).turn, "turn-1");
    assert.equal(chat.busy, true);
    hear({ event: "done", data: { cancelled: true } });
  });
  assert.equal(chat.busy, false);
});

test("a failed permission answer stays visible, then retries by ID without echoing input", async (t) => {
  const chat = conversation();
  const ask = { id: "permission", tool: "mcp__name__tool", input: { query: "test" } };
  chat.state.asks.push(ask);
  const fetch = t.mock.method(globalThis, "fetch", async () => new Response(null, { status: 204 }));
  fetch.mock.mockImplementationOnce(async () => { throw new Error("interrupted"); });
  await chat.answerAsk(ask, true);
  assert.deepEqual(chat.state.asks, [ask]);
  await chat.answerAsk(ask, true);
  assert.deepEqual(chat.state.asks, []);
  assert.deepEqual(JSON.parse(fetch.mock.calls[1].arguments[1].body), { id: "permission", result: { behavior: "allow" } });
});

test("a late permission answer cannot update another turn or be sent twice", async (t) => {
  const chat = conversation();
  chat.add = t.mock.fn();
  const ask = { id: "asked", tool: "test" };
  chat.state.asks.push(ask);
  const response = Promise.withResolvers();
  const fetch = t.mock.method(globalThis, "fetch", () => response.promise);
  const sent = chat.answerAsk(ask, true);
  chat.state.running = { turn: "new" };
  chat.state.asks = [];
  response.resolve(new Response(null, { status: 204 }));
  await sent;
  await chat.answerAsk(ask, true);
  assert.equal(chat.add.mock.callCount(), 0);
  assert.equal(fetch.mock.callCount(), 1);
});

test("a synchronous page failure sends an answer and retries without repeating the handler", async (t) => {
  const chat = conversation();
  const run = t.mock.fn(() => { throw new Error("view deleted"); });
  chat.o.functions = [{ name: "open_saved", run }];
  const fetch = t.mock.method(globalThis, "fetch", async () => new Response(null, { status: 204 }));
  fetch.mock.mockImplementationOnce(async () => { throw new Error("interrupted"); });
  t.mock.method(globalThis, "setTimeout", (fn) => fn());
  await chat.answerPage(chat.state.running, "call", "open_saved", {});
  assert.equal(run.mock.callCount(), 1);
  assert.equal(fetch.mock.callCount(), 2);
  assert.deepEqual(JSON.parse(fetch.mock.calls[1].arguments[1].body), { id: "call", error: "view deleted" });
  assert.deepEqual(chat.state.running.replies, []);
});

test("a replayed event at the saved cursor cannot repeat a completed action", async (t) => {
  const chat = conversation();
  Object.assign(chat.state.running, { turn: "active", lastId: "3" });
  const run = t.mock.fn();
  chat.o.functions = [{ name: "remove_saved", run }];
  const fetch = t.mock.method(globalThis, "fetch", async () => new Response(null, { status: 204 }));
  await chat.follow(async (hear) => {
    hear({ id: "3", event: "call", data: { id: "done", name: "remove_saved" } });
    hear({ id: "4", event: "done", data: { ok: true } });
  });
  assert.equal(run.mock.callCount(), 0);
  assert.equal(fetch.mock.callCount(), 0);
});

test("a lost stream keeps Retry, Stop, the cursor and permission until a terminal event", async (t) => {
  const chat = conversation();
  let requests = 0;
  t.mock.method(globalThis, "setTimeout", (fn) => fn());
  const fetch = t.mock.method(globalThis, "fetch", async (path) => {
    assert.equal(path, "/shell/turns?turn=active&after=2");
    requests++;
    throw new TypeError("offline");
  });
  await chat.follow(async (hear) => {
    hear({ id: "1", event: "turn", data: { turn: "active" } });
    hear({ id: "2", event: "call", data: { id: "approval", name: "permission", arguments: { tool_name: "tool" } } });
    throw new TypeError("interrupted");
  });
  assert.equal(requests, 4);
  assert.ok(chat.busy && chat.disconnected);
  assert.equal(chat.state.running.turn, "active");
  assert.equal(chat.state.running.lastId, "2");
  assert.equal(chat.state.asks[0].id, "approval");
  fetch.mock.mockImplementationOnce(async (path, init) => {
    assert.equal(path, "/shell/turns/stop");
    assert.deepEqual(JSON.parse(init.body), { turn: "active" });
    return Response.json({ error: "offline" }, { status: 503 });
  });
  await chat.stop();
  assert.ok(!chat.state.running.stopping && chat.disconnected);
  fetch.mock.mockImplementationOnce(async (path) => {
    assert.equal(path, "/shell/turns?turn=active&after=2");
    return new Response('id: 3\nevent: done\ndata: {"ok":true}\n\n');
  });
  await chat.retry();
  assert.equal(chat.state.running, null);
  assert.equal(chat.busy, false);
  assert.deepEqual(chat.state.asks, []);
});

test("an authoritative missing turn ends a disconnected conversation", async (t) => {
  const chat = conversation();
  Object.assign(chat.state.running, { turn: "missing", lastId: "3" });
  chat.disconnected = true;
  t.mock.method(globalThis, "fetch", async () => Response.json({ error: "gone" }, { status: 404 }));
  await chat.retry();
  assert.equal(chat.state.running, null);
  assert.equal(chat.busy, false);
});

test("a malformed event is retried, and each new event resets the reconnect allowance", async (t) => {
  const chat = conversation();
  const after = [];
  t.mock.method(globalThis, "setTimeout", (fn) => fn());
  t.mock.method(globalThis, "fetch", async (path) => {
    const cursor = Number(new URL(path, location.origin).searchParams.get("after"));
    after.push(cursor);
    const event = cursor === 6 ? "done" : "activity";
    return new Response(`id: ${cursor + 1}\nevent: ${event}\ndata: {"ok":true}\n\n`);
  });
  await chat.follow(async (hear) => {
    hear({ id: "1", event: "turn", data: { turn: "active" } });
    hear({ id: "2", event: "done", data: "{broken" });
  });
  assert.deepEqual(after, [1, 2, 3, 4, 5, 6]);
  assert.equal(chat.state.running, null);
});

test("room events update the public roster first and leave clears it only after acknowledgement", async () => {
  const { rooms, ws } = await connect();
  const reply = (type, data) => ws.receive({ type: "webapps.room." + type, inreplyto: ws.sent.id, source: "/apps/demo/rooms", data });
  const join = rooms.join({ room: "r" });
  const member = { n: 1, connected: true, state: { x: 2 } };
  reply("welcome", { you: member, leader: 1, members: [member], room: "r", resume: "fixture" });
  await join;
  let seen;
  rooms.on("state", ({ data }) => {
    seen = data;
    assert.deepEqual(rooms.members[0].state, data);
    assert.deepEqual(rooms.you.state, data);
  });
  ws.receive({ type: "webapps.room.state", from: 1, data: { x: 3 } });
  assert.deepEqual(seen, { x: 3 });
  const refused = rooms.leave();
  reply("error", { message: "refused" });
  await assert.rejects(refused, /refused/);
  assert.equal(rooms.leading, true);
  assert.equal(rooms.room, "r");
  assert.deepEqual(rooms.members[0].state, seen);
  const leave = rooms.leave();
  reply("ok", {});
  await leave;
  assert.deepEqual([rooms.you, rooms.room, rooms.members, rooms.leader], [null, "", [], 0]);
  ws.receive({ type: "webapps.room.members", data: { members: [member], leader: 1 } });
  rooms.end();
  assert.deepEqual([rooms.members, rooms.leader], [[], 0]);
});

test("a registered page action takes only the displayed fields and never an owner operation", async () => {
  const { registry } = await import("../../internal/shell/page/js/actions.js");
  const calls = [];
  const op = { name: "add_note", fields: ["title"], description: "Save a note", run: async (args) => calls.push(args) };
  const local = registry([op]);
  assert.deepEqual(local.actions, [{ name: "add_note", fields: ["title"], description: "Save a note" }]);
  for (const name of ["permission", "deploy_app", "review_network", "list_apps", "add_connector", "ask_user", "constructor", "__proto__"]) {
    assert.throws(() => registry([{ ...op, name }]));
    await assert.rejects(local.invoke(name, { title: "New" }));
  }
  assert.throws(() => registry([op, op]));
  for (const args of [null, [], {}, { title: false }, { title: "a", other: "b" }, { title: "a".repeat(16385) }, Object.create({ title: "x" })]) {
    await assert.rejects(local.invoke("add_note", args));
  }
  await local.invoke("add_note", { title: "New" });
  assert.deepEqual(calls, [{ title: "New" }]);
});

test("an unfinished form belongs only to the requesting turn and call", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async () => new Response(null, { status: 204 }));
  for (const reason of ["expired", "stop", "done", "disconnect"]) {
    const chat = conversation();
    chat.o.body = { app: "desk", folder: "work-chat" };
    const calls = [];
    chat.o.functions = [{ name: "finish", run: (_, signal) => new Promise((resolve) => {
      calls.push(signal);
      signal.addEventListener("abort", () => resolve("closed"), { once: true });
    }) }];
    await chat.follow(async (hear) => {
      hear({ id: "1", event: "call", data: { id: "one", name: "finish" } });
      hear({ id: "2", event: "call_end", data: { id: "other", state: "expired" } });
      assert.equal(calls[0].aborted, false);
      if (reason === "expired") hear({ id: "3", event: "call_end", data: { id: "one", state: "expired" } });
      if (reason === "stop") await chat.stop();
      if (reason === "disconnect") return;
      if (reason !== "done") assert.equal(calls[0].aborted, true);
      hear({ id: "4", event: "done", data: { ok: false } });
    });
    assert.equal(calls[0].aborted, true);
    assert.equal(calls.length, 1);
  }
  assert.equal(fetch.mock.callCount(), 0);
});

test("page operations reject credential-shaped data on both sides of a review", async () => {
  const { definitions, reviewable } = await import("../../internal/shell/page/js/actions.js");
  for (const field of ["api_key", "client_secret", "password", "refresh_token"]) {
    assert.throws(() => definitions([{ name: "draft", description: "Draft", fields: [field] }]));
    assert.equal(reviewable({ rows: [{ [field]: "private" }] }), false);
  }
  assert.equal(reviewable({ title: "Authorization: Bearer hidden" }), false);
  assert.equal(reviewable({ rows: [{ status: "queued", title: "Order checked" }] }), true);
});

test("manual inputs and encoded page replies distinguish ordinary prose from credentials", async () => {
  const { reviewable } = await import("../../internal/shell/page/js/actions.js");
  for (const value of ["Make a basic timer.", "Basic meeting", "a basic Calculator", "https://example.invalid/notes"]) {
    assert.ok(reviewable({ text: value }));
    assert.ok(reviewable(JSON.stringify([{ value }])));
  }
  for (const value of [
    "Basic eDp5", "bAsIc dTphYg==", "basic yjpr", "Basic eDo=", "Authorization: Basic value", "Basic Basic eDp5",
    "Cookie: session=value", "set-cookie: x=y", "credential=value", "Bearer abc", "https://user:pass@example.invalid/",
    "//user@example.invalid/", '{"credential":"value"}', '{"crede\\u006etial":"value"}',
  ]) {
    assert.equal(reviewable({ text: value }), false);
    assert.equal(reviewable(JSON.stringify([{ value }])), false);
  }
});

test("WebView previews accept only plain documents and round-trip outside the app namespace", async (t) => {
  const preview = t.mock.fn(), show = showWebView(preview);
  const doc = { title: "Plan", items: [{ name: "Next", detail: "Review" }] };
  const id = "a".repeat(32);
  for (const input of [{ ...doc, id }, { ...doc, script: "x" }, { ...doc, title: "a".repeat(81) },
    { ...doc, items: [] }, { ...doc, items: Array(65).fill(doc.items[0]) },
    ...["", "a\u202eb", "line\nbreak", "token=test-value", "x".repeat(601)].map(detail =>
      ({ title: doc.title, items: [{ name: "Next", detail }] }))]) {
    await assert.rejects(show.run(input));
  }
  await show.run(doc);
  assert.equal(preview.mock.callCount(), 1);
  assert.deepEqual(preview.mock.calls[0].arguments[0], doc);
  assert.deepEqual(webView({ id, ...doc }), { id, ...doc });
  assert.throws(() => webView({ ...doc, id: "t" + id }));
  for (const key of [id, "t" + id]) {
    for (const hash of ["view=" + key, "split=rows&p=board,:view=" + key + "&s=60,40"]) {
      assert.equal(hashOf(viewOf("#" + hash)), hash);
    }
  }
  for (const hash of ["#view=board", "#app=:view=" + id, "#view=" + id + "&app=board"]) {
    assert.equal(viewOf(hash).kind, "home");
  }
});
