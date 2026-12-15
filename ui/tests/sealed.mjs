// Sealed rooms, in the committed client: off unless asked for, so an app that makes its own links (from a room and an
// invite) keeps working as it did; asked for, the opener gets the key for its links' fragments, a member joins with
// it, and the key never goes to the server.
import test from "node:test";
import assert from "node:assert/strict";

globalThis.location = {
  pathname: "/apps/demo/", hash: "", search: "", protocol: "https:", host: "demo.example",
  origin: "https://demo.example", href: "https://demo.example/apps/demo/",
};
globalThis.history = { state: null, replaceState() {} };
const modern = await import("../../internal/shell/page/js/rooms.js");
globalThis.window = globalThis;
await import("../../internal/shell/page/js/rooms.legacy.js");
const { Rooms, canSeal } = modern;

class Socket {
  static all = [];
  bufferedAmount = 0;
  constructor(url) {
    Socket.all.push(this);
    this.url = url;
    this.readyState = WebSocket.OPEN;
    this.wire = [];
  }
  close() {}
  #read = 0;
  #ready;
  send(data) {
    this.wire.push(typeof data === "string" ? JSON.parse(data) : data);
    this.#ready?.();
  }
  async next() {
    if (this.#read === this.wire.length) await new Promise(resolve => { this.#ready = resolve; });
    return this.wire[this.#read++];
  }
  receive(data) { this.onmessage({ data: JSON.stringify(data) }); }
}

async function member(Client = Rooms) {
  const rooms = new Client("wss://demo.example/.webapps/rooms", Socket);
  const start = rooms.start();
  const ws = Socket.all.at(-1);
  ws.onopen();
  await start;
  return { rooms, ws };
}
const opened = { room: "r1", owner: "o1", invite: "i1", code: "" };
const welcome = (n) => ({ room: "r1", code: "", meta: null, leader: 1, resume: "x", you: { n, name: "P", connected: true },
  members: [] });
async function answer(ws, type, data) {
  ws.receive({ inreplyto: (await ws.next()).id, type, source: "/apps/demo/rooms", data });
}

test("a room is not sealed unless asked: its data goes as it is, and Opened has no key", async () => {
  const { rooms, ws } = await member();
  const pending = rooms.open({ participants: 4 });
  await answer(ws, "webapps.room.opened", opened);
  const o = await pending;
  assert.equal(o.key, undefined);
  assert.equal(rooms.key, "");
  assert.equal(rooms.sealed, false);
  assert.equal("sealed" in ws.wire[0].data, false, "sealed is the client's, not the server's");
  rooms.send({ move: 1 });
  assert.deepEqual((await ws.next()).data, { move: 1 });
});

test("asked to seal: the opener gets the key, members join with it, and the server sees neither key nor content", async () => {
  assert.equal(canSeal(), true);
  const a = await member();
  const pending = a.rooms.open({ sealed: true });
  await answer(a.ws, "webapps.room.opened", opened);
  const o = await pending;
  assert.match(o.key, /^[A-Za-z0-9_-]{43}$/);
  assert.equal(a.rooms.key, o.key);
  assert.equal("sealed" in a.ws.wire[0].data, false);
  const owning = a.rooms.join({ room: o.room, owner: o.owner }); // the opener joins its room, as it does
  await answer(a.ws, "webapps.room.welcome", welcome(1));
  await owning;

  // A member joins by the app's own link: the room, the invite and the key from its fragment.
  const b = await member();
  const joining = b.rooms.join({ room: o.room, invite: o.invite, key: o.key });
  await answer(b.ws, "webapps.room.welcome", welcome(2));
  await joining;
  const ask = b.ws.wire.find((e) => e.type === "webapps.room.join");
  assert.deepEqual(ask.data, { room: "r1", invite: "i1" }, "the key stays on the page");
  assert.ok(!JSON.stringify(b.ws.wire).includes(o.key));
  assert.ok(!JSON.stringify(a.ws.wire).includes(o.key));

  // The opener sends: the wire has only {sealed}; the member reads the move.
  a.rooms.send({ move: 7 });
  const wire = await a.ws.next();
  assert.deepEqual(Object.keys(wire.data), ["sealed"]);
  assert.ok(!JSON.stringify(wire).includes("move"));
  const heard = new Promise((resolve) => b.rooms.on("message", resolve));
  b.ws.receive({ type: "webapps.room.message", source: "/apps/demo/rooms", id: "m1", from: 1, channel: 0, data: wire.data });
  assert.deepEqual((await heard).data, { move: 7 });

  // One that joins without the key reads nothing of it.
  const c = await member();
  const blind = c.rooms.join({ room: o.room, invite: o.invite });
  await answer(c.ws, "webapps.room.welcome", welcome(3));
  await blind;
  const seen = new Promise((resolve) => c.rooms.on("message", resolve));
  c.ws.receive({ type: "webapps.room.message", source: "/apps/demo/rooms", id: "m2", from: 1, channel: 0, data: wire.data });
  assert.ok(!JSON.stringify((await seen).data).includes("move"));
});

test("a room with a typed code, or on a page that can't seal, is refused sealing rather than opened open", async () => {
  const { rooms, ws } = await member();
  await assert.rejects(rooms.open({ sealed: true, code: true }), /typed code/);
  assert.equal(ws.wire.length, 0, "nothing was opened");
  location.protocol = "http:";
  try {
    assert.equal(canSeal(), false);
    await assert.rejects(rooms.open({ sealed: true }), /can't seal/);
  } finally {
    location.protocol = "https:";
  }
});

async function join({ rooms, ws }, options, extra = {}) {
  const joined = rooms.join(options);
  await answer(ws, "webapps.room.welcome", { ...welcome(1), room: options.room, ...extra });
  return joined;
}

for (const client of [modern, window.webappsRooms]) {
  const build = client === modern ? "module" : "classic";
  test(build + ": room sockets follow the page's HTTP or HTTPS origin only", async t => {
    const before = location;
    t.after(() => { globalThis.location = before; });
    for (const [page, protocol] of [["https://pad.example", "wss:"], ["http://127.0.0.1:4711", "ws:"]]) {
      globalThis.location = new URL(page + "/apps/demo/?example=1#ticket=test");
      const ready = client.connect({ WebSocket: Socket });
      const ws = Socket.all.at(-1);
      const url = new URL(ws.url);
      assert.equal(url.protocol, protocol);
      assert.equal(url.host, location.host);
      assert.equal(url.pathname, "/.webapps/rooms");
      assert.equal(url.search + url.hash, "");
      ws.onopen();
      (await ready).end();
    }
    const count = Socket.all.length;
    globalThis.location = new URL("file:///apps/demo/");
    const unsupported = client.connect({ WebSocket: Socket });
    assert.equal(Socket.all.length, count);
    await assert.rejects(unsupported, { code: "unsupported" });
  });

  test(build + ": droppable frames count pending encryption and the socket's buffer", async () => {
    const a = await member(client.Rooms);
    await join(a, { room: "one", invite: "i", key: "A".repeat(43) });
    const bytes = new Uint8Array(32 << 10);
    const burst = Array.from({ length: 64 }, () => a.rooms.sendBytes(bytes, { droppable: true }));
    assert.equal(burst.filter(Boolean).length, 1);
    assert.equal(a.rooms.buffered, bytes.length + 31);
    a.ws.bufferedAmount = (await a.ws.next()).length;
    assert.equal(a.rooms.buffered, a.ws.bufferedAmount);
    assert.equal(a.rooms.sendBytes(bytes, { droppable: true }), false);
    a.ws.bufferedAmount = 0;
    assert.equal(a.rooms.sendBytes(bytes, { droppable: true }), true);
    a.rooms.end();
    assert.equal(a.rooms.buffered, 0);
  });

  test(build + ": failed and canceled encryptions release their place without crossing rooms", async t => {
    const a = await member(client.Rooms);
    const enter = room => join(a, { room, invite: "i", key: "A".repeat(43) });
    await enter("one");
    const held = Promise.withResolvers();
    const encrypt = t.mock.method(crypto.subtle, "encrypt");
    encrypt.mock.mockImplementationOnce(() => Promise.reject(new Error("failed")));
    a.rooms.state({ old: true });
    a.rooms.sendBytes(Uint8Array.of(1), { channel: 1 });
    assert.equal((await a.ws.next())[0], 1);
    assert.equal(a.rooms.buffered, 0);
    encrypt.mock.mockImplementationOnce(() => held.promise);
    const big = new Uint8Array(4 << 20);
    for (let i = 0; i < 3; i++) assert.equal(a.rooms.sendBytes(big), true);
    assert.equal(a.rooms.sendBytes(big), false);
    const leaving = a.rooms.leave();
    await answer(a.ws, "webapps.room.ok", {});
    await leaving;
    assert.equal(a.rooms.buffered, 0);
    await enter("two");
    a.rooms.sendBytes(Uint8Array.of(2), { channel: 2 });
    held.resolve(new ArrayBuffer(16));
    assert.equal((await a.ws.next())[0], 2);
    assert.equal(a.rooms.buffered, 0);
    const stall = Promise.withResolvers();
    encrypt.mock.mockImplementationOnce(() => stall.promise);
    for (let i = 0; i < 2048; i++) assert.equal(a.rooms.sendBytes(new Uint8Array()), true);
    assert.equal(a.rooms.sendBytes(new Uint8Array()), false);
    assert.throws(() => a.rooms.send({ full: true }), { code: "unavailable" });
    a.ws.onclose({ code: 4001, reason: "replaced" });
    assert.equal(a.rooms.buffered, 0);
    const opening = a.rooms.start();
    a.ws = Socket.all.at(-1);
    a.ws.onopen();
    await opening;
    await enter("three");
    a.rooms.sendBytes(Uint8Array.of(3), { channel: 3 });
    stall.resolve(new ArrayBuffer(16));
    assert.equal((await a.ws.next())[0], 3);
    a.rooms.end();
  });

  test(build + ": a resumed controller ignores data still decrypting on the old socket", async t => {
    const { rooms, ws } = await member(client.Rooms);
    const key = "A".repeat(43);
    await join({ rooms, ws }, { room: "r1", invite: "i", key });
    const held = Promise.withResolvers();
    const started = Promise.withResolvers();
    t.mock.method(crypto.subtle, "decrypt", () => {
      started.resolve();
      return held.promise;
    });
    const seen = [];
    rooms.on("bytes", ({ bytes }) => seen.push(...bytes));
    ws.onmessage({ data: new Uint8Array(32).buffer });
    await started.promise;
    t.mock.timers.enable({ apis: ["setTimeout"] });
    ws.onclose({ code: 1006 });
    t.mock.timers.runAll();
    const next = Socket.all.at(-1);
    next.onopen();
    await answer(next, "webapps.room.welcome", welcome(1));
    assert.deepEqual(next.wire[0].data, { room: "r1", resume: "x" });
    held.resolve(Uint8Array.of(7).buffer);
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(rooms.key, key);
    assert.deepEqual(seen, []);
    next.onmessage({ data: new Uint8Array(32).buffer });
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(seen, [7]);
    rooms.end();
  });

  test(build + ": sealed frames validate targets before encryption and preserve routing bytes", async () => {
    const a = await member(client.Rooms);
    await join(a, { room: "one", invite: "i", key: "A".repeat(43) });
    assert.throws(() => a.rooms.send({ private: true }, { to: 256 }), /member/);
    assert.throws(() => a.rooms.sendBytes(Uint8Array.of(7), { to: 256 }), /member/);
    assert.throws(() => a.rooms.sendBytes(Uint8Array.of(7), { channel: 256 }), /channel/);
    a.rooms.sendBytes(Uint8Array.of(7), { channel: 255, to: "leader", droppable: true });
    const frame = await a.ws.next();
    assert.deepEqual(Array.from(frame.slice(0, 3)), [255, 255, 1]);
    assert.ok(frame.length > 4);
  });

  test(build + ": two links carry keys only to their own room and ticket, on different sockets", async () => {
    const read = (room, ticket, key) => {
      location.hash = "#webapps.room=" + room + "&webapps.ticket=" + ticket + "&webapps.key=" + key;
      return client.joinFromLocation();
    };
    const a = read("one", "a", "A".repeat(43));
    const b = read("two", "b", "B".repeat(43));
    const unrelated = await member(client.Rooms);
    await join(unrelated, { room: a.room, ticket: b.ticket });
    assert.equal(unrelated.rooms.sealed, false);
    const x = await member(client.Rooms);
    const y = await member(client.Rooms);
    await Promise.all([join(x, a), join(y, b)]);
    assert.equal(x.rooms.key, "A".repeat(43));
    assert.equal(y.rooms.key, "B".repeat(43));
    assert.ok(!JSON.stringify([x.ws.wire, y.ws.wire]).includes("key"));
    const leaving = x.rooms.leave();
    await answer(x.ws, "webapps.room.ok", {});
    await leaving;
    assert.equal(x.rooms.key, "");
    await join(x, { room: "plain", invite: "i" });
    assert.equal(x.rooms.sealed, false);
    y.rooms.end();
    assert.equal(y.rooms.key, "");
  });

  test(build + ": an encrypted room never sends a key for a QR or attaches it to another room", async () => {
    const { rooms, ws } = await member(client.Rooms);
    const opening = rooms.open({ sealed: true });
    await answer(ws, "webapps.room.opened", opened);
    const own = await opening;
    const link = rooms.link({ room: own.room, owner: own.owner });
    await answer(ws, "webapps.room.linked", { room: own.room, ticket: "ticket" });
    const { url } = await link;
    assert.ok(new URL(url).hash.includes(own.key));
    for (const name of ["webapps.key", "webapps%2ekey", "join.key", "custom"]) {
      const text = url.replace("webapps.key", name);
      const result = rooms.qr(text);
      assert.ok(!ws.wire.some(e => e.type === "webapps.qr"));
      await assert.rejects(result, { code: "unsupported" });
    }
    await assert.rejects(rooms.link({ room: own.room, owner: own.owner, page: "https://other.test/" }));
    const other = rooms.link({ room: "other", owner: "theirOwner" });
    await answer(ws, "webapps.room.linked", { room: "other", ticket: "t2" });
    assert.ok(!(await other).url.includes(own.key));
    const fresh = rooms.open();
    await answer(ws, "webapps.room.opened", { ...opened, room: "other" });
    await fresh;
    assert.equal(rooms.sealed, false);
    const normal = rooms.qr("https://demo.example/apps/demo/#webapps.room=other");
    await answer(ws, "webapps.qrcode", { qr: "png" });
    assert.equal(await normal, "png");
  });

  test(build + ": only authenticated messages and state reach events and snapshots", async () => {
    const sender = await member(client.Rooms);
    const key = "A".repeat(43);
    const options = { room: "r1", invite: "i", key };
    await join(sender, options);
    sender.rooms.state({ x: 5 });
    const wire = (await sender.ws.next()).data;
    const altered = { sealed: (wire.sealed[0] === "A" ? "B" : "A") + wire.sealed.slice(1) };
    const members = [{ n: 1, state: wire }, { n: 2, state: altered }, { n: 3, state: { x: 9 } }];
    const receiver = await member(client.Rooms);
    const w = await join(receiver, options, { members });
    const states = list => list.map(m => m.state);
    assert.deepEqual(states(w.members), [{ x: 5 }, undefined, undefined]);
    const { rooms, ws } = receiver;
    const seen = [];
    for (const event of ["message", "state"]) {
      rooms.on(event, e => seen.push(e.data));
      for (const data of [{ x: 4 }, altered, wire]) ws.receive({ type: "webapps.room." + event, from: 1, data });
    }
    const bytes = [];
    rooms.on("bytes", e => bytes.push([...e.bytes]));
    sender.rooms.sendBytes(Uint8Array.of(7, 8));
    const encrypted = await sender.ws.next();
    const forged = encrypted.slice();
    forged[forged.length - 1] ^= 1;
    for (const frame of [Uint8Array.of(1, 2, 0, 4), forged, encrypted]) ws.onmessage({ data: frame.buffer });
    const listed = new Promise(resolve => rooms.on("members", resolve));
    ws.receive({ type: "webapps.room.members", data: { members } });
    assert.deepEqual(states((await listed).members), [{ x: 5 }, undefined, undefined]);
    assert.deepEqual(seen, [{ x: 5 }, { x: 5 }]);
    assert.deepEqual(bytes, [[7, 8]]);
  });
}
