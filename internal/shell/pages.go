package shell

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
)

// signInPage receives a local explanation or an empty string on success.
// Credentials stay in the connection registry.
func signInPage(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if why != "" {
		// The reason is a local error message escaped for HTML.
		// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
		_, _ = fmt.Fprintf(w, "<!doctype html><title>Not signed in</title><p>The sign-in didn't end with a token: %s</p><p>Close this tab and try again.</p>", html.EscapeString(why))
	} else {
		_, _ = fmt.Fprint(w, "<!doctype html><title>Signed in</title><p>Signed in. You can close this tab.</p><script>window.close()</script>")
	}
}

// refuseChanged answers for an app changed outside WebApps: its page says so,
// in the person's language.
func refuseChanged(w http.ResponseWriter, r *http.Request) {
	text := "This app was changed outside WebApps, so WebApps doesn't run it. Install it again from where it came."
	switch lang := strings.ToLower(r.Header.Get("Accept-Language")); {
	case strings.HasPrefix(lang, "nn"):
		text = "Denne appen vart endra utanfor WebApps, så WebApps køyrer han ikkje. Installer han på nytt frå der han kom frå."
	case strings.HasPrefix(lang, "nb"), strings.HasPrefix(lang, "no"):
		text = "Denne appen ble endret utenfor WebApps, så WebApps kjører den ikke. Installer den på nytt fra der den kom fra."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">`+
		`<body style="font:16px system-ui,sans-serif;margin:2rem;max-width:36rem;line-height:1.5"><p>`+text+`</p></body>`)
}

// newPage is the first index.html of a newly created app.
func newPage(name string) string {
	return "<!doctype html>\n<html>\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>" +
		html.EscapeString(name) + "</title>\n</head>\n<body>\n</body>\n</html>\n"
}
