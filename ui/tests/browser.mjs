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
