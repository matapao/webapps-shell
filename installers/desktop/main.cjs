"use strict";

// One desktop shell. The installed Go helper owns the profile, credentials,
// background work, app origins and installation review in both editions.
const { app, BrowserWindow, dialog, Menu, session, shell } = require("electron");
const { execFile } = require("node:child_process");
const path = require("node:path");
const { promisify } = require("node:util");
const { launchURL, offer, externalURL, localURL } = require("./policy.cjs");

const mac = process.platform === "darwin";
// The shell can rename its enclosing .app while this window is running.
// Keep a handle on the original Helpers directory through that rename.
if (mac) process.chdir(path.resolve(process.resourcesPath, "../Helpers"));
const helper = mac ? "./webapps-shell" : path.resolve(process.resourcesPath, "../../webapps-shell.exe");
const invoke = promisify(execFile);
const flags = [];
const data = process.env.WEBAPPS_DESKTOP_DATA;
const addr = process.env.WEBAPPS_DESKTOP_ADDR;
if (data !== undefined || addr !== undefined) {
  // An alternate profile must have its own listener and Chromium storage.
  if (!data || !path.isAbsolute(data) || (!mac && !/^[a-z]:[\\/][^:]*$/i.test(data)) || !/^127\.0\.0\.1:[1-9]\d{0,4}$/.test(addr) ||
      !URL.canParse("http://" + addr)) throw new Error("Invalid WebApps profile");
  app.setPath("userData", path.join(data, "desktop"));
  flags.push("-data", data, "-addr", addr);
}
// A file or protocol activation cannot enable an inspector. Local test
// automation has a separate data directory and never uses the default port.
const forbidden = ["no-sandbox", "disable-web-security", "disable-site-isolation-trials", "allow-file-access-from-files",
  "ignore-certificate-errors", "proxy-server", "proxy-pac-url", "remote-debugging-pipe", "remote-debugging-address"];
if (!data || addr === "127.0.0.1:8099") forbidden.push("remote-debugging-port");
if (forbidden.some(flag => app.commandLine.hasSwitch(flag))) app.exit(1);

// Only the Go launcher may receive a configured owner credential.
const approver = process.env.WEBAPPS_SHELL_APPROVER_TOKEN;
delete process.env.WEBAPPS_SHELL_APPROVER_TOKEN;
delete process.env.NODE_OPTIONS;
delete process.env.ELECTRON_RUN_AS_NODE;

const origin = "http://" + (addr || "127.0.0.1:8099");
const preferences = {
  sandbox: true, contextIsolation: true, nodeIntegration: false, webviewTag: false,
  webSecurity: true, navigateOnDragDrop: false, devTools: false,
};
app.enableSandbox();
app.commandLine.appendSwitch("disable-background-networking");

const label = (en, nb, nn = nb) => {
  const lang = app.getLocale().split("-")[0];
  if (lang === "nn") return nn;
  return lang === "nb" || lang === "no" ? nb : en;
};
const windows = new Set();
const deny = () => ({ action: "deny" });
let asking = false;

async function outside(parent, raw) {
  const url = externalURL(raw);
  if (!url || asking || parent.isDestroyed()) return;
  asking = true;
  try {
    const { response } = await dialog.showMessageBox(parent, {
      message: label("Open in the default browser?", "Åpne i standardnettleseren?", "Opne i standardnettlesaren?"),
      detail: new URL(url).hostname,
      buttons: [label("Cancel", "Avbryt"), label("Open", "Åpne", "Opne")],
      defaultId: 0, cancelId: 0, noLink: true,
    });
    if (response === 1 && !parent.isDestroyed()) await shell.openExternal(url);
  } catch {
    dialog.showErrorBox("WebApps", label("The browser could not open.", "Kunne ikke åpne nettleseren.", "Klarte ikkje å opne nettlesaren."));
  } finally {
    asking = false;
  }
}

function secureSession(s) {
  // No page, including the app iframes, can reach an arbitrary website here.
  s.webRequest.onBeforeRequest(({ url, resourceType }, done) => {
    const main = resourceType === "mainFrame";
    const allowed = url === "about:blank" || (main ? url.split("#")[0] === origin + "/" :
      localURL(url, origin) || url.startsWith("data:") || url.startsWith("blob:"));
    done({ cancel: !allowed });
  });
  const permitted = (permission, address) =>
    ["fullscreen", "pointerLock", "clipboard-sanitized-write"].includes(permission) && localURL(address, origin);
  s.setPermissionCheckHandler((_wc, permission, address) => permitted(permission, address));
  s.setPermissionRequestHandler((_wc, permission, respond, details) => respond(permitted(permission, details.requestingUrl)));
  s.setDisplayMediaRequestHandler((_request, respond) => respond({}));
}

function protect(win) {
  const wc = win.webContents;
  wc.on("will-navigate", event => event.preventDefault());
  wc.on("will-redirect", event => { if (event.isMainFrame) event.preventDefault(); });
  wc.on("will-attach-webview", event => event.preventDefault());
  // A page can open an empty tab in the user's click before Go has issued
  // the sign-in URL. Catch the first navigation without loading the provider.
  let pending;
  wc.setWindowOpenHandler(({ url }) => {
    // Ctrl/Cmd-click on a home tile gets its own ticket. Never forward an
    // arbitrary fragment from a popup into a privileged shell window.
    const home = origin + "/";
    if (url.startsWith(home + "#app=") && [home, home + "#"].includes(wc.getURL()) &&
        wc.mainFrame.frames.length === 0) {
      const id = url.slice(home.length + 5);
      if (/^[a-z0-9][a-z0-9-]{0,62}$/.test(id)) launch({ app: id });
      return deny();
    }
    if (url !== "about:blank") {
      void outside(win, url);
      return deny();
    }
    if (pending && !pending.isDestroyed()) return deny();
    return { action: "allow", overrideBrowserWindowOptions: { show: false, parent: win, webPreferences: preferences } };
  });
  wc.on("did-create-window", tab => {
    pending = tab;
    const expire = setTimeout(() => tab.destroy(), 30000);
    tab.once("closed", () => clearTimeout(expire));
    tab.webContents.setWindowOpenHandler(deny);
    tab.webContents.on("will-navigate", event => {
      event.preventDefault();
      void outside(win, event.url);
      setImmediate(() => { if (!tab.isDestroyed()) tab.destroy(); });
    });
  });
}

async function open(target, browser = false) {
  const args = ["open", ...flags];
  if (!browser) args.push("-desktop");
  if (target?.app) args.push("-app", target.app);
  else if (target) args.push("--", target);
  const env = approver ? { ...process.env, WEBAPPS_SHELL_APPROVER_TOKEN: approver } : process.env;
  const { stdout } = await invoke(helper, args, { env, windowsHide: true, timeout: 45000, maxBuffer: 256 * 1024 });
  if (browser) return;
  const url = launchURL(stdout, origin);
  if (!url) throw new Error("Invalid launch response");
  const win = new BrowserWindow({
    width: 1220, height: 820, minWidth: 380, minHeight: 400,
    title: "WebApps", show: false, webPreferences: preferences,
    ...(mac ? {} : { icon: path.resolve(process.resourcesPath, "../../icon.ico") }),
  });
  windows.add(win);
  win.once("closed", () => windows.delete(win));
  protect(win);
  try {
    await win.loadURL(url);
    win.show();
  } catch (err) {
    if (!win.isDestroyed()) win.destroy();
    throw err;
  }
}

// Serialise first launches so only one helper starts a new profile.
let work = Promise.resolve();
let opening = 0;
function launch(target, browser = false) {
  opening++;
  work = work.then(() => open(target, browser)).catch(() => {
    // execFile errors include arguments and loadURL errors include the ticket.
    dialog.showErrorBox("WebApps", label("Could not open WebApps. Close other copies and try again.",
      "Kunne ikke åpne WebApps. Lukk andre kopier og prøv igjen.", "Klarte ikkje å opne WebApps. Lukk andre kopiar og prøv igjen."));
    if (!windows.size && opening === 1) app.quit();
  }).finally(() => { opening--; });
}

function menu() {
  const navigate = (op) => (_item, win) => {
    if (windows.has(win)) op(win.webContents.navigationHistory);
  };
  Menu.setApplicationMenu(Menu.buildFromTemplate([
    ...(mac ? [{ role: "appMenu" }] : []),
    { label: label("File", "Fil"), submenu: [
      { label: label("New Window", "Nytt vindu", "Nytt vindauge"), accelerator: "CmdOrCtrl+N", click: () => launch() },
      { label: label("Open in Browser", "Åpne i nettleser", "Opne i nettlesar"), accelerator: "CmdOrCtrl+Shift+B", click: () => launch(null, true) },
      { type: "separator" }, { role: mac ? "close" : "quit" },
    ] },
    { role: "editMenu" },
    { label: label("View", "Vis"), submenu: [
      { label: label("Back", "Tilbake"), accelerator: mac ? "Cmd+[" : "Alt+Left", click: navigate(h => { if (h.canGoBack()) h.goBack(); }) },
      { label: label("Forward", "Frem", "Fram"), accelerator: mac ? "Cmd+]" : "Alt+Right", click: navigate(h => { if (h.canGoForward()) h.goForward(); }) },
      { type: "separator" }, { role: "reload" }, { role: "resetZoom" }, { role: "zoomIn" }, { role: "zoomOut" }, { role: "togglefullscreen" },
    ] },
    { role: "windowMenu" },
  ]));
}

const first = offer(process.argv.at(-1));
const pending = [];
function activate(target) {
  if (!app.isReady()) return pending.push(target);
  const win = windows.values().next().value;
  if (target || (!win && !opening)) return launch(target);
  if (!win) return;
  if (win.isMinimized()) win.restore();
  win.show();
  win.focus();
}
if (!app.requestSingleInstanceLock({ target: first })) {
  app.quit();
} else {
  for (const event of ["open-file", "open-url"]) {
    app.on(event, (e, input) => {
      e.preventDefault();
      const target = offer(input);
      if (target) activate(target);
    });
  }
  app.on("second-instance", (_event, _args, _cwd, data) => activate(offer(data?.target)));
  app.on("window-all-closed", () => app.quit());
  app.whenReady().then(() => {
    secureSession(session.defaultSession);
    menu();
    if (pending.length) pending.forEach(target => launch(target));
    else launch(first);
    app.on("activate", () => activate(null));
  });
}
