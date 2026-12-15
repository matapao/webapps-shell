// An app's storage: the app is always on this computer, and the person may also keep it in a folder of their own
// choosing (a disk, or a folder their own cloud keeps in step), where it is kept after each change and can be brought
// back from. The dialog lists the folders found here by the cloud that keeps them, or takes any other folder's path.
import { w } from "./words.js";
import { api, errorMessage, listIn, objectOf } from "./api.js";
import { h, clear, timeEl } from "./dom.js";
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
    dialog?.remove();
    const d = h("dialog", { class: "make-dialog storage-dialog", "aria-labelledby": "storage-title" });
    dialog = d;
    const body = h("div", { class: "storage-body" }, h("p", { class: "note", text: w("storageLoading") }));
    const close = h("button", { type: "button", class: "button", text: w("close"), onclick: () => d.close() });
    d.append(h("div", { class: "storage-frame" }, h("h2", { id: "storage-title", text: w("storageOf", name) }), body, h("div", { class: "dialog-actions" }, close)));
    d.addEventListener("close", () => d.remove());
    document.body.append(d);
    d.showModal();
    const path = `/shell/apps/${encodeURIComponent(id)}/storage`;
    async function load(note = "") {
        try {
            const got = objectOf(await api(path));
            if (got)
                render(got, note);
        }
        catch (err) {
            clear(body);
            body.append(h("p", { class: "error-line", role: "alert", text: w("storageError") + errorMessage(err) }));
        }
    }
    function render(v, note) {
        clear(body);
        body.append(h("p", { text: w("storageIntro", name) }));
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
        const warning = h("p", { class: "note storage-warning", role: "note" });
        const error = h("p", { class: "error-line", role: "alert", hidden: true });
        const save = h("button", { type: "submit", class: "button primary", text: w("storageSave") });
        const form = h("form", { class: "storage-form" }, group, otherRow, warning, error, h("div", { class: "dialog-actions" }, save));
        const chosen = () => {
            const picked = form.querySelector("input[name=storage-place]:checked")?.value ?? "";
            return picked === "other" ? other.value.trim() : picked;
        };
        const update = () => {
            const picked = form.querySelector("input[name=storage-place]:checked")?.value ?? "";
            otherRow.hidden = picked !== "other";
            const place = places.find((p) => p.path === picked);
            warning.textContent = place && AMERICAN.has(place.kind) ? w("storageAmerican", CLOUD_NAME[place.kind] ?? "") : "";
            warning.hidden = !warning.textContent;
        };
        form.addEventListener("change", update);
        update();
        form.addEventListener("submit", (e) => {
            e.preventDefault();
            void (async () => {
                save.disabled = true;
                error.hidden = true;
                try {
                    await api(path, { method: "PUT", installation, body: { folder: chosen() } });
                    await load(w("storageSaved"));
                }
                catch (err) {
                    error.textContent = w("storageFailed") + errorMessage(err);
                    error.hidden = false;
                }
                finally {
                    save.disabled = false;
                }
            })();
        });
        body.append(form);
        const status = h("p", { class: "note", role: "status" });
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
    function keptList(kept) {
        const section = h("section", { class: "storage-kept", "aria-labelledby": "storage-kept-title" }, h("h3", { id: "storage-kept-title", text: w("storageKept") }));
        if (!kept.length) {
            section.append(h("p", { class: "note", text: w("storageNone") }));
            return section;
        }
        section.append(h("p", { class: "note", text: w("storageNote") }));
        const list = h("ol", { class: "storage-kept-list" });
        for (const k of kept) {
            const back = h("button", { type: "button", class: "button", text: w("storageBack") });
            back.addEventListener("click", () => {
                void (async () => {
                    back.disabled = true;
                    try {
                        await api(`${path}/back`, { method: "POST", installation, body: { name: k.name } });
                        onBack();
                        await load(w("storageBackDone"));
                    }
                    catch (err) {
                        back.disabled = false;
                        back.after(h("span", { class: "error-line", role: "alert", text: w("storageError") + errorMessage(err) }));
                    }
                })();
            });
            const where = k.here ? w("storageThis") : k.computer;
            list.append(h("li", {}, h("span", {}, timeEl(k.at), " ", h("small", { text: w("storageOn", where) })), back));
        }
        section.append(list);
        return section;
    }
    void load();
}
