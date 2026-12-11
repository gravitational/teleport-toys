package swarm

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testPublicHost = "controller-83c8.beams.example"

// DashboardHandler serves the dashboard with no Teleport identity verifier.
func DashboardHandler(store *RunStore) http.Handler {
	return dashboardHandler(store, nil)
}

type testCluster struct {
	t       *testing.T
	ec      *ecdsa.PrivateKey
	rsa     *rsa.PrivateKey
	fetches atomic.Int32
	auth    *teleportAuth
	now     time.Time
}

func newTestCluster(t *testing.T) *testCluster {
	t.Helper()
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c := &testCluster{t: t, ec: ec, rsa: rk, now: time.Unix(1_800_000_000, 0)}
	b64 := func(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.fetches.Add(1)
		if r.URL.Path != "/.well-known/jwks.json" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "EC", "crv": "P-256", "kid": "ec", "x": b64(ec.X.FillBytes(make([]byte, 32))), "y": b64(ec.Y.FillBytes(make([]byte, 32)))},
			{"kty": "RSA", "kid": "rsa", "n": b64(rk.N.Bytes()), "e": b64(big.NewInt(int64(rk.E)).Bytes())},
		}})
	}))
	t.Cleanup(srv.Close)
	profile := TeleportProfile{Proxy: strings.TrimPrefix(srv.URL, "https://"), Cluster: "beams.example", User: "alice"}
	c.auth = newTeleportAuth(profile)
	c.auth.client = srv.Client()
	c.auth.now = func() time.Time { return c.now }
	return c
}

func (c *testCluster) claims(user string, roles ...string) map[string]any {
	return map[string]any{
		"iss": "beams.example", "aud": "https://10.0.0.10:8443", "sub": user, "username": user,
		"roles": roles, "nbf": c.now.Add(-time.Minute).Unix(), "exp": c.now.Add(time.Hour).Unix(),
	}
}

func (c *testCluster) sign(alg, kid string, claims map[string]any) string {
	c.t.Helper()
	enc := func(v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			c.t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	signed := enc(map[string]string{"alg": alg, "kid": kid, "typ": "JWT"}) + "." + enc(claims)
	sum := sha256.Sum256([]byte(signed))
	var sig []byte
	switch alg {
	case "ES256":
		r, s, err := ecdsa.Sign(rand.Reader, c.ec, sum[:])
		if err != nil {
			c.t.Fatal(err)
		}
		sig = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	case "RS256":
		var err error
		if sig, err = rsa.SignPKCS1v15(rand.Reader, c.rsa, crypto.SHA256, sum[:]); err != nil {
			c.t.Fatal(err)
		}
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// published builds a request the way Teleport forwards it to a published
// dashboard: from loopback, to the app's internal address.
func published(method, path, token, body string) *http.Request {
	r := httptest.NewRequest(method, "http://10.0.0.10:8443"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:41000"
	r.Header.Set("X-Forwarded-Host", testPublicHost)
	r.Header.Set("X-Forwarded-Proto", "https")
	if token != "" {
		r.Header.Set(teleportJWTHeader, token)
	}
	if method == http.MethodPost || method == http.MethodPatch {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://"+testPublicHost)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestPublishedDashboardAdmitsOnlyOperators(t *testing.T) {
	isolateLiveStore(t)
	c := newTestCluster(t)
	h := dashboardHandler(&RunStore{root: t.TempDir()}, c.auth)
	operator := c.sign("ES256", "ec", c.claims("alice", "access", DefaultOperatorRole))
	// The owner without swarm-operator.
	researcher := c.sign("ES256", "ec", c.claims("alice", "researcher"))
	beamClaims := c.claims("alice", "access", DefaultOperatorRole)
	beamClaims["traits"] = map[string][]string{beamIDTrait: {"beam-123"}}
	beamOperator := c.sign("ES256", "ec", beamClaims)
	otherOperator := c.sign("ES256", "ec", c.claims("bob", "access", DefaultOperatorRole))

	for _, path := range []string{"/", "/api/workspace", "/api/runs", "/api/runs/current"} {
		if w := serve(h, published(http.MethodGet, path, researcher, "")); w.Code != http.StatusForbidden {
			t.Fatalf("researcher GET %s: %d", path, w.Code)
		}
	}
	if w := serve(h, published(http.MethodGet, "/api/workspace", beamOperator, "")); w.Code != http.StatusForbidden {
		t.Fatalf("delegated Beam with operator role: %d %s", w.Code, w.Body)
	}
	if w := serve(h, published(http.MethodGet, "/api/workspace", otherOperator, "")); w.Code != http.StatusForbidden {
		t.Fatalf("operator who does not own the swarm: %d %s", w.Code, w.Body)
	}
	w := serve(h, published(http.MethodGet, "/api/workspace", operator, ""))
	if w.Code != http.StatusOK {
		t.Fatalf("operator GET: %d %s", w.Code, w.Body)
	}
	var ws WorkspaceView
	if err := json.Unmarshal(w.Body.Bytes(), &ws); err != nil || ws.User != "alice" {
		t.Fatalf("workspace user %q %v", ws.User, err)
	}
	if ws.Access != "teleport" || !slices.Equal(ws.Roles, []string{"swarm-operator"}) {
		t.Fatalf("workspace access %q roles %v", ws.Access, ws.Roles)
	}

	ok := `{"id":"web","goal":"Find it."}`
	if w := serve(h, published(http.MethodPost, "/api/experiments", researcher, ok)); w.Code != http.StatusForbidden {
		t.Fatalf("researcher POST: %d", w.Code)
	}
	for name, edit := range map[string]func(*http.Request){
		"no origin":      func(r *http.Request) { r.Header.Del("Origin") },
		"cross origin":   func(r *http.Request) { r.Header.Set("Origin", "https://attacker.example") },
		"plain http":     func(r *http.Request) { r.Header.Set("Origin", "http://"+testPublicHost) },
		"cross site":     func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"no public host": func(r *http.Request) { r.Header.Del("X-Forwarded-Host") },
	} {
		r := published(http.MethodPost, "/api/experiments", operator, ok)
		edit(r)
		if w := serve(h, r); w.Code != http.StatusForbidden {
			t.Fatalf("%s: %d", name, w.Code)
		}
	}
	if ids, _ := ListExperiments(); len(ids) != 0 {
		t.Fatalf("rejected requests wrote %v", ids)
	}
	if w := serve(h, published(http.MethodPost, "/api/experiments", operator, ok)); w.Code != http.StatusCreated {
		t.Fatalf("operator POST: %d %s", w.Code, w.Body)
	}
	detail, err := experimentDetail(experimentsDir, "web")
	if err != nil {
		t.Fatal(err)
	}
	patch, _ := json.Marshal(ExperimentUpdate{Revision: detail.Revision, Goal: editPtr("Updated by the operator.")})
	if w := serve(h, published(http.MethodPatch, "/api/experiments/web", researcher, string(patch))); w.Code != http.StatusForbidden {
		t.Fatalf("researcher PATCH: %d", w.Code)
	}
	crossOrigin := published(http.MethodPatch, "/api/experiments/web", operator, string(patch))
	crossOrigin.Header.Set("Origin", "https://attacker.example")
	if w := serve(h, crossOrigin); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin PATCH: %d", w.Code)
	}
	if w := serve(h, published(http.MethodPatch, "/api/experiments/web", operator, string(patch))); w.Code != http.StatusOK {
		t.Fatalf("operator PATCH: %d %s", w.Code, w.Body)
	}
}

func TestPublishedDashboardRejectsForgedTokens(t *testing.T) {
	c := newTestCluster(t)
	h := dashboardHandler(&RunStore{root: t.TempDir()}, c.auth)
	good := c.claims("alice", "swarm-operator")
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	impostor := &testCluster{t: t, ec: other, rsa: c.rsa, now: c.now}

	expired := c.claims("alice", "swarm-operator")
	expired["exp"] = c.now.Add(-2 * time.Minute).Unix()
	early := c.claims("alice", "swarm-operator")
	early["nbf"] = c.now.Add(5 * time.Minute).Unix()
	foreign := c.claims("alice", "swarm-operator")
	foreign["iss"] = "other.example"
	noExpiry := c.claims("alice", "swarm-operator")
	delete(noExpiry, "exp")

	valid := c.sign("ES256", "ec", good)
	parts := strings.Split(valid, ".")
	body, _ := json.Marshal(c.claims("swarm", "researcher", "swarm-operator"))
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString(body) + "." + parts[2]
	none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","kid":"ec"}`)) + "." + parts[1] + "."

	for name, token := range map[string]string{
		"other signer":    impostor.sign("ES256", "ec", good),
		"tampered claims": tampered,
		"alg none":        none,
		"alg swapped":     c.sign("RS256", "ec", good),
		"expired":         c.sign("ES256", "ec", expired),
		"not yet valid":   c.sign("ES256", "ec", early),
		"other cluster":   c.sign("ES256", "ec", foreign),
		"no expiry":       c.sign("ES256", "ec", noExpiry),
		"unknown key":     c.sign("ES256", "missing", good),
		"garbage":         "not-a-token",
	} {
		if w := serve(h, published(http.MethodGet, "/api/workspace", token, "")); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", name, w.Code)
		}
	}
	for name, token := range map[string]string{
		"ES256": valid,
		"RS256": c.sign("RS256", "rsa", good),
	} {
		if w := serve(h, published(http.MethodGet, "/api/workspace", token, "")); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestPublishedDashboardLimitsKeyRefetches(t *testing.T) {
	c := newTestCluster(t)
	h := dashboardHandler(&RunStore{root: t.TempDir()}, c.auth)
	for i := 0; i < 5; i++ {
		serve(h, published(http.MethodGet, "/api/workspace", c.sign("ES256", "unknown", c.claims("alice", "swarm-operator")), ""))
	}
	if got := c.fetches.Load(); got != 1 {
		t.Fatalf("unknown keys fetched the key set %d times", got)
	}
	if w := serve(h, published(http.MethodGet, "/api/workspace", c.sign("ES256", "ec", c.claims("alice", "swarm-operator")), "")); w.Code != http.StatusOK {
		t.Fatalf("known key after a refused one: %d", w.Code)
	}
}

func TestDashboardWithoutTeleportAuthRefusesPublishedRequests(t *testing.T) {
	c := newTestCluster(t)
	token := c.sign("ES256", "ec", c.claims("alice", "swarm-operator"))
	for name, h := range map[string]http.Handler{
		"no auth":  DashboardHandler(&RunStore{root: t.TempDir()}),
		"no proxy": dashboardHandler(&RunStore{root: t.TempDir()}, newTeleportAuth(TeleportProfile{})),
	} {
		for _, path := range []string{"/api/workspace", "/api/snapshot"} {
			if w := serve(h, published(http.MethodGet, path, token, "")); w.Code != http.StatusForbidden {
				t.Fatalf("%s %s: %d", name, path, w.Code)
			}
		}
	}
	local := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/api/workspace", nil)
	local.RemoteAddr = "127.0.0.1:50000"
	if w := serve(DashboardHandler(&RunStore{root: t.TempDir()}), local); w.Code != http.StatusOK {
		t.Fatalf("local GET: %d", w.Code)
	}
}

func TestTeleportAuthFromProfile(t *testing.T) {
	a := newTeleportAuth(TeleportProfile{Proxy: "beams.example:443", User: "swarm", Cluster: "beams.example"})
	if a == nil || a.issuer != "beams.example" || a.user != "swarm" || a.jwksURL != "https://beams.example:443/.well-known/jwks.json" {
		t.Fatalf("auth %+v", a)
	}
	if len(a.roles) != 1 || a.roles[0] != DefaultOperatorRole {
		t.Fatalf("roles %q", a.roles)
	}
	if newTeleportAuth(TeleportProfile{}) != nil {
		t.Fatal("empty profile should disable Teleport auth")
	}
}
