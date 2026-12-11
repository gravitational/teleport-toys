package swarm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddedDashboardShipsOfflineAssetsAndSources(t *testing.T) {
	handler := DashboardHandler(&RunStore{root: t.TempDir()})
	entries, err := dashboardAssets.ReadDir("dashboard/assets")
	if err != nil || len(entries) == 0 {
		t.Fatalf("dashboard assets missing: %v", err)
	}
	paths := []string{"/", "/observer.js", "/observer.css", "/ui-source.tar.gz", "/THIRD_PARTY_NOTICES.txt"}
	for _, entry := range entries {
		paths = append(paths, "/assets/"+entry.Name())
	}
	for _, path := range paths {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || response.Body.Len() == 0 {
			t.Fatalf("embedded asset %s: %d", path, response.Code)
		}
		if response.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("asset %s lost response headers", path)
		}
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, nil))
		if response.Code != http.StatusMethodNotAllowed {
			t.Fatalf("asset accepts writes: %s %d", path, response.Code)
		}
	}
	if strings.Contains(string(observerCSS), "https://") || strings.Contains(string(dashboardHTML), "https://") {
		t.Fatal("dashboard requires externally hosted fonts or assets")
	}
	notices := string(dashboardAsset("THIRD_PARTY_NOTICES.txt"))
	for _, name := range []string{"@gravitational/design-system", "Apache License", "UBUNTU FONT LICENCE", "GNU AFFERO GENERAL PUBLIC LICENSE"} {
		if !strings.Contains(notices, name) {
			t.Errorf("bundled dependency notice missing %s", name)
		}
	}
	compressed, err := gzip.NewReader(bytes.NewReader(dashboardAsset("ui-source.tar.gz")))
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	archive := tar.NewReader(compressed)
	wanted := map[string]bool{
		"beam-swarm-dashboard/src/App.tsx":                   false,
		"beam-swarm-dashboard/package-lock.json":             false,
		"beam-swarm-dashboard/vendor/teleport/LICENSE":       false,
		"beam-swarm-dashboard/vendor/teleport/manifest.json": false,
		"beam-swarm-dashboard/THIRD_PARTY_NOTICES.txt":       false,
	}
	for {
		entry, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := wanted[entry.Name]; ok {
			wanted[entry.Name] = true
		}
	}
	for name, found := range wanted {
		if !found {
			t.Errorf("source archive missing %s", name)
		}
	}
}
