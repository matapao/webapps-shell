package shell

import (
	"crypto/rand"
	"fmt"
	"html"
	"net/http"
	"strings"

	"github.com/matapao/indre"
)

type deviceWords struct {
	scan, waiting, pair, pairPlain, label, needName, codeLabel, pairButton, badCode, cantOpen string
}

// fill inserts the supplied names as plain text, once per placeholder.
func fill(words string, page indre.DevicePage) string {
	return strings.NewReplacer("{shell}", html.EscapeString(page.Name), "{device}", html.EscapeString(page.Label)).Replace(words)
}

// pageWords are the device's pages' words, in its browser's language:
// {shell} and {device} are filled in (fill).
func pageWords(r *http.Request) deviceWords {
	al := strings.ToLower(r.Header.Get("Accept-Language"))
	if strings.HasPrefix(al, "nn") {
		return deviceWords{
			scan:       "Skann koden i WebApps for å kople til denne eininga.",
			waiting:    "Dette er <strong>{device}</strong>. På <strong>{shell}</strong>: skriv inn denne koden for å godkjenne ho. Kjem ikkje koden fram der, så godkjenn ikkje.",
			pair:       "Kople denne eininga til <strong>{shell}</strong>, med eingongskoden derifrå.",
			pairPlain:  "Kople denne eininga til, med eingongskoden frå WebApps.",
			label:      "Kva kallar du eininga? Det er namnet ho står med i WebApps.",
			needName:   "Gi eininga eit namn først: det er slik du kjenner ho att i WebApps.",
			codeLabel:  "Eingongskode",
			pairButton: "Kople til",
			badCode:    "Koden verkar ikkje: han er brukt, gått ut eller feil. Lag ein ny i WebApps.",
			cantOpen:   "Appen kan ikkje opnast no. Prøv att om litt.",
		}
	}
	if strings.HasPrefix(al, "nb") || strings.HasPrefix(al, "no") {
		return deviceWords{
			scan:       "Skann koden i WebApps for å koble til denne enheten.",
			waiting:    "Dette er <strong>{device}</strong>. På <strong>{shell}</strong>: skriv inn denne koden for å godkjenne den. Kommer ikke koden fram der, så ikke godkjenn.",
			pair:       "Koble denne enheten til <strong>{shell}</strong>, med engangskoden derfra.",
			pairPlain:  "Koble til denne enheten, med engangskoden fra WebApps.",
			label:      "Hva kaller du enheten? Det er navnet den står med i WebApps.",
			needName:   "Gi enheten et navn først: det er slik du kjenner den igjen i WebApps.",
			codeLabel:  "Engangskode",
			pairButton: "Koble til",
			badCode:    "Koden virker ikke: den er brukt, utløpt eller feil. Lag en ny i WebApps.",
			cantOpen:   "Appen kan ikke åpnes nå. Prøv igjen om litt.",
		}
	}
	return deviceWords{
		scan:       "Scan the code in WebApps to connect this device.",
		waiting:    "This is <strong>{device}</strong>. On <strong>{shell}</strong>, enter this code to approve it. If it doesn't ask for one there, don't approve it.",
		pair:       "Connect this device to <strong>{shell}</strong>, with the one-time code from there.",
		pairPlain:  "Connect this device, with the one-time code from WebApps.",
		label:      "What do you call this device? It's the name WebApps lists it by.",
		needName:   "Give this device a name first: it's how you'll know it in WebApps.",
		codeLabel:  "One-time code",
		pairButton: "Connect",
		badCode:    "That code doesn't work: it's used, expired or wrong. Make a new one in WebApps.",
		cantOpen:   "That app can't be opened now. Try again in a moment.",
	}
}

// pairForm is the form a device pairs with: its name, as the person gives it,
// and the code.
func pairForm(words deviceWords, code string) string {
	return `<form method="post" action="` + indre.DevicePairPath + `">` +
		`<label>` + words.label + ` <input name="name" maxlength="40" autocomplete="off" required value=""></label>` +
		`<label>` + words.codeLabel + ` <input name="code" class="code" autocomplete="one-time-code" autocapitalize="characters" maxlength="8" value="` + html.EscapeString(code) + `"></label>` +
		`<button>` + words.pairButton + `</button></form>`
}

// devicePage renders the pairing state allowed by the host. Only a waiting
// device gets the script that reloads when the person decides.
func devicePage(w http.ResponseWriter, r *http.Request, page indre.DevicePage) {
	words := pageWords(r)
	var text, more string
	switch page.State {
	case indre.DeviceScan:
		text = words.scan
	case indre.DeviceWaiting:
		text = fill(words.waiting, page)
		more = `<p class="confirm">` + html.EscapeString(page.Code) + `</p>`
	case indre.DevicePair:
		text = words.pairPlain
		if page.Name != "" {
			text = fill(words.pair, page)
		}
		more = pairForm(words, page.Code)
	case indre.DeviceNeedsName:
		text, more = words.needName, pairForm(words, page.Code)
	case indre.DeviceBadCode:
		text = words.badCode
	case indre.DeviceUnavailable:
		text = words.cantOpen
	default:
		http.NotFound(w, r)
		return
	}
	csp, head := "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'", ""
	if page.State == indre.DeviceWaiting {
		nonce := rand.Text()
		csp += "; script-src 'nonce-" + nonce + "'; connect-src 'self'"
		head = `<script nonce="` + nonce + `">new EventSource("` + indre.DeviceWaitPath + `").onmessage = () => location.reload();</script>`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", csp)
	w.WriteHeader(page.Status)
	// The fragments come from this file. Names and codes are escaped as text.
	// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
	_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light dark">%s<title>WebApps</title>
<style>
:root{color-scheme:light dark;--fg:#1d1f24;--muted:#5d6270;--bg:#eef0f4;--card:#fff;--line:#d7dbe3;--accent:#3557d6}
@media (prefers-color-scheme:dark){:root{--fg:#e9ebf0;--muted:#9aa0ad;--bg:#111317;--card:#1b1e25;--line:#2c313b;--accent:#8ea6ff}}
*{box-sizing:border-box}
body{font:17px/1.5 system-ui,sans-serif;margin:0;padding:12vh 1.25rem 3rem;background:var(--bg);color:var(--fg)}
main{max-width:30rem;margin:0 auto}
p{margin:0 0 1.25rem}
.muted{color:var(--muted)}
input,button{font:inherit;padding:.6rem .8rem;border-radius:10px;border:1px solid var(--line);background:var(--card);color:var(--fg)}
button{background:var(--accent);border-color:var(--accent);color:#fff;font-weight:600;padding:.6rem 1.2rem}
form{display:flex;flex-direction:column;gap:1rem;align-items:stretch}
label{display:flex;flex-direction:column;gap:.35rem;font-weight:600;font-size:.95rem}
label input{font-weight:400}
.code{letter-spacing:.2em;text-transform:uppercase;font-family:ui-monospace,monospace}
.confirm{font:600 2.4rem/1.2 ui-monospace,monospace;letter-spacing:.12em;text-align:center;padding:1rem;border-radius:14px;background:var(--card);border:1px solid var(--line)}
</style></head>
<body><main><p>%s</p>%s</main></body></html>`, head, text, more)
}
