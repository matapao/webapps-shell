// Answers are text keyed by the questions shown. A question never grants permission.
import { isRecord } from "./api.js";
import { h } from "./dom.js";
import { eventDetails } from "./progress.js";
import { w } from "./words.js";
export function questionHistory(agent, { input, answers }) {
    const card = h("div", { class: "question-history" }, h("small", { text: agent + " · " + w("questionForYou") }));
    const questions = isRecord(input) && Array.isArray(input.questions) ? input.questions : [input];
    for (const q of questions) {
        if (!isRecord(q) || typeof q.question !== "string")
            continue;
        card.append(h("p", { text: q.question }));
        if (answers)
            card.append(Object.hasOwn(answers, q.question)
                ? h("p", { class: "question-answer" }, h("strong", { text: w("you") }), "  ", answers[q.question])
                : h("small", { text: w("answeredElsewhere") }));
    }
    if (!answers)
        card.append(h("small", { text: w(answers === null ? "questionSkipped" : "requestEnded") }));
    card.append(eventDetails(input, w("askDetails")));
    return card;
}
function fits(value, limit) {
    return typeof value === "string" && (value.length <= limit || (value.length <= 2 * limit && [...value].length <= limit));
}
let groupID = 0;
export function questionCard(input, native, submit) {
    if (!isRecord(input))
        return null;
    if (!native && Object.keys(input).some((key) => !["question", "options", "multiple"].includes(key)))
        return null;
    const questions = native ? input.questions : [input];
    if (!Array.isArray(questions) || !questions.length || questions.length > 4)
        return null;
    const form = h("form", { class: "question-card", autocomplete: "off", novalidate: true });
    const answers = new Map();
    for (const q of questions) {
        if (!isRecord(q))
            return null;
        const question = q.question;
        const header = native ? q.header : undefined;
        const multiple = native ? q.multiSelect : q.multiple;
        const options = !native && q.options === undefined ? [] : q.options;
        if (!fits(question, 4096) || !question.trim() || answers.has(question))
            return null;
        if (header !== undefined && !fits(header, 128))
            return null;
        if (multiple !== undefined && typeof multiple !== "boolean")
            return null;
        if (!Array.isArray(options) || (native ? options.length < 2 || options.length > 4 : options.length > 12))
            return null;
        const id = "question-" + ++groupID;
        const many = multiple && options.length ? h("small", { id: id + "-many", text: w("selectMany") }) : null;
        const group = h("fieldset", { class: "question-group", "aria-describedby": many?.id }, h("legend", {}, header ? h("span", { class: "question-header", text: header }) : null, question), many);
        const free = h("textarea", { rows: options.length ? 1 : 2, autocomplete: "off", required: !options.length });
        const error = h("p", { id: id + "-error", class: "error-line", hidden: true });
        const validate = (message) => {
            error.hidden = !message;
            error.textContent = message;
            free.setCustomValidity(message);
            free.setAttribute("aria-invalid", String(!!message));
            if (message)
                free.setAttribute("aria-describedby", error.id);
            else
                free.removeAttribute("aria-describedby");
        };
        const choices = [];
        for (const item of options) {
            const option = native ? item : { label: item };
            if (!isRecord(option))
                return null;
            const { label, description, preview } = option;
            if (!fits(label, 512) || !label.trim() || choices.some((c) => c.value === label))
                return null;
            if (description !== undefined && !fits(description, 4096))
                return null;
            if (preview !== undefined && !fits(preview, 16384))
                return null;
            // Keep long previews out of the radio or checkbox's accessible name.
            const detail = id + "-option-" + choices.length;
            const choice = h("input", { type: multiple ? "checkbox" : "radio", name: id, value: label,
                "aria-label": label, "aria-describedby": description ? detail : null });
            if (!multiple)
                choice.onchange = () => { if (choice.checked)
                    free.value = ""; };
            choices.push(choice);
            group.append(h("label", { class: "question-option" }, choice, h("span", {}, label, description ? h("small", { id: detail, class: "question-description", text: description }) : null, preview ? h("code", { class: "question-preview", text: preview }) : null)));
        }
        if (!multiple)
            free.oninput = () => {
                if (free.value.trim())
                    for (const choice of choices)
                        choice.checked = false;
            };
        group.oninput = () => { if (!error.hidden)
            validate(""); };
        group.append(h("label", { class: "question-free" }, h("span", { text: w("ownAnswer") }), free), error);
        form.append(group);
        answers.set(question, () => {
            const typed = free.value.trim();
            const selected = !multiple && typed ? [] : choices.filter((c) => c.checked).map((c) => c.value);
            if (typed)
                selected.push(typed);
            const answer = selected.join(", ");
            validate(!answer ? w("answerRequired") : !fits(answer, 16384) ? w("questionTooLong") : "");
            return answer;
        });
    }
    form.append(h("div", { class: "ask-actions" }, h("button", { type: "submit", class: "button primary", text: w("answerQuestion") }), h("button", { type: "button", class: "button", text: w("skipQuestion"), onclick: () => submit(null) })));
    form.onsubmit = (event) => {
        event.preventDefault();
        const result = Object.fromEntries(Array.from(answers, ([question, read]) => [question, read()]));
        const invalid = form.querySelector("textarea:invalid");
        if (invalid)
            invalid.focus();
        else
            submit(result);
    };
    return form;
}
