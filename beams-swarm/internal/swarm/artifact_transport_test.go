package swarm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeArtifactArchive(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		hdr := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestArtifactManifestRoundTrip(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("artifact-manifest-test")
	if err != nil {
		t.Fatal(err)
	}
	stamp := strings.Repeat("a", 64)
	if err := saveAgentArtifactManifest(rc, AgentArtifact{Source: "alpha", Stamp: stamp}); err != nil {
		t.Fatal(err)
	}
	got := loadAgentArtifactManifests(rc)
	if len(got) != 1 || got[0].Source != "alpha" || got[0].Stamp != stamp || got[0].Deleted {
		t.Fatalf("manifest: %+v", got)
	}
	if err := saveAgentArtifactManifest(rc, AgentArtifact{Source: "alpha", Deleted: true}); err != nil {
		t.Fatal(err)
	}
	got = loadAgentArtifactManifests(rc)
	if len(got) != 1 || !got[0].Deleted || got[0].Stamp != "" {
		t.Fatalf("deleted manifest: %+v", got)
	}
}

func TestExtractArtifactTarGzRejectsTraversal(t *testing.T) {
	dest := t.TempDir()
	bad := makeArtifactArchive(t, map[string]string{"../../escape.txt": "bad"})
	if err := extractArtifactTarGz(bytes.NewReader(bad), dest); err == nil {
		t.Fatal("path traversal archive was accepted")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dest), "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("archive escaped destination: %v", err)
	}
}

func TestExtractArtifactTarGzWritesRegularFiles(t *testing.T) {
	dest := t.TempDir()
	good := makeArtifactArchive(t, map[string]string{"nested/report.txt": "hello"})
	if err := extractArtifactTarGz(bytes.NewReader(good), dest); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "nested", "report.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Fatalf("file = %q", data)
	}
}

func TestAgentArtifactRequiresTheResearcherBeamIdentity(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("artifact-identity-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.SaveRecord(RunRecord{RunID: rc.ID}); err != nil {
		t.Fatal(err)
	}
	token, _ := newAgentCapability()
	if err := writeAgentTransportRecord(rc, agentTransportRecord{
		RunID: rc.ID, Alias: "alpha", BeamUUID: "beam-alpha", TokenSHA256: capabilitySHA256(token),
		Expires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	cluster := newTestCluster(t)
	h := dashboardHandler(&RunStore{root: t.TempDir()}, cluster.auth)
	get := func(jwt string) *httptest.ResponseRecorder {
		r := published(http.MethodGet, agentArtifactPath+"?run="+rc.ID, jwt, "")
		r.Header.Set(agentTransportHeader, token)
		r.Header.Set(agentResearcherHeader, "alpha")
		return serve(h, r)
	}
	if w := get(cluster.sign("ES256", "ec", cluster.claims("swarm", "swarm-operator"))); w.Code != http.StatusForbidden {
		t.Fatalf("owner without a Beam identity: %d %s", w.Code, w.Body)
	}
	if w := get(beamToken(cluster, "beam-other", "beam-other")); w.Code != http.StatusForbidden {
		t.Fatalf("another Beam: %d %s", w.Code, w.Body)
	}
	// Past the identity check, the missing source is the next refusal.
	if w := get(beamToken(cluster, "beam-alpha", "beam-alpha")); w.Code != http.StatusBadRequest {
		t.Fatalf("researcher Beam: %d %s", w.Code, w.Body)
	}
}
