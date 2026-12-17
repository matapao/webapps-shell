// Connectors in Settings (connectors.go): the person's own and each app's, each with the apps that may use it on their
// behalf; what each app uses and reaches; adding one by its address; and what their own Claude Code and Codex reach,
// added with a click where WebApps can call it. Keys go to the shell and are never shown back.

import { w } from "./words.js";
import { api, errorMessage, installationsOf, isRecord, listIn, text } from "./api.js";
import { h, grantButtons, hostOf, type AppIdentity } from "./dom.js";

const YOURS = "_you";

interface Tool {
  name: string;
}

interface Connector {
  app: string;
  id: string;
  revision: number;
  kind: string;
  title?: string;
  url?: string;
  base_url?: string;
  headers: string[];
  enabled: boolean;
  discovering?: boolean;
  discoveryFailed?: boolean;
  tools: Tool[];
  grant?: string;
  signedIn: boolean;
  from?: string;
  apps?: string[];
}

interface AppUse extends AppIdentity {
  own: string[];
  uses: string[];
  reaches: string[];
  services: string[];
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

const nameOf = (c: Connector): string => c.title || c.id;
const path = (c: Connector, action: string): string =>
  "/shell/connectors/" + encodeURIComponent(c.app) + "/" + encodeURIComponent(c.id) + "/" + action;

const showing = new WeakMap<HTMLElement, object>();
const saving = new WeakSet<HTMLElement>();

/** Shows the connectors in root, read now. */
export async function showConnectors(root: HTMLElement, message = ""): Promise<void> {
  const view = {};
  showing.set(root, view);
  const error = h("p", { class: "error-line", role: "alert", text: message, hidden: !message });
  let conns: Connector[] = [];
  let apps: AppUse[] = [];
  try {
    const got = await api("/shell/connectors");
    if (showing.get(root) !== view) return;
    conns = listIn<Connector>(got, "connectors");
    apps = listIn<AppUse>(got, "apps");
  } catch (err) {
    if (showing.get(root) !== view) return;
    root.replaceChildren();
    root.append(error, h("p", { class: "error-line", role: "alert", text: w("connError") + errorMessage(err) }));
    return;
  }
  const appName = (id: string): string => apps.find((a) => a.id === id)?.name ?? id;
  /** Keep one change in flight, then replace every control with confirmed state, even on failure. */
  const change = (run: () => Promise<unknown>, refresh = true): void => {
    if (saving.has(root) || showing.get(root) !== view) return;
    const active = root.contains(document.activeElement) ? document.activeElement : null;
    const row = active?.closest<HTMLElement>(".conn-row")?.dataset.row;
    const grant = active instanceof HTMLElement ? active.dataset.grant : undefined;
    saving.add(root);
    root.inert = true;
    error.hidden = true;
    void run().then(() => refresh ? showConnectors(root) : undefined,
      (err: unknown) => showConnectors(root, w("connError") + errorMessage(err))).finally(() => {
        root.inert = false;
        saving.delete(root);
        // Rebuild from confirmed data, then return to the same grant, even if rows moved.
        if (!active || (document.activeElement !== document.body && document.activeElement !== active)) return;
        const current = row ? [...root.querySelectorAll<HTMLElement>(".conn-row")].find(el => el.dataset.row === row) : null;
        const chip = grant && current ? [...current.querySelectorAll<HTMLElement>(".conn-chip")].find(el => el.dataset.grant === grant) : null;
        const fallback = active.closest(".conn-add") ? "#conn-name" : active.closest(".conn-found") ? "#conn-agents" : "h3";
        const target = root.querySelector<HTMLElement>(".error-line:not([hidden])") ?? chip
          ?? current?.querySelector<HTMLElement>(refresh ? "input[role=switch]" : ".conn-actions a")
          ?? root.querySelector<HTMLElement>(fallback);
        if (target) {
          if (target.matches("h3, p")) target.tabIndex = -1;
          target.focus();
        }
      });
  };

  function grants(c: Connector): HTMLElement {
    const others = apps.filter((a) => a.id !== c.app);
    if (!others.length) return h("span", { class: "muted small", text: w("connNoOtherApps") });
    const expected = c.apps ?? [];
    const chips = grantButtons(others, expected, (next) => {
      const installations = installationsOf(others, next);
      change(() => post(c, "apps", { apps: next, expected, installations }));
    });
    chips.querySelectorAll("button").forEach((chip, i) => {
      const app = others[i];
      if (app) chip.dataset.grant = JSON.stringify([app.id, app.installation]);
    });
    return chips;
  }

  function post(c: Connector, action: string, fields = {}): Promise<unknown> {
    return api(path(c, action), { method: "POST", body: { ...fields, revision: c.revision } });
  }

  /** One connector: what it is, where it came from, on or off, its key or sign-in, and the apps that may use it. */
  function row(c: Connector): HTMLElement {
    const mine = c.app === YOURS;
    const source = mine ? w(FROM[c.from ?? ""] ?? "connFromHere") : w("connOwnBy", appName(c.app));
    let state = w("connOff");
    if (c.enabled) state = c.discovering ? w("connFinding") : w("connTools", String(c.tools.length));
    const on = h("input", { type: "checkbox", role: "switch", checked: c.enabled, "aria-label": nameOf(c) });
    on.addEventListener("change", () => {
      const action = on.checked ? "enable" : "disable";
      on.checked = c.enabled;
      change(() => post(c, action));
    });
    const chips = grants(c);
    const actions = h("div", { class: "conn-actions" });
    if (c.enabled && c.discoveryFailed && !c.discovering) {
      actions.append(h("button", { type: "button", class: "button", text: w("retry"),
        onclick: () => change(() => post(c, "rediscover")) }));
    }
    if (c.grant === "code" && !c.signedIn) {
      const signIn = h("button", { type: "button", class: "button", text: w("connSignIn"), onclick: () => {
        change(async () => {
          const got = await post(c, "signin");
          const url = isRecord(got) ? text(got.url) : "";
          if (!/^https?:\/\//i.test(url)) throw new Error(w("connWhyAddress"));
          if (showing.get(root) !== view) return;
          // A delayed popup can be blocked. Keep the same sign-in available without starting a second one.
          signIn.replaceWith(h("a", { class: "button", href: url, target: "_blank", rel: "noopener noreferrer", text: w("connSignIn") }));
          window.open(url, "_blank", "noopener,noreferrer");
        }, false);
      } });
      actions.append(signIn);
    }
    if (mine && !c.grant) {
      const key = h("input", { type: "password", class: "conn-key", autocomplete: "off", placeholder: w("connKey"),
        "aria-label": w("connKey") + " · " + nameOf(c), hidden: true });
      const save = h("button", { type: "button", class: "button", text: w("connSaveKey"), hidden: true,
        onclick: () => change(() => post(c, "key", { key: key.value })) });
      const open = h("button", { type: "button", class: "button", text: w("connSetKey"), onclick: () => {
        open.hidden = true;
        key.hidden = false;
        save.hidden = false;
        key.focus();
      } });
      actions.append(open, key, save);
    }
    if (mine) {
      actions.append(h("button", { type: "button", class: "button", text: w("connRemove"), "aria-label": w("connRemove") + " " + nameOf(c), onclick: () => {
        if (confirm(w("connRemoveAsk", nameOf(c)))) change(() => post(c, "remove"));
      } }));
    }
    return h("li", { class: "conn-row", dataset: { row: JSON.stringify([c.app, c.id]) } },
      h("label", { class: "switch-row" }, on,
        h("span", {},
          h("strong", { text: nameOf(c) }),
          h("span", { class: "muted small", text: [c.kind === "mcp" ? w("connMcp") : w("connApi"), hostOf(c.url || c.base_url), source, state].filter(Boolean).join(" · ") }))),
      h("div", { class: "conn-use", role: "group", "aria-label": nameOf(c) + " · " + w("connMayUse") },
        h("span", { class: "muted small", text: w("connMayUse") }), chips),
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
    agents.replaceChildren();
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
              "aria-label": w(f.added ? "addAdded" : "connAddIt") + " " + f.name,
              onclick: () => change(() => api("/shell/connectors", { method: "POST", body: { from: f.from, name: f.name, where: f.where ?? "" } })) })
          : null));
    }
  }, (err: unknown) => {
    agents.replaceChildren();
    agents.append(h("li", { class: "error-line", text: w("connError") + errorMessage(err) }));
  });

  // Each app: the connectors it uses, and what it reaches of its own.
  const byApp = h("ul", { class: "conn-list" }, apps.map((a) => {
    const uses = [...a.own.map((id) => titleOf(a.id + "." + id)), ...a.uses.map(titleOf)];
    const line = (label: string, items: string[]): HTMLElement | null =>
      items.length ? h("span", { class: "muted small", text: label + ": " + items.join(", ") }) : null;
    const lines = [line(w("connUses"), uses), line(w("connBrings"), a.services), line(w("connPageReaches"), a.reaches)]
      .filter((x) => x !== null);
    return h("li", { class: "conn-row conn-app" }, h("strong", { text: a.name }),
      lines.length ? h("span", { class: "conn-lines" }, lines) : h("span", { class: "muted small", text: w("connNothing") }));
  }));

  root.replaceChildren(h("div", { class: "conn-body" },
    h("p", { class: "muted", text: w("connIntro") }), error,
    h("h3", { text: w("connYours") }),
    yours.length ? h("ul", { class: "conn-list" }, yours.map(row)) : h("p", { class: "muted small", text: w("connYoursNone") }),
    theirs.length ? h("h3", { text: w("connAppsOwn") }) : null,
    theirs.length ? h("ul", { class: "conn-list" }, theirs.map(row)) : null,
    h("h3", { text: w("connAdd") }), add, h("p", { class: "muted small", text: w("connWebApi") }),
    h("h3", { id: "conn-agents", text: w("connAgents") }), agents, h("p", { class: "muted small", text: w("connClaudeAi") }),
    apps.length ? h("h3", { text: w("connByApp") }) : null,
    apps.length ? byApp : null,
  ));
}
