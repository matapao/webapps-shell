// An app's storage: the app is always on this computer, and the person may also keep it in a folder of their own
// choosing (a disk, or a folder their own cloud keeps in step), where it is kept after each change and can be brought
// back from. The dialog lists the folders found here by the cloud that keeps them, or takes any other folder's path.
import { w } from "./words.js";
import { api, errorMessage, isRecord, listIn, objectOf, text } from "./api.js";
import { fullTime, h, timeEl } from "./dom.js";
import { declaredServices } from "./catalogue.js";
/** The clouds whose company is American: what a business keeps there is theirs to allow. */
const AMERICAN = new Set(["icloud", "google", "onedrive", "dropbox", "box"]);
const CLOUD_NAME = {
    icloud: "iCloud Drive",
    google: "Google Drive",
    onedrive: "OneDrive",
    dropbox: "Dropbox",
    box: "Box",
    jottacloud: "Jottacloud",
    nextcloud: "Nextcloud",
};
function placeName(p) {
    if (p.kind === "documents")
        return w("placeDocuments");
    const cloud = CLOUD_NAME[p.kind];
    if (!cloud)
        return p.name || p.path;
    return p.name ? `${cloud}: ${p.name}` : cloud;
}
let dialog = null;
/** Opens the storage of the app id, named name; onBack runs when it was brought back from its folder. */
export function openStorage(id, name, installation, onBack) {
    dialog?.close();
    dialog?.remove();
    const d = h("dialog", { class: "make-dialog storage-dialog", "aria-labelledby": "storage-title" });
    dialog = d;
    const title = h("h2", { id: "storage-title", text: w("storageOf", name), tabindex: -1, autofocus: true });
    const body = h("div", { class: "storage-body" }, h("p", { class: "note", role: "status", text: w("storageLoading") }));
    const close = h("button", { type: "button", class: "button", text: w("close"), onclick: () => d.close() });
    d.append(h("div", { class: "storage-frame" }, title, body, h("div", { class: "dialog-actions" }, close)));
    d.addEventListener("close", () => {
        if (dialog === d)
            dialog = null;
        d.remove();
    });
    document.body.append(d);
    d.showModal();
    const path = `/shell/apps/${encodeURIComponent(id)}/storage`;
    function finishAction() {
        body.inert = false;
        if (!d.open || document.activeElement === close)
            return;
        const result = body.querySelector('[role="alert"]:not([hidden])')
            ?? body.querySelector(".storage-result, .storage-review p");
        if (result) {
            result.tabIndex = -1;
            result.focus();
        }
    }
    async function load(note = "") {
        try {
            const got = objectOf(await api(path));
            if (got && d.open)
                render(got, note);
        }
        catch (err) {
            body.replaceChildren(h("p", { class: "error-line", role: "alert", text: w("storageError") + errorMessage(err) }));
        }
    }
    function render(v, note) {
        body.replaceChildren(h("p", { text: w("storageIntro", name) }));
        const places = listIn(v.places);
        const known = places.some((p) => p.path === v.folder);
        const group = h("fieldset", { class: "storage-places" }, h("legend", { text: w("storageWhere") }));
        const choice = (value, label, where = "") => {
            const input = h("input", { type: "radio", name: "storage-place", value });
            input.checked = value === "" ? !v.folder : value === v.folder || (value === "other" && !!v.folder && !known);
            // A cloud is known by its name: its folder's whole path is there for those who look.
            return h("label", { class: "storage-place", title: where || null }, input, h("span", { text: label }));
        };
        group.append(choice("", w("storageOnlyHere")));
        for (const p of places)
            group.append(choice(p.path, placeName(p), p.path));
        group.append(choice("other", w("storageOther")));
        const other = h("input", { type: "text", id: "storage-path", autocomplete: "off", spellcheck: "false", placeholder: w("storagePathHint") });
        other.value = known ? "" : v.folder;
        const otherRow = h("div", { class: "storage-other" }, h("label", { for: "storage-path", text: w("storagePath") }), other);
        const warning = h("p", { class: "note storage-warning", id: "storage-warning", role: "status" });
        const error = h("p", { class: "error-line", role: "alert", hidden: true });
        const save = h("button", { type: "submit", class: "button primary", text: w("storageSave"), "aria-describedby": "storage-warning" });
        const form = h("form", { class: "storage-form" }, group, otherRow, warning, error, h("div", { class: "dialog-actions" }, save));
        const choiceValue = () => group.querySelector(":checked")?.value;
        const update = () => {
            const picked = choiceValue();
            error.hidden = true;
            otherRow.hidden = picked !== "other";
            const place = places.find((p) => p.path === picked);
            warning.textContent = place && AMERICAN.has(place.kind) ? w("storageAmerican", CLOUD_NAME[place.kind] ?? "") : "";
            warning.hidden = !warning.textContent;
        };
        form.addEventListener("change", update);
        update();
        form.addEventListener("submit", async (e) => {
            e.preventDefault();
            const picked = choiceValue();
            if (body.inert || !d.open || picked === undefined)
                return;
            const folder = picked === "other" ? other.value.trim() : picked;
            if (picked === "other" && !folder) {
                error.textContent = w("storagePathRequired");
                error.hidden = false;
                other.focus();
                return;
            }
            body.inert = true;
            error.hidden = true;
            try {
                await api(path, { method: "PUT", installation, body: { folder } });
                await load(w("storageSaved"));
            }
            catch (err) {
                error.textContent = w("storageFailed") + errorMessage(err);
                error.hidden = false;
            }
            finally {
                finishAction();
            }
        });
        body.append(form);
        const status = h("p", { class: "note storage-result", role: "status" });
        if (note)
            status.append(note, " ");
        if (v.last?.error)
            status.append(h("span", { class: "error-line", text: w("storageFailed") + v.last.error }));
        if (v.error)
            status.append(h("span", { class: "error-line", text: w("storageFailed") + v.error }));
        body.append(status);
        if (v.folder)
            body.append(keptList(listIn(v.kept)));
    }
    async function restore(k, button, copy) {
        if (body.inert || !d.open || !button.isConnected)
            return;
        body.inert = true;
        body.querySelector(".restore-error")?.remove();
        try {
            if (k.foreign && !copy) {
                const got = await api(path + "/review", { method: "POST", installation, body: { name: k.name } });
                if (!d.open || !button.isConnected)
                    return;
                if (!isRecord(got) || !text(got.digest) || !Array.isArray(got.reaches) || !got.reaches.every((r) => typeof r === "string")) {
                    throw new Error(w("storageReviewFailed"));
                }
                const digest = text(got.digest);
                const confirm = h("button", { type: "button", class: "button primary", text: w("storageCopy"),
                    onclick: () => void restore(k, confirm, digest) });
                const cancel = h("button", { type: "button", class: "button", text: w("cancel"), onclick: () => {
                        body.replaceChildren();
                        title.focus();
                        void load();
                    } });
                body.replaceChildren(h("section", { class: "storage-review" }, h("p", { text: w("storageCopyReview", text(got.name) || k.appName || name) }), declaredServices(got.reaches), h("div", { class: "dialog-actions" }, cancel, confirm)));
                return;
            }
            await api(path + "/back", { method: "POST", installation, body: { name: k.name, copy } });
            onBack(Boolean(copy));
            await load(w(copy ? "storageCopied" : "storageBackDone"));
        }
        catch (err) {
            button.after(h("span", { class: "error-line restore-error", role: "alert", text: w("storageError") + errorMessage(err) }));
        }
        finally {
            finishAction();
        }
    }
    function keptList(kept) {
        const section = h("section", { class: "storage-kept", "aria-labelledby": "storage-kept-title" }, h("h3", { id: "storage-kept-title", text: w("storageKept") }));
        if (!kept.length) {
            section.append(h("p", { class: "note", text: w("storageNone") }));
            return section;
        }
        section.append(h("p", { class: "note", text: w("storageNote") }));
        const list = h("ol", { class: "storage-kept-list" });
        for (const k of kept) {
            const where = k.here ? w("storageThis") : k.computer;
            const action = w(k.foreign ? "storageCopy" : "storageBack");
            const back = h("button", { type: "button", class: "button", text: action,
                "aria-label": [action, k.appName || name, fullTime(k.at), w("storageOn", where)].join(" · ") });
            back.addEventListener("click", () => void restore(k, back));
            list.append(h("li", {}, h("span", {}, timeEl(k.at), " ", h("small", { text: w("storageOn", where) }), k.foreign ? h("strong", { text: " · " + w("storageForeign", k.appName || name) }) : null), back));
        }
        section.append(list);
        return section;
    }
    void load();
}
