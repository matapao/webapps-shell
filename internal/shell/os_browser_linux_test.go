package shell

import (
	"strings"
	"testing"
)

func TestBrowserClientSocket(t *testing.T) {
	const row = "   3: 0100007F:CAFE 0100007F:1092 01 00000000:00000000 00:00000000 00000000 1001 0 2201 1"
	read := func(line string) string {
		return clientSocket(strings.NewReader("header\n"+line+"\n"), 0xcafe, 4242, "1001")
	}
	if read(row) != "2201" {
		t.Fatal("missed the browser socket")
	}
	for _, wrong := range []string{"other", strings.Replace(row, "1001", "2001", 1), strings.Replace(row, " 01 ", " 06 ", 1),
		strings.Replace(row, "CAFE", "CAFF", 1), strings.Replace(row, "7F", "7E", 1), strings.Replace(row, "2201", "0", 1)} {
		if read(wrong) != "" {
			t.Error("trusted an unknown browser")
		}
	}
}
