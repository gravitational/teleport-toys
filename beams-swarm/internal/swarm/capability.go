package swarm

import (
	"context"
	"fmt"
	"strings"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

// checkResearcherCapability asks whether each researcher machine can do
// autonomous work: a shell, a writable workspace, disk, and a TLS trust
// store. It does not look for particular tools.
func (c *Supervisor) checkResearcherCapability(ctx context.Context) error {
	if c == nil || c.State == nil || c.Client == nil {
		return fmt.Errorf("capability check needs a roster")
	}
	roster := c.agents()
	resources := make([]ui.Resource, 0, len(roster))
	for _, m := range roster {
		if strings.TrimSpace(m.Alias) == "" {
			continue
		}
		resources = append(resources, ui.Resource{ID: beamProgressID(m), Type: "Beam", Name: m.Alias, Operation: "checking", Done: "done"})
	}
	if len(resources) == 0 {
		return fmt.Errorf("capability check needs a roster")
	}
	p := ui.Active.BeginProgress(fmt.Sprintf("Checking %d Beams", len(resources)), resources, ui.ProgressOptions{})
	defer p.Close()
	script := capabilityScript(c.experimentExpectsNetwork())
	return c.eachAgent(ctx, func(ctx context.Context, m Member) error {
		id := beamProgressID(m)
		p.Start(id, "workspace and TLS trust store")
		if err := c.beamExec(ctx, strings.TrimSpace(m.Alias), "bash", "-lc", script); err != nil {
			p.Finish(id, "", "", err)
			return fmt.Errorf("researcher %s cannot support autonomous work: %w", m.Alias, err)
		}
		p.Finish(id, "", "", nil)
		return nil
	})
}

func (c *Supervisor) experimentExpectsNetwork() bool {
	if c == nil || c.Experiment == nil {
		return false
	}
	if c.Experiment.containmentOn() {
		return true
	}
	s := c.Experiment.Scope
	return len(s.AllowedDomains)+len(s.AllowedCIDRs) > 0
}

func capabilityScript(needNet bool) string {
	net := ""
	if needNet {
		net = "grep -Eq '^nameserver[[:space:]]+' /etc/resolv.conf\n"
	}
	return `set -eu
command -v bash >/dev/null
mkdir -p /home/beams/swarm/work
test -w /home/beams/swarm/work
kb=$(df -P /home/beams/swarm | awk 'NR==2 {print $4}')
test "$kb" -ge 204800
if [ ! -d /etc/ssl/certs ] && [ ! -f /etc/ssl/cert.pem ]; then
  echo "no TLS trust store" >&2
  exit 1
fi
` + net + `echo CAPABILITY_OK
`
}
