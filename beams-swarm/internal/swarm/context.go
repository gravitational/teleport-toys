package swarm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxContextBytes = 256 * 1024

func (ch *Experiment) attachContext(yamlPath string) error {
	if ch == nil {
		return nil
	}
	dir := filepath.Dir(yamlPath)
	requested := strings.TrimSpace(ch.Context)
	if requested == "" {
		return nil
	}
	resolved, err := safeContextPath(dir, requested)
	if err != nil {
		return err
	}
	st, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("context %q: %w", requested, err)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("context %q is not a file", requested)
	}
	local := resolved
	data, err := os.ReadFile(local)
	if err != nil {
		return fmt.Errorf("context %s: %w", local, err)
	}
	if len(data) > maxContextBytes {
		return fmt.Errorf("context is larger than 256KiB")
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return fmt.Errorf("context is empty")
	}
	sum := sha256.Sum256(data)
	ch.contextLocal = local
	ch.ContextSHA = hex.EncodeToString(sum[:])
	return nil
}

func (ch Experiment) guestContextPath() string {
	if strings.TrimSpace(ch.contextLocal) == "" && strings.TrimSpace(ch.ContextSHA) == "" {
		return ""
	}
	return guestContextFile
}

func safeContextPath(root, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || filepath.IsAbs(rel) {
		return "", fmt.Errorf("context path must be relative to the experiment file")
	}
	if strings.Contains(rel, "\\") {
		return "", fmt.Errorf("context path %q", rel)
	}
	cleaned := filepath.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("context path escapes the experiment directory")
	}
	target := filepath.Join(root, cleaned)
	relToRoot, err := filepath.Rel(root, target)
	if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("context path escapes the experiment directory")
	}
	return target, nil
}

func (c *Supervisor) plantContext(ctx context.Context) error {
	if c == nil || c.Experiment == nil {
		return nil
	}
	local := strings.TrimSpace(c.Experiment.contextLocal)
	if local == "" {
		return nil
	}
	if c.Run != nil {
		if err := copyFile(local, filepath.Join(c.Run.Dir, "context.md")); err != nil {
			return fmt.Errorf("record context: %w", err)
		}
	}
	if len(c.rosterAliases()) == 0 {
		return fmt.Errorf("context file needs a researcher beam")
	}
	dest := guestContextFile
	err := c.eachAgent(ctx, func(ctx context.Context, m Member) error {
		if err := c.beamExec(ctx, m.Alias, "mkdir", "-p", filepath.Dir(dest)); err != nil {
			return err
		}
		if c.Client == nil {
			return fmt.Errorf("scp context needs a teleport client")
		}
		res, err := c.Client.Run(ctx, []string{"beams", "scp", local, m.Alias + ":" + dest}, 30*time.Second)
		if err != nil || res.Code != 0 {
			return tshCmdErr("scp context", res, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	_ = c.appendJournal("context", "", dest)
	return nil
}

func copyExperimentContext(srcYaml, destYaml string, destBody []byte) error {
	src, err := LoadExperiment(srcYaml)
	if err != nil {
		return err
	}
	if strings.TrimSpace(src.contextLocal) == "" {
		return nil
	}
	destDir := filepath.Dir(destYaml)
	name := src.Context
	if !yamlMapsContext(destBody) {
		stem := strings.TrimSuffix(filepath.Base(destYaml), filepath.Ext(destYaml))
		name = stem + ".context.md"
	}
	dest, err := safeContextPath(destDir, name)
	if err != nil {
		return err
	}
	if samePath(dest, src.contextLocal) {
		return nil
	}
	return copyFile(src.contextLocal, dest)
}

func samePath(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	return errA == nil && errB == nil && absA == absB
}

func yamlMapsContext(raw []byte) bool {
	for _, line := range strings.Split(string(raw), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if strings.HasPrefix(trim, "context:") {
			return true
		}
	}
	return false
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}
