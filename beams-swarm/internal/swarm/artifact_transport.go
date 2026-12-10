package swarm

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	agentArtifactPath        = "/api/agent/artifact"
	agentResearcherHeader    = "X-Swarm-Researcher"
	agentArtifactMaxDownload = 256 << 20
)

type AgentArtifact struct {
	Source  string `json:"source"`
	Stamp   string `json:"stamp,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
	Updated string `json:"updated,omitempty"`
}

func artifactManifestDir(rc *RunContext) string {
	return filepath.Join(rc.Dir, "shared", ".manifests")
}

func artifactBundleDir(rc *RunContext) string {
	return filepath.Join(rc.Dir, "shared", ".bundles")
}

func artifactManifestPath(rc *RunContext, source string) string {
	return filepath.Join(artifactManifestDir(rc), sanitizeHandle(source)+".json")
}

func artifactBundlePath(rc *RunContext, source, stamp string) string {
	return filepath.Join(artifactBundleDir(rc), sanitizeHandle(source)+"-"+strings.ToLower(strings.TrimSpace(stamp))+".tar.gz")
}

func saveAgentArtifactManifest(rc *RunContext, manifest AgentArtifact) error {
	if rc == nil || strings.TrimSpace(manifest.Source) == "" {
		return fmt.Errorf("artifact manifest needs run and source")
	}
	manifest.Source = strings.TrimSpace(manifest.Source)
	manifest.Stamp = strings.ToLower(strings.TrimSpace(manifest.Stamp))
	manifest.Updated = time.Now().UTC().Format(time.RFC3339Nano)
	if !manifest.Deleted {
		if _, ok := parseRemoteArtifactStamp(manifest.Stamp); !ok {
			return fmt.Errorf("invalid artifact stamp")
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return atomicObserverWrite(artifactManifestPath(rc, manifest.Source), append(data, '\n'))
}

func loadAgentArtifactManifests(rc *RunContext) []AgentArtifact {
	if rc == nil {
		return nil
	}
	entries, err := os.ReadDir(artifactManifestDir(rc))
	if err != nil {
		return nil
	}
	out := make([]AgentArtifact, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(artifactManifestDir(rc), entry.Name()))
		if err != nil {
			continue
		}
		var manifest AgentArtifact
		if json.Unmarshal(data, &manifest) != nil || strings.TrimSpace(manifest.Source) == "" {
			continue
		}
		out = append(out, manifest)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

func validateAgentCapabilityRequest(auth *teleportAuth, r *http.Request, runID, alias string) (*RunContext, agentTransportRecord, error) {
	if auth == nil || strings.TrimSpace(r.Header.Get(teleportJWTHeader)) == "" {
		return nil, agentTransportRecord{}, fmt.Errorf("Teleport identity is required")
	}
	id, err := auth.verify(r.Context(), r.Header.Get(teleportJWTHeader))
	if err != nil {
		return nil, agentTransportRecord{}, fmt.Errorf("Teleport identity could not be verified")
	}
	if strings.TrimSpace(auth.user) == "" || !sameOwner(id.User, auth.user) {
		return nil, agentTransportRecord{}, fmt.Errorf("Teleport identity is not the swarm owner")
	}
	if !safeRunID(strings.TrimSpace(runID)) || strings.TrimSpace(alias) == "" {
		return nil, agentTransportRecord{}, fmt.Errorf("invalid agent identity")
	}
	rc, err := OpenRun(strings.TrimSpace(runID))
	if err != nil {
		return nil, agentTransportRecord{}, fmt.Errorf("run not found")
	}
	runRec, err := rc.LoadRecord()
	if err != nil {
		return nil, agentTransportRecord{}, fmt.Errorf("run state unavailable")
	}
	if strings.TrimSpace(runRec.TerminatedAt) != "" {
		return nil, agentTransportRecord{}, fmt.Errorf("run is terminated")
	}
	rec, err := readAgentTransportRecord(rc, alias)
	if err != nil || rec.RunID != runID || rec.Alias != alias || transportExpired(rec, time.Now()) ||
		!capabilityMatches(rec.TokenSHA256, r.Header.Get(agentTransportHeader)) {
		return nil, agentTransportRecord{}, fmt.Errorf("agent capability rejected")
	}
	if !signedTraitMatches(id, beamIDTrait, rec.BeamUUID) || !signedTraitMatches(id, beamAliasTrait, rec.Alias) {
		return nil, agentTransportRecord{}, fmt.Errorf("Teleport Beam identity does not match researcher capability")
	}
	return rc, rec, nil
}

func agentArtifactHandler(auth *teleportAuth) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		runID := strings.TrimSpace(r.URL.Query().Get("run"))
		alias := strings.TrimSpace(r.Header.Get(agentResearcherHeader))
		rc, _, err := validateAgentCapabilityRequest(auth, r, runID, alias)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		source := strings.TrimSpace(r.URL.Query().Get("source"))
		stamp := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("stamp")))
		if source == "" {
			http.Error(w, "artifact source is required", http.StatusBadRequest)
			return
		}
		want, ok := parseRemoteArtifactStamp(stamp)
		if !ok {
			http.Error(w, "invalid artifact stamp", http.StatusBadRequest)
			return
		}
		var matched bool
		for _, manifest := range loadAgentArtifactManifests(rc) {
			if manifest.Source == source && !manifest.Deleted && manifest.Stamp == want {
				matched = true
				break
			}
		}
		if !matched {
			http.NotFound(w, r)
			return
		}
		path := artifactBundlePath(rc, source, want)
		f, err := os.Open(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.Copy(w, f)
	}
}

func syncGuestArtifacts(ctx context.Context, client *http.Client, cfg AgentTransportConfig, manifests []AgentArtifact) error {
	if len(manifests) == 0 || !cfg.enabled() {
		return nil
	}
	statePath := filepath.Join(guestRunDir, "transport.artifacts.json")
	state := map[string]string{}
	if data, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(data, &state)
	}
	for _, manifest := range manifests {
		source := strings.TrimSpace(manifest.Source)
		if source == "" || source == cfg.Alias {
			continue
		}
		dest := filepath.Join(guestSharedDir, sanitizeHandle(source))
		if manifest.Deleted {
			if state[source] != "" {
				_ = os.RemoveAll(dest)
				state[source] = ""
			}
			continue
		}
		if state[source] == manifest.Stamp {
			continue
		}
		if err := pullAgentArtifact(ctx, client, cfg, manifest, dest); err != nil {
			return err
		}
		state[source] = manifest.Stamp
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return atomicGuestWrite(statePath, append(data, '\n'))
}

func pullAgentArtifact(ctx context.Context, client *http.Client, cfg AgentTransportConfig, manifest AgentArtifact, dest string) error {
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return err
	}
	u.Path = agentArtifactPath
	query := u.Query()
	query.Set("run", cfg.RunID)
	query.Set("source", manifest.Source)
	query.Set("stamp", manifest.Stamp)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set(agentTransportHeader, cfg.Token)
	req.Header.Set(agentResearcherHeader, cfg.Alias)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("artifact %s from %s: %s: %s", manifest.Stamp, manifest.Source, resp.Status, strings.TrimSpace(string(detail)))
	}
	if resp.ContentLength > agentArtifactMaxDownload {
		return fmt.Errorf("artifact %s exceeds %d bytes", manifest.Stamp, agentArtifactMaxDownload)
	}
	if err := os.MkdirAll(guestSharedDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(guestSharedDir, ".artifact-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := extractArtifactTarGz(io.LimitReader(resp.Body, agentArtifactMaxDownload+1), tmp); err != nil {
		return err
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

func extractArtifactTarGz(r io.Reader, dest string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var written int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(filepath.FromSlash(hdr.Name))
		if name == "." {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("artifact archive contains unsafe path %q", hdr.Name)
		}
		target := filepath.Join(dest, name)
		rel, err := filepath.Rel(dest, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("artifact archive escapes destination")
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			written += hdr.Size
			if hdr.Size < 0 || written > agentArtifactMaxDownload {
				return fmt.Errorf("artifact archive exceeds %d bytes", agentArtifactMaxDownload)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, copyErr := io.CopyN(f, tr, hdr.Size)
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			return fmt.Errorf("artifact archive contains unsupported entry %q", hdr.Name)
		}
	}
}
