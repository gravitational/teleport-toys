package swarm

import (
	"os"
	"path/filepath"
	"strings"
)

// storeExperimentsDir is the controller catalog: $BEAM_SWARM_DIR/experiments.
// Dashboard creates and swarm run both use this so state lives with the
// rest of the controller store, not the process working directory.
func storeExperimentsDir() string {
	root := strings.TrimSpace(os.Getenv("BEAM_SWARM_DIR"))
	if root == "" && onControllerBeam() {
		dir, err := SwarmDir()
		if err != nil {
			return ""
		}
		root = dir
	}
	if root == "" {
		return ""
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return filepath.Join(root, experimentsDir)
	}
	return filepath.Join(abs, experimentsDir)
}

func writeCatalog() string {
	if dir := storeExperimentsDir(); dir != "" {
		return dir
	}
	return experimentsDir
}

func experimentCatalogs() []string {
	var out []string
	seen := map[string]struct{}{}
	add := func(dir string) {
		if strings.TrimSpace(dir) == "" {
			return
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			abs = dir
		}
		if _, ok := seen[abs]; ok {
			return
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
	}
	add(storeExperimentsDir())
	add(experimentsDir)
	return out
}

func experimentInCatalogs(catalog, name string) (string, string, error) {
	catalogs := append([]string{catalog}, experimentCatalogs()...)
	for _, cat := range catalogs {
		if strings.TrimSpace(cat) == "" {
			continue
		}
		path, err := experimentFile(cat, name)
		if err == nil {
			return path, cat, nil
		}
	}
	return "", "", errNoExperiment
}

func locateExperiment(name string, catalogs ...string) (string, error) {
	if len(catalogs) == 0 {
		catalogs = experimentCatalogs()
	}
	var last error
	for _, catalog := range catalogs {
		path, err := experimentFile(catalog, name)
		if err == nil {
			return path, nil
		}
		last = err
	}
	if last != nil {
		return "", last
	}
	return "", errNoExperiment
}

func catalogCandidates(ref string) []string {
	var out []string
	add := func(p string) {
		if p != "" {
			out = append(out, p)
		}
	}
	base, err := experimentBase(ref)
	short := !strings.Contains(ref, "/") && !strings.Contains(ref, string(filepath.Separator))
	for _, catalog := range experimentCatalogs() {
		if err == nil {
			add(filepath.Join(catalog, base, "experiment.yaml"))
			add(filepath.Join(catalog, base+".yaml"))
		}
		if short {
			add(filepath.Join(catalog, ref, "experiment.yaml"))
			add(filepath.Join(catalog, ref))
			if !strings.HasSuffix(ref, ".yaml") {
				add(filepath.Join(catalog, ref+".yaml"))
			}
		}
	}
	return out
}

// promoteExperimentsToStore copies cwd catalog files into the controller
// store so a definition created before this layout still launches.
func promoteExperimentsToStore(root string) {
	dst := filepath.Join(root, experimentsDir)
	src, err := filepath.Abs(experimentsDir)
	if err != nil || src == dst {
		return
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		from := filepath.Join(src, name)
		to := filepath.Join(dst, name)
		if _, err := os.Stat(to); err == nil {
			continue
		}
		if entry.IsDir() {
			_ = copyTree(from, to)
			continue
		}
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}
		_ = copyFile(from, to)
	}
}
