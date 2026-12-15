import test from "node:test";
import assert from "node:assert/strict";
import { resources } from "../../internal/shell/page/js/resources.js";

function page(t) {
  globalThis.location = new URL("http://notes.123.localhost:4711/apps/other/?app=other");
  t.after(() => { delete globalThis.location; });
  const calls = [];
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(new URL(url).origin, location.origin);
    assert.equal(init.headers.Authorization, "Bearer test-token");
    assert.equal(init.credentials, "omit");
    assert.equal(init.redirect, "error");
    assert.equal(init.mode, "same-origin");
    assert.ok(!url.includes("test-token"));
    calls.push({ path: url.slice(location.origin.length), ...init });
    return new Response(null, { status: init.method === "PUT" ? 412 : 200, headers: { ETag: '"r1"' } });
  });
  return calls;
}

test("document uses the current app origin and preserves ETag conflicts", async t => {
  const calls = page(t);
  const table = resources("test-token", { save: { kind: "document", app: "other", url: "//other" } });
  await assert.rejects(table.open("constructor"), /unknown mount/);
  const doc = await table.open("save");
  const read = await doc.read();
  assert.throws(() => doc.write({}), /ETag/);
  const write = await doc.write({ saved: true }, read.headers.get("ETag"));
  assert.equal(write.status, 412);
  assert.deepEqual(calls.map(c => [c.method, c.path]), [
    ["GET", "/shell/apps/notes/state"], ["PUT", "/shell/apps/notes/state"],
  ]);
  assert.equal(calls[1].headers["If-Match"], '"r1"');
  assert.equal(calls[1].body, '{"saved":true}');
  globalThis.location = new URL("http://other.localhost:4711/");
  assert.throws(() => doc.read(), /origin/);
  for (const origin of ["http://localhost", "http://127.0.0.1", "http://notes.localhost.example", "https://public.example"]) {
    globalThis.location = new URL(origin);
    assert.throws(() => resources("test-token", {}), /local app/);
  }
  table.close();
  assert.ok(calls[0].signal.aborted);
});

test("folder names and paths cannot select a different operation or app", async t => {
  const calls = page(t);
  const files = folder => resources("test-token", { archive: { kind: "folder", folder } }).open("archive");
  for (const name of [".", "..", "/other", "a/b", "a\\b"]) await assert.rejects(files(name), /folder/);
  const dir = await files("saved #1");
  for (const path of ["../other", "/abs", "a/../b", "a\\b"]) assert.throws(() => dir.read(path), /path/);
  await dir.list();
  await dir.mkdir("dir");
  await dir.write("dir/a&op=list", "text");
  await dir.read("dir/a&op=list");
  await dir.remove();
  const root = "/shell/folders/notes/saved%20%231";
  assert.deepEqual(calls.map(c => [c.method, c.path.slice(root.length)]), [
    ["GET", "?op=list&path="], ["POST", "?op=mkdir&path=dir"], ["POST", "?op=write&path=dir%2Fa%26op%3Dlist"],
    ["GET", "?op=read&path=dir%2Fa%26op%3Dlist"], ["DELETE", ""],
  ]);
  assert.ok(calls.every(c => c.path.startsWith(root)));
  assert.equal(calls[2].body, "text");
});

test("service and graph mounts expose only turns, never direct tool calls", async t => {
  const calls = page(t);
  assert.throws(() => resources("test-token", { bad: { kind: "call", url: "/mcp" } }), /unknown/);
  for (const kind of ["service", "graph"]) {
    const mount = { kind, tool: "forecast", app: "other", mode: "on", method: "DELETE", url: "/mcp" };
    const table = resources("test-token", { weather: mount });
    mount.tool = "changed";
    const target = await table.open("weather");
    assert.deepEqual(Object.keys(target), ["turn"]);
    assert.throws(() => target.turn({ tool: "forecast", arguments: {} }), /runtime/);
    assert.equal(calls.length, 0);
    await target.turn("codex", "Get the forecast");
    const call = calls.shift();
    assert.equal(call.path, "/shell/turns");
    assert.equal(call.method, "POST");
    assert.equal(call.headers.Accept, "text/event-stream");
    assert.deepEqual(JSON.parse(call.body), {
      app: "notes", runtime: "codex", prompt: "Get the forecast", tools: [{ name: "forecast", mode: "ask" }],
    });
  }
});

test("a named connector stays in its instance and never falls back to the default", async t => {
  const calls = page(t);
  const mount = { kind: "service", tool: "forecast", instance: "allocated" };
  const table = resources("test-token", { weather: mount });
  mount.instance = "";
  const target = await table.open("weather");
  await target.turn("codex", "Get the forecast");
  assert.deepEqual(JSON.parse(calls[0].body).tools, [{ name: "forecast", instance: "allocated", mode: "ask" }]);
  await assert.rejects(resources("test-token", { weather: mount }).open("weather"), /instance/);
  assert.equal(calls.length, 1);
});

function sockets(t) {
  page(t);
  const original = WebSocket, all = [];
  globalThis.WebSocket = class {
    static OPEN = 1;
    readyState = 1;
    sent = [];
    constructor(url, protocol) { this.url = url; this.protocol = protocol; all.push(this); }
    send(msg) { this.sent.push(msg); }
    close() { this.readyState = 3; }
    bind() { this.onopen(); this.onmessage({ data: "ok" }); }
  };
  t.after(() => { globalThis.WebSocket = original; });
  return all;
}

test("names share a bound socket, imported and wildcard subjects can only read", async t => {
  const all = sockets(t);
  const table = resources("test-token", {
    game: { kind: "room" },
    events: { kind: "subject", name: "game.*" },
    score: { kind: "subject", name: "game.score", export: true },
    other: { kind: "subject", name: "theirs", from: "other", resource: "score", approved: true },
  });
  const pending = Promise.all(["game", "events", "score", "other"].map(n => table.open(n)));
  assert.equal(all.length, 2);
  const [room, wire] = all;
  const url = new URL(room.url);
  assert.equal(url.protocol, "ws:");
  assert.equal(url.host, location.host);
  assert.equal(url.pathname, "/.webapps/rooms");
  room.onopen();
  wire.bind();
  const [game, events, score, other] = await pending;
  assert.equal(await table.open("game"), game);
  assert.deepEqual(room.sent, []);
  assert.deepEqual(JSON.parse(wire.sent.shift()), { token: "test-token", bindings: [
    { name: "game.*" }, { name: "game.score", export: true }, { name: "theirs", from: "other", resource: "score" },
  ] });
  for (const target of [events, other]) assert.throws(() => target.send(Uint8Array.of(7)), /read-only/);
  score.send(Uint8Array.of(42));
  await Promise.resolve();
  assert.deepEqual(wire.sent, [Uint8Array.of(2, 0, 1, 42)]);
  wire.onmessage({ data: Uint8Array.of(3, 0, 1, 7).buffer });
  assert.deepEqual((await other.read()).bytes, Uint8Array.of(7));
  table.close();
  assert.ok(all.every(s => s.readyState === 3));
  await assert.rejects(table.open("score"), { name: "AbortError" });
});

test("failed opens may retry and closing also releases a late connection", async t => {
  const all = sockets(t);
  const table = resources("test-token", { events: { kind: "subject", name: "events" } });
  const first = table.open("events");
  all[0].onerror();
  await assert.rejects(first, /binding failed/);
  const retry = table.open("events");
  table.close();
  all[1].bind();
  await assert.rejects(retry, { name: "AbortError" });
  assert.ok(all.every(s => s.readyState === 3));
});
