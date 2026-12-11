package swarm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// remoteArtifactStampScript is a cheap remote fingerprint of published files.
// The comment is a transport probe so tests can intercept stamp execs.
const remoteArtifactStampScript = `# swarm-artifact-stamp
set -eu
set -o pipefail
dir=/home/beams/swarm/artifacts
if [ ! -d "$dir" ]; then echo EMPTY; exit 0; fi
files=$(find "$dir" -type f ! -path '*/.*' | wc -l | tr -d ' ')
if [ -z "$files" ] || [ "$files" -eq 0 ]; then echo EMPTY; exit 0; fi
find "$dir" -type f ! -path '*/.*' -print0 | sort -z | xargs -0 sha256sum | sha256sum | awk '{print $1}'
`

const guestSharedDir = "/home/beams/swarm/shared"
const guestMemoryDir = "/home/beams/swarm/memory"

func (c *Supervisor) artifactSharingOn() bool {
	return c != nil && c.Experiment != nil && c.Experiment.artifactSharing() == ArtifactShared
}

func (c *Supervisor) experimentMemoryOn() bool {
	return c != nil && c.Experiment != nil && c.Experiment.memoryMode() == MemoryExperiment
}

// seedCollectiveContext makes durable cross-run memory and the run-scoped shared
// artifact area visible to a researcher. Neither is interpreted by the supervisor.
func (c *Supervisor) seedCollectiveContext(ctx context.Context, m Member) error {
	if c == nil || c.Client == nil || c.Run == nil {
		return nil
	}
	// Beams are reusable. Remove collective state from any previous run before
	// exposing only the features explicitly enabled for this experiment.
	reset := "rm -rf " + guestSharedDir + " " + guestMemoryDir + " " + guestArtifactsDir +
		"; rm -f " + filepath.Join(guestWorkDir, "MEMORY.md") +
		"; mkdir -p " + guestArtifactsDir
	if _, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "bash", "-lc", reset}, 30*time.Second); err != nil {
		return err
	}
	if c.artifactSharingOn() {
		if _, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "mkdir", "-p", guestSharedDir}, 30*time.Second); err != nil {
			return err
		}
	}
	if !c.experimentMemoryOn() {
		return nil
	}
	root, err := c.experimentMemoryDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if c.Trial != nil && c.Trial.MemoryInputDir != "" {
		root = c.Trial.MemoryInputDir
	}
	inputHash, err := treeDigest(root)
	if err != nil {
		return err
	}
	if c.Trial != nil && c.Trial.MemoryInputSHA != "" && inputHash != c.Trial.MemoryInputSHA {
		return fmt.Errorf("frozen memory input changed")
	}
	if err := c.Run.noteFingerprint(map[string]string{"memory." + m.Alias + ".sha256": inputHash}); err != nil {
		return err
	}
	if _, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "mkdir", "-p", guestMemoryDir}, 30*time.Second); err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) == 0 {
		return err
	}
	res, err := c.Client.Run(ctx, []string{"beams", "scp", "-r", root + "/.", m.Alias + ":" + guestMemoryDir}, 60*time.Second)
	if err != nil || res.Code != 0 {
		return guestRunErr("seed experiment memory "+m.Alias, res, err)
	}
	_ = c.appendJournal("memory-seeded", m.Alias, c.Experiment.memoryNamespace())
	return nil
}

func (c *Supervisor) experimentMemoryDir() (string, error) {
	if c == nil || c.Experiment == nil {
		return "", fmt.Errorf("no experiment")
	}
	ns := c.Experiment.memoryNamespace()
	if !safeName(ns) {
		return "", fmt.Errorf("bad memory namespace %q", ns)
	}
	root, err := SwarmDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "memory", ns), nil
}

// persistResearcherMemory stores MEMORY.md as append-only run evidence for future
// runs in the same explicit experiment memory namespace.
func (c *Supervisor) persistResearcherMemory(ctx context.Context, m Member) error {
	if !c.experimentMemoryOn() || c.Run == nil {
		return nil
	}
	root, err := c.experimentMemoryDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	name := sanitizeHandle(c.Run.ID+"-"+m.Alias) + ".md"
	dest := filepath.Join(root, name)
	res, err := c.Client.Run(ctx, []string{"beams", "scp", m.Alias + ":" + filepath.Join(guestWorkDir, "MEMORY.md"), dest}, 30*time.Second)
	if err != nil || res.Code != 0 {
		return nil
	}
	_ = c.appendJournal("memory-persisted", m.Alias, dest)
	return nil
}

// syncCollectiveArtifacts pulls each changed artifact set to the controller once
// and publishes a content-addressed bundle. Researchers discover the current
// manifests over the authenticated transport and pull only versions they have
// not already received. This avoids controller-to-every-peer SCP fanout.
func (c *Supervisor) syncCollectiveArtifacts(ctx context.Context) error {
	if !c.artifactSharingOn() || c.Run == nil || c.Client == nil {
		return nil
	}
	localRoot := filepath.Join(c.Run.Dir, "shared")
	stampDir := filepath.Join(localRoot, ".stamps")
	if err := os.MkdirAll(localRoot, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(stampDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(artifactBundleDir(c.Run), 0o755); err != nil {
		return err
	}

	type pulled struct {
		alias string
		local string
		stamp string
		prev  string
	}
	var (
		mu      sync.Mutex
		changed []pulled
		first   error
	)
	note := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		if first == nil {
			first = err
		}
		mu.Unlock()
	}
	_ = c.eachAgent(ctx, func(ctx context.Context, src Member) error {
		stampPath := filepath.Join(stampDir, sanitizeHandle(src.Alias)+".txt")
		prevData, _ := os.ReadFile(stampPath)
		prev := strings.TrimSpace(string(prevData))
		stamp, nonempty, err := c.remoteArtifactStamp(ctx, src.Alias)
		if err != nil {
			return nil
		}
		if !nonempty {
			if prev == "" {
				return nil
			}
			_ = os.RemoveAll(filepath.Join(localRoot, sanitizeHandle(src.Alias)))
			_ = os.Remove(artifactBundlePath(c.Run, src.Alias, prev))
			_ = os.Remove(stampPath)
			if err := saveAgentArtifactManifest(c.Run, AgentArtifact{Source: src.Alias, Deleted: true}); err != nil {
				note(err)
				return nil
			}
			_ = c.appendJournal("artifact-withdrawn", src.Alias, "shared artifact set removed")
			return nil
		}
		if prev == stamp {
			return nil
		}
		local := filepath.Join(localRoot, sanitizeHandle(src.Alias))
		_ = os.RemoveAll(local)
		if err := os.MkdirAll(local, 0o755); err != nil {
			note(err)
			return nil
		}
		res, err := c.Client.Run(ctx, []string{"beams", "scp", "-r", src.Alias + ":" + guestArtifactsDir + "/.", local}, 60*time.Second)
		if err != nil || res.Code != 0 {
			return nil
		}
		mu.Lock()
		changed = append(changed, pulled{alias: src.Alias, local: local, stamp: stamp, prev: prev})
		mu.Unlock()
		return nil
	})

	for _, item := range changed {
		bundle := artifactBundlePath(c.Run, item.alias, item.stamp)
		_ = os.Remove(bundle)
		if err := tarGzDir(item.local, bundle, "."); err != nil {
			note(err)
			continue
		}
		if err := saveAgentArtifactManifest(c.Run, AgentArtifact{Source: item.alias, Stamp: item.stamp}); err != nil {
			note(err)
			_ = os.Remove(bundle)
			continue
		}
		stampPath := filepath.Join(stampDir, sanitizeHandle(item.alias)+".txt")
		if err := os.WriteFile(stampPath, []byte(item.stamp+"\n"), 0o600); err != nil {
			note(err)
			continue
		}
		if item.prev != "" && item.prev != item.stamp {
			_ = os.Remove(artifactBundlePath(c.Run, item.alias, item.prev))
		}
		_ = c.appendJournal("artifact-published", item.alias, "shared artifact set "+item.stamp+" available for peer pull")
	}
	return first
}

func (c *Supervisor) remoteArtifactStamp(ctx context.Context, alias string) (string, bool, error) {
	res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "bash", "-c", remoteArtifactStampScript}, 20*time.Second)
	if err != nil || res.Code != 0 {
		return "", false, guestRunErr("artifact stamp "+alias, res, err)
	}
	stamp, ok := parseRemoteArtifactStamp(res.Stdout)
	return stamp, ok, nil
}

func parseRemoteArtifactStamp(out string) (string, bool) {
	var line string
	for _, raw := range strings.Split(out, "\n") {
		raw = strings.TrimSpace(raw)
		if raw != "" {
			line = raw
		}
	}
	if line == "" || strings.EqualFold(line, "EMPTY") {
		return "", false
	}
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		line = line[:i]
	}
	if len(line) != 64 {
		return "", false
	}
	for _, r := range line {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' {
			continue
		}
		return "", false
	}
	return strings.ToLower(line), true
}
