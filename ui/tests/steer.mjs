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
