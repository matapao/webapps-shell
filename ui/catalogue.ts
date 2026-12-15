// Adding apps from elsewhere (catalogue.go): the apps a catalogue offers (the shell's own, if it has one, or any site's), any
// address that leads to one or to a package, a package file picked or dropped, and what came after an installed app
// where it came from. Whatever brought it, the app is shown with where it came from and what it may reach, and
// installed only when the person says so. And an app shared: its package, as a file to send.

import { w } from "./words.js";
import { api, errorMessage, errorStatus, isRecord, listIn, objectOf, text, token } from "./api.js";
import { h, clear } from "./dom.js";

interface Listing {
  id: string;
  name: string;
  version?: string;
  description?: string;
  /** Its icon, as a data: address the shell fetched. */
  icon?: string;
  installed?: boolean;
  have?: string;
  here?: boolean;
  update?: boolean;
}

interface Catalogue {
  name?: string;
  from: string;
  apps: Listing[];
}

interface Offer {
  id: string;
  app: { id: string; name: string; version?: string; description?: string; editable?: boolean };
  icon?: string;
  site?: string;
  reaches: string[];
  installed?: { name: string; version?: string; locked?: boolean; same?: boolean; update?: boolean };
}

interface Update {
  id: string;
  name: string;
  have?: string;
  version: string;
  from: string;
  app?: string;
}

export interface AddOptions {
  /** The apps changed: one was installed. */
  appsChanged: () => Promise<void>;
  /** Opens the app id, once installed. */
  open: (id: string) => void;
}

/** Where the dialog starts: an address given (a webapps: link opened with WebApps), an offer made, or a file. */
export interface AddStart {
  add?: string;
  offer?: string;
  file?: File;
}

let dismiss: (() => void) | undefined;

function release(of: Offer): void {
  void api("/shell/offers/" + encodeURIComponent(of.id), { method: "DELETE" }).catch(() => undefined);
}

/** A letter on a colour, for an app whose icon is elsewhere: the catalogue's icons aren't fetched from its site. */
function letterArt(name: string): HTMLElement {
  return h("span", { class: "add-art", "aria-hidden": "true", text: name.trim().charAt(0).toUpperCase() || "?" });
}

/** POSTs a file to the shell, as the body. */
async function postFile(path: string, file: Blob): Promise<unknown> {
  const res = await fetch(path, { method: "POST", redirect: "error", headers: { Authorization: "Bearer " + token(), "Content-Type": "application/octet-stream" }, body: file });
  const got: unknown = await res.json().catch(() => null);
  if (!res.ok) throw new Error(isRecord(got) && text(got.error) ? text(got.error) : res.statusText);
  return got;
}

/** Opens Add an app. */
export function openAdd(o: AddOptions, start: AddStart = {}): void {
  dismiss?.();
  const d = h("dialog", { class: "make-dialog storage-dialog add-dialog", "aria-labelledby": "add-title" });
  const body = h("div", { class: "storage-body" });
  const error = h("p", { class: "error-line", role: "alert", hidden: true });
  const close = h("button", { type: "button", class: "button", text: w("close"), onclick: () => d.close() });
  d.append(h("div", { class: "storage-frame" }, h("h2", { id: "add-title", text: w("addTitle") }), error, body, h("div", { class: "dialog-actions" }, close)));
  let shown: Offer | null = null;
  let sequence = 0;
  let installing = false;
  const discard = (): void => {
    sequence++;
    if (shown) release(shown);
    shown = null;
  };
  const finish = (): void => {
    if (dismiss !== finish) return;
    dismiss = undefined;
    discard();
    if (d.open) d.close();
    d.remove();
  };
  dismiss = finish;
  d.addEventListener("close", finish);
  // A file dropped on it is offered as one picked.
  d.addEventListener("dragover", (e) => e.preventDefault());
  d.addEventListener("drop", (e) => {
    e.preventDefault();
    const f = e.dataTransfer?.files[0];
    if (f && !installing) void offerFrom(() => postFile("/shell/offers", f));
  });
  document.body.append(d);
  d.showModal();

  const say = (msg: string): void => {
    error.textContent = msg;
    error.hidden = !msg;
  };

  /** Asks the shell for an offer, and shows it, or the catalogue it led to. */
  async function offerFrom(ask: () => Promise<unknown>, repeatable = true, message = ""): Promise<void> {
    if (!d.open) return;
    discard();
    const request = sequence;
    say(message);
    close.hidden = false;
    clear(body);
    body.append(h("p", { class: "note", text: w("addLooking") }));
    try {
      const got = await ask();
      const c = isRecord(got) ? objectOf<Catalogue>(got.catalogue) : null;
      const of = isRecord(got) ? objectOf<Offer>(got.offer) : null;
      if (!d.open || request !== sequence) {
        if (of) release(of);
        return;
      }
      if (of) showOffer(of, repeatable ? ask : null);
      else if (c) void showStart(c);
      else void showStart();
    } catch (err) {
      if (!d.open || request !== sequence) return;
      void showStart();
      say(w("addError") + errorMessage(err));
    }
  }

  const fromAddress = (from: string, id = ""): Promise<void> =>
    offerFrom(() => api("/shell/offers", { method: "POST", body: id ? { from, id } : { from } }));

  /** A catalogue's apps, each to add, or update where it came from here. */
  function listOf(c: Catalogue): HTMLElement {
    if (!c.apps.length) return h("p", { class: "muted small", text: w("addNone") });
    return h("ul", { class: "add-list" }, c.apps.map((l) => {
      const updates = l.here && l.update;
      const done = l.here && !updates;
      return h("li", { class: "add-row" },
        l.icon?.startsWith("data:image/") ? h("img", { class: "add-icon", src: l.icon, alt: "", width: 56, height: 56 }) : letterArt(l.name),
        h("span", { class: "add-names" },
          h("b", { text: l.name }),
          l.description ? h("span", { class: "muted small", text: l.description }) : null,
          l.version ? h("span", { class: "muted small", text: updates && l.have ? `${l.have} → ${l.version}` : l.version }) : null),
        h("button", { type: "button", class: "button" + (done ? "" : " primary"), disabled: done,
          text: w(done ? "addAdded" : updates ? "addUpdate" : "addIt"), onclick: () => void fromAddress(c.from, l.id) }));
    }));
  }

  /** The start: updates, a catalogue (the shell's own, if it has one, or the one an address led to), an address, and a file. */
  async function showStart(c?: Catalogue): Promise<void> {
    discard();
    close.hidden = false;
    clear(body);
    const updates = h("section", { class: "add-section", hidden: true });
    const listed = h("section", { class: "add-section" }, h("p", { class: "note", text: w("addLooking") }));
    const address = h("input", { type: "text", id: "add-address", autocomplete: "off", spellcheck: "false", placeholder: w("addAddressHint") });
    const look = h("form", { class: "add-address" },
      h("label", { for: "add-address", class: "add-label", text: w("addAddress") }),
      h("span", { class: "add-address-row" }, address, h("button", { type: "submit", class: "button", text: w("addLook") })));
    look.addEventListener("submit", (e) => {
      e.preventDefault();
      if (address.value.trim()) void fromAddress(address.value.trim());
    });
    const picker = h("input", { type: "file", accept: ".webapp,.zip", class: "visually-hidden", id: "add-file" });
    picker.addEventListener("change", () => {
      const f = picker.files?.[0];
      if (f) void offerFrom(() => postFile("/shell/offers", f));
    });
    const file = h("section", { class: "add-section add-file" },
      h("span", { class: "add-label", text: w("addFile") }),
      h("span", { class: "add-address-row" },
        h("button", { type: "button", class: "button", text: w("addChoose"), onclick: () => picker.click() }), picker,
        h("span", { class: "muted small", text: w("addDrop") })));
    body.append(updates, listed, look, file);

    void api("/shell/updates").then((got) => {
      const list = listIn<Update>(got, "updates");
      if (!list.length) return;
      updates.hidden = false;
      updates.append(h("h3", { text: w("addUpdates") }), h("ul", { class: "add-list" }, list.map((u) =>
        h("li", { class: "add-row" }, letterArt(u.name),
          h("span", { class: "add-names" }, h("b", { text: u.name }), h("span", { class: "muted small", text: `${u.have ?? ""} → ${u.version}` })),
          h("button", { type: "button", class: "button primary", text: w("addUpdate"), onclick: () => void fromAddress(u.from, u.app ?? "") })))));
    }).catch(() => undefined);

    let cat = c;
    if (!cat) {
      try {
        cat = objectOf<Catalogue>(await api("/shell/catalogue")) ?? undefined;
      } catch (err) {
        clear(listed);
        listed.append(h("h3", { text: w("addCatalogue") }), h("p", { class: "muted small", text: w("addCatalogueOff") + errorMessage(err) }));
        return;
      }
    }
    if (!cat) {
      listed.remove();
      return;
    }
    clear(listed);
    listed.append(h("h3", { text: c ? w("addFrom", siteOf(cat.from)) : w("addCatalogue") }), listOf(cat));
    if (c) listed.append(h("button", { type: "button", class: "button add-back", text: w("addBack"), onclick: () => void showStart() }));
  }

  /** An app to install: what it is, where from, what it may reach, and what it replaces. */
  function showOffer(of: Offer, refresh: (() => Promise<unknown>) | null): void {
    shown = of;
    close.hidden = true;
    clear(body);
    const a = of.app;
    const art = of.icon ? h("img", { class: "add-icon", src: of.icon, alt: "", width: 56, height: 56 }) : letterArt(a.name);
    const has = of.installed;
    let keep = Boolean(has && !has.same);
    const choice = has && !has.same
      ? h("fieldset", { class: "storage-places" },
          h("legend", { text: w("addHave", has.version ? `${has.name} ${has.version}` : has.name) }),
          has.locked ? null : h("label", { class: "storage-place" },
            h("input", { type: "radio", name: "add-keep", onchange: () => (keep = false) }), h("span", { text: w("addReplace") })),
          h("label", { class: "storage-place" },
            h("input", { type: "radio", name: "add-keep", checked: true, onchange: () => (keep = true) }), h("span", { text: w("addKeepBoth") })))
      : null;
    const blocked = Boolean(has?.same && has.locked);
    const again = Boolean(has?.same && has.version === a.version);
    const install = h("button", { type: "button", class: "button primary", disabled: blocked,
      text: w(blocked ? "addLocked" : has?.update ? "addUpdate" : again ? "addReinstall" : "addInstall") });
    const cancel = h("button", { type: "button", class: "button", text: w("cancel"), onclick: () => {
      if (!installing && shown === of) void showStart();
    } });
    install.addEventListener("click", () => {
      if (!d.open || shown !== of || installing || blocked) return;
      const confirmReplace = Boolean(has && !has.same && !keep);
      if (confirmReplace && !confirm(w("addReplaceConfirm", has?.name ?? a.id))) return;
      // POST consumes the offer even on a conflict. Never resubmit that ID.
      shown = null;
      installing = true;
      cancel.disabled = install.disabled = true;
      void (async () => {
        try {
          const got = await api("/shell/offers/" + encodeURIComponent(of.id), { method: "POST", body: { keep, confirmReplace } });
          const id = isRecord(got) ? text(got.id) : "";
          await o.appsChanged();
          if (!d.open) return;
          finish();
          if (id) o.open(id);
        } catch (err) {
          if (!errorStatus(err)) release(of);
          if (!d.open) return;
          if (refresh && [404, 409].includes(errorStatus(err))) {
            void offerFrom(refresh, true, w("addReviewAgain"));
          } else {
            void showStart();
            say(w("addError") + errorMessage(err) + " " + w("addReviewAgain"));
          }
        } finally {
          installing = false;
        }
      })();
    });
    body.replaceChildren(h("div", { class: "storage-body" },
      h("div", { class: "add-offer" }, art,
        h("span", { class: "add-names" },
          h("b", { text: (a.version ? `${a.name} ${a.version}` : a.name) + " (" + a.id + ")" }),
          a.description ? h("span", { class: "muted small", text: a.description }) : null,
          h("span", { class: "muted small", text: of.site ? w("addFrom", of.site) : w("addFromFile") }))),
      h("section", { class: "add-section" },
        h("h3", { text: w("addReaches") }),
        of.reaches.length
          ? h("ul", { class: "add-reaches" }, of.reaches.map((r) => h("li", { text: r })))
          : h("p", { class: "muted small", text: w("addReachesNone") }),
        h("p", { class: "muted small", text: w("addAsks") })),
      a.editable === false ? h("p", { class: "note", text: w("addFixed") }) : null,
      has?.same ? h("p", { class: "note",
        text: w(blocked ? "addLockedNote" : has.update ? "addSame" : again ? "addAgain" : "addOtherVersion",
          has.version ? `${has.name} ${has.version}` : has.name) }) : null,
      choice,
      h("div", { class: "dialog-actions" }, cancel, install),
    ));
    (blocked ? cancel : install).focus();
  }

  if (start.offer) void offerFrom(() => api("/shell/offers/" + encodeURIComponent(start.offer ?? "")), false);
  else if (start.add) void fromAddress(start.add);
  else if (start.file) {
    const f = start.file;
    void offerFrom(() => postFile("/shell/offers", f));
  } else void showStart();
}

function siteOf(addr: string): string {
  try {
    return new URL(addr).host;
  } catch {
    return addr;
  }
}

/** Saves the app id as its package, a file to send: whoever has WebApps adds it from Add an app. */
export async function sharePackage(id: string): Promise<void> {
  const res = await fetch("/shell/apps/" + encodeURIComponent(id) + "/package", { headers: { Authorization: "Bearer " + token() } });
  if (!res.ok) throw new Error(res.statusText);
  const name = /filename="?([^";]+)"?/.exec(res.headers.get("Content-Disposition") ?? "")?.[1] ?? id + ".webapp";
  const url = URL.createObjectURL(await res.blob());
  const a = h("a", { href: url, download: name });
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 60_000);
}
