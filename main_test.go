package main

import (
	"flag"
	"strings"
	"testing"
)

func TestFlagOrder(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		file    string
		browser bool
	}{
		{[]string{"folder", "-data", "profile"}, "folder", false},
		{[]string{"-data=profile", "--", "-folder"}, "-folder", false},
		{[]string{"-", "-data=profile"}, "-", false},
		{[]string{"-browser", "-data", "profile", "--", "-data=other"}, "-data=other", true},
		{[]string{"-data=profile", "-browser", "--", "webapps:example"}, "webapps:example", true},
		{[]string{"-browser", "-data", "profile", "--", "notes.webapp"}, "notes.webapp", true},
		{[]string{"webapps:example", "-data=profile", "-browser"}, "webapps:example", true},
	} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		data := fs.String("data", "", "")
		browser := fs.Bool("browser", false, "")
		if err := fs.Parse(reorder(tc.args)); err != nil || fs.NArg() != 1 || fs.Arg(0) != tc.file || *data != "profile" || *browser != tc.browser {
			t.Errorf("wrong flag order %v", tc.args)
		}
	}
}

func TestGatewayRejectsIncompleteZone(t *testing.T) {
	for _, extra := range [][]string{{"-zone", "example.org"}, {"-cert", "cert", "-key", "key"}, {"-key", "key"}, {"-cert", "cert"}, {"-zone", "example.org", "-key", "key"}, {"-zone", "example.org", "-cert", "cert"}, {"extra"}} {
		args := append([]string{"-hub", "invalid", "-creds", "missing", "-route", "name=host"}, extra...)
		if err := gateway(args); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Errorf("accepted %v: %v", extra, err)
		}
	}
}
