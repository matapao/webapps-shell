// Two fresh public homes. Only the room transport and the public catalogue are simulated.
import { Rooms } from "/shell/js/rooms.js";
import { qrImage } from "/shell/js/qr.js";

function publicControls({ query, check }) {
  let element = null;
  const changed = next => {
    element = next;
    document.dispatchEvent(new Event("fullscreenchange"));
  };
  Object.defineProperties(document, {
    fullscreenEnabled: { value: true },
    fullscreenElement: { get: () => element },
    exitFullscreen: { value: () => changed(null) },
  });
  document.documentElement.requestFullscreen = () => changed(document.documentElement);
  return () => {
    const toggle = query("#to-fullscreen");
    const enter = toggle.getAttribute("aria-label");
    toggle.click();
    check(enter && toggle.getAttribute("aria-label") !== enter && query("#stage .stage-edge"), "no way home in fullscreen");
    toggle.click();
    check(!element && !query("#stage .stage-edge"), "could not exit fullscreen");
    toggle.click();
    changed(null); // Escape or a browser gesture.
    check(toggle.getAttribute("aria-label") === enter && !query("#stage .stage-edge"), "stale fullscreen state");
    document.documentElement.requestFullscreen = () => { throw new Error("blocked"); };
    toggle.click();
    check(query("#add-sheet[open] .sheet-lead"), "missing manual fullscreen help");
    query("#add-sheet .sheet-done").click();
  };
}

export async function exerciseSteering(phone, { query, check, until }) {
  const room = "0123456789ab", ticket = "b".repeat(36), key = "A".repeat(43);
  const link = `${location.origin}/?steer#webapps.room=${room}&webapps.ticket=${ticket}&webapps.key=${key}`;
  const app = { id: "a", name: "Atlas", url: "https://a.example/apps/a/" };
  const other = { id: "b", name: "Birch", url: "https://b.example/apps/b/" };
  const all = selector => [...document.querySelectorAll(selector)];
  const home = { id: "", url: "" };
  const leader = { n: 1, name: "", connected: true, observer: false, state: phone ? { compare: "072816" } : null };
  const observer = { n: 2, name: "", connected: true, observer: true };
  const sent = [], unexpected = [];
  const events = new Map();
  let opened, joined, active;
  const mobile = location.search.endsWith("&mobile");
  if (mobile) Object.defineProperty(navigator, "userAgent", { value: "Android Mobile" });
  history.replaceState(null, "", phone ? link : "/");
  window.BroadcastChannel = undefined; // This public tab has no peer with a token.
  window.fetch = async (path, { method = "GET" } = {}) => {
    if (method === "GET" && path === "/shell/seat") return new Response(null, { status: 404 });
    if (method === "GET" && path === "/shell/public") return Response.json({
      apps: [app, other], installers: [
        { system: "macos", arch: "universal", url: location.origin + "/WebApps.dmg", version: "0.1.5", bytes: 20409664 },
        { system: "macos", arch: "universal", url: location.origin + "/WebApps-Desktop.dmg", version: "0.1.5", bytes: 263104094 },
        { system: "linux", arch: "amd64", url: location.origin + "/WebApps-linux-amd64.run", signing: "unsigned" },
        { system: "linux", arch: "arm64", url: location.origin + "/WebApps-linux-arm64.run", signing: "unsigned" },
        { system: "windows" },
      ],
    });
    unexpected.push(path);
    return new Response(null, { status: 404 });
  };

  Object.defineProperty(Rooms.prototype, "sealed", { get() { return !!this.room; } });
  Object.assign(Rooms.prototype, {
    async start() {},
    async open(options) {
      opened = options;
      return { room, owner: "c".repeat(36), invite: "d".repeat(36), key, code: "" };
    },
    async join(options) {
      joined = options;
      active = this;
      this.room = room;
      this.leader = leader.n;
      this.you = phone ? observer : leader;
      this.members = phone ? [leader, observer] : [leader];
      return { room, leader: this.leader, you: this.you, members: this.members, resume: "e".repeat(36) };
    },
    async link() { return { room, ticket, url: link, until: new Date(Date.now() + 120000).toISOString() }; },
    on(type, fn) { events.set(type, fn); return () => events.delete(type); },
    state(data) { leader.state = data; },
    send(data, options) { sent.push({ data, to: options?.to }); },
    async close() {},
    async leave() {},
  });
  const tools = !phone && publicControls({ query, check });
  await import("/shell/js/shell.js");
  await until(() => query("#app-grid a"), "public home did not load");
  check(!query("#to-make, #to-add, #to-preview") && query("#to-settings").hidden, "private controls on public home");
  check(!query("#to-mcp, .mcp-guide"), "public home offered MCP setup");
  if (mobile) {
    check(!query("#dock a[download]"), "desktop downloads on a phone");
    check(query("#to-split").hidden && query("#to-split").disabled, "split offered on a phone");
    check(!query("#steer-preview, #steer-pop, #to-steer") && !opened && !joined, "phone offered a QR code");
    location.hash = "split=cols&p=a,b";
    await until(() => all(".app-frame").length === 2, "shared split link stopped working on a phone");
  } else if (!phone) {
    const mac = query('#dock button[popovertarget="dock-macos"]');
    check(mac?.textContent === "macOS" && mac.title.includes("0.1.5") && mac.querySelector(".icon"), "Mac menu");
    mac.click();
    for (const [file, edition, hint, size] of [
      ["WebApps.dmg", "Browser", "default browser", "19.5 MiB"],
      ["WebApps-Desktop.dmg", "Desktop", "own WebApps window", "251 MiB"],
    ]) {
      const link = query(`#dock-macos a[download][href$="/${file}"]`);
      check(link?.querySelector("strong")?.textContent === edition && link.offsetWidth &&
        link.querySelector("small").textContent.includes(hint) && link.querySelector("span").textContent === size,
        "missing Mac " + edition + " download details");
    }
    mac.click();
    check(query("#dock .soon")?.textContent === "Windows Coming soon" && !query("#dock .soon:is(a,button)"),
      "Windows availability should be visible without a download action");
    check(!/Notarized|Unsigned/i.test(query("#dock").textContent), "unexpected signing labels");
    check(query('#dock button[popovertarget="dock-linux"]')?.textContent === "Linux" &&
      query('#dock-linux [href$="/WebApps-linux-amd64.run"][download]')?.textContent === "Intel or AMD" &&
      query('#dock-linux [href$="/WebApps-linux-arm64.run"][download]')?.textContent === "Arm", "Linux processor menu");
    tools();
    const image = qrImage(link);
    await until(() => query("#steer-preview img")?.src === image, "missing local QR preview");
    check(opened?.sealed && joined?.room === room, "home opened an unsealed room");
    query("#steer-preview").click();
    await until(() => query("#steer-pop:popover-open"), "QR preview did not open");
    check(query("#steer-qr").src === image && query("#steer-stop"), "missing invitation or stop control");
    check(opened.observers === 1 && !leader.state, "controller state shared before pairing");
    active.members.push(observer);
    events.get("members")();
    const digits = query("dialog.pair-card[open] .pair-number")?.textContent;
    check(/^\d{6}$/.test(digits) && digits === leader.state.compare, "missing comparison number");
    events.get("message")({ from: observer.n, data: { id: app.id } });
    check(!location.hash && !query("#steer-qr").hasAttribute("src"), "unapproved command or reusable QR");
    query("#pair-deny").click();
    await until(() => query("#steer-preview img")?.src === image, "QR did not renew on denial");
    active.members.push(observer);
    events.get("members")();
    query("#pair-allow").click();
    check(!query("dialog.pair-card") && leader.state.id === "", "approval did not open the home");

    // Pick in reverse catalogue order. Each choice redraws the tiles and the mode bar.
    const order = [other, app];
    const tile = a => query(`#app-grid a[data-app="${a.id}"]`);
    const open = () => query("#mode-bar button.primary");
    check(!query("#to-split").hidden && !query("#to-split").disabled, "split picker unavailable");
    query("#to-split").click();
    check(open().disabled && order.every(a => tile(a).getAttribute("aria-pressed") === "false"), "preselected an app");
    tile(other).click();
    check(open().disabled && tile(other).getAttribute("aria-pressed") === "true", "split allowed one app");
    tile(app).click();
    check(!open().disabled, "split refused two apps");
    open().click();
    const frames = () => all("#stage .slot .app-frame");
    await until(() => frames().length === 2, "missing split frames");
    const original = frames();
    check(order.every((a, i) => original[i].src === a.url), "lost split selection order");
    query(".split-handle").click();
    const dialog = query("dialog.split-tools");
    const turns = () => all("dialog.split-tools .split-turn");
    function split(layout, turned) {
      check(dialog.open && dialog.isConnected, "split tools closed during an edit");
      const now = frames();
      check(now.length === 2 && original.every((frame, i) => now[i] === frame), "split replaced an app");
      const buttons = turns();
      check(buttons.length === 2 && order.every((a, i) =>
        (buttons[i].getAttribute("aria-label") || buttons[i].textContent).includes(a.name) &&
        buttons[i].getAttribute("aria-pressed") === String(i === 1 && turned)), "wrong rotation controls");
      const [first, second] = now.map(frame => frame.closest(".slot"));
      check(!first.classList.contains("turned") && second.classList.contains("turned") === turned, "wrong pane turned");
      if (turned) {
        const matrix = new DOMMatrixReadOnly(getComputedStyle(second).transform);
        check(matrix.a === -1 && matrix.d === -1 && Math.abs(matrix.b) < 1e-6 && Math.abs(matrix.c) < 1e-6, "missing half turn");
      }
      const [a, b] = [first, second].map(slot => slot.getBoundingClientRect());
      check(layout === "cols" ? b.left > a.left && b.top === a.top : b.top > a.top && b.left === a.left, "wrong split axis");
    }
    split("cols", false);
    turns()[1].click();
    split("cols", true);
    for (const axis of ["rows", "cols"]) {
      query(".split-axis").click();
      split(axis, true);
    }
    query(".split-close").click();
    check(!dialog.open, "split tools stayed open");
    location.hash = "";
    await until(() => !query("#home").hidden && !frames().length, "did not return to the public home");
  } else {
    await until(() => events.has("state") && joined, "phone did not join");
    check(joined.room === room && joined.ticket === ticket && joined.observer, "wrong room or role");
    check(!location.hash, "room credentials remained in the address");
    const publish = (data) => {
      leader.state = data;
      events.get("state")({ from: leader.n, data });
    };
    check(query(".pair-number")?.textContent === "072816" && query("#app-grid").inert, "phone skipped verification");
    query('#app-grid a[data-app="a"]').click();
    check(!sent.length, "unapproved phone sent a command");
    publish(home);
    check(query(".pair-card").hidden && !query("#app-grid").inert, "phone stayed on the number");
    const request = async (button, id) => {
      query(button).click();
      await until(() => sent.length, "missing steering command");
      const message = sent.shift();
      check(message.to === "leader" && message.data.id === id && !sent.length, "wrong target or app");
    };
    await request('#app-grid a[data-app="a"]', app.id);
    const url = app.url + "pad/#sealed";
    publish({ id: app.id, url });
    await until(() => query("iframe#steer-controller")?.src === url, "controller did not open");
    const pads = [{ id: app.id, url }, { id: other.id, url: other.url + "#sealed" }];
    publish({ pads });
    const choices = () => all("#steer-choose button");
    check(choices().length === 2 && choices()[0].textContent === app.name && choices()[1].textContent === other.name &&
      choices()[0].getAttribute("aria-pressed") === "true", "missing controller choices");
    choices()[1].click();
    check(choices()[1].getAttribute("aria-pressed") === "true" && choices()[0].getAttribute("aria-pressed") === "false" &&
      all("#steer-controller").length === 1 && query("#steer-controller").src === pads[1].url && !sent.length,
      "switching controllers changed the display or left the wrong controller open");
    await request("#steer-home", "");
    publish(home);
    await until(() => !query("#steer-controller"), "controller remained open at home");
    check(query("#dock").hidden && !query("#app-grid").hidden && !choices().length, "controller picker remained at home");
  }
  check(!unexpected.length, "unexpected public home request");
}
