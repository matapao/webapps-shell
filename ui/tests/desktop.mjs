import assert from "node:assert/strict";
import test from "node:test";
import policy from "../../installers/desktop/policy.cjs";

const origin = "http://127.0.0.1:47123";
const ticket = "a3".repeat(32);
const link = "webapps://install?from=https%3A%2F%2Fstore.example%2Fwebapps.json&id=my-app";

test("the helper returns one launch ticket for this shell and at most one destination", () => {
  const page = origin + "/#launch=" + ticket;
  for (const suffix of ["", "&app=my-app", "&offer=ABCDEFGHIJKLMNOPQRSTUVWXYZ", "&add=" + encodeURIComponent(link)]) {
    assert.equal(policy.launchURL(page + suffix + "\n", origin), page + suffix);
  }
  for (const bad of [page, page + "\n\n", "log\n" + page + "\n", page + "\n" + page + "\n"]) {
    assert.equal(policy.launchURL(bad, origin), null, JSON.stringify(bad));
  }
  for (const bad of [
    page.replace("47123", "47124"), page.replace("127.0.0.1", "store.example"),
    page.replace("/#", "/apps/my-app/#"), page.replace("/#", "/?extra=1#"),
    page.replace("launch=", "token="), page.replace(ticket, ticket.toUpperCase()), page.slice(0, -1),
    page + "&token=private", page + "&%74oken=private", page + "&other=1", page + "&launch=" + ticket,
    page + "&app=a&app=b", page + "&app=my-app&add=" + encodeURIComponent(link),
  ]) assert.equal(policy.launchURL(bad + "\n", origin), null, bad);
});

test("file associations accept local packages or a WebApps link and reject switches and network paths", () => {
  const file = process.platform === "win32" ? "C:\\Local apps\\My app.webapp" : "/tmp/Local apps/My app.webapp";
  for (const value of [file, link]) assert.equal(policy.offer(value), value);
  for (const bad of [
    "my-app.webapp", "--inspect", file + ".exe", file.replace("My", "My\n"), file + "\0",
    "\\\\server\\share\\app.webapp", "//server/share/app.webapp", link + "\r\n", "https://store.example/app.webapp",
  ]) assert.equal(policy.offer(bad), null, JSON.stringify(bad));
});

test("external links use HTTPS on public-looking DNS names and preserve the provider's query", () => {
  assert.equal(policy.externalURL("https://Login.Example:443/oauth?scope=read%20write&state=abc"),
    "https://login.example/oauth?scope=read%20write&state=abc");
  for (const bad of [
    "file:///tmp/demo", "javascript:alert(1)", link, "http://login.example/", "https://login.example:444/",
    "https://user@login.example/", "https://login.example\\@other.example/", "https://login.example/a b",
    "https://log\nin.example/", "https://intranet/", "https://localhost/", "https://app.localhost/",
    "https://printer.local/", "https://127.0.0.1/", "https://203.0.113.1/", "https://[::1]/",
    "https://-login.example/", "https://login-.example/",
  ]) assert.equal(policy.externalURL(bad), null, JSON.stringify(bad));
});

test("only the shell and its installation-shaped app origins share local HTTP and WebSockets", () => {
  const id = "b7".repeat(16);
  const app = `http://my-app.${id}.localhost:47123`;
  for (const base of [origin, app, "http://my-app.localhost:47123"]) {
    assert.equal(policy.localURL(base + "/shell/apps?view=1", origin), true);
    assert.equal(policy.localURL(base.replace("http:", "ws:") + "/rooms", origin), true);
    for (const bad of [
      base.replace("47123", "47124"), base.replace("http:", "https:"), base.replace("http:", "wss:"),
      base.replace("http://", "http://user@"), base.replace(":47123", ".other.example:47123"),
    ]) assert.equal(policy.localURL(bad, origin), false, bad);
  }
  for (const host of ["localhost", "127.0.0.2", "my.app.localhost", `x.${id.slice(1)}.localhost`,
    `x.g${id.slice(1)}.localhost`, `-app.${id}.localhost`, `x.y.${id}.localhost`, `${"a".repeat(64)}.${id}.localhost`]) {
    assert.equal(policy.localURL(`http://${host}:47123/`, origin), false, host);
  }
});

test("the Electron default is cleared before enforcing launch restrictions", () => {
  const flags = new Set(["allow-file-access-from-files"]);
  const args = { removeSwitch: key => flags.delete(key), hasSwitch: key => flags.has(key) };
  assert(policy.safeSwitches(args, false));
  assert.equal(flags.size, 0);
  flags.add("remote-debugging-port");
  assert(!policy.safeSwitches(args, false));
  assert(policy.safeSwitches(args, true));
  flags.add("disable-web-security");
  assert(!policy.safeSwitches(args, true));
  flags.clear();
  flags.add("allow-file-access-from-files");
  assert(!policy.safeSwitches({ ...args, removeSwitch() {} }, false));
});
