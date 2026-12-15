// Two fresh public homes. Only the room transport and the public catalogue are simulated.
import { Rooms } from "/shell/js/rooms.js";
import { qrImage } from "/shell/js/qr.js";

export async function exerciseSteering(phone, { query, check, until }) {
  const room = "0123456789ab", ticket = "b".repeat(36), key = "A".repeat(43);
  const link = `${location.origin}/?steer#webapps.room=${room}&webapps.ticket=${ticket}&webapps.key=${key}`;
  const app = { id: "a", name: "A", url: "https://a.example/apps/a/" };
  const home = { id: "", url: "" };
  const leader = { n: 1, name: "", connected: true, observer: false, state: home };
  const observer = { n: 2, name: "", connected: true, observer: true };
  const sent = [], unexpected = [];
  const events = new Map();
  let opened, joined;
  history.replaceState(null, "", phone ? link : "/");
  window.BroadcastChannel = undefined; // This public tab has no peer with a token.
  window.fetch = async (path, { method = "GET" } = {}) => {
    if (method === "GET" && path === "/shell/seat") return new Response(null, { status: 404 });
    if (method === "GET" && path === "/shell/public") return Response.json({ apps: [app] });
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
  await import("/shell/js/shell.js");
  await until(() => query("#app-grid a"), "public home did not load");
  if (!phone) {
    const image = qrImage(link);
    await until(() => query("#steer-preview img")?.src === image, "missing local QR preview");
    check(opened?.sealed && joined?.room === room, "home opened an unsealed room");
    query("#steer-preview").click();
    await until(() => query("#steer-pop:popover-open"), "QR preview did not open");
    check(query("#steer-qr").src === image && query("#steer-stop"), "missing invitation or stop control");
  } else {
    await until(() => events.has("state") && joined, "phone did not join");
    check(joined.room === room && joined.ticket === ticket && joined.observer, "wrong room or role");
    check(!location.hash, "room credentials remained in the address");
    const publish = (data) => {
      leader.state = data;
      events.get("state")({ from: leader.n, data });
    };
    const request = async (button, id) => {
      query(button).click();
      await until(() => sent.length, "missing steering command");
      const message = sent.shift();
      check(message.to === "leader" && message.data.id === id && !sent.length, "wrong target or app");
    };
    await request("#app-grid a", app.id);
    const url = app.url + "pad/#sealed";
    publish({ id: app.id, url });
    await until(() => query("iframe#steer-controller")?.src === url, "controller did not open");
    await request("#steer-home", "");
    publish(home);
    await until(() => !query("#steer-controller"), "controller remained open at home");
  }
  check(!unexpected.length, "unexpected public home request");
}
