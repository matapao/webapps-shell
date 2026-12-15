import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { connect } from "../page/js/wires.js";

const [socket, page, token] = JSON.parse(readFileSync(0, "utf8"));
globalThis.location = new URL(page);
assert.equal(location.protocol, "http:");
assert.ok(location.hostname.endsWith(".localhost"));
const endpoint = new URL("/.webapps/wires", location.origin);
endpoint.protocol = "ws:";
globalThis.WebSocket = class extends WebSocket {
  constructor(url, protocol) {
    assert.equal(url, endpoint.href);
    super(socket, protocol);
  }
  get url() { return endpoint.href; }
};
const a = await connect(token, ["a", "b"]);
const b = await connect(token, ["b", "a"]);
try {
  for (let i = 0; i < 4; i++) {
    // Exactly one full window on each iteration. The next one needs credit.
    const full = new Uint8Array(65536).fill(i);
    assert.ok(a.send(1, full));
    assert.deepEqual((await b.read(2)).bytes, full);
    assert.ok(b.send(1, Uint8Array.of(i)));
    assert.deepEqual((await a.read(2)).bytes, Uint8Array.of(i));
  }
} finally {
  a.close();
  b.close();
}
