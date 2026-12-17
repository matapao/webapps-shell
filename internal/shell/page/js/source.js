// Creator uses the same deployment transaction as a reviewed edit. These
// operations stay on the owner page and are never offered to app frames.
import { api, errorMessage, errorStatus, isRecord, text } from "./api.js";
import { h } from "./dom.js";
import { networkCard } from "./permissions.js";
import { w } from "./words.js";
export function sourceEditor(panel, id, installation, blocked, changed) {
    const url = "/shell/apps/" + encodeURIComponent(id) + "/source";
    const path = h("input", { "aria-label": w("projectPath"), placeholder: w("projectPath"), spellcheck: "false", autocomplete: "off" });
    const picker = h("select", { "aria-label": w("projectFiles") });
    const input = h("textarea", { "aria-label": w("projectText"), spellcheck: "false", autocapitalize: "off", autocomplete: "off", dir: "ltr" });
    const save = h("button", { type: "button", class: "button primary", text: w("save") });
    const remove = h("button", { type: "button", class: "button", text: w("removeFile") });
    const reload = h("button", { type: "button", class: "button", text: w("reload") });
    const status = h("div", { role: "status", class: "muted small" });
    const review = h("div", {});
    panel.append(h("div", { class: "source-select" }, picker, reload), path, input, status, review, h("div", { class: "source-buttons" }, remove, save));
    let current = "index.html";
    let original = "";
    let fingerprint = "";
    let binary = false;
    let busy = false;
    let paths = [];
    const dirty = () => input.value !== original || (!current && !!path.value);
    function update() {
        const reason = blocked();
        const pending = review.childElementCount > 0;
        const off = busy || pending || !!reason;
        picker.disabled = off;
        reload.disabled = busy || pending || !!reason;
        path.hidden = !!current;
        path.disabled = off;
        remove.hidden = !current;
        remove.disabled = off || !fingerprint;
        input.readOnly = off || !fingerprint || binary;
        save.disabled = input.readOnly || !dirty() || (!current && (!path.value.trim() || paths.includes(path.value)));
        if (reason)
            status.textContent = reason;
    }
    function problem(err) {
        status.textContent = errorStatus(err) === 409 ? w("fileConflict") : errorMessage(err);
    }
    async function read(next, saved = false) {
        if (busy || blocked())
            return update();
        busy = true;
        update();
        try {
            const got = await api(url + "?path=" + encodeURIComponent(next), { installation });
            if (!isRecord(got) || !Array.isArray(got.paths) || !text(got.fingerprint))
                throw new Error(w("fileConflict"));
            fingerprint = text(got.fingerprint);
            paths = got.paths.filter((v) => typeof v === "string");
            current = next;
            picker.replaceChildren(...paths.map((name) => h("option", { text: name, value: name })), h("option", { text: w("newFile"), value: "" }));
            picker.value = current;
            binary = got.binary === true || got.large === true;
            path.value = "";
            input.value = text(got.text);
            original = input.value;
            status.textContent = got.large === true ? w("sourceLarge") : binary ? w("fileBinary") : saved ? w("saved") : "";
        }
        catch (err) {
            picker.value = current;
            problem(err);
        }
        finally {
            busy = false;
            update();
            if (!current && !panel.hidden)
                path.focus();
        }
    }
    async function publish(deleting, approved = "") {
        if (busy || blocked() || !fingerprint)
            return;
        busy = true;
        review.replaceChildren();
        update();
        const file = current || path.value;
        try {
            const edits = deleting ? { remove: [file] } : { files: [{ path: file, text: input.value }] };
            const got = await api(url, { method: "POST", installation, body: { fingerprint, approved, edits } });
            if (!isRecord(got))
                throw new Error(w("fileConflict"));
            if (got.review && text(got.digest)) {
                const card = networkCard(got.review, (allow) => {
                    review.replaceChildren();
                    update();
                    if (allow)
                        void publish(deleting, text(got.digest));
                    else
                        save.focus();
                });
                review.append(card);
                card.focus();
                return;
            }
            if (typeof got.revision !== "string")
                throw new Error(w("fileConflict"));
            await changed();
            busy = false;
            await read(deleting ? "index.html" : file, true);
            input.focus();
        }
        catch (err) {
            problem(err);
        }
        finally {
            busy = false;
            update();
        }
    }
    picker.onchange = () => {
        if (dirty() && !confirm(w("unsavedFile"))) {
            picker.value = current;
            return;
        }
        void read(picker.value);
    };
    reload.onclick = () => { if (!dirty() || confirm(w("unsavedFile")))
        void read(current || "index.html"); };
    path.oninput = input.oninput = () => { status.textContent = ""; update(); };
    save.onclick = () => void publish(false);
    remove.onclick = () => { if (current && confirm(w("confirmFile", current)))
        void publish(true); };
    return () => {
        update();
        if (!busy && !dirty() && !review.childElementCount && !blocked())
            void read(current);
    };
}
