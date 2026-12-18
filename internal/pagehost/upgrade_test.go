package pagehost

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestWorkerUpgrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "upgrade.test.mjs")
	cmd.Stdin = strings.NewReader(index)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("worker upgrade: %v\n%s", err, output)
	}
}
