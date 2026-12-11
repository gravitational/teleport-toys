package swarm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const guestExperimentDir = "/home/beams/swarm/experiment"

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported bundle file: %s", rel)
		}
		if err := copyFile(path, out); err != nil {
			return err
		}
		return os.Chmod(out, info.Mode().Perm())
	})
}

func (c *Supervisor) snapshotExperimentBundle() error {
	if c == nil || c.Experiment == nil || c.Run == nil {
		return nil
	}
	dst := filepath.Join(c.Run.Dir, "experiment")
	if c.Experiment.sourcePath == filepath.Join(dst, "experiment.yaml") {
		return nil
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if strings.TrimSpace(c.Experiment.bundleDir) != "" {
		if err := copyTree(c.Experiment.bundleDir, dst); err != nil {
			return err
		}
		c.Experiment.bundleDir = dst
	} else {
		if strings.TrimSpace(c.Experiment.sourcePath) == "" {
			return nil
		}
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		if err := copyFile(c.Experiment.sourcePath, filepath.Join(dst, "experiment.yaml")); err != nil {
			return err
		}
		if c.Experiment.contextLocal != "" {
			contextPath, err := safeContextPath(dst, c.Experiment.Context)
			if err != nil {
				return err
			}
			if err := copyFile(c.Experiment.contextLocal, contextPath); err != nil {
				return err
			}
		}
	}
	c.Experiment.sourceDir = dst
	c.Experiment.sourcePath = filepath.Join(dst, "experiment.yaml")
	if err := c.Experiment.attachContext(c.Experiment.sourcePath); err != nil {
		return err
	}
	sum, err := treeDigest(dst)
	if err != nil {
		return err
	}
	c.Experiment.InputSHA = sum
	return nil
}

func (c *Supervisor) plantExperimentBundle(ctx context.Context) error {
	if c == nil || c.Experiment == nil || c.Client == nil {
		return nil
	}
	if strings.TrimSpace(c.Experiment.bundleDir) == "" {
		return c.plantContext(ctx)
	}
	if err := c.plantContext(ctx); err != nil {
		return err
	}
	src := filepath.Join(c.Experiment.bundleDir, "researcher")
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		return nil
	}
	return c.eachAgent(ctx, func(ctx context.Context, m Member) error {
		return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(src, path)
			if err != nil {
				return err
			}
			dest := filepath.Join(guestExperimentDir, rel)
			if info.IsDir() {
				return c.beamExec(ctx, m.Alias, "mkdir", "-p", dest)
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			if err := c.beamExec(ctx, m.Alias, "mkdir", "-p", filepath.Dir(dest)); err != nil {
				return err
			}
			res, err := c.Client.Run(ctx, []string{"beams", "scp", path, m.Alias + ":" + dest}, 60*time.Second)
			if err != nil || res.Code != 0 {
				return tshCmdErr("copy experiment bundle "+m.Alias+" "+rel, res, err)
			}
			return nil
		})
	})
}

func (ch Experiment) guestExperimentPath() string {
	if strings.TrimSpace(ch.bundleDir) != "" {
		return guestExperimentDir
	}
	return ch.guestContextPath()
}

func (ch Experiment) validateBundle() error {
	if strings.TrimSpace(ch.bundleDir) == "" {
		return nil
	}
	for _, name := range []string{"researcher", "supervisor"} {
		p := filepath.Join(ch.bundleDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return fmt.Errorf("%s must be a directory", name)
		}
	}
	return nil
}
