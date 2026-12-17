// This device is paired to one document. Even a launch fragment or app
// deep link must leave it on that document without contacting another API.
const id = "a".repeat(32);
const doc = {
  id, title: "Weekend <b>plan</b>",
  items: [{ name: "Costs", detail: '</p><img src="/not-an-image"><script>no()</script>' }],
};
const fragment = "#launch=ignored&token=ignored&app=another";
history.replaceState(null, "", fragment);
let reads = 0, seats = 0, unexpected = 0;
let answer = () => Response.json({ views: [doc] });
window.BroadcastChannel = class { constructor() { unexpected++; } };
window.fetch = async (path, options = {}) => {
  const { method = "GET", headers, cache, redirect } = options;
  if (method === "GET" && cache === "no-store" && redirect === "error") {
    if (path === "/shell/seat" && ++seats === 1) {
      return Response.json({ seat: "device", guestView: id, label: "Reader", edit: false, token: "reader" });
    }
    if (path === "/shell/webviews" && new Headers(headers).get("Authorization") === "Bearer reader") {
      reads++;
      return answer();
    }
  }
  unexpected++;
  return new Response(null, { status: 403 });
};
// Advance the guest refresh explicitly so the checks never wait for a clock.
const schedule = window.setTimeout, cancel = window.clearTimeout;
let refresh;
window.setTimeout = (fn, delay, ...args) => {
  if (delay !== 4000) return schedule(fn, delay, ...args);
  refresh = fn;
  return -1;
};
window.clearTimeout = key => {
  if (key === -1) refresh = undefined;
  else cancel(key);
};
async function poll() {
  const next = refresh;
  refresh = undefined;
  await next();
}
const frame = () => document.querySelector(".guest-view iframe.view-frame");
function check(ok, message) {
  if (!ok) throw new Error(message);
}
function visible(show) {
  Object.defineProperty(document, "hidden", { value: !show, configurable: true });
  document.dispatchEvent(new Event("visibilitychange"));
}
async function waitFor(selector) {
  if (document.querySelector(selector)) return;
  await new Promise(resolve => {
    const observer = new MutationObserver(() => {
      if (!document.querySelector(selector)) return;
      observer.disconnect();
      resolve();
    });
    observer.observe(document.body, { childList: true, subtree: true });
  });
}

const result = document.createElement("pre");
result.id = "result";
try {
  await import("/shell/js/shell.js");
  await waitFor(".guest-view iframe");
  check(reads === 1 && location.hash === fragment, "a guest followed a fragment");
  check(!document.querySelector("a, button, form, #home, #chat-drawer, .app-frame"), "unexpected guest controls");
  check(frame().getAttribute("sandbox") === "" && frame().referrerPolicy === "no-referrer", "unsafe guest frame");
  const page = new DOMParser().parseFromString(frame().srcdoc, "text/html");
  check(!page.querySelector("script, img, b, button, form, a"), "document interpreted markup");
  check(page.querySelector("h1").textContent === doc.title && page.querySelector("p").textContent === doc.items[0].detail,
    "document text changed");

  visible(false);
  check(!frame() && !refresh, "document remained visible or active when hidden");
  answer = () => Response.json({ views: [{ ...doc, id: "b".repeat(32) }] });
  visible(true);
  await waitFor(".guest-view [role=alert]");
  check(!frame(), "guest saw another document");
  answer = () => Response.json({ views: [doc] });
  visible(true);
  await waitFor(".guest-view iframe");
  answer = () => Response.json({ views: [{ ...doc, tag: "script" }] });
  await poll();
  check(!frame(), "an invalid update kept the guest view visible");
  answer = () => Response.json({ views: [doc] });
  visible(false);
  visible(true);
  await waitFor(".guest-view iframe");
  answer = () => new Response(null, { status: 401 });
  await poll();
  check(!frame() && !refresh && document.querySelector(".guest-view [role=alert]"), "guest remained active after revocation");
  check(seats === 1 && !unexpected, "unexpected route, peer or credentials");
  result.textContent = "passed";
} catch (err) {
  result.textContent = String(err.stack || err);
}
document.body.replaceChildren(result);
