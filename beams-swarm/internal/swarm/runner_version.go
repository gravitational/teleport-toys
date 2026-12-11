package swarm

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// Only probe the native Beam CLIs. A custom command is never executed as a
// version probe, and unavailable metadata cannot fail a researcher.
func providerVersion(ctx context.Context, p ProviderSpec) string {
	if len(p.Argv) > 0 || (p.Provider != "claude" && p.Provider != "codex") {
		return ""
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probe, p.Provider, "--version").Output()
	if err != nil {
		return ""
	}
	return clip(oneLine(strings.TrimSpace(string(out))), 120)
}
