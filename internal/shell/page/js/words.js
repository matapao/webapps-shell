// The page's own words, in the browser's language: Norwegian (bokmål or nynorsk) or English.
const en = {
    apps: "Apps",
    chat: "Chat",
    settings: "Settings",
    welcome: "Welcome",
    nameIt: "What do you want to call it? Its icon on this computer takes the name too.",
    save: "Save",
    keep: "Keep {name}",
    renameFailed: "Couldn't rename it: ",
    saved: "Saved.",
    chatEmpty: "Chat with your agent, outside any app.",
    chatEmptyMore: "What it sends out waits here for your OK, above the message box.",
};
const nb = {
    apps: "Apper",
    chat: "Chat",
    settings: "Innstillinger",
    welcome: "Velkommen",
    nameIt: "Hva vil du kalle den? Ikonet på denne datamaskinen får også navnet.",
    save: "Lagre",
    keep: "Behold {name}",
    renameFailed: "Kunne ikke gi den nytt navn: ",
    saved: "Lagret.",
    chatEmpty: "Chat med agenten din, utenfor appene.",
    chatEmptyMore: "Det den sender ut, venter her på ditt ja, over meldingsfeltet.",
};
const nn = {
    apps: "Appar",
    chat: "Chat",
    settings: "Innstillingar",
    welcome: "Velkomen",
    nameIt: "Kva vil du kalle han? Ikonet på denne datamaskina får òg namnet.",
    save: "Lagre",
    keep: "Behald {name}",
    renameFailed: "Kunne ikkje gje han nytt namn: ",
    saved: "Lagra.",
    chatEmpty: "Chat med agenten din, utanfor appane.",
    chatEmptyMore: "Det han sender ut, ventar her på ditt ja, over meldingsfeltet.",
};
/** The language of the browser's first one the page has words for. */
function pick() {
    for (const l of navigator.languages ?? [navigator.language]) {
        const code = l.toLowerCase().split("-")[0];
        if (code === "nn")
            return { lang: "nn", words: nn };
        if (code === "nb" || code === "no")
            return { lang: "nb", words: nb };
        if (code === "en")
            return { lang: "en", words: en };
    }
    return { lang: "en", words: en };
}
const chosen = pick();
/** The page's language code. */
export const lang = chosen.lang;
/** A word of the page's, with {name} filled in. */
export function w(key, name = "") {
    return chosen.words[key].replace("{name}", name);
}
