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
    appsNone: "No apps installed yet.",
    appsHow: "Install one with {name}, and it appears here.",
    appsError: "Couldn't read the installed apps: ",
    waiting: "{name} waiting for you",
    nameTitle: "Name",
    nameLabel: "What you call it on this computer",
    nameHelp: "Its icon in your apps, the Start menu or your applications menu takes this name, and so does this tab.",
    splitTitle: "Split screen",
    splitLabel: "Show apps side by side",
    splitHelp: "Point at the top right corner of an open app for its menu, and put another app or the chat beside it. Drag the line between them to change their sizes. Each split has an address of its own, to bookmark or open in a new tab.",
    activity: "Activity",
    activityEvery: "Updated every 3 seconds",
    activityNone: "Nothing has happened yet.",
    kindTurn: "Agent",
    kindDecision: "Decision",
    kindCall: "Call",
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
    appsNone: "Ingen apper er installert ennå.",
    appsHow: "Installer en med {name}, så dukker den opp her.",
    appsError: "Kunne ikke lese de installerte appene: ",
    waiting: "{name} venter på deg",
    nameTitle: "Navn",
    nameLabel: "Hva du kaller den på denne datamaskinen",
    nameHelp: "Ikonet blant appene dine, i Start-menyen eller i programmenyen får dette navnet, og det gjør også denne fanen.",
    splitTitle: "Delt skjerm",
    splitLabel: "Vis apper side om side",
    splitHelp: "Pek på øverste høyre hjørne av en åpen app for å få fram menyen, og legg en annen app eller chatten ved siden av. Dra i streken mellom dem for å endre størrelsen. Hver deling har sin egen adresse, som du kan bokmerke eller åpne i en ny fane.",
    activity: "Aktivitet",
    activityEvery: "Oppdateres hvert 3. sekund",
    activityNone: "Ingenting har skjedd ennå.",
    kindTurn: "Agent",
    kindDecision: "Avgjørelse",
    kindCall: "Kall",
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
    appsNone: "Ingen appar er installerte enno.",
    appsHow: "Installer ein med {name}, så dukkar han opp her.",
    appsError: "Kunne ikkje lese dei installerte appane: ",
    waiting: "{name} ventar på deg",
    nameTitle: "Namn",
    nameLabel: "Kva du kallar han på denne datamaskina",
    nameHelp: "Ikonet blant appane dine, i Start-menyen eller i programmenyen får dette namnet, og det gjer òg denne fana.",
    splitTitle: "Delt skjerm",
    splitLabel: "Vis appar side om side",
    splitHelp: "Peik på øvre høgre hjørne av ein open app for å få fram menyen, og legg ein annan app eller chatten ved sida av. Dra i streken mellom dei for å endre storleiken. Kvar deling har si eiga adresse, som du kan bokmerke eller opne i ei ny fane.",
    activity: "Aktivitet",
    activityEvery: "Oppdaterast kvart 3. sekund",
    activityNone: "Ingenting har skjedd enno.",
    kindTurn: "Agent",
    kindDecision: "Avgjerd",
    kindCall: "Kall",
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
