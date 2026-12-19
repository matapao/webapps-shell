// A short tour the first time the home shows: what is where, a step at a
// time, each pointing at what it names. Done or skipped, it doesn't show
// again, until the person asks for it in the settings.
import { byId as $, h } from "./dom.js";
import { w } from "./words.js";
const STEPS = [
    { at: "#app-grid > li:first-child", title: "tourAppsTitle", text: "tourApps" },
    { at: "#to-make", title: "make", text: "tourMake" },
    { at: "#to-add", title: "addTitle", text: "addFirst", creator: false },
    { at: "#to-split", title: "tourSplitTitle", text: "tourSplit" },
    { at: "#to-edit", title: "tourEditTitle", text: "tourEdit", creator: true },
    { at: "#to-edit", title: "tourEditTitle", text: "deleteHint", creator: false },
    { at: "#to-chat", title: "tourChatTitle", text: "tourChat" },
    { at: "#to-remote", title: "tourDevicesTitle", text: "tourDevices" },
    { at: "#to-settings", title: "tourSettingsTitle", text: "tourSettings", creator: true },
    { at: "#to-settings", title: "tourSettingsTitle", text: "tourSettingsMore", creator: false },
];
/** The tour; done is called once it is finished or skipped, and creator says whether Creator is on. */
export function setupTour(done, creator) {
    const box = $("tour");
    let at = -1;
    let target = null;
    const shown = (step) => {
        if (step.creator !== undefined && step.creator !== creator())
            return null;
        const el = document.querySelector(step.at);
        return el && !el.matches(":disabled") && el.getClientRects().length > 0 ? el : null;
    };
    function place() {
        if (!target)
            return;
        const r = target.getBoundingClientRect();
        const card = box.getBoundingClientRect();
        const gap = 12;
        const below = r.bottom + gap + card.height <= window.innerHeight;
        const top = below ? r.bottom + gap : Math.max(gap, Math.min(r.top, window.innerHeight) - gap - card.height);
        const left = Math.min(Math.max(gap, r.left + r.width / 2 - card.width / 2), window.innerWidth - card.width - gap);
        box.style.top = `${top}px`;
        box.style.left = `${left}px`;
    }
    function show(i, focus = true) {
        target?.classList.remove("tour-target");
        const step = STEPS[i];
        if (!step) {
            finish();
            return;
        }
        at = i;
        target = shown(step);
        if (!target) {
            show(i + 1, focus); // what it names isn't here (a public home has no chat): the next
            return;
        }
        target.classList.add("tour-target");
        // Counted over the steps whose button is here: Devices shows only once a way for them is on.
        const here = STEPS.filter(shown);
        const n = here.indexOf(step) + 1;
        const last = n === here.length;
        const next = h("button", { type: "button", class: "button primary", "aria-describedby": "tour-count tour-title tour-text",
            text: last ? w("tourDone") : w("tourNext"), onclick: () => show(i + 1) });
        box.replaceChildren(h("p", { id: "tour-count", class: "tour-count muted small", text: w("tourCount").replace("{n}", String(n)).replace("{m}", String(here.length)) }), h("h2", { id: "tour-title", text: w(step.title) }), h("p", { id: "tour-text", text: w(step.text) }), h("div", { class: "tour-actions" }, last ? null : h("button", { type: "button", class: "button", text: w("tourSkip"), onclick: finish }), next));
        box.hidden = false;
        place();
        if (focus)
            next.focus();
    }
    function finish() {
        const back = target?.matches("a, button") ? target : target?.querySelector("a, button");
        stop();
        back?.focus();
        done();
    }
    function stop() {
        target?.classList.remove("tour-target");
        target = null;
        at = -1;
        box.hidden = true;
    }
    window.addEventListener("resize", place);
    box.addEventListener("keydown", (e) => {
        if (e.key === "Escape") {
            e.preventDefault();
            finish();
        }
    });
    return {
        start: () => {
            if (at < 0)
                show(0);
            else if (!target?.isConnected)
                show(at, box.contains(document.activeElement));
            else
                place();
        },
        stop: () => {
            if (at >= 0)
                stop();
        },
    };
}
