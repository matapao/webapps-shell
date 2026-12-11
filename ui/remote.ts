// Remote devices, as a computer's Wi-Fi and Bluetooth settings show theirs: a
// switch for all of it, with its state (also in the top bar); per app, a
// switch; a one-time code to add a device (shown here alone, as a QR and as
// letters); and the devices that used one: asking to connect (approve or
// decline), connected, or last seen, each to forget. What the shell has is
// pushed here as it changes (one event stream), never asked for again.

import { api, errorMessage, errorStatus, listIn, objectOf, stream } from "./api.js";
import { byId as $, h, icon, refreshTimes, timeEl } from "./dom.js";
import { icons } from "./icons.js";
import { w } from "./words.js";

interface Device {
  id: string;
  name: string;
  /** What the person called it, on the device. */
  label?: string;
  added: string;
  seen?: string;
  approved: boolean;
  pq: boolean;
  connected?: boolean;
}

interface RemoteApp {
  id: string;
  name: string;
  on: boolean;
  names: string[];
  /** Its live one-time code, if any. */
  code?: string;
  devices: Device[];
}

interface Remote {
  joined: boolean;
  on?: boolean;
  connected?: boolean;
  apps?: RemoteApp[];
}

interface Code {
  code: string;
  link: string;
  until: string;
  qr: string;
}

/** The code shown for an app, while the shell has it live (until it is used or runs out). */
const shown = new Map<string, Code>();
let last: Remote = { joined: false };
let listening: AbortController | null = null;

/** Short words for a browser's user agent: its device and browser. */
function deviceLabel(ua: string): string {
  const device = /iPhone/.test(ua) ? "iPhone" : /iPad/.test(ua) ? "iPad" : /Android/.test(ua) ? "Android"
    : /Macintosh/.test(ua) ? "Mac" : /Windows/.test(ua) ? "Windows" : /Linux/.test(ua) ? "Linux" : "";
  const browser = /Edg\//.test(ua) ? "Edge" : /Firefox\/|FxiOS/.test(ua) ? "Firefox" : /Chrome\/|CriOS/.test(ua) ? "Chrome"
    : /Safari\//.test(ua) ? "Safari" : "";
  return [device, browser].filter(Boolean).join(", ") || ua.slice(0, 60) || w("remoteUnknown");
}

/** What went wrong last, shown in the settings and the menu until the next change goes through. */
let error = "";

/** The error line: its words, or hidden. */
function showError(text = ""): void {
  error = text;
  $("remote-error").textContent = text;
  $("remote-error").hidden = !text;
  const line = document.querySelector("#remote-menu .error-line");
  if (line) {
    line.textContent = text;
    (line as HTMLElement).hidden = !text;
  }
}

/** A change the person makes; what it changed comes back on the stream. */
async function act(path: string, method: string, body?: unknown): Promise<void> {
  try {
    await api(path, { method, body });
    showError();
  } catch (err) {
    showError(errorMessage(err));
    render(last); // a switch the person flipped goes back as the shell has it
  }
}

async function addDevice(app: string): Promise<void> {
  try {
    const c = objectOf<Code>(await api("/shell/remote/apps/" + encodeURIComponent(app) + "/code", { method: "POST" }));
    if (c) {
      shown.set(app, c);
      // Gone from here as it runs out.
      setTimeout(() => {
        if (shown.get(app) === c) shown.delete(app);
        render(last);
      }, Math.max(0, Date.parse(c.until) - Date.now()));
    }
    showError();
  } catch (err) {
    showError(errorMessage(err));
  }
  render(last);
}

/** A device's name: what the person called it, or its browser. */
function nameOf(d: Device): string {
  return d.label || deviceLabel(d.name);
}

/** Approve and Decline for a device asking to connect: approving takes the code the device shows. */
function decide(d: Device): HTMLElement {
  const path = "/shell/remote/devices/" + encodeURIComponent(d.id);
  const code = h("input", { type: "text", class: "remote-confirm", inputmode: "numeric", autocomplete: "off", maxlength: 7,
    placeholder: "000 000", "aria-label": w("remoteCodeLabel"), dataset: { device: d.id } });
  const approve = (): void => void act(path + "/approve", "POST", { code: code.value });
  code.addEventListener("keydown", (e) => {
    if (e.key === "Enter") approve();
  });
  return h(
    "span",
    { class: "remote-device-actions" },
    code,
    h("button", { type: "button", class: "button primary", text: w("remoteApprove"), onclick: approve }),
    h("button", { type: "button", class: "button", text: w("remoteDecline"), onclick: () => void act(path, "DELETE") }),
  );
}

function deviceRow(d: Device): HTMLElement {
  const path = "/shell/remote/devices/" + encodeURIComponent(d.id);
  const encryption = d.pq ? w("remotePQ") : w("remoteClassic");
  let status: (Node | string)[];
  if (!d.approved) status = [w("remoteEnterCode")];
  else if (d.connected) status = [h("span", { class: "remote-dot", "aria-hidden": "true" }), w("remoteLive"), " · ", encryption];
  else if (d.seen) status = [w("remoteSeen"), " ", timeEl(d.seen), " · ", encryption];
  else status = [w("remoteNotSeen")];
  return h(
    "li",
    { class: "remote-device" + (d.approved ? "" : " waiting") + (d.connected ? " live" : "") },
    h(
      "span",
      { class: "remote-device-text" },
      h("strong", { text: nameOf(d), title: d.name }),
      d.label ? h("span", { class: "muted small", text: deviceLabel(d.name) }) : null,
      h("span", { class: "muted small remote-device-status" }, status),
    ),
    d.approved
      ? h("span", { class: "remote-device-actions" },
          h("button", { type: "button", class: "button", text: w("remoteForget"), onclick: () => void act(path, "DELETE") }))
      : decide(d),
  );
}

function appBlock(a: RemoteApp): HTMLElement {
  const code = shown.get(a.id);
  return h(
    "li",
    { class: "remote-app" },
    h(
      "label",
      { class: "switch-row" },
      h("input", { type: "checkbox", checked: a.on, "data-key": "app:" + a.id,
        onchange: (e: Event) => void act("/shell/remote/apps/" + encodeURIComponent(a.id), "PUT",
          { on: (e.target as HTMLInputElement).checked }) }),
      h("span", null, h("strong", { text: a.name || a.id }),
        h("span", { class: "muted small", text: a.on ? a.names.join(", ") : w("remoteOff") })),
    ),
    a.on
      ? h(
          "div",
          { class: "remote-body" },
          code
            ? h(
                "div",
                { class: "remote-code" },
                h("img", { src: code.qr, alt: code.link, width: 220, height: 220 }),
                h(
                  "span",
                  null,
                  h("code", { class: "remote-letters", text: code.code }),
                  h("span", { class: "muted small" }, w("remoteScan"), " ", timeEl(code.until), "."),
                ),
              )
            : h("button", { type: "button", class: "button", text: w("remoteAdd"), onclick: () => void addDevice(a.id) }),
          a.devices.length
            ? h("ul", { class: "remote-devices" }, a.devices.map(deviceRow))
            : h("p", { class: "muted small", text: w("remoteNone") }),
        )
      : null,
  );
}

/** A switch of the menu's: its words, checked or not, and what flipping it does. */
function menuSwitch(key: string, label: string, sub: string, checked: boolean, flip: (on: boolean) => void): HTMLElement {
  return h(
    "label",
    { class: "remote-menu-switch" },
    h("span", null, h("strong", { text: label }), sub ? h("span", { class: "muted small", text: sub }) : null),
    h("input", { type: "checkbox", role: "switch", checked, "data-key": key, onchange: (e: Event) => flip((e.target as HTMLInputElement).checked) }),
  );
}

/** The top bar's menu, as a computer's Wi-Fi menu: the switch, each app's, devices asking to connect, and those connected. */
function renderMenu(r: Remote): void {
  const menu = $("remote-menu");
  if (!r.joined) {
    menu.replaceChildren();
    return;
  }
  const apps = r.on ? (r.apps ?? []) : [];
  const status = !r.on ? w("remoteStatusOff") : r.connected ? w("remoteStatusOn") : w("remoteStatusOffline");
  const asking = apps.flatMap((a) => (a.on ? a.devices.filter((d) => !d.approved).map((d) => ({ a, d })) : []));
  const live = apps.flatMap((a) => (a.on ? a.devices.filter((d) => d.connected).map((d) => ({ a, d })) : []));
  const parts: (HTMLElement | null)[] = [
    menuSwitch("on", w("remoteTitle"), status.split(": ").pop() ?? "", r.on === true, (on) => void act("/shell/remote", "PUT", { on })),
    apps.length
      ? h("section", null, h("h3", { text: w("apps") }),
          apps.map((a) => menuSwitch("app:" + a.id, a.name || a.id, a.on ? a.names.join(", ") : w("remoteOff"), a.on,
            (on) => void act("/shell/remote/apps/" + encodeURIComponent(a.id), "PUT", { on }))))
      : null,
    asking.length
      ? h("section", null, h("h3", { text: w("remoteAsking") }),
          asking.map(({ a, d }) => h("div", { class: "remote-menu-device asking" },
            h("span", null, h("strong", { text: nameOf(d), title: d.name }),
              h("span", { class: "muted small", text: (a.name || a.id) + " · " + w("remoteEnterCode") })),
            decide(d))))
      : null,
    live.length
      ? h("section", null, h("h3", { text: w("remoteLive") }),
          live.map(({ a, d }) => h("div", { class: "remote-menu-device" },
            h("span", null, h("strong", null, h("span", { class: "remote-dot", "aria-hidden": "true" }), nameOf(d)),
              h("span", { class: "muted small", text: a.name || a.id })))))
      : null,
    h("p", { class: "error-line", role: "alert", text: error, hidden: !error }),
    h("a", { class: "remote-menu-link", href: "#settings", text: w("remoteMenuSettings"), onclick: () => menu.hidePopover() }),
  ];
  menu.replaceChildren(...parts.filter((p) => p !== null));
}

/** Opens the menu under its sign in the top bar, its right edge with the sign's. */
function placeMenu(): void {
  const at = $("to-remote").getBoundingClientRect();
  const menu = $("remote-menu");
  menu.style.top = `${at.bottom + 8}px`;
  menu.style.right = `${Math.max(8, window.innerWidth - at.right)}px`;
}

/** The top bar's sign of it, as a computer's Wi-Fi: on and connected, connecting, or off; and devices asking to connect. */
function renderStatus(r: Remote): void {
  const pill = $("to-remote");
  pill.hidden = !r.joined;
  if (!r.joined) return;
  const state = !r.on ? "off" : r.connected ? "on" : "connecting";
  const label = state === "off" ? w("remoteStatusOff") : state === "on" ? w("remoteStatusOn") : w("remoteStatusOffline");
  pill.className = "pill icon-only remote-pill " + state;
  pill.title = label;
  pill.setAttribute("aria-label", label);
  const asking = (r.apps ?? []).reduce((n, a) => n + (a.on ? a.devices.filter((d) => !d.approved).length : 0), 0);
  pill.replaceChildren(
    icon(state === "off" ? icons.remoteOff : icons.remote),
    h("span", { class: "badge", "aria-hidden": "true", text: String(asking), hidden: asking === 0 }),
  );
}

function render(r: Remote): void {
  last = r;
  // A code the person is typing stays as it is, and what has the keyboard keeps it, whatever comes.
  const typed = new Map<string, string>();
  for (const el of document.querySelectorAll<HTMLInputElement>("input.remote-confirm")) {
    if (el.value) typed.set(keyOf(el), el.value);
  }
  const active = document.activeElement;
  const focused = active instanceof HTMLInputElement && active.closest("#remote-menu, #remote-apps") ? keyOf(active) : "";
  renderStatus(r);
  renderMenu(r);
  const list = $("remote-apps");
  $("remote-master").hidden = !r.joined;
  if (!r.joined) {
    $("remote-status").textContent = "";
    $("remote-help").textContent = w("remoteNotJoined");
    list.replaceChildren();
    return;
  }
  $("remote-help").textContent = "";
  $("remote-on", HTMLInputElement).checked = r.on === true;
  $("remote-status").textContent = !r.on ? w("remoteSwitchedOff") : r.connected ? w("remoteConnected") : w("remoteOffline");
  const apps = r.on ? (r.apps ?? []) : [];
  for (const [id, c] of shown) if (apps.find((a) => a.id === id)?.code !== c.code) shown.delete(id);
  list.replaceChildren(...apps.map(appBlock));
  for (const el of document.querySelectorAll<HTMLInputElement>("input.remote-confirm")) el.value = typed.get(keyOf(el)) ?? "";
  if (focused) {
    for (const el of document.querySelectorAll<HTMLInputElement>("#remote-menu input, #remote-apps input")) {
      if (keyOf(el) === focused) el.focus();
    }
  }
}

/** Which input this is, in the menu or on the page, as each render makes it anew. */
function keyOf(el: HTMLInputElement): string {
  const where = el.closest("#remote-menu") ? "menu:" : "page:";
  return where + (el.dataset["key"] ?? "device:" + (el.dataset["device"] ?? ""));
}

/** Hears the shell's remote devices while the page shows; again a moment after the stream breaks. */
async function listen(): Promise<void> {
  if (listening || document.visibilityState !== "visible") return;
  const ctl = new AbortController();
  listening = ctl;
  let wait = 1000;
  while (!ctl.signal.aborted) {
    try {
      await stream("/shell/remote/events", {
        signal: ctl.signal,
        onEvent: (ev) => {
          const got = objectOf<Remote>(ev.data);
          if (!got) return;
          wait = 1000;
          showError();
          render({ ...got, apps: listIn<RemoteApp>(got, "apps") });
        },
      });
      if (!last.joined) break; // not joined: one answer, and nothing to hear until the shell starts again
    } catch (err) {
      if (ctl.signal.aborted || errorStatus(err) === 401) break;
      showError(w("remoteError") + errorMessage(err));
    }
    await new Promise((done) => setTimeout(done, wait));
    wait = Math.min(wait * 2, 30000);
  }
  if (listening === ctl) listening = null;
}

/** Its words, its switch, and hearing it while the page shows. */
export function setupRemote(): void {
  $("remote-title").textContent = w("remoteTitle");
  $("remote-on-label").textContent = w("remoteSwitch");
  $("remote-on").addEventListener("change", (e) => void act("/shell/remote", "PUT", { on: (e.target as HTMLInputElement).checked }));
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") void listen();
    else {
      listening?.abort();
      listening = null;
    }
  });
  $("remote-menu").addEventListener("beforetoggle", (e) => {
    if ((e as ToggleEvent).newState === "open") placeMenu();
  });
  setInterval(() => refreshTimes($("remote-apps")), 30000); // "last seen" ages
  void listen();
}
