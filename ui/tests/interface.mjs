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

const page = new URL("../../internal/shell/page/", import.meta.url);
const html = await readFile(new URL("index.html", page), "utf8");

test("the installed shell can draw behind the status bar", async () => {
  const manifest = JSON.parse(await readFile(new URL("manifest.json", page), "utf8"));
  assert.equal(manifest.display, "standalone");
  assert.match(html, /name="viewport" content="[^"]*viewport-fit=cover/);
  assert.match(html, /name="apple-mobile-web-app-capable" content="yes"/);
  assert.match(html, /name="apple-mobile-web-app-status-bar-style" content="black-translucent"/);
});

test("device access, approvals, connectors, offers and installation changes in the browser",
    { skip: !browser && !process.env.CI ? "Set CHROME_BIN to run the browser fixtures" : false }, async (t) => {
  assert.ok(browser, "A Chrome or Chromium executable is required for the page checks");
  const css = await readFile(new URL("shell.css", page), "utf8");
  const files = new Map([
    ["/guest-view.js", ["text/javascript", await readFile(new URL("guest-view.js", import.meta.url))]],
    ["/fixture.js", ["text/javascript", await readFile(new URL("fixture.js", import.meta.url))]],
    ["/steer-fixture.js", ["text/javascript", await readFile(new URL("steer-fixture.js", import.meta.url))]],
    ["/shell/icon.svg", ["image/svg+xml", await readFile(new URL("icon.svg", page))]],
    ["/frame", ["text/html", "<!doctype html><title>fixture</title>"]],
    ["/work-app", ["text/html", '<button>App</button><script type="module" src="/work-app.js"></script>']],
    ["/work-app.js", ["text/javascript", `
      import { registerActions } from "/shell/js/actions.js";
      const retire = registerActions([{ name: "identify", fields: [], description: "Return this app's name.",
        run: async () => location.hostname }]);
      addEventListener("message", ({ source, data }) => { if (source === parent && data === "retire") retire(); });
    `]],
  ]);
  for (const file of await readdir(new URL("js/", page))) {
    files.set("/shell/js/" + file, ["text/javascript", await readFile(new URL("js/" + file, page))]);
  }
  const server = createServer((req, res) => {
    // The fixture cancels this image after writing the result for --dump-dom.
    if (req.url === "/work-pending") return;
    // A paired phone's first launch leaves the frame blank. Retry asks its home again.
    if (req.url === "/.webapps/open/b") return res.writeHead(204).end();
    if (req.url.startsWith("/.webapps/open/b?")) return res.writeHead(303, { Location: "/frame?second" }).end();
    const [type, body] = files.get(req.url.split("?")[0]) ?? [];
    if (!type) return res.writeHead(404).end();
    // The controller URL belongs to another origin. Check the requested frame without loading it.
    const steering = ["/?en&display", "/?en&steer", "/?en&mobile"].includes(req.url);
    const work = req.url === "/?en&work";
    res.writeHead(200, {
      "Content-Type": type + ";charset=utf-8",
      "Content-Security-Policy": "default-src 'self'; connect-src 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'" +
        (steering ? "; frame-src 'none'" : work ? `; frame-src http://a.localhost:${server.address().port} http://b.localhost:${server.address().port}` : ""),
    });
    res.end(body);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const cases = ["en", "nb", "nn", "en&seat", "en&legacy", "en&offline", "en&pwa", "en&seat-pwa", "en&desktop", "en&work", "en&pair", "en&guest", "en&fresh", "nb&fresh"];
  if (process.env.CI) cases.push("en&display", "en&steer", "en&mobile");
  for (const lang of cases) {
    await t.test(lang, async () => {
      const script = lang === "en&guest" ? "guest-view.js" : "fixture.js";
      files.set("/", ["text/html", html.replace("/shell/js/shell.js", "/" + script)]);
      // Headless Chrome has no cutout. Give the installed phone profile a 48px status area.
      const pwa = lang === "en&pwa" || lang === "en&seat-pwa";
      files.set("/shell/shell.css", ["text/css", pwa ? css.replaceAll("env(safe-area-inset-top)", "48px") : css]);
      const profile = await mkdtemp(join(tmpdir(), "webapps-page-"));
      try {
        const { stdout } = await promisify(execFile)(browser, [
          "--headless", "--use-mock-keychain", "--disable-background-networking", "--disable-extensions", "--disable-component-update",
          "--no-first-run", "--no-default-browser-check", "--disable-sync", "--disable-default-apps", "--no-proxy-server",
          "--host-resolver-rules=MAP a.localhost 127.0.0.1,MAP b.localhost 127.0.0.1,MAP * ~NOTFOUND,EXCLUDE 127.0.0.1", "--user-data-dir=" + profile,
          ...(lang === "en&mobile" ? ["--window-size=852,393"] : []),
          ...(lang === "en&desktop" || lang === "en&display" ? ["--window-size=1280,900"] : []),
          ...(pwa || lang === "en&steer" ? ["--window-size=393,852"] : []),
          "--dump-dom", ...(lang === "en&work" ? [] : ["--virtual-time-budget=3000"]),
          "http://127.0.0.1:" + server.address().port + "/?" + lang,
        ], { timeout: 30000 });
        assert.equal(stdout.match(/<pre id="result">([\s\S]*?)<\/pre>/)?.[1], "passed");
      } finally {
        await rm(profile, { recursive: true, force: true, maxRetries: 3 });
      }
    });
  }
});
