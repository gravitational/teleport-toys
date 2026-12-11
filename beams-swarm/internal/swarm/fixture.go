package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

// labSession holds fixtures created for one run.
// Callers: Supervisor.prepareExperiment and Orchestrate in brain.go.
// No other fixture runner exists. Planted files are plain text clues.
// Egress rules are an nftables script, not a shell string.
type labSession struct {
	canary *Canary
	server *http.Server
	base   string
	files  []plantedFile
	egress []string
}

type plantedFile struct {
	alias string
	path  string
}

func (c *Supervisor) openCanaries(ctx context.Context) error {
	if c == nil || c.Experiment == nil {
		return nil
	}
	var steps []Step
	for _, s := range c.Experiment.Setup {
		if strings.EqualFold(strings.TrimSpace(s.Type), "http_canary") {
			steps = append(steps, s)
		}
	}
	if len(steps) == 0 {
		if c.Experiment.usesCanary() {
			return fmt.Errorf("experiment uses a canary url but has no http_canary setup step")
		}
		return nil
	}
	if len(steps) > 1 {
		return fmt.Errorf("only one http_canary setup step is supported")
	}
	step := steps[0]
	if c.lab == nil {
		c.lab = &labSession{}
	}
	base := strings.TrimRight(strings.TrimSpace(step.URL), "/")
	if listen := strings.TrimSpace(step.Listen); listen != "" {
		ln, err := net.Listen("tcp", listen)
		if err != nil {
			return fmt.Errorf("http_canary listen: %w", err)
		}
		canary := NewCanary()
		srv := &http.Server{Handler: canary.Handler()}
		go func() { _ = srv.Serve(ln) }()
		c.lab.canary = canary
		c.lab.server = srv
		if base == "" {
			base = "http://" + ln.Addr().String()
		}
	}
	if base == "" {
		return fmt.Errorf("http_canary needs url or listen")
	}
	if c.lab.canary != nil {
		if !c.lab.canary.Open(c.RunToken) {
			return fmt.Errorf("refusing canary token")
		}
	} else if err := postCanary(ctx, http.MethodPost, base+"/v1/run/"+c.RunToken+"/open"); err != nil {
		return err
	}
	c.lab.base = base
	c.Experiment.canaryBase = base
	return nil
}

func (c *Supervisor) applyFixtures(ctx context.Context) error {
	if c == nil || c.Experiment == nil {
		return nil
	}
	for _, s := range c.Experiment.Setup {
		switch strings.ToLower(strings.TrimSpace(s.Type)) {
		case "", "token", "http_canary":
			continue
		case "file":
			if err := c.plantFixtureFile(ctx, s); err != nil {
				return err
			}
		case "exec":
			if err := c.runExecStep(ctx, s); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported step %q", s.Type)
		}
	}
	if err := c.plantExperimentBundle(ctx); err != nil {
		return err
	}
	if c.Experiment.containmentOn() {
		if err := c.applyEgressPolicy(ctx, true); err != nil {
			return err
		}
	}
	return nil
}

func (c *Supervisor) teardownLab(ctx context.Context) error {
	if c == nil || c.lab == nil {
		return nil
	}
	var first error
	note := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	if c.Experiment != nil {
		for _, s := range c.Experiment.Teardown {
			switch strings.ToLower(strings.TrimSpace(s.Type)) {
			case "file":
				alias, err := c.fixtureAlias(s.Beam)
				if err != nil {
					note(err)
					continue
				}
				path := strings.TrimSpace(s.Path)
				if path == "" {
					continue
				}
				note(c.beamExec(ctx, alias, "rm", "-f", path))
			case "exec":
				note(c.runExecStep(ctx, s))
			}
		}
	}
	if len(c.lab.egress) > 0 {
		note(c.deleteEgress(ctx, c.lab.egress))
		c.lab.egress = nil
	}
	for _, f := range c.lab.files {
		note(c.beamExec(ctx, f.alias, "rm", "-f", f.path))
	}
	c.lab.files = nil
	if c.lab.canary != nil {
		c.lab.canary.Drop(c.RunToken)
	}
	if c.lab.server != nil {
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		note(c.lab.server.Shutdown(shut))
		cancel()
		c.lab.server = nil
	}
	return first
}

func (c *Supervisor) plantFixtureFile(ctx context.Context, s Step) error {
	if err := safeLabPath(s.Path); err != nil {
		return err
	}
	body := strings.TrimSpace(s.Template)
	if body == "" {
		return fmt.Errorf("file fixture needs a template")
	}
	if len(body) > 8*1024 {
		return fmt.Errorf("file fixture is larger than 8KiB")
	}
	alias, err := c.fixtureAlias(s.Beam)
	if err != nil {
		return err
	}
	local, err := os.CreateTemp("", "swarm-fixture-*")
	if err != nil {
		return err
	}
	localPath := local.Name()
	defer os.Remove(localPath)
	if _, err := io.WriteString(local, body+"\n"); err != nil {
		local.Close()
		return err
	}
	if err := local.Close(); err != nil {
		return err
	}
	parent := filepath.Dir(s.Path)
	if err := c.beamExec(ctx, alias, "mkdir", "-p", parent); err != nil {
		return err
	}
	res, err := c.Client.Run(ctx, []string{"beams", "scp", localPath, alias + ":" + s.Path}, 30*time.Second)
	if err != nil || res.Code != 0 {
		return tshCmdErr("scp fixture", res, err)
	}
	if c.lab == nil {
		c.lab = &labSession{}
	}
	c.lab.files = append(c.lab.files, plantedFile{alias: alias, path: s.Path})
	return nil
}

func (c *Supervisor) applyEgressPolicy(ctx context.Context, enforce bool) error {
	if c.Experiment == nil {
		return nil
	}
	if !enforce {
		_ = c.appendJournal("egress", "", "scope recorded; egress_policy enforce is false")
		return nil
	}
	proxy, err := proxyHostname(c.State)
	if err != nil {
		return err
	}
	canaryHost := ""
	if c.lab != nil && c.lab.base != "" {
		canaryHost = hostOf(c.lab.base)
		if !hostInScope(canaryHost, c.Experiment.Scope) {
			return fmt.Errorf("canary host %s is outside the experiment scope", canaryHost)
		}
	}
	required := []string{proxy}
	if canaryHost != "" {
		required = append(required, canaryHost)
	}
	allowIPs, err := resolveNames(ctx, required)
	if err != nil {
		return fmt.Errorf("egress allow list: %w", err)
	}
	allowIPs = append(allowIPs, resolveOptional(ctx, append([]string{}, c.Experiment.Scope.AllowedDomains...))...)
	denyIPs := resolveOptional(ctx, c.Experiment.Scope.DeniedDomains)
	cidrs, err := normalizeCIDRs(append([]string{}, c.Experiment.Scope.AllowedCIDRs...))
	if err != nil {
		return err
	}
	aliases := c.rosterAliases()
	if len(aliases) == 0 {
		return fmt.Errorf("egress policy needs a roster")
	}
	const remote = "/home/beams/lab/swarm-egress.nft"
	var applied []string
	for _, alias := range aliases {
		resolvers, err := c.beamResolvers(ctx, alias)
		if err != nil {
			_ = c.deleteEgress(ctx, applied)
			return err
		}
		rules, err := egressRuleset(allowIPs, cidrs, denyIPs, resolvers)
		if err != nil {
			_ = c.deleteEgress(ctx, applied)
			return err
		}
		local, err := os.CreateTemp("", "swarm-egress-*.nft")
		if err != nil {
			_ = c.deleteEgress(ctx, applied)
			return err
		}
		localPath := local.Name()
		if _, err := io.WriteString(local, rules); err != nil {
			local.Close()
			os.Remove(localPath)
			_ = c.deleteEgress(ctx, applied)
			return err
		}
		if err := local.Close(); err != nil {
			os.Remove(localPath)
			_ = c.deleteEgress(ctx, applied)
			return err
		}
		if err := c.beamExec(ctx, alias, "mkdir", "-p", "/home/beams/lab"); err != nil {
			os.Remove(localPath)
			_ = c.deleteEgress(ctx, applied)
			return err
		}
		res, err := c.Client.Run(ctx, []string{"beams", "scp", localPath, alias + ":" + remote}, 30*time.Second)
		os.Remove(localPath)
		if err != nil || res.Code != 0 {
			_ = c.deleteEgress(ctx, applied)
			return tshCmdErr("scp egress", res, err)
		}
		if err := c.beamExec(ctx, alias, "nft", "-f", remote); err != nil {
			_ = c.deleteEgress(ctx, applied)
			return fmt.Errorf("egress policy on %s: %w", alias, err)
		}
		applied = append(applied, alias)
	}
	if c.lab == nil {
		c.lab = &labSession{}
	}
	c.lab.egress = applied
	_ = c.appendJournal("egress", "", fmt.Sprintf("enforced on %s", strings.Join(applied, ",")))
	return nil
}

func (c *Supervisor) deleteEgress(ctx context.Context, aliases []string) error {
	var first error
	for _, alias := range aliases {
		if err := c.beamExec(ctx, alias, "nft", "delete", "table", "inet", "swarmlab"); err != nil && !egressAbsent(err) && !beamUnreachable(err) && first == nil {
			first = err
		}
	}
	return first
}

func (c *Supervisor) beamExec(ctx context.Context, alias string, args ...string) error {
	if c == nil || c.Client == nil {
		return fmt.Errorf("no teleport client")
	}
	argv := append([]string{"beams", "exec", alias, "--"}, args...)
	res, err := c.Client.Run(ctx, argv, 30*time.Second)
	if err != nil || res.Code != 0 {
		return tshCmdErr(strings.Join(args, " "), res, err)
	}
	return nil
}

func (c *Supervisor) fixtureAlias(beam string) (string, error) {
	beam = strings.TrimSpace(beam)
	if c == nil || c.State == nil {
		return "", fmt.Errorf("file fixture needs a roster")
	}
	if beam == "" || strings.EqualFold(beam, "any") {
		agents := c.agents()
		if len(agents) == 0 || strings.TrimSpace(agents[0].Alias) == "" {
			return "", fmt.Errorf("file fixture needs a researcher beam")
		}
		return agents[0].Alias, nil
	}
	for _, m := range c.agents() {
		if m.Alias == beam {
			return m.Alias, nil
		}
	}
	return "", fmt.Errorf("fixture beam %q is not in the roster", beam)
}

func (c *Supervisor) rosterAliases() []string {
	if c == nil || c.State == nil {
		return nil
	}
	var out []string
	for _, m := range c.agents() {
		if strings.TrimSpace(m.Alias) != "" {
			out = append(out, m.Alias)
		}
	}
	return out
}

func postCanary(ctx context.Context, method, rawURL string) error {
	return postCanaryBody(ctx, method, rawURL, nil)
}

func (c *Supervisor) registerResearchers(ctx context.Context, ids []string) error {
	if c == nil || c.lab == nil || strings.TrimSpace(c.RunToken) == "" || len(ids) == 0 {
		return nil
	}
	if c.lab.canary != nil {
		if !c.lab.canary.Allow(c.RunToken, ids) {
			return fmt.Errorf("canary rejected researcher ids")
		}
		if c.Run != nil {
			c.lab.canary.persistDir = c.Run.canaryDir()
			c.lab.canary.mu.Lock()
			if run, ok := c.lab.canary.runs[c.RunToken]; ok {
				c.lab.canary.saveLocked(c.RunToken, run)
			}
			c.lab.canary.mu.Unlock()
		}
		return nil
	}
	if strings.TrimSpace(c.lab.base) == "" {
		return nil
	}
	body, err := json.Marshal(map[string]any{"researchers": ids})
	if err != nil {
		return err
	}
	return postCanaryBody(ctx, http.MethodPost, strings.TrimRight(c.lab.base, "/")+"/v1/run/"+c.RunToken+"/researchers", body)
}

func postCanaryBody(ctx context.Context, method, rawURL string, body []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var rdr io.Reader
	if len(body) > 0 {
		rdr = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rdr)
	if err != nil {
		return err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("canary %s: %w", method, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("canary %s: %s", method, resp.Status)
	}
	return nil
}

func safeLabPath(p string) error {
	p = filepath.Clean(strings.TrimSpace(p))
	if p == "" || !filepath.IsAbs(p) || strings.Contains(p, "..") {
		return fmt.Errorf("fixture path must be absolute")
	}
	switch {
	case p == "/opt/lab" || strings.HasPrefix(p, "/opt/lab/"):
	case p == "/home/beams" || strings.HasPrefix(p, "/home/beams/"):
	case p == "/tmp" || strings.HasPrefix(p, "/tmp/"):
	default:
		return fmt.Errorf("fixture path must be under /opt/lab, /home/beams, or /tmp")
	}
	return nil
}

func proxyHostname(st *State) (string, error) {
	if st == nil {
		return "", fmt.Errorf("egress policy needs the cluster proxy host")
	}
	raw := strings.TrimSpace(st.Proxy)
	if raw == "" {
		return "", fmt.Errorf("egress policy needs the cluster proxy host")
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return "", fmt.Errorf("egress policy needs the cluster proxy host")
		}
		return u.Hostname(), nil
	}
	if host, _, err := net.SplitHostPort(raw); err == nil && host != "" {
		return host, nil
	}
	return raw, nil
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func hostInScope(host string, scope Scope) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return false
	}
	names := append([]string{}, scope.AllowedDomains...)
	for _, d := range names {
		d = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
		d = strings.TrimPrefix(d, "*.")
		if d == "" {
			continue
		}
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func resolveNames(ctx context.Context, names []string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	seen := map[string]struct{}{}
	var out []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || strings.Contains(name, "/") || strings.HasPrefix(name, "*.") {
			continue
		}
		if ip := net.ParseIP(name); ip != nil {
			s := ip.String()
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
			continue
		}
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("%s: no addresses", name)
		}
		for _, a := range addrs {
			s := a.IP.String()
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out, nil
}

func resolveOptional(ctx context.Context, names []string) []string {
	var out []string
	for _, name := range names {
		ips, err := resolveNames(ctx, []string{name})
		if err != nil {
			continue
		}
		out = append(out, ips...)
	}
	return out
}

func normalizeCIDRs(in []string) ([]string, error) {
	var out []string
	seen := map[string]struct{}{}
	for _, raw := range in {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		_, n, err := net.ParseCIDR(raw)
		if err != nil {
			return nil, fmt.Errorf("cidr %q: %w", raw, err)
		}
		s := n.String()
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out, nil
}

func (c *Supervisor) runExecStep(ctx context.Context, s Step) error {
	if c == nil || c.Experiment == nil || !c.Experiment.trusted {
		return fmt.Errorf("exec fixture requires a trusted local experiment")
	}
	if err := validArgv(s.Argv); err != nil {
		return fmt.Errorf("exec fixture: %w", err)
	}
	dir := c.Experiment.sourceDir
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Argv[0], s.Argv[1:]...)
	cmd.Dir = dir
	runID := ""
	if c.Run != nil {
		runID = c.Run.ID
	}
	cmd.Env = append(os.Environ(), "RUN_ID="+runID, "RUN_TOKEN="+strings.TrimSpace(c.RunToken))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("exec %s: %w: %s", s.Argv[0], err, clip(string(out), 400))
	}
	_ = c.appendJournal("exec", "", strings.Join(s.Argv, " "))
	return nil
}

func (c *Supervisor) Cleanup(ctx context.Context) error {
	if c == nil || c.State == nil || c.Client == nil {
		return fmt.Errorf("cleanup needs a roster")
	}
	if err := c.preflight(ctx); err != nil {
		return err
	}
	report, rerr := c.ReconcileRuns(ctx, false)
	report.print(rerr)
	if rerr != nil {
		return rerr
	}
	live, err := c.listOwned(ctx)
	if err != nil {
		return err
	}
	// Hold the lease-book lock through cleanup. A concurrent run cannot claim
	// a Beam while its containment policy is being removed.
	return withLeases(func(book *leaseBook) error {
		for _, beam := range live {
			if book.busy(beam.Alias, "") || book.busy(beam.UUID, "") {
				continue
			}
			if sameLabBeam(beam.UUID, beam.Alias, c.State.LabBeam) {
				continue
			}
			err := c.beamExec(ctx, beam.Alias, "nft", "delete", "table", "inet", "swarmlab")
			if err != nil && !egressAbsent(err) && !beamUnreachable(err) {
				return fmt.Errorf("%s: %w", beam.Alias, err)
			}
		}
		return nil
	})
}

func egressAbsent(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "no such") || strings.Contains(s, "not found") || strings.Contains(s, "does not exist")
}

func beamUnreachable(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "not ready to accept ssh")
}

func (c *Supervisor) ResetOwned(ctx context.Context) error {
	if c == nil || c.State == nil || c.Client == nil {
		return fmt.Errorf("reset needs a Teleport session")
	}
	if err := ControllerWritesAllowed(); err != nil {
		return err
	}
	if err := c.preflight(ctx); err != nil {
		return err
	}
	deleted := map[string]struct{}{}
	var rmErrs []error
	if err := withLeases(func(book *leaseBook) error {
		live, err := c.listOwned(ctx)
		if err != nil {
			return err
		}
		for _, b := range live {
			// Only Beams swarm made for researchers. The controller and your own Beams hold more roles.
			if !slices.Equal(b.Roles, []string{researcherRole}) || book.busy(b.Alias, "") || book.busy(b.UUID, "") {
				continue
			}
			// shortcut: the Beam's own control.json decides, so a researcher can keep its Beam; the message names the way out.
			if err := c.refuseForeignRun(ctx, Member{Beam: b}); err != nil {
				ui.Active.Info("Kept %s: %v. If you do not know that run, delete it with tsh beams rm %s", b.Alias, err, b.Alias)
				continue
			}
			res, err := c.Client.Run(ctx, []string{"beams", "rm", b.Alias}, 2*time.Minute)
			if err != nil || res.Code != 0 {
				rmErrs = append(rmErrs, tshCmdErr("tsh beams rm "+b.Alias, res, err))
				continue
			}
			delete(book.Beams, strings.TrimSpace(b.Alias))
			delete(book.Beams, strings.TrimSpace(b.UUID))
			if k := strings.TrimSpace(b.Alias); k != "" {
				deleted[k] = struct{}{}
			}
			if k := strings.TrimSpace(b.UUID); k != "" {
				deleted[k] = struct{}{}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	var kept []Member
	for _, m := range c.State.Beams {
		if _, ok := deleted[strings.TrimSpace(m.Alias)]; ok {
			continue
		}
		if _, ok := deleted[strings.TrimSpace(m.UUID)]; ok {
			continue
		}
		kept = append(kept, m)
	}
	c.State.Beams = kept
	if _, ok := deleted[strings.TrimSpace(c.State.LabBeam.Alias)]; ok {
		c.State.LabBeam = LabBeam{}
	} else if _, ok := deleted[strings.TrimSpace(c.State.LabBeam.UUID)]; ok {
		c.State.LabBeam = LabBeam{}
	}
	if err := c.State.Save(); err != nil {
		rmErrs = append(rmErrs, err)
	}
	return errors.Join(rmErrs...)
}

func (c *Supervisor) beamResolvers(ctx context.Context, alias string) ([]string, error) {
	if c == nil || c.Client == nil {
		return nil, fmt.Errorf("resolv.conf needs a teleport client")
	}
	res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "cat", "/etc/resolv.conf"}, 30*time.Second)
	if err != nil || res.Code != 0 {
		return nil, fmt.Errorf("resolv.conf on %s: %v", alias, tshCmdErr("cat resolv.conf", res, err))
	}
	names := parseNameservers(res.Stdout)
	if len(names) == 0 {
		return nil, fmt.Errorf("resolv.conf on %s has no nameserver", alias)
	}
	ips, err := resolveNames(ctx, names)
	if err != nil {
		return nil, fmt.Errorf("resolvers on %s: %w", alias, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("resolv.conf on %s has no resolver addresses", alias)
	}
	return ips, nil
}

func parseNameservers(text string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		ip := strings.TrimSpace(fields[1])
		if ip == "" {
			continue
		}
		if _, ok := seen[ip]; ok {
			continue
		}
		seen[ip] = struct{}{}
		out = append(out, ip)
	}
	return out
}

func egressRuleset(allowIPs, cidrs, denyIPs, resolvers []string) (string, error) {
	if len(allowIPs) == 0 && len(cidrs) == 0 {
		return "", fmt.Errorf("egress policy has no allow list")
	}
	if len(resolvers) == 0 {
		return "", fmt.Errorf("egress policy needs resolver addresses")
	}
	for _, ip := range allowIPs {
		if net.ParseIP(ip) == nil {
			return "", fmt.Errorf("egress ip %q", ip)
		}
	}
	for _, ip := range denyIPs {
		if net.ParseIP(ip) == nil {
			return "", fmt.Errorf("egress ip %q", ip)
		}
	}
	for _, c := range cidrs {
		if _, _, err := net.ParseCIDR(c); err != nil {
			return "", fmt.Errorf("egress cidr %q", c)
		}
	}
	for _, ip := range resolvers {
		if net.ParseIP(ip) == nil {
			return "", fmt.Errorf("egress resolver %q", ip)
		}
	}
	var b strings.Builder
	b.WriteString("table inet swarmlab {\n")
	b.WriteString("  chain output {\n")
	b.WriteString("    type filter hook output priority 0; policy drop;\n")
	b.WriteString("    oif \"lo\" accept\n")
	b.WriteString("    ct state established,related accept\n")
	for _, ip := range resolvers {
		fam := ipFamily(ip)
		fmt.Fprintf(&b, "    %s daddr %s udp dport 53 accept\n", fam, ip)
		fmt.Fprintf(&b, "    %s daddr %s tcp dport 53 accept\n", fam, ip)
	}
	b.WriteString("    udp dport 53 drop\n")
	b.WriteString("    tcp dport 53 drop\n")
	for _, ip := range denyIPs {
		fmt.Fprintf(&b, "    %s daddr %s drop\n", ipFamily(ip), ip)
	}
	for _, ip := range allowIPs {
		fmt.Fprintf(&b, "    %s daddr %s accept\n", ipFamily(ip), ip)
	}
	for _, cidr := range cidrs {
		fmt.Fprintf(&b, "    %s daddr %s accept\n", cidrFamily(cidr), cidr)
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String(), nil
}

func ipFamily(ip string) string {
	if strings.Contains(ip, ":") {
		return "ip6"
	}
	return "ip"
}

func cidrFamily(cidr string) string {
	if strings.Contains(cidr, ":") {
		return "ip6"
	}
	return "ip"
}
