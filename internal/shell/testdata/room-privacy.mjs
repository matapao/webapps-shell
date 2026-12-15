// Exercise the shipped client. Only the browser side needs Node. The Go test
// supplies an ephemeral loopback socket to the public app through its edge.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { Rooms } from "../page/js/rooms.js";

const [socket, page, marker] = JSON.parse(readFileSync(0, "utf8"));
globalThis.location = new URL(page);
let key;
class CheckedSocket extends WebSocket {
  send(data) {
    // Check outgoing frames before WebSocket masking. The hub can undo it.
    if (typeof data === "string") {
      // A rejected send may be caught by the client. Fail independently.
      if (data.includes(marker) || (key && data.includes(key))) process.exit(3);
    }
    super.send(data);
  }
}
const screen = new Rooms(socket, CheckedSocket);
const pad = new Rooms(socket, CheckedSocket);
try {
  await Promise.all([screen.start(), pad.start()]);
  const opened = await screen.open({ sealed: true });
  key = opened.key;
  assert.ok(key);
  await screen.join({ room: opened.room, owner: opened.owner });
  const link = new URL((await screen.link({ role: "pad" })).url);
  const fragment = new URLSearchParams(link.hash.slice(1));
  await pad.join({ room: opened.room, ticket: fragment.get("webapps.ticket"), key: fragment.get("webapps.key") });
  const heard = new Promise(resolve => screen.on("message", resolve));
  pad.send({ marker });
  const message = await heard;
  assert.equal(message.from, pad.you.n);
  assert.equal(message.data.marker, marker);
  // Return the throwaway room key only to the parent, for its capture check.
  process.stdout.write(key);
} finally {
  screen.end();
  pad.end();
}
