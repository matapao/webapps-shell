//go:build windows

// Command probe stands in for Claude Code in the MSIX test. It calls no model:
// it records what a program started by the packaged WebApps can see and change.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func identity() string {
	buf := make([]uint16, 512)
	n := uint32(len(buf))
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetCurrentPackageFullName")
	status, _, _ := proc.Call(uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0]))) //nolint:gosec // G103: a bounded buffer for a name.
	if status != 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func mcp(config string) (readable bool, status string) {
	b, err := os.ReadFile(config) //nolint:gosec // the file the shell names
	if err != nil {
		return false, err.Error()
	}
	var c struct {
		MCPServers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return false, err.Error()
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"probe","version":"0"}}}`
	req, err := http.NewRequest(http.MethodPost, c.MCPServers["webapps"].URL, strings.NewReader(body)) //nolint:noctx,gosec // the shell's own loopback address
	if err != nil {
		return true, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return true, err.Error()
	}
	_ = res.Body.Close()
	return true, res.Status
}

func main() {
	switch {
	case len(os.Args) > 1 && os.Args[1] == "--version":
		fmt.Println("0.0.0 (MSIX probe)")
		return
	case len(os.Args) > 1 && os.Args[1] == "auth":
		return
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	cwd, cwdErr := os.Getwd()
	report := map[string]any{"identity": identity(), "cwd": cwd, "temp": os.TempDir()}
	if cwdErr != nil {
		report["cwdError"] = cwdErr.Error()
	}
	names := []string{}
	entries, err := os.ReadDir(cwd)
	if err != nil {
		report["listError"] = err.Error()
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	report["sees"] = names
	if err := os.WriteFile(filepath.Join(cwd, "agent.txt"), []byte("written by the agent"), 0o600); err != nil {
		report["writeError"] = err.Error()
	}
	for i, a := range os.Args {
		if a == "--mcp-config" && i+1 < len(os.Args) {
			report["mcpConfigReadable"], report["mcp"] = mcp(os.Args[i+1])
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		dir := filepath.Join(home, "msix-probe")
		_ = os.MkdirAll(dir, 0o700)
		b, _ := json.Marshal(report)
		_ = os.WriteFile(filepath.Join(dir, "agent.json"), b, 0o600)
	}
	fmt.Println(`{"type":"result","subtype":"success","is_error":false,"result":"probe done"}`)
}
