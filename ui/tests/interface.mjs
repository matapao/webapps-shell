// The real page, a fresh browser profile and a synthetic API. Only the fixture
// server is reachable. No installed shell, model, catalogue or device is used.
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { existsSync } from "node:fs";
import { mkdtemp, readFile, readdir, rm } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { promisify } from "node:util";

const browser = [process.env.CHROME_BIN, "/usr/bin/google-chrome", "/usr/bin/chromium",
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"].find((path) => path && existsSync(path));

test("device access, approvals, connectors, offers and installation changes in the browser",
    { skip: !browser && !process.env.CI ? "Set CHROME_BIN to run the browser fixtures" : false }, async (t) => {
  assert.ok(browser, "A Chrome or Chromium executable is required for the page checks");
  const page = new URL("../../internal/shell/page/", import.meta.url);
  const files = new Map([
    ["/", ["text/html", (await readFile(new URL("index.html", page), "utf8")).replace('src="/shell/js/shell.js"', 'src="/fixture.js"')]],
    ["/fixture.js", ["text/javascript", await readFile(new URL("fixture.js", import.meta.url))]],
    ["/shell/shell.css", ["text/css", await readFile(new URL("shell.css", page))]],
    ["/shell/icon.svg", ["image/svg+xml", await readFile(new URL("icon.svg", page))]],
    ["/frame", ["text/html", "<!doctype html><title>fixture</title>"]],
  ]);
  for (const file of await readdir(new URL("js/", page))) {
    files.set("/shell/js/" + file, ["text/javascript", await readFile(new URL("js/" + file, page))]);
  }
  const server = createServer((req, res) => {
    const [type, body] = files.get(req.url.split("?")[0]) ?? [];
    if (!type) return res.writeHead(404).end();
    res.writeHead(200, {
      "Content-Type": type + ";charset=utf-8",
      "Content-Security-Policy": "default-src 'self'; connect-src 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'",
    });
    res.end(body);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  for (const lang of ["en", "nb", "nn", "en&seat", "en&legacy", "en&offline"]) {
    await t.test(lang, async () => {
      const profile = await mkdtemp(join(tmpdir(), "webapps-page-"));
      try {
        const { stdout } = await promisify(execFile)(browser, [
          "--headless", "--disable-background-networking", "--disable-extensions", "--disable-component-update",
          "--no-first-run", "--no-default-browser-check", "--disable-sync", "--disable-default-apps", "--no-proxy-server",
          "--host-resolver-rules=MAP * ~NOTFOUND,EXCLUDE 127.0.0.1", "--user-data-dir=" + profile,
          "--dump-dom", "--virtual-time-budget=3000", "http://127.0.0.1:" + server.address().port + "/?" + lang,
        ], { timeout: 30000 });
        assert.equal(stdout.match(/<pre id="result">([\s\S]*?)<\/pre>/)?.[1], "passed");
      } finally {
        await rm(profile, { recursive: true, force: true, maxRetries: 3 });
      }
    });
  }
});
