import assert from "node:assert/strict";
import test from "node:test";
import { announcement, command, controls, invitation } from "../../internal/shell/page/js/steer.js";
import { Rooms } from "../../internal/shell/page/js/rooms.js";

const a = { id: "a", url: "https://a.example/apps/a/" };
const b = { id: "b", url: "https://b.example/apps/b/" };
const app = id => [a, b].find(item => item.id === id);
const url = a.url + "pad/#sealed";
const frame = { src: a.url, contentWindow: {} };
const event = { origin: "https://a.example", source: frame.contentWindow, data: { type: "webapps.controller", url } };
globalThis.location = new URL("https://home.example/?steer");
globalThis.history = { replaceState(_state, _title, path) { location.href = new URL(path, location).href; } };

test("a controller belongs to the current frame, its origin and its own public directory", () => {
  assert.equal(announcement(a, frame, event), url);
  assert.equal(announcement(a, frame, { ...event, data: { ...event.data, url: "" } }), "");
  for (const wrong of [{ origin: "null" }, { origin: "https://b.example" }, { source: {} }, { source: null },
      { data: { type: "open", url } }, { data: null }]) assert.equal(announcement(a, frame, { ...event, ...wrong }), undefined);
  assert.equal(announcement(a, { ...frame, src: b.url }, event), undefined);
  for (const bad of [null, {}, "javascript:void(0)", "//a.example/apps/a/#x", b.url + "pad/#x",
      "https://a.example/apps/b/#x", "https://a.example@evil.example/apps/a/#x", "http://a.example/apps/a/#x",
      a.url + "../../shell/settings#x", a.url + "%2e%2e/b/#x", a.url + "pad/?key=x#y", a.url + "pad/",
      a.url + "pad\\#x", a.url + "pad/#" + "x".repeat(1024)]) {
    assert.equal(announcement(a, frame, { ...event, data: { ...event.data, url: bad } }), undefined);
    assert.equal(controls({ id: "a", url: bad }, app), undefined);
  }
});

test("phones check the public listing again and keep split controllers separate", () => {
  const first = { id: "a", url }, second = { id: "b", url: b.url + "control.html#key" };
  assert.deepEqual(controls({ id: "", url: "" }, app), []);
  assert.deepEqual(controls(first, app), [first]);
  assert.deepEqual(controls({ pads: [first, second] }, app), [first, second]);
  for (const state of [null, {}, { ...first, id: "unknown" }, { pads: [first, first] },
      { pads: [first, { ...second, url }] }]) assert.equal(controls(state, app), undefined);
});

test("only connected observer commands can return home or open a listed app by ID", () => {
  const sender = { observer: true, connected: true };
  assert.equal(command({ id: "" }, sender, app), "");
  assert.equal(command({ id: "a" }, sender, app), "a");
  for (const id of ["settings", ":make=a", "__proto__", url, null, {}, 1]) assert.equal(command({ id }, sender, app), undefined);
  for (const from of [undefined, { role: "observer", connected: true }, { ...sender, connected: false }])
    assert.equal(command({ id: "b" }, from, app), undefined);
});

test("home rooms match only home replies and keep the QR key out of requests and history", async () => {
  const room = "a".repeat(12), ticket = "b".repeat(36), key = "C".repeat(43);
  const pair = "#webapps.room=" + room + "&webapps.ticket=" + ticket;
  for (const malformed of [pair, pair + "&webapps.key=bad", pair + "&webapps.key=" + key + "&app=a"]) {
    location.hash = malformed;
    assert.equal(invitation(), undefined);
    assert.equal(location.hash, "");
  }
  location.hash = pair + "&webapps.key=" + key;
  const join = invitation();
  assert.deepEqual(join, { room, ticket });
  assert.equal(location.hash, "");
  class Socket {
    readyState = WebSocket.OPEN;
    constructor() { queueMicrotask(() => this.onopen()); }
    send(data) {
      const request = JSON.parse(data);
      assert.deepEqual(request.data, { room, ticket, observer: true });
      queueMicrotask(() => {
        for (const source of ["/apps/a/rooms", "/apps/home:home.example/rooms"]) {
          this.onmessage({ data: JSON.stringify({ source, type: "webapps.room.welcome", inreplyto: request.id,
            data: { room, members: [], you: { n: 2, observer: true }, resume: "ok", leader: source.includes("home:") ? 1 : 99 } }) });
        }
      });
    }
    close() {}
  }
  const client = new Rooms("wss://home.example/shell/steer", Socket);
  await client.start();
  const welcome = await client.join({ ...join, observer: true });
  assert.equal(welcome.leader, 1);
  assert.equal(client.sealed, true);
  assert.equal(client.key, key);
  client.end();
});

test("every phone needs its own timely approval before state or commands cross the room", async t => {
  const { pairing } = await import("../../internal/shell/page/js/pair.js");
  t.mock.timers.enable({ apis: ["Date", "setTimeout"] });
  globalThis.window = globalThis;
  globalThis.document = { hidden: false };
  t.after(() => { delete globalThis.document; delete globalThis.window; });
  const clients = [], messages = [], admitted = [];
  let decide, image;
  t.mock.method(Rooms.prototype, "start", async function () { clients.push(this); });
  t.mock.method(Rooms.prototype, "open", async options => {
    assert.deepEqual(options, { sealed: true, participants: 1, observers: 1, grace: 20 });
    return { room: "r" + clients.length, owner: "owner" };
  });
  t.mock.method(Rooms.prototype, "join", async function (o) {
    this.room = o.room;
    this.leader = 1;
    this.you = { n: 1, connected: true };
    this.members = [this.you];
    Object.defineProperty(this, "sealed", { value: true });
  });
  t.mock.method(Rooms.prototype, "on", function (type, fn) { this[type + "Event"] = fn; });
  t.mock.method(Rooms.prototype, "close", async function () { this.closed = true; });
  t.mock.method(Rooms.prototype, "link", async function (options) {
    assert.deepEqual(options, { page: "/?steer", observer: true, ttl: 120 });
    return { url: this.room };
  });
  t.mock.method(Rooms.prototype, "state", function (data) { this.sent = data; });
  const sessions = pairing({
    picture(url) { image = url; },
    status(phones) { admitted.push(phones); },
    confirm(digits, choose) {
      assert.match(digits, /^\d{6}$/);
      decide = choose;
      return () => { decide = undefined; };
    },
    update: () => ({ id: "a", url }),
    receive: data => messages.push(data),
  });
  async function scan() {
    await new Promise(resolve => setImmediate(resolve));
    const r = clients.at(-1);
    assert.equal(image, r.room);
    assert.equal(r.sent, undefined);
    r.members.push({ n: 2, observer: true, connected: true });
    r.membersEvent();
    assert.equal(image, undefined);
    sessions.publish();
    assert.match(r.sent.compare, /^\d{6}$/);
    assert.deepEqual(Object.keys(r.sent), ["compare"]);
    r.messageEvent({ from: 2, data: "too early" });
    assert.deepEqual(messages, []);
    return r;
  }
  sessions.show(true);
  const refused = await scan();
  const stale = decide;
  decide(false);
  const expired = await scan();
  stale(true);
  t.mock.timers.tick(60_000);
  assert.ok(refused.closed && expired.closed);
  const abandoned = await scan();
  sessions.show(false);
  assert.ok(abandoned.closed);
  sessions.show(true);
  for (let i = 1; i <= 8; i++) {
    const r = await scan();
    decide(true);
    assert.deepEqual(r.sent, { id: "a", url });
    assert.equal(admitted.at(-1), i);
  }
  assert.equal(image, undefined);
  assert.equal(clients.length, 11);
  const last = clients.at(-1);
  last.messageEvent({ from: 3, data: "wrong observer" });
  last.messageEvent({ from: 2, data: "approved" });
  sessions.stop();
  last.messageEvent({ from: 2, data: "stopped" });
  assert.deepEqual(messages, ["approved"]);
  assert.equal(admitted.at(-1), 0);
  assert.ok(clients.every(r => r.closed));
});
