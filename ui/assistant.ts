// What the assistant (the person's own Claude Code or Codex, in the panel over the home) may do in this window, as
// functions of its turns: each something the person can do here by hand. It shows apps, alone or side by side;
// saves apps together as a tile on the home, or removes one; renames the computer; shows a code to add a device;
// shows the tour. What isn't here it never does: approve or forget a device, switch how devices reach the computer,
// sign in, or touch keys. On a device, it renames nothing and adds no device either: those are the computer's. Making and changing apps are the shell's own tools of its turns (apptools.go). The
// descriptions are the agent's, in English, whatever the page's language.

import type { AppIdentity } from "./dom.js";
import type { PageFunction } from "./chat.js";
import { CREATOR, LAYOUTS, MAX_PANES, makeOf, sizesFor, viewOf, type Layout, type View } from "./layout.js";

/** Apps saved together on the home, by a name (views.go). */
export interface SavedView {
  id: string;
  name: string;
  /** The address fragment that shows them, without its #. */
  view: string;
}

/** What the window lends the assistant's functions. */
interface AssistantHost {
  apps: () => readonly AppIdentity[];
  loadApps: () => Promise<void>;
  views: () => readonly SavedView[];
  current: () => View;
  go: (v: View) => void;
  saveView: (name: string, v: View) => Promise<void>;
  removeView: (id: string) => Promise<void>;
  /** Renames the computer: the name it has now, or an error. This computer's alone: not on a device. */
  rename?: (name: string) => Promise<string>;
  /** Shows a code for a device that opens apps (never one that changes them). This computer's alone. */
  addDevice?: (scope: { all: boolean; apps: string[] }) => Promise<void>;
  tour: () => void;
}

const LAYOUT_WORDS: Record<Layout, string> = {
  cols: "side by side",
  rows: "stacked",
  grid: "in a grid",
  main: "one large beside a column",
};

const appsProp = {
  type: "array",
  items: { type: "string" },
  minItems: 1,
  maxItems: MAX_PANES,
  description: "Apps' ids, as list_apps gives them: one, or up to " + MAX_PANES + " to show together",
};
const layoutProp = {
  type: "string",
  enum: [...LAYOUTS],
  description: "For several apps: cols (side by side, the default), rows (stacked), grid (2 by 2), main (one large beside a column)",
};
const nameProp = (what: string): Record<string, unknown> => ({ type: "string", description: what });

export function assistantFunctions(host: AssistantHost): PageFunction[] {
  const textOf = (v: unknown): string => (typeof v === "string" ? v.trim() : "");
  const idsOf = (v: unknown): string[] => (Array.isArray(v) ? [...new Set(v.filter((x): x is string => typeof x === "string"))] : []);
  const { rename, addDevice } = host;
  const editing = (v: View): boolean => v.kind === "panes" && v.panes.some((k) => k === CREATOR || makeOf(k));
  // An earlier reply can arrive after the person has moved into an editor.
  const checkWindow = (): void => {
    if (editing(host.current())) throw new Error("Creator is open. Leave the current workspace in place.");
  };
  const unknown = (id: string): boolean => !host.apps().some((a) => a.id === id);
  const checkApps = (ids: string[]): void => {
    const missing = ids.filter(unknown);
    if (missing.length) throw new Error("No app has the id " + missing.join(", ") + ". list_apps gives the ids.");
  };

  /** The apps named, each installed, as a view: one alone, or several in a layout. */
  const viewFor = async (args: Record<string, unknown>, save = false): Promise<View> => {
    if (Object.keys(args).some(k => k !== "apps" && k !== "layout" && !(save && k === "name"))) {
      throw new Error(save ? "Give only a name, apps and layout." : "show_apps accepts only apps and layout in this window.");
    }
    const { apps, layout } = args;
    if (layout !== undefined && !LAYOUTS.some(l => l === layout)) throw new Error("Choose a layout from " + LAYOUTS.join(", ") + ".");
    const ids = idsOf(apps);
    if (!Array.isArray(apps) || ids.length !== apps.length) throw new Error("Give distinct app ids.");
    if (ids.length < 1 || ids.length > MAX_PANES) throw new Error("Give one app, or up to " + MAX_PANES + ".");
    // The same turn may have installed an app since the home last refreshed.
    if (ids.some(unknown)) await host.loadApps();
    checkApps(ids);
    if (ids.length === 1) return { kind: "panes", layout: "cols", panes: ids, sizes: [100] };
    const l: Layout = LAYOUTS.find((x) => x === layout) ?? "cols";
    return { kind: "panes", layout: l, panes: ids, sizes: sizesFor(l, ids.length, []) };
  };
  const describe = (v: View): string => {
    if (v.kind !== "panes") return "";
    const names = v.panes.map((id) => host.apps().find((a) => a.id === id)?.name ?? id);
    return names.length === 1 ? names.join("") : names.join(", ") + ", " + LAYOUT_WORDS[v.layout];
  };
  const viewNamed = (name: string): SavedView => {
    const v = host.views().find((x) => x.name.toLowerCase() === name.toLowerCase());
    if (!v) throw new Error(`Nothing is saved as "${name}". list_saved gives what is.`);
    return v;
  };

  return [
    {
      name: "show_apps",
      description: "Shows the person apps in this window now: one app alone, filling it, or 2 to 4 together. " +
        "The assistant's panel closes as they show; the browser's Back button brings the person to the home again.",
      input: { type: "object", additionalProperties: false, properties: { apps: appsProp, layout: layoutProp }, required: ["apps"] },
      run: async (args) => {
        const v = await viewFor(args);
        checkWindow();
        host.go(v);
        return "Showing " + describe(v) + ".";
      },
    },
    {
      name: "save_together",
      description: "Saves apps together on the person's home, as one tile with a name, which opens them as they are " +
        "arranged: one app, or 2 to 4. Saving under a name in use replaces what it had.",
      input: {
        type: "object",
        additionalProperties: false,
        properties: { name: nameProp("The tile's name, as the person would call it"), apps: appsProp, layout: layoutProp },
        required: ["name", "apps"],
      },
      run: async (args) => {
        const name = textOf(args.name);
        if (!name) throw new Error("Give it a name.");
        const v = await viewFor(args, true);
        await host.saveView(name, v);
        return `Saved "${name}" on the home: ${describe(v)}.`;
      },
    },
    {
      name: "list_saved",
      description: "What is saved together on the person's home: each tile's name and its apps.",
      input: { type: "object" },
      run: () => {
        const lines = host.views().map((v) => `${v.name}: ${describe(viewOf("#" + v.view))}`);
        return Promise.resolve(lines.length ? lines.join("\n") : "Nothing is saved together yet.");
      },
    },
    {
      name: "open_saved",
      description: "Shows what is saved together under a name, in this window now. The assistant's panel closes as it shows.",
      input: { type: "object", additionalProperties: false, properties: { name: nameProp("Its name") }, required: ["name"] },
      run: async (args) => {
        if (Object.keys(args).some(k => k !== "name")) throw new Error("Give only a saved name in this window.");
        await host.loadApps();
        const v = viewNamed(textOf(args.name));
        const target = viewOf("#" + v.view);
        if (target.kind !== "panes" || editing(target)) throw new Error("Open this layout from the home screen.");
        checkApps(target.panes);
        checkWindow();
        host.go(target);
        return `Showing "${v.name}".`;
      },
    },
    {
      name: "remove_saved",
      description: "Removes a tile of apps saved together from the person's home. The apps stay.",
      input: { type: "object", additionalProperties: false, properties: { name: nameProp("Its name") }, required: ["name"] },
      run: async (args) => {
        const v = viewNamed(textOf(args.name));
        await host.removeView(v.id);
        return `Removed "${v.name}" from the home.`;
      },
    },
    ...(rename ? [{
      name: "rename_computer",
      description: "Gives WebApps on this computer the name the person calls it: its window, its icon and other devices show it.",
      input: { type: "object", properties: { name: nameProp("The name") }, required: ["name"] },
      run: async (args) => {
        const name = textOf(args.name);
        if (!name) throw new Error("Give a name.");
        return `It is called "${await rename(name)}" now.`;
      },
    } satisfies PageFunction] : []),
    ...(addDevice ? [{
      name: "add_device",
      description: "Shows the person a one-time code (a QR) on this screen, to add another device, such as a phone " +
        "or a tablet, that may open every app (those added later too) or only the apps given. The person scans it " +
        "with the device and approves it here themselves. Those apps can run their own tasks. This code grants no permission to manage apps.",
      input: {
        type: "object",
        properties: {
          all: { type: "boolean", description: "Every app, those added later too" },
          apps: { ...appsProp, maxItems: 100, description: "Or only these apps' ids" },
        },
      },
      run: async (args) => {
        const all = args.all === true;
        const ids = all ? [] : idsOf(args.apps);
        const missing = ids.filter((id) => !host.apps().some((a) => a.id === id));
        if (missing.length) throw new Error("No app has the id " + missing.join(", ") + ".");
        if (!all && ids.length === 0) throw new Error("Say every app (all), or which apps.");
        checkWindow();
        await addDevice({ all, apps: ids });
        return "The code is on the screen now, for five minutes. The person scans it with the device, then approves the device here.";
      },
    } satisfies PageFunction] : []),
    {
      name: "show_tour",
      description: "Shows the person the short tour of the home again: what is where, and that Back returns to it.",
      input: { type: "object" },
      run: () => {
        checkWindow();
        host.tour();
        return Promise.resolve("The tour is showing.");
      },
    },
  ];
}
