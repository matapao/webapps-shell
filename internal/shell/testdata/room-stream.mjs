// Exercise one local socket and one approved browser stream on loopback.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { Rooms } from "../page/js/rooms.js";

const [base, origin] = readFileSync(0, "utf8").split("\n");
globalThis.location = new URL(origin + "/apps/demo/");
const screen = new Rooms(base.replace("http:", "ws:") + "/.webapps/rooms");
await screen.start();

Object.defineProperty(navigator, "serviceWorker", { value: { controller: { scriptURL: origin + "/sw-" + "a".repeat(43) + ".js" } } });
const request = fetch;
globalThis.fetch = (path, init) => {
  assert.equal(path, "/.webapps/rooms");
  assert.equal(init.credentials, "omit");
  assert.equal(init.redirect, "error");
  return request(base + path, init);
};
const device = await import("../page/js/rooms.js?device");
const pad = await device.connect({ WebSocket: class { constructor() { throw Error("unwrapped socket"); } } });
try {
  const opened = await screen.open({ sealed: true });
  await screen.join({ room: opened.room, owner: opened.owner });
  const link = await screen.link({ role: "pad" });
  await pad.join({ room: opened.room, ticket: link.ticket, key: opened.key });
  assert.equal(pad.sealed, true);
  assert.equal(pad.you.role, "pad");
  const got = new Promise(resolve => screen.on("message", resolve));
  pad.send({ input: 1 }, { to: "leader" });
  assert.deepEqual((await got).data, { input: 1 });
  const reply = new Promise(resolve => pad.on("bytes", resolve));
  screen.sendBytes(Uint8Array.of(1, 2, 3), { to: pad.you.n });
  assert.deepEqual([...(await reply).bytes], [1, 2, 3]);
  const revoked = new Promise(resolve => pad.on("connection", resolve));
  process.stdout.write("connected\n");
  assert.equal((await revoked).connected, false);
} finally {
  pad.end();
  screen.end();
}
