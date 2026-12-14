// Exercise the committed modules without a browser, network or agent.
import test from "node:test";
import assert from "node:assert/strict";
import { Rooms } from "../../internal/shell/page/js/rooms.js";
import { takeToken } from "../../internal/shell/page/js/api.js";
import { Conversation } from "../../internal/shell/page/js/chat.js";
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

class Socket {
  static all = [];
  constructor() {
    Socket.all.push(this);
    this.readyState = WebSocket.OPEN;
  }
  close() {}
  send(data) { this.sent = JSON.parse(data); }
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

function conversation() {
  return Object.assign(Object.create(Conversation.prototype), {
    state: { running: { turn: "", runtime: "test" }, asks: [], sessions: {} },
    answering: new Set(), o: { isStopped: () => false },
    save() {}, renderMessages() {}, add() {}, setBusy(on) { this.busy = on; },
    status() {}, updateComposer() {},
  });
}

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
