package main

import (
	"flag"
	"strings"
	"testing"
)

func TestFlagOrder(t *testing.T) {
	for _, tc := range []struct {
		args []string
		file string
	}{
		{[]string{"folder", "-data", "profile"}, "folder"},
		{[]string{"-data=profile", "--", "-folder"}, "-folder"},
		{[]string{"-", "-data=profile"}, "-"},
	} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		data := fs.String("data", "", "")
		if err := fs.Parse(reorder(tc.args)); err != nil || fs.NArg() != 1 || fs.Arg(0) != tc.file || *data != "profile" {
			t.Errorf("wrong flag order %v", tc.args)
		}
	}
}

func TestGatewayRejectsIncompleteZone(t *testing.T) {
	for _, extra := range [][]string{{"-key", "key"}, {"-cert", "cert"}, {"-zone", "example.org", "-key", "key"}, {"-zone", "example.org", "-cert", "cert"}, {"extra"}} {
		args := append([]string{"-hub", "invalid", "-creds", "missing", "-route", "name=host"}, extra...)
		if err := gateway(args); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Errorf("accepted %v: %v", extra, err)
		}
	}
}

func TestHubServiceUsage(t *testing.T) {
	for _, tc := range []struct {
		run  func([]string) error
		args []string
	}{
		{gateway, []string{"-hub", "invalid", "-creds", "missing"}},
		{gateway, []string{"-hub", "invalid", "-route", "example.test=somehost"}},
		{enrollService, []string{"-hub", "invalid", "-creds", "missing"}},
		{enrollService, []string{"-hub", "invalid", "-signer", "missing"}},
		{enrollService, []string{"-hub", "invalid", "-creds", "missing", "-signer", "missing", "extra"}},
	} {
		if err := tc.run(tc.args); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Errorf("expected usage for %v, got %v", tc.args, err)
		}
	}
}
