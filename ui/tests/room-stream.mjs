import assert from "node:assert/strict";
import test from "node:test";

const page = new URL("https://a" + "b".repeat(26) + ".example/apps/demo/");
globalThis.location = page;
const controller = { scriptURL: page.origin + "/sw-" + "a".repeat(43) + ".js" };
Object.defineProperty(navigator, "serviceWorker", { value: { controller } });
const { connect, pageLink } = await import("../../internal/shell/page/js/rooms.js");
const key = Uint8Array.from({ length: 16 }, (_, i) => i);
const frame = (kind, data) => {
  const b = new Uint8Array(5 + data.length);
  b[0] = kind;
  new DataView(b.buffer).setUint32(1, data.length);
  b.set(data, 5);
  return b;
};
const response = body => new Response(body, { headers: { "Content-Type": "application/octet-stream" } });
const noSocket = { WebSocket: class { constructor() { assert.fail("channel bypassed"); } } };

test("a wrapped room handles arbitrary chunk boundaries and sends ordered, bounded batches", async t => {
  const posts = [];
  let stream;
  const body = new ReadableStream({ start(c) { stream = c; } });
  const next = Promise.withResolvers();
  const fetch = t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(url, "/.webapps/rooms");
    assert.equal(init.credentials, "omit");
    assert.equal(init.mode, "same-origin");
    assert.equal(init.redirect, "error");
    if (!init.method) return response(body);
    assert.equal(init.method, "POST");
    const batch = init.body;
    assert.deepEqual(batch.slice(0, 16), key);
    assert.equal(new DataView(batch.buffer).getUint32(16), posts.length);
    posts.push(batch.subarray(20));
    if (posts.length === 2) next.resolve();
    return new Response(null, { status: 204 });
  });
  const start = connect(noSocket);
  for (const byte of frame(0, key)) stream.enqueue(Uint8Array.of(byte));
  const room = await start;
  t.after(() => room.end());
  const received = new Promise(resolve => room.on("bytes", resolve));
  const incoming = frame(2, [3, 5, 1, 4, 7]);
  stream.enqueue(incoming.slice(0, 7));
  stream.enqueue(incoming.slice(7));
  assert.deepEqual(await received, { from: 5, channel: 3, droppable: true, bytes: Uint8Array.of(4, 7) });

  for (let i = 0; i < 129; i++) room.sendBytes(Uint8Array.of(i));
  await next.promise;
  assert.equal(posts[0].length, 128 * 9);
  assert.deepEqual(posts[1], frame(2, [0, 0, 0, 128]));
  const closed = new Promise(resolve => room.on("connection", resolve));
  stream.enqueue(frame(3, [0x0f, 0xa1, 65]));
  assert.deepEqual(await closed, { connected: false, code: 4001, reason: "A" });
  assert.equal(fetch.mock.callCount(), 3);
  assert.equal(room.buffered, 0);
});

test("a lost worker cannot send a batch outside the encrypted channel", async t => {
  let stream;
  const body = new ReadableStream({ start(c) { stream = c; } });
  const fetch = t.mock.method(globalThis, "fetch", async () => response(body));
  const start = connect(noSocket);
  stream.enqueue(frame(0, key));
  const room = await start;
  t.after(() => { navigator.serviceWorker.controller = controller; room.end(); });
  const closed = new Promise(resolve => room.on("connection", resolve));
  navigator.serviceWorker.controller = null;
  room.send("only inside the channel");
  assert.equal((await closed).code, 1006);
  room.end();
  await assert.rejects(connect(noSocket), { code: "unreachable" });
  assert.equal(fetch.mock.callCount(), 1);
});

test("empty, truncated or oversized stream openings fail closed", async t => {
  const fetch = t.mock.method(globalThis, "fetch");
  for (const bad of [new Uint8Array(), frame(0, key).slice(0, -1), frame(2, key), Uint8Array.of(0, 255, 255, 255, 255)]) {
    fetch.mock.mockImplementationOnce(async () => response(bad));
    await assert.rejects(connect(noSocket), { code: "unreachable" });
  }
});

test("an app invitation starts at Home with its whole private destination in the fragment", async t => {
  const { roomPage } = await import("../../internal/shell/page/js/layout.js");
  const home = "https://h" + "a".repeat(26) + ".example";
  const fetch = t.mock.method(globalThis, "fetch", async path => {
    assert.equal(path, "/.webapps/home");
    return new Response(home);
  });
  const href = page.href + "pad/?game=private#room=one&invite=secret%2Bkey";
  const link = new URL(await pageLink(href));
  assert.equal(link.origin, home);
  assert.equal(link.pathname, "/");
  assert.equal(link.search, "");
  const got = roomPage(link.hash);
  assert.equal(got.app, "demo");
  assert.equal(got.page.href, href);
  for (const bad of [page.origin + "/apps/other/#room=a", "https://other.test/apps/demo/#room=b",
    page.href + "#token=private", page.href + "#launch=private", page.href]) await assert.rejects(pageLink(bad));
  assert.equal(fetch.mock.callCount(), 1);
});

test("a local app ID that resembles a wrapped name keeps its room links", async t => {
  const local = new URL("http://a" + "b".repeat(26) + "." + "f".repeat(32) + ".localhost:4721/apps/demo/");
  const previous = navigator.serviceWorker.controller;
  t.after(() => {
    globalThis.location = page;
    navigator.serviceWorker.controller = previous;
  });
  navigator.serviceWorker.controller = null;
  globalThis.location = local;
  const localRooms = await import("../../internal/shell/page/js/rooms.js?local");
  const link = local.href + "#room=one";
  assert.equal(await localRooms.pageLink(link), link);
  globalThis.location = page;
  const offline = await import("../../internal/shell/page/js/rooms.js?offline");
  await assert.rejects(offline.pageLink(page.href + "#room=one"), { code: "invalid" });
});
