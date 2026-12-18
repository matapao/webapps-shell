import assert from "node:assert/strict";
import test from "node:test";
import { api, browserAccess, redeemLaunch, requireHomeWorker, stream, useToken } from "../../internal/shell/page/js/api.js";

const home = new URL("https://h" + "a".repeat(26) + ".example.test/");
const path = "/sw-" + "b".repeat(43) + ".js";
const worker = { controller: null };
Object.defineProperty(navigator, "serviceWorker", { value: worker });

test("wrapped Home checks its worker before every authenticated request", async t => {
  globalThis.location = home;
  useToken("fixture");
  const fetch = t.mock.method(globalThis, "fetch", async () => Response.json({ views: [] }));
  worker.controller = { scriptURL: home.origin + path };
  assert.deepEqual(await api("/shell/views"), { views: [] });
  assert.equal(fetch.mock.calls[0].arguments[1].headers.Authorization, "Bearer fixture");

  worker.controller = null;
  await assert.rejects(api("/shell/views", { method: "POST", body: { name: "private" } }), /secure connection/);
  await assert.rejects(stream("/shell/turns", { body: { prompt: "private" }, onEvent() {} }), /secure connection/);
  await assert.rejects(browserAccess({ op: "approve", code: "private" }), /secure connection/);
  assert.equal(await redeemLaunch("private"), "");
  assert.equal(fetch.mock.callCount(), 1);
});

test("only a hashed worker at Home's own origin qualifies, and other homes need no worker", () => {
  globalThis.location = home;
  for (const scriptURL of ["https://other.test" + path, home.origin + "/sw.js", home.origin + path + "?other"]) {
    worker.controller = { scriptURL };
    assert.throws(requireHomeWorker, /secure connection/);
  }
  worker.controller = null;
  for (const url of ["http://127.0.0.1/", "https://webapps.example.test/"]) {
    globalThis.location = new URL(url);
    requireHomeWorker();
  }
});
