package textutil

import "testing"

func TestClipAndFirstLine(t *testing.T) {
	s := FirstLine("  gå🙂\n  home  ")
	if s != "gå🙂" {
		t.Fatal(s)
	}
	for n, want := range map[int]string{0: "…", 2: "g…", 3: "gå…", 6: "gå…", 7: s} {
		if got := Clip(s, n); got != want {
			t.Errorf("Clip(%q, %d) = %q, want %q", s, n, got, want)
		}
	}
}
