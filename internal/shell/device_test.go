package shell

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/matapao/indre"
)

func renderDevice(t *testing.T, language string, page indre.DevicePage) (string, string) {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", language)
	w := httptest.NewRecorder()
	devicePage(w, r, page)
	if w.Code != page.Status || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("device page headers for state %d: %d %v", page.State, w.Code, w.Header())
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, directive := range []string{"default-src 'none'", "frame-ancestors 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, directive) {
			t.Errorf("missing CSP directive %q", directive)
		}
	}
	body := w.Body.String()
	if page.State != indre.DeviceWaiting && (strings.Contains(body, "<script") || strings.Contains(csp, "script-src")) {
		t.Fatal("only the waiting page may run a script")
	}
	return body, csp
}

func TestDevicePairForm(t *testing.T) {
	page := indre.DevicePage{State: indre.DevicePair, Status: 200, Code: "ABCDEFGH"}
	body, _ := renderDevice(t, "en", page)
	if strings.Contains(body, "<strong>") || !strings.Contains(body, "Connect this device, with") {
		t.Fatal("anonymous form must leave out the computer name")
	}
	page.Name = "Sam's <desk>"
	for language, button := range map[string]string{"en": "Connect", "nb-NO": "Koble til", "no": "Koble til", "nn-NO": "Kople til"} {
		body, _ := renderDevice(t, language, page)
		for _, want := range []string{
			`<form method="post" action="/.webapps/pair">`, `name="name"`, `name="code"`, `value="ABCDEFGH"`,
			"<strong>Sam&#39;s &lt;desk&gt;</strong>", "<button>" + button + "</button>",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s form missing %q", language, want)
			}
		}
	}
	page = indre.DevicePage{State: indre.DeviceNeedsName, Status: 400, Code: `"><b>`}
	body, _ = renderDevice(t, "en", page)
	if !strings.Contains(body, "Give this device a name first") || !strings.Contains(body, `value="&#34;&gt;&lt;b&gt;"`) {
		t.Fatal("the form should ask for a name and safely preserve the code")
	}
}

func TestDeviceWaitingPage(t *testing.T) {
	page := indre.DevicePage{State: indre.DeviceWaiting, Status: 403, Name: "Home & {device}", Label: "Kari's <b>tablet</b>", Code: "123 456"}
	body, csp := renderDevice(t, "en", page)
	for _, want := range []string{
		"enter this code", "<strong>Kari&#39;s &lt;b&gt;tablet&lt;/b&gt;</strong>", "<strong>Home &amp; {device}</strong>",
		`<p class="confirm">123 456</p>`, `new EventSource("/.webapps/wait").onmessage = () => location.reload();`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("waiting page missing %q", want)
		}
	}
	_, rest, _ := strings.Cut(csp, "script-src 'nonce-")
	nonce, _, ok := strings.Cut(rest, "'")
	if !ok || nonce == "" || !strings.Contains(body, `<script nonce="`+nonce+`">`) || !strings.Contains(csp, "connect-src 'self'") {
		t.Fatal("the decision stream script must use the nonce from the policy")
	}
	if _, next := renderDevice(t, "en", page); next == csp {
		t.Fatal("waiting pages reused a script nonce")
	}
}

func TestDeviceMessages(t *testing.T) {
	for _, test := range []struct {
		state   indre.DevicePageState
		status  int
		message string
	}{
		{indre.DeviceScan, 401, "Scan the code"},
		{indre.DeviceBadCode, 403, "That code doesn't work"},
		{indre.DeviceUnavailable, 503, "That app can't be opened"},
	} {
		body, _ := renderDevice(t, "en", indre.DevicePage{State: test.state, Status: test.status})
		if !strings.Contains(body, test.message) || strings.Contains(body, "<form") {
			t.Errorf("expected a plain message for state %d", test.state)
		}
	}
}
