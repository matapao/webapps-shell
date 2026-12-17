package shell

import (
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopRejectsUncapturedLaunch(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "unused")
	file, err := os.CreateTemp(dir, "output")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	device, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()
	for _, out := range []*os.File{nil, file, device} {
		if err := OpenDesktop(t.Context(), "127.0.0.1:0", data, "", "", out); err == nil || !strings.Contains(err.Error(), "pipe") {
			t.Fatal("desktop output should be checked before starting WebApps")
		}
	}
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatal("desktop launch touched the profile without a private pipe")
	}
}

func TestDesktopLaunch(t *testing.T) {
	e := newShell(t)
	launch := func(data, app, what string) (string, error) {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		t.Setenv("WEBAPPS_SHELL_APPROVER_TOKEN", e.token)
		err = OpenDesktop(t.Context(), e.s.addr, data, app, what, w)
		_ = w.Close()
		got, readErr := io.ReadAll(r)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return string(got), err
	}
	if got, err := launch(t.TempDir(), "", ""); err == nil || got != "" {
		t.Fatal("launched a different profile with the same token")
	}
	file := filepath.Join(t.TempDir(), "sample.webapp")
	if err := os.WriteFile(file, zipOf(t, map[string]string{"app.json": `{"id":"sample"}`, "index.html": "sample"}), 0600); err != nil {
		t.Fatal(err)
	}
	link := "webapps:example?query=test&fragment=#place"
	for _, tc := range []struct{ app, what, suffix string }{
		{},
		{"demo", link, "&app=demo&add=" + url.QueryEscape(link)},
		{"", file, "&offer="},
	} {
		got, err := launch(e.data, tc.app, tc.what)
		if err != nil {
			t.Fatal(err)
		}
		params, err := url.ParseQuery(strings.TrimSuffix(strings.TrimPrefix(got, e.base+"/#"), "\n"))
		if err != nil {
			t.Fatal("malformed desktop launch parameters")
		}
		ticket := params.Get("launch")
		suffix := tc.suffix
		if tc.what == file {
			offer := params.Get("offer")
			if offer == "" {
				t.Fatal("no private package offer")
			}
			suffix += offer
		}
		if ticket == "" || strings.Contains(got, e.token) || got != e.base+"/#launch="+ticket+suffix+"\n" {
			t.Fatal("expected exactly one ticket URL on the pipe")
		}
		for _, want := range []int{200, 401} {
			res, _ := e.do("POST", "/shell/launch", "", map[string]string{"Authorization": "Bearer " + ticket})
			if res.StatusCode != want {
				t.Fatalf("desktop ticket exchange returned %d, want %d", res.StatusCode, want)
			}
		}
	}
}
