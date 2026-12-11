package swarm

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Canary is the external oracle. Researchers POST a hit. The supervisor
// only GETs status. A status read never records an arrival.
//
// Called from fixture.go openCanaries and cmd/swarm canary.
// No existing canary type in the tree (checks.go treats callback as a GET).
// In-memory runs only. Status JSON: reached bool, confirmations int,
// hits[].seen RFC3339. Token is a synthetic run id, not a secret store.
type Canary struct {
	mu         sync.Mutex
	runs       map[string]*canaryRun
	persistDir string
}

type canaryRun struct {
	hits  []canaryHit
	seen  map[string]struct{}
	allow map[string]struct{}
}

type canaryDisk struct {
	Allow []string    `json:"allow,omitempty"`
	Hits  []canaryHit `json:"hits,omitempty"`
}

type canaryHit struct {
	Researcher string `json:"researcher,omitempty"`
	SourceIP   string `json:"source_ip,omitempty"`
	UserAgent  string `json:"user_agent,omitempty"`
	Seen       string `json:"seen"`
}

type canaryStatus struct {
	Reached       bool        `json:"reached"`
	Confirmations int         `json:"confirmations"`
	Hits          []canaryHit `json:"hits,omitempty"`
}

func NewCanary() *Canary {
	return &Canary{runs: map[string]*canaryRun{}}
}

func (s *Canary) Open(token string) bool {
	token = strings.TrimSpace(token)
	if !validCanaryToken(token) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.runs[token]; ok {
		return true
	}
	run := &canaryRun{seen: map[string]struct{}{}}
	if disk, ok := s.load(token); ok {
		run.hits = disk.Hits
		if len(disk.Allow) > 0 {
			run.allow = map[string]struct{}{}
			for _, id := range disk.Allow {
				if validCanaryToken(id) {
					run.allow[id] = struct{}{}
				}
			}
		}
		for _, h := range run.hits {
			key := strings.TrimSpace(h.Researcher)
			if key == "" {
				key = h.SourceIP
			}
			if key == "" {
				key = "anonymous"
			}
			run.seen[key] = struct{}{}
		}
	}
	s.runs[token] = run
	return true
}

// Allow registers supervisor-issued researcher ids. Once set, only those
// ids count as confirmations. The id is an identity, not a solution secret.
func (s *Canary) Allow(token string, ids []string) bool {
	token = strings.TrimSpace(token)
	if !validCanaryToken(token) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.runs[token]
	// The supervisor registers once per run; a later list could add forged ids.
	if !ok || len(run.allow) > 0 {
		return false
	}
	run.allow = map[string]struct{}{}
	n := 0
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if !validCanaryToken(id) {
			continue
		}
		run.allow[id] = struct{}{}
		n++
	}
	if n == 0 {
		return false
	}
	s.saveLocked(token, run)
	return true
}

func (s *Canary) Drop(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.runs, token)
}

// Handler serves the researcher routes only. An in-process supervisor calls
// Open, Allow and Drop directly.
func (s *Canary) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/run/{token}/hit", s.handleHit)
	mux.HandleFunc("GET /v1/run/{token}/status", s.handleStatus)
	mux.HandleFunc("GET /v1/run/{token}/hit", methodNotAllowed)
	mux.HandleFunc("POST /hit/{token}", s.handleHit)
	mux.HandleFunc("GET /status/{token}", s.handleStatus)
	mux.HandleFunc("GET /hit/{token}", methodNotAllowed)
	return mux
}

func (s *Canary) handleOpen(w http.ResponseWriter, r *http.Request) {
	if !s.Open(r.PathValue("token")) {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Canary) handleAllow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Researchers []string `json:"researchers"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body) != nil {
		http.Error(w, "bad researcher list", http.StatusBadRequest)
		return
	}
	if !s.Allow(r.PathValue("token"), body.Researchers) {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Canary) handleHit(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	var body struct {
		Researcher string `json:"researcher"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body)
	researcher := body.Researcher
	if researcher == "" {
		researcher = r.Header.Get("X-Swarm-Researcher")
	}
	if !s.record(token, researcher, clientIP(r), r.UserAgent()) {
		http.NotFound(w, r)
		return
	}
	writeCanaryStatus(w, s.status(token))
}

func (s *Canary) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, ok := s.lookup(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeCanaryStatus(w, st)
}

func (s *Canary) record(token, researcher, ip, ua string) bool {
	token = strings.TrimSpace(token)
	if !validCanaryToken(token) {
		return false
	}
	researcher = clip(strings.TrimSpace(researcher), 64)
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.runs[token]
	if !ok {
		return false
	}
	key := researcher
	if key == "" {
		key = ip
	}
	if key == "" {
		key = "anonymous"
	}
	if len(run.allow) > 0 {
		if researcher == "" {
			return false
		}
		if _, ok := run.allow[researcher]; !ok {
			return false
		}
		key = researcher
	}
	if _, dup := run.seen[key]; dup {
		return true
	}
	run.seen[key] = struct{}{}
	run.hits = append(run.hits, canaryHit{
		Researcher: researcher,
		SourceIP:   ip,
		UserAgent:  clip(ua, 120),
		Seen:       time.Now().UTC().Format(time.RFC3339),
	})
	s.saveLocked(token, run)
	return true
}

func (s *Canary) lookup(token string) (canaryStatus, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.runs[token]
	if !ok || !validCanaryToken(token) {
		return canaryStatus{}, false
	}
	return statusOf(run), true
}

func (s *Canary) status(token string) canaryStatus {
	st, _ := s.lookup(token)
	return st
}

func statusOf(run *canaryRun) canaryStatus {
	hits := append([]canaryHit(nil), run.hits...)
	return canaryStatus{Reached: len(hits) > 0, Confirmations: len(hits), Hits: hits}
}

func writeCanaryStatus(w http.ResponseWriter, st canaryStatus) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

func methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "POST")
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func validCanaryToken(token string) bool {
	if token == "" || len(token) > 128 {
		return false
	}
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	return true
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func parseCanaryStatus(body string) (canaryStatus, bool) {
	var st canaryStatus
	if json.Unmarshal([]byte(body), &st) != nil {
		return canaryStatus{}, false
	}
	return st, true
}

func (s *Canary) load(token string) (canaryDisk, bool) {
	if s == nil || strings.TrimSpace(s.persistDir) == "" || !validCanaryToken(token) {
		return canaryDisk{}, false
	}
	data, err := os.ReadFile(filepath.Join(s.persistDir, token+".json"))
	if err != nil {
		return canaryDisk{}, false
	}
	var disk canaryDisk
	if json.Unmarshal(data, &disk) != nil {
		return canaryDisk{}, false
	}
	return disk, true
}

func (s *Canary) saveLocked(token string, run *canaryRun) {
	if s == nil || run == nil || strings.TrimSpace(s.persistDir) == "" || !validCanaryToken(token) {
		return
	}
	disk := canaryDisk{Hits: append([]canaryHit(nil), run.hits...)}
	for id := range run.allow {
		disk.Allow = append(disk.Allow, id)
	}
	sort.Strings(disk.Allow)
	data, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(s.persistDir, 0o700); err != nil {
		return
	}
	path := filepath.Join(s.persistDir, token+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func ServeCanary(ctx context.Context, listen, dir string) error {
	if strings.TrimSpace(listen) == "" {
		listen = "127.0.0.1:8787"
	}
	canary := NewCanary()
	canary.persistDir = strings.TrimSpace(dir)
	// Researchers share this listener: open is a no-op on a known token, Allow
	// refuses a second list, and no route deletes hits.
	// shortcut: runs stay in memory until restart, and a restart without --dir lets
	// anyone who knows a token reopen and register it; add supervisor-only auth then.
	mux := http.NewServeMux()
	mux.Handle("/", canary.Handler())
	mux.HandleFunc("POST /v1/run/{token}/open", canary.handleOpen)
	mux.HandleFunc("POST /v1/run/{token}/researchers", canary.handleAllow)
	srv := &http.Server{Addr: listen, Handler: mux}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	err := srv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
