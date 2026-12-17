package shell

import (
	"os"
	"strconv"
	"testing"
)

func TestBrowserClientRecord(t *testing.T) {
	const pair = "127.0.0.1:51394->127.0.0.1:4242"
	const owner = "p99999999\x00u501\x00\nf4\x00n"
	const other = "p99999998\x00u502\x00\nf4\x00n"
	if !ownsClientSocket(other+"unrelated\x00\n"+owner+pair+"\x00\n", "501", pair) {
		t.Fatal("missed an exact client socket from this account")
	}
	for _, bad := range []string{
		other + pair, owner + pair + "0", owner + "127.0.0.1:4242->127.0.0.1:51394",
		owner + "unrelated\x00\np99999998\x00\nf9\x00n" + pair,
		"p" + strconv.Itoa(os.Getpid()) + "\x00u501\x00\nf4\x00n" + pair,
	} {
		if ownsClientSocket(bad+"\x00\n", "501", pair) {
			t.Error("trusted the wrong socket or process")
		}
	}
}
