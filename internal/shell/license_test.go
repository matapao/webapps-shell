package shell

import (
	"os"
	"strings"
	"testing"
)

// The license's page shows the repository's LICENSE as it is.
func TestLicensePage(t *testing.T) {
	license, err := os.ReadFile("../../LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	page, err := pageFiles.ReadFile("page/license.html")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(string(license))
	if !strings.Contains(string(page), `<pre class="license-text" id="license-text" lang="en">`+text+`</pre>`) {
		t.Fatal("license.html doesn't show LICENSE as it is")
	}
}
