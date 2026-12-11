// Remote devices, in the settings: per app, whether devices anywhere may reach
// it (through the hub), a one-time code to add one (shown here alone, as a QR
// and as letters), and the devices that used one: waiting for the person's
// approval, or approved, each removable.

import { api, errorMessage, listIn, objectOf } from "./api.js";
import { byId as $, clear, h, timeEl } from "./dom.js";
import { w } from "./words.js";

interface Device {
  id: string;
  name: string;
  added: string;
  seen?: string;
  approved: boolean;
  pq: boolean;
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
let timer = 0;
let busy = false;
let sig = "";

/** Short words for a browser's user agent: its device and browser. */
function deviceLabel(ua: string): string {
  const device = /iPhone/.test(ua) ? "iPhone" : /iPad/.test(ua) ? "iPad" : /Android/.test(ua) ? "Android"
    : /Macintosh/.test(ua) ? "Mac" : /Windows/.test(ua) ? "Windows" : /Linux/.test(ua) ? "Linux" : "";
  const browser = /Edg\//.test(ua) ? "Edge" : /Firefox\/|FxiOS/.test(ua) ? "Firefox" : /Chrome\/|CriOS/.test(ua) ? "Chrome"
    : /Safari\//.test(ua) ? "Safari" : "";
  return [device, browser].filter(Boolean).join(", ") || ua.slice(0, 60) || w("remoteUnknown");
}

/** The error line: its words, or hidden. */
function showError(text = ""): void {
  $("remote-error").textContent = text;
  $("remote-error").hidden = !text;
}

async function act(path: string, method: string, body?: unknown): Promise<void> {
  try {
    await api(path, { method, body });
    showError();
  } catch (err) {
    showError(errorMessage(err));
  }
  sig = ""; // drawn again as the shell has it, a switch the person flipped too
  await poll(true);
}

async function addDevice(app: string): Promise<void> {
  try {
    const c = objectOf<Code>(await api("/shell/remote/apps/" + encodeURIComponent(app) + "/code", { method: "POST" }));
    if (c) shown.set(app, c);
    showError();
  } catch (err) {
    showError(errorMessage(err));
  }
  await poll(true);
}

function deviceRow(d: Device): HTMLElement {
  return h(
    "li",
    { class: "remote-device" + (!d.approved ? " waiting" : d.seen ? "" : " unseen") },
    h(
      "span",
      { class: "remote-device-text" },
      h("strong", { text: deviceLabel(d.name), title: d.name }),
      h(
        "span",
        { class: "muted small" },
        !d.approved ? w("remoteWaiting")
          : d.seen ? [w("remoteSeen"), " ", timeEl(d.seen), " · ", d.pq ? w("remotePQ") : w("remoteClassic")]
          : w("remoteNotSeen"),
      ),
    ),
    h(
      "span",
      { class: "remote-device-actions" },
      d.approved ? null : h("button", { type: "button", class: "button primary", text: w("remoteApprove"),
        onclick: () => void act("/shell/remote/devices/" + encodeURIComponent(d.id) + "/approve", "POST") }),
      h("button", { type: "button", class: "button", text: w("remoteRemove"),
        onclick: () => void act("/shell/remote/devices/" + encodeURIComponent(d.id), "DELETE") }),
    ),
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
      h("input", { type: "checkbox", checked: a.on,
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

function render(r: Remote): void {
  const list = $("remote-apps");
  $("remote-help").textContent = !r.joined ? w("remoteNotJoined") : r.connected ? w("remoteHelp") : w("remoteOffline");
  if (!r.joined) {
    clear(list);
    sig = "";
    return;
  }
  const apps = r.apps ?? [];
  for (const [id, c] of shown) if (apps.find((a) => a.id === id)?.code !== c.code) shown.delete(id);
  const now = JSON.stringify([apps, [...shown.keys()]]);
  if (now === sig) return;
  sig = now;
  list.replaceChildren(...apps.map(appBlock));
}

/** Whether something may change soon: a code shown, a device waiting, or one approved and not seen yet. */
function eager(): boolean {
  return shown.size > 0 || $("remote-apps").querySelector(".remote-device.waiting, .remote-device.unseen") !== null;
}

/** Reads the remote devices again; while the settings show, every 3 s while something may change soon (eager), else every 15 s. */
export async function poll(now = false): Promise<void> {
  clearTimeout(timer);
  if ($("settings").hidden || document.visibilityState !== "visible") return;
  if (!busy || now) {
    busy = true;
    try {
      const got = objectOf<Remote>(await api("/shell/remote"));
      if (got) render({ ...got, apps: listIn<RemoteApp>(got, "apps") });
    } catch (err) {
      showError(w("remoteError") + errorMessage(err));
    } finally {
      busy = false;
    }
  }
  timer = setTimeout(() => void poll(), eager() ? 3000 : 15000);
}

/** Its words, once. */
export function setupRemote(): void {
  $("remote-title").textContent = w("remoteTitle");
}
