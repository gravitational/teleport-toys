package swarm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
