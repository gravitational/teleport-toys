package swarm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const maxExperimentYAML = 1 << 20

type ExperimentYAMLView struct {
	Revision string `json:"revision"`
	YAML     string `json:"yaml"`
}

type experimentYAMLWrite struct {
	Revision string `json:"revision,omitempty"`
	YAML     string `json:"yaml"`
}

// dashboardRead protects operator-only source such as raw experiment YAML.
// Loopback dashboards are trusted the same way as existing writes. Published
// dashboards require a Teleport identity that passed teleportAuth.
func dashboardRead(w http.ResponseWriter, r *http.Request) bool {
	if localSameOrigin(r) {
		return true
	}
	if _, ok := teleportOperator(r); ok {
		return true
	}
	http.Error(w, "experiment source is only available to a Teleport operator or the local dashboard", http.StatusForbidden)
	return false
}

func getExperimentYAMLHandler(w http.ResponseWriter, r *http.Request) {
	if !dashboardRead(w, r) {
		return
	}
	view, err := readExperimentYAML(experimentsDir, r.PathValue("name"))
	if err != nil {
		if errors.Is(err, errNoExperiment) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, view)
}

func createExperimentYAMLHandler(w http.ResponseWriter, r *http.Request) {
	if !dashboardWrite(w, r) {
		return
	}
	var req experimentYAMLWrite
	if err := decodeExperimentYAMLRequest(w, r, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name, err := createExperimentYAML(req.YAML)
	switch {
	case errors.Is(err, errExperimentExists):
		http.Error(w, "An experiment with this name already exists.", http.StatusConflict)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		writeJSONStatus(w, http.StatusCreated, map[string]string{"id": name})
	}
}

func updateExperimentYAMLHandler(w http.ResponseWriter, r *http.Request) {
	if !dashboardWrite(w, r) {
		return
	}
	var req experimentYAMLWrite
	if err := decodeExperimentYAMLRequest(w, r, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := updateExperimentYAML(experimentsDir, r.PathValue("name"), req.Revision, req.YAML); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errNoExperiment) {
			status = http.StatusNotFound
		}
		if errors.Is(err, errExperimentChanged) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	view, err := readExperimentYAML(experimentsDir, r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, view)
}

func decodeExperimentYAMLRequest(w http.ResponseWriter, r *http.Request, out *experimentYAMLWrite) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*maxExperimentYAML))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid experiment YAML request: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("invalid experiment YAML request")
	}
	if strings.TrimSpace(out.YAML) == "" {
		return fmt.Errorf("experiment YAML is empty")
	}
	if len(out.YAML) > maxExperimentYAML {
		return fmt.Errorf("experiment YAML is larger than 1 MiB")
	}
	return nil
}

func readExperimentYAML(catalog, name string) (ExperimentYAMLView, error) {
	path, _, err := experimentInCatalogs(catalog, name)
	if err != nil {
		return ExperimentYAMLView{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ExperimentYAMLView{}, err
	}
	if len(data) > maxExperimentYAML {
		return ExperimentYAMLView{}, fmt.Errorf("experiment is too large")
	}
	return ExperimentYAMLView{Revision: experimentRevision(data), YAML: string(data)}, nil
}

func validateDashboardYAML(raw []byte) (Experiment, error) {
	if len(raw) == 0 || len(raw) > maxExperimentYAML {
		return Experiment{}, fmt.Errorf("experiment YAML must be between 1 byte and 1 MiB")
	}
	var ch Experiment
	if err := yaml.Unmarshal(raw, &ch); err != nil {
		return Experiment{}, fmt.Errorf("parse experiment: %w", err)
	}
	ch.ID = strings.TrimSpace(ch.ID)
	ch.Goal = strings.TrimSpace(ch.Goal)
	if ch.ID == "" {
		return Experiment{}, fmt.Errorf("experiment id is required")
	}
	if _, err := experimentBase(ch.ID); err != nil {
		return Experiment{}, err
	}
	if ch.Goal == "" {
		return Experiment{}, fmt.Errorf("goal required")
	}
	ch.normalize()
	if err := ch.validate(); err != nil {
		return Experiment{}, err
	}
	return ch, nil
}

func createExperimentYAML(raw string) (_ string, retErr error) {
	body := []byte(raw)
	ch, err := validateDashboardYAML(body)
	if err != nil {
		return "", err
	}
	base, err := experimentBase(ch.ID)
	if err != nil {
		return "", err
	}
	if existing, err := existingExperimentPath(base); err != nil {
		return "", err
	} else if existing != "" {
		return "", errExperimentExists
	}
	if err := refuseLaptopLiveStore(); err != nil {
		return "", err
	}
	catalog := writeCatalog()
	if err := os.MkdirAll(catalog, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(catalog, base+".yaml")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", errExperimentExists
		}
		return "", err
	}
	created := true
	defer func() {
		if retErr != nil && created {
			_ = os.Remove(path)
		}
	}()
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if _, err := LoadExperiment(path); err != nil {
		return "", err
	}
	created = false
	return base, nil
}

func updateExperimentYAML(catalog, name, revision, raw string) error {
	experimentEditMu.Lock()
	defer experimentEditMu.Unlock()

	path, err := editableExperimentPath(catalog, name)
	if err != nil {
		return err
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if revision == "" || revision != experimentRevision(before) {
		return errExperimentChanged
	}
	var current Experiment
	if err := yaml.Unmarshal(before, &current); err != nil {
		return fmt.Errorf("parse current experiment: %w", err)
	}
	next, err := validateDashboardYAML([]byte(raw))
	if err != nil {
		return err
	}
	if strings.TrimSpace(current.ID) != strings.TrimSpace(next.ID) {
		return fmt.Errorf("experiment id cannot be changed in the YAML editor")
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".experiment-yaml-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	latest, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if experimentRevision(latest) != revision {
		return errExperimentChanged
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if _, err := LoadExperiment(path); err != nil {
		// The semantic validator above cannot see bundle-relative files. Restore
		// the previous source if full loading detects a broken bundle/context.
		rollback, rerr := os.CreateTemp(filepath.Dir(path), ".experiment-rollback-*.tmp")
		if rerr == nil {
			rollbackName := rollback.Name()
			_ = rollback.Chmod(info.Mode().Perm())
			_, _ = rollback.Write(before)
			_ = rollback.Close()
			_ = os.Rename(rollbackName, path)
			_ = os.Remove(rollbackName)
		}
		return err
	}
	return nil
}

func editableExperimentPath(catalog, name string) (string, error) {
	path, catalog, err := experimentInCatalogs(catalog, name)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(catalog)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	catalogAbs, err := filepath.Abs(catalog)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(catalogAbs, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errNoExperiment
	}
	rootAbs, _ := filepath.Abs(root)
	real, _ := filepath.Abs(resolved)
	if filepath.Join(rootAbs, rel) != real {
		return "", fmt.Errorf("experiment links cannot be edited")
	}
	return path, nil
}
