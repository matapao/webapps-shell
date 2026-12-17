package agentruntimes

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestWindowsHeadlessCommand(t *testing.T) {
	const helper = "WEBAPPS_TEST_WINDOWS_RUNTIME"
	if os.Getenv(helper) == "1" {
		// A hidden console is fine. Check its actual window, independent of
		// the redirected standard handles used to talk to the runtime.
		system := filepath.Join(os.Getenv("SystemRoot"), "System32")
		kernel := syscall.NewLazyDLL(filepath.Join(system, "kernel32.dll"))
		if hwnd, _, _ := kernel.NewProc("GetConsoleWindow").Call(); hwnd != 0 {
			user := syscall.NewLazyDLL(filepath.Join(system, "user32.dll"))
			if visible, _, _ := user.NewProc("IsWindowVisible").Call(hwnd); visible != 0 {
				t.Fatal("runtime has a visible console")
			}
		}
		// Echo the prompt, then block on the still-open pipe until stopped.
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd, err := Command(ctx, t.TempDir(), self, "-test.run=^TestWindowsHeadlessCommand$")
	if err != nil {
		t.Fatal(err)
	}
	const createNoWindow = 0x08000000
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatal("missing CREATE_NO_WINDOW")
	}
	cmd.Env = append(os.Environ(), helper+"=1")
	// A failed taskkill must not pass just because WaitDelay later kills the child.
	stop := cmd.Cancel
	stopped := make(chan error, 1)
	cmd.Cancel = func() error {
		err := stop()
		stopped <- err
		return err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	const prompt = "hello\n"
	reply := make([]byte, len(prompt))
	if _, err = io.WriteString(in, prompt); err == nil {
		_, err = io.ReadFull(out, reply)
	}
	cancel()
	exit := cmd.Wait()
	if err != nil || string(reply) != prompt {
		t.Fatalf("runtime echo = %q, error %v", reply, err)
	}
	select {
	case err := <-stopped:
		if err != nil || exit == nil || cmd.ProcessState.Success() {
			t.Fatalf("cancel = %v, exit = %v", err, exit)
		}
	default:
		t.Fatal("runtime exited before cancellation")
	}
}

// npm installs a .cmd shim. Its version and sign-in probes use the same
// headless path as a turn, with output redirected to the shell.
func TestWindowsRuntimeProbe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claude.cmd")
	if err := os.WriteFile(path, []byte("@echo off\r\necho %1 %2\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := runQuiet(t.Context(), path, "auth", "status")
	if err != nil || strings.TrimSpace(out) != "auth status" {
		t.Fatalf("probe = %q, error %v", out, err)
	}
}
