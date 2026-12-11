package core

import (
	"fmt"
	"os"
	"path/filepath"
)

// FindRepoRoot walks up from cwd until it sees go.mod.
func FindRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("not inside the beam-swarm repository")
		}
		dir = parent
	}
}
