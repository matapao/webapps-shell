//go:build ignore

// Only installers/build.sh runs this helper. Neither the original file nor
// its path goes into the overlay, the source tree or the build arguments.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/matapao/webapps-shell/internal/shell"
)

func main() {
	if !prepare() {
		fmt.Fprintln(os.Stderr, "ENROLL_FILE must be an external installer configuration with enrollment-only public credentials")
		os.Exit(1)
	}
}

func prepare() bool {
	file, err := filepath.EvalSymlinks(os.Getenv("ENROLL_FILE"))
	if err != nil || !filepath.IsAbs(file) || len(os.Args) < 2 {
		return false
	}
	for _, dir := range append(os.Args[2:], ".") {
		if dir == "" {
			continue
		}
		base, err := filepath.Abs(dir)
		if err != nil {
			return false
		}
		base, err = filepath.EvalSymlinks(base)
		if err != nil {
			return false
		}
		rel, err := filepath.Rel(base, file)
		if err != nil || filepath.IsLocal(rel) {
			return false
		}
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return false
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	defer clear(raw)
	config, err := shell.InstallerEnrollment(raw)
	if err != nil {
		return false
	}
	work := os.Args[1]
	data := filepath.Join(work, "enroll.json")
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{"internal/shell/enroll.empty": data}})
	return err == nil && os.WriteFile(data, config, 0o600) == nil &&
		os.WriteFile(filepath.Join(work, "overlay.json"), overlay, 0o600) == nil
}
