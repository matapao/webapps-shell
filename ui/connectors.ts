// Connectors in Settings (connectors.go): the person's own and each app's, each with the apps that may use it on their
// behalf; what each app uses and reaches; adding one by its address; and what their own Claude Code and Codex reach,
// added with a click where WebApps can call it. Keys go to the shell and are never shown back.

import { w } from "./words.js";
import { api, errorMessage, listIn, text } from "./api.js";
import { h, clear } from "./dom.js";

const YOURS = "_you";

interface Tool {
  name: string;
}

interface Connector {
  app: string;
  id: string;
  kind: string;
  title?: string;
  url?: string;
  base_url?: string;
  headers: string[];
  enabled: boolean;
  discovering?: boolean;
  tools: Tool[];
  grant?: string;
  signedIn: boolean;
  from?: string;
  apps?: string[];
}

interface AppUse {
  id: string;
  name: string;
  own: string[];
  uses: string[];
  reaches: string[];
  services: string[];
  offers?: string[];
  shares?: string[];
  borrows?: string[];
}

interface Found {
  from: string;
  name: string;
  where?: string;
  url?: string;
  usable: boolean;
  why?: string;
  added: boolean;
}

const FROM: Record<string, Parameters<typeof w>[0]> = {
  "": "connFromHere",
  assistant: "connFromAssistant",
  "claude-code": "connFromClaude",
  codex: "connFromCodex",
};

const WHY: Record<string, Parameters<typeof w>[0]> = { command: "connWhyCommand", sse: "connWhySse", address: "connWhyAddress" };

function hostOf(addr = ""): string {
  try {
    return new URL(addr).host;
  } catch {
    return addr;
  }
}

const nameOf = (c: Connector): string => c.title || c.id;
const path = (c: Connector, action: string): string =>
  "/shell/connectors/" + encodeURIComponent(c.app) + "/" + encodeURIComponent(c.id) + "/" + action;

/** Shows the connectors in root, read now. */
export async function showConnectors(root: HTMLElement): Promise<void> {
  const error = h("p", { class: "error-line", role: "alert", hidden: true });
  const say = (msg: string): void => {
    error.textContent = msg;
    error.hidden = !msg;
  };
  let conns: Connector[] = [];
  let apps: AppUse[] = [];
  try {
    const got = await api("/shell/connectors");
    conns = listIn<Connector>(got, "connectors");
    apps = listIn<AppUse>(got, "apps");
  } catch (err) {
    clear(root);
    root.append(h("p", { class: "error-line", role: "alert", text: w("connError") + errorMessage(err) }));
    return;
  }
  const appName = (id: string): string => apps.find((a) => a.id === id)?.name ?? id;
  const again = (): void => void showConnectors(root);
  /** Runs a change, then shows them all again; its failure said. */
  const change = (run: () => Promise<unknown>): void => {
    say("");
    void run().then(again, (err: unknown) => say(w("connError") + errorMessage(err)));
  };

  /** One connector: what it is, where it came from, on or off, its key or sign-in, and the apps that may use it. */
  function row(c: Connector): HTMLElement {
    const mine = c.app === YOURS;
    const source = mine ? w(FROM[c.from ?? ""] ?? "connFromHere") : w("connOwnBy", appName(c.app));
    let state = w("connOff");
    if (c.enabled) state = c.discovering ? w("connFinding") : w("connTools", String(c.tools.length));
    const on = h("input", { type: "checkbox", role: "switch", checked: c.enabled, "aria-label": nameOf(c) });
    on.addEventListener("change", () => change(() => api(path(c, on.checked ? "enable" : "disable"), { method: "POST" })));
    const others = apps.filter((a) => a.id !== c.app);
    const allowed = new Set(c.apps ?? []);
    const chips = others.length
      ? h("span", { class: "conn-chips" }, others.map((a) =>
          h("button", {
            type: "button", class: "conn-chip", "aria-pressed": String(allowed.has(a.id)), text: a.name,
            onclick: () => {
              if (allowed.has(a.id)) allowed.delete(a.id);
              else allowed.add(a.id);
              change(() => api(path(c, "apps"), { method: "POST", body: { apps: [...allowed] } }));
            },
          })))
      : h("span", { class: "muted small", text: w("connNoOtherApps") });
    const actions = h("div", { class: "conn-actions" });
    if (c.grant && !c.signedIn) {
      actions.append(h("button", { type: "button", class: "button", text: w("connSignIn"), onclick: () => {
        void api(path(c, "signin"), { method: "POST" }).then((got) => {
          const u = got && typeof got === "object" ? text((got as Record<string, unknown>).url) : "";
          if (u) window.open(u, "_blank", "noopener");
        }, (err: unknown) => say(w("connError") + errorMessage(err)));
      } }));
    }
    if (mine && !c.grant) {
      const key = h("input", { type: "password", class: "conn-key", autocomplete: "off", placeholder: w("connKey"), hidden: true });
      const save = h("button", { type: "button", class: "button", text: w("connSaveKey"), hidden: true,
        onclick: () => change(() => api(path(c, "key"), { method: "POST", body: { key: key.value } })) });
      const open = h("button", { type: "button", class: "button", text: w("connSetKey"), onclick: () => {
        open.hidden = true;
        key.hidden = false;
        save.hidden = false;
        key.focus();
      } });
      actions.append(open, key, save);
    }
    if (mine) {
      actions.append(h("button", { type: "button", class: "button", text: w("connRemove"), onclick: () => {
        if (confirm(w("connRemoveAsk", nameOf(c)))) change(() => api(path(c, "remove"), { method: "POST" }));
      } }));
    }
    return h("li", { class: "conn-row" },
      h("label", { class: "switch-row" }, on,
        h("span", {},
          h("strong", { text: nameOf(c) }),
          h("span", { class: "muted small", text: [c.kind === "mcp" ? w("connMcp") : w("connApi"), hostOf(c.url || c.base_url), source, state].filter(Boolean).join(" · ") }))),
      h("div", { class: "conn-use" }, h("span", { class: "muted small", text: w("connMayUse") }), chips),
      actions.childElementCount ? actions : null);
  }

  const yours = conns.filter((c) => c.app === YOURS);
  const theirs = conns.filter((c) => c.app !== YOURS);
  const titleOf = (key: string): string => {
    const [owner, ...rest] = key.split(".");
    const c = conns.find((x) => x.app === owner && x.id === rest.join("."));
    return c ? nameOf(c) : key;
  };

  // Adding one by its address, with its key.
  const name = h("input", { type: "text", id: "conn-name", autocomplete: "off" });
  const address = h("input", { type: "url", id: "conn-address", autocomplete: "off", spellcheck: "false", placeholder: "https://…" });
  const key = h("input", { type: "password", id: "conn-key", autocomplete: "off" });
  const add = h("form", { class: "conn-add" },
    h("label", { for: "conn-name", text: w("connName") }), name,
    h("label", { for: "conn-address", text: w("connAddress") }), address,
    h("label", { for: "conn-key", text: w("connKey") }), key,
    h("span", {}, h("button", { type: "submit", class: "button", text: w("connAddIt") })));
  add.addEventListener("submit", (e) => {
    e.preventDefault();
    if (!address.value.trim()) return;
    change(() => api("/shell/connectors", { method: "POST", body: { title: name.value, url: address.value, key: key.value } }));
  });

  const agents = h("ul", { class: "conn-list" }, h("li", { class: "muted small", text: w("connAgentsLooking") }));
  void api("/shell/connectors/found").then((got) => {
    const list = listIn<Found>(got, "found");
    clear(agents);
    if (!list.length) agents.append(h("li", { class: "muted small", text: w("connAgentsNone") }));
    for (const f of list) {
      const where = f.where ? w("connInFolder", f.where.split(/[\\/]/).pop() ?? f.where) : "";
      agents.append(h("li", { class: "conn-row conn-found" },
        h("span", {},
          h("strong", { text: f.name }),
          h("span", { class: "muted small", text: [w(FROM[f.from] ?? "connFromHere"), where, hostOf(f.url)].filter(Boolean).join(" · ") }),
          f.usable ? null : h("span", { class: "muted small", text: w(WHY[f.why ?? ""] ?? "connWhyCommand") })),
        f.usable
          ? h("button", { type: "button", class: "button" + (f.added ? "" : " primary"), disabled: f.added, text: w(f.added ? "addAdded" : "connAddIt"),
              onclick: () => change(() => api("/shell/connectors", { method: "POST", body: { from: f.from, name: f.name, where: f.where ?? "" } })) })
          : null));
    }
  }, (err: unknown) => {
    clear(agents);
    agents.append(h("li", { class: "error-line", text: w("connError") + errorMessage(err) }));
  });

  // Each app: the connectors it uses, and what it reaches of its own.
  const byApp = h("ul", { class: "conn-list" }, apps.map((a) => {
    const uses = [...a.own.map((id) => titleOf(a.id + "." + id)), ...a.uses.map(titleOf)];
    const line = (label: string, items: string[]): HTMLElement | null =>
      items.length ? h("span", { class: "muted small", text: label + ": " + items.join(", ") }) : null;
    const borrows = (a.borrows ?? []).map(appName);
    const lines = [line(w("connUses"), uses), line(w("connBorrows"), borrows), line(w("connBrings"), a.services),
      line(w("connPageReaches"), a.reaches), line(w("connOffers"), a.offers ?? [])].filter((x) => x !== null);
    // What it offers agents: the other apps the person lets use it.
    let sharing: HTMLElement | null = null;
    if (a.offers?.length) {
      const shared = new Set(a.shares ?? []);
      const others = apps.filter((o) => o.id !== a.id);
      sharing = h("div", { class: "conn-use" }, h("span", { class: "muted small", text: w("connMayUse") }),
        others.length
          ? h("span", { class: "conn-chips" }, others.map((o) =>
              h("button", { type: "button", class: "conn-chip", "aria-pressed": String(shared.has(o.id)), text: o.name, onclick: () => {
                if (shared.has(o.id)) shared.delete(o.id);
                else shared.add(o.id);
                change(() => api("/shell/apps/" + encodeURIComponent(a.id) + "/shares", { method: "POST", body: { apps: [...shared] } }));
              } })))
          : h("span", { class: "muted small", text: w("connNoOtherApps") }));
    }
    return h("li", { class: "conn-row conn-app" }, h("strong", { text: a.name }),
      lines.length ? h("span", { class: "conn-lines" }, lines) : h("span", { class: "muted small", text: w("connNothing") }), sharing);
  }));

  root.replaceChildren(h("div", { class: "conn-body" },
    h("p", { class: "muted", text: w("connIntro") }), error,
    h("h3", { text: w("connYours") }),
    yours.length ? h("ul", { class: "conn-list" }, yours.map(row)) : h("p", { class: "muted small", text: w("connYoursNone") }),
    theirs.length ? h("h3", { text: w("connAppsOwn") }) : null,
    theirs.length ? h("ul", { class: "conn-list" }, theirs.map(row)) : null,
    h("h3", { text: w("connAdd") }), add, h("p", { class: "muted small", text: w("connWebApi") }),
    h("h3", { text: w("connAgents") }), agents, h("p", { class: "muted small", text: w("connClaudeAi") }),
    apps.length ? h("h3", { text: w("connByApp") }) : null,
    apps.length ? byApp : null,
  ));
}
