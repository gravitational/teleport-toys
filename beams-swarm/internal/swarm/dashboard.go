package swarm

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// Compiled Teleport components and fonts ship with the binary. No Node runtime
// or remote asset service is needed to run the observer.
//
//go:embed dashboard
var dashboardAssets embed.FS

var (
	dashboardHTML = dashboardAsset("index.html")
	observerJS    = dashboardAsset("observer.js")
	observerCSS   = dashboardAsset("observer.css")
)

func dashboardAsset(name string) []byte {
	data, err := dashboardAssets.ReadFile("dashboard/" + name)
	if err != nil {
		panic(fmt.Sprintf("embedded dashboard asset %s: %v", name, err))
	}
	return data
}

// ServeDashboard serves the observer on listen. Its only write is creating a
// new experiment file, for same-origin requests from this machine or from a
// Teleport operator (see teleportAuth). A non-loopback address requires
// allowRemote. Called from cmd/swarm dashboard.
func ServeDashboard(ctx context.Context, listen string, allowRemote bool) error {
	if err := refuseLaptopLiveStore(); err != nil {
		return err
	}
	if err := checkDashboardListen(listen, allowRemote); err != nil {
		return err
	}
	store, err := OpenStore()
	if err != nil {
		return err
	}
	promoteExperimentsToStore(store.root)
	if onControllerBeam() {
		if _, err := EnsureSwarmRecord(); err != nil {
			return err
		}
		release, err := holdController()
		if err != nil {
			return err
		}
		defer release()
		if c, err := New("", ""); err == nil {
			go c.maintainController(ctx)
		} else {
			noteControllerError(err)
		}
	}
	srv := &http.Server{
		Addr:              listen,
		Handler:           dashboardHandler(store, loadTeleportAuth()),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go newLauncher(store.root).autoCleanup(ctx)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// StartDashboard listens in the background until ctx is cancelled.
// Callers: swarm run --dashboard. A busy port is returned so the caller can
// keep going when a dashboard is already up.
func StartDashboard(ctx context.Context, listen string) error {
	if err := refuseLaptopLiveStore(); err != nil {
		return err
	}
	if err := checkDashboardListen(listen, false); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	store, err := OpenStore()
	if err != nil {
		_ = ln.Close()
		return err
	}
	srv := &http.Server{
		Handler:           dashboardHandler(store, loadTeleportAuth()),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	return nil
}

func checkDashboardListen(listen string, allowRemote bool) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("dashboard listen: %w", err)
	}
	if allowRemote || loopbackHost(host) {
		return nil
	}
	return fmt.Errorf("dashboard bind %s is not loopback; pass --allow-remote to listen beyond this machine", listen)
}

func loopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// dashboardHandler is the observer HTTP API and page. With a nil auth it
// refuses every request that arrives through Teleport.
func dashboardHandler(store *RunStore, auth *teleportAuth) http.Handler {
	return dashboardMux(store, auth, newLauncher(store.root), newBeamDirectory(store))
}

func dashboardMux(store *RunStore, auth *teleportAuth, runs *launcher, beams *beamDirectory) http.Handler {
	mux := http.NewServeMux()
	assets, err := fs.Sub(dashboardAssets, "dashboard")
	if err != nil {
		panic(fmt.Sprintf("embedded dashboard: %v", err))
	}
	static := http.FileServer(http.FS(assets))
	mux.Handle("GET /assets/", static)
	mux.Handle("GET /ui-source.tar.gz", static)
	mux.Handle("GET /THIRD_PARTY_NOTICES.txt", static)
	mux.HandleFunc("GET /observer.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(observerJS)
	})
	mux.HandleFunc("GET /observer.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(observerCSS)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(dashboardHTML)
	})
	mux.HandleFunc("GET /api/runs", func(w http.ResponseWriter, r *http.Request) {
		rows, err := store.List()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if rows == nil {
			rows = []RunSummary{}
		}
		writeJSON(w, rows)
	})
	mux.HandleFunc("GET /api/workspace", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, workspaceFor(r, store))
	})
	mux.HandleFunc("GET /api/live", func(w http.ResponseWriter, r *http.Request) {
		views := store.Live()
		if views == nil {
			views = []RunView{}
		}
		writeJSON(w, views)
	})
	mux.HandleFunc("GET /api/snapshot", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, dashboardSnapshot(r, store, runs))
	})
	mux.HandleFunc("GET /api/runs/current", func(w http.ResponseWriter, r *http.Request) {
		v, err := store.Current()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, v)
	})
	mux.HandleFunc("GET /api/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		v, err := store.View(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, v)
	})
	mux.HandleFunc("GET /api/runs/{id}/agents", func(w http.ResponseWriter, r *http.Request) {
		v, err := store.View(r.PathValue("id"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if v.Researchers == nil {
			v.Researchers = []AgentView{}
		}
		writeJSON(w, v.Researchers)
	})
	mux.HandleFunc("GET /api/runs/{id}/board", func(w http.ResponseWriter, r *http.Request) {
		v, err := store.View(r.PathValue("id"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		kind := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("kind")))
		from := strings.TrimSpace(r.URL.Query().Get("from"))
		out := make([]BoardLine, 0, len(v.Messages))
		for _, m := range v.Messages {
			if kind != "" && m.Kind != kind {
				continue
			}
			if from != "" && !strings.EqualFold(m.Alias, from) && !strings.EqualFold(m.From, from) {
				continue
			}
			out = append(out, m)
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/runs/{id}/journal", func(w http.ResponseWriter, r *http.Request) {
		v, err := store.View(r.PathValue("id"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if v.Journal == nil {
			v.Journal = []JournalEvent{}
		}
		writeJSON(w, v.Journal)
	})
	mux.HandleFunc("GET /api/runs/{id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		v, err := store.View(r.PathValue("id"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if v.Artifacts == nil {
			v.Artifacts = []Artifact{}
		}
		writeJSON(w, v.Artifacts)
	})
	mux.HandleFunc("GET /api/runs/{id}/artifacts/{name...}", func(w http.ResponseWriter, r *http.Request) {
		data, err := store.Artifact(r.PathValue("id"), r.PathValue("name"))
		if err != nil {
			if errors.Is(err, errArtifactTooLarge) {
				http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
				return
			}
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	})
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		streamEvents(w, r, store, runs)
	})
	mux.HandleFunc("GET /api/models", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, experimentModelCatalog(experimentsDir, r.URL.Query().Get("experiment")))
	})
	mux.HandleFunc("GET /api/experiments/{name}", func(w http.ResponseWriter, r *http.Request) {
		d, err := experimentDetail(experimentsDir, r.PathValue("name"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, d)
	})
	mux.HandleFunc("GET /api/beams", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, beams.get(r.Context(), r.URL.Query().Get("fresh") == "1"))
	})
	mux.HandleFunc("GET /api/launches", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, runs.Launches())
	})
	mux.HandleFunc("POST /api/experiments", createExperimentHandler)
	mux.HandleFunc("POST /api/experiments/yaml", createExperimentYAMLHandler)
	mux.HandleFunc("GET /api/experiments/{name}/yaml", getExperimentYAMLHandler)
	mux.HandleFunc("PUT /api/experiments/{name}/yaml", updateExperimentYAMLHandler)
	mux.HandleFunc("PATCH /api/experiments/{name}", updateExperimentHandler)
	mux.HandleFunc("POST /api/runs", func(w http.ResponseWriter, r *http.Request) {
		if !dashboardWrite(w, r) {
			return
		}
		var req struct {
			Experiment string `json:"experiment"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "invalid request: "+err.Error(), http.StatusBadRequest)
			return
		}
		v, err := runs.Start(strings.TrimSpace(req.Experiment), dashboardActor(r))
		switch {
		case errors.Is(err, errNoExperiment):
			http.Error(w, "experiment not found", http.StatusNotFound)
		case errors.Is(err, errControllerDraining), errors.Is(err, errControllerStandby), errors.Is(err, errControllerHandedOff), errors.Is(err, errLaptopNotStore):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, errLaunching):
			writeJSONStatus(w, http.StatusConflict, v)
		case err != nil && v.ID == "":
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case err != nil:
			writeJSONStatus(w, http.StatusUnprocessableEntity, v)
		default:
			writeJSONStatus(w, http.StatusAccepted, v)
		}
	})
	mux.HandleFunc("POST /api/runs/{id}/review", func(w http.ResponseWriter, r *http.Request) {
		if !dashboardWrite(w, r) {
			return
		}
		id := r.PathValue("id")
		if _, err := store.readRecord(id); err != nil || !safeRunID(id) {
			http.NotFound(w, r)
			return
		}
		// Use this dashboard's store rather than the process's default root.
		rc := &RunContext{ID: id, Dir: filepath.Join(store.root, "runs", id)}
		if err := rc.acknowledgeReview(dashboardActor(r)); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		view, err := store.View(id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, view)
	})
	mux.HandleFunc("GET /api/runs/{id}/live-summary", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		v, err := store.View(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]any{"record": v.LiveSummary, "history": readLiveSummaryHistory(filepath.Join(store.root, "runs", id), liveSummaryHistoryLimit)})
	})
	mux.HandleFunc("POST /api/runs/{id}/live-summary/refresh", func(w http.ResponseWriter, r *http.Request) {
		if !dashboardWrite(w, r) {
			return
		}
		id := r.PathValue("id")
		if !safeRunID(id) {
			http.NotFound(w, r)
			return
		}
		rec, err := store.readRecord(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		dir := filepath.Join(store.root, "runs", id)
		live := readLiveSummary(dir)
		switch {
		case !runOpen(rec):
			http.Error(w, "This swarm has finished.", http.StatusConflict)
			return
		case live == nil:
			http.Error(w, "Live summaries start when research begins.", http.StatusConflict)
			return
		case !live.live():
			http.Error(w, "Live summaries are not running for this swarm.", http.StatusConflict)
			return
		}
		// The narrator serves the request once its minimum gap has passed.
		if err := requestLiveSummaryRefresh(dir, dashboardActor(r)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSONStatus(w, http.StatusAccepted, map[string]string{"id": id, "status": "requested"})
	})
	mux.HandleFunc("POST "+agentTransportPath, agentExchangeHandler(auth))
	mux.HandleFunc("GET "+agentArtifactPath, agentArtifactHandler(auth))
	mux.HandleFunc("POST /api/runs/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		if !dashboardWrite(w, r) {
			return
		}
		id, action := r.PathValue("id"), r.PathValue("action")
		if !runControlActions[action] {
			http.NotFound(w, r)
			return
		}
		if _, err := store.readRecord(id); err != nil || !safeRunID(id) {
			http.NotFound(w, r)
			return
		}
		// Finish the command even if the operator closes the page.
		if err := runs.Control(context.WithoutCancel(r.Context()), id, action); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if rc, err := OpenRun(id); err == nil {
			_ = rc.AppendJournal("operator", "", dashboardActor(r)+" ran "+action+" from the dashboard")
		}
		writeJSON(w, map[string]string{"id": id, "action": action})
	})
	guarded := auth.middleware(mux)
	agentExchange := agentExchangeHandler(auth)
	agentArtifact := agentArtifactHandler(auth)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost && r.URL.Path == agentTransportPath {
			agentExchange.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == agentArtifactPath {
			agentArtifact.ServeHTTP(w, r)
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// workspaceFor shows a Teleport operator as the signed-in user.
func workspaceFor(r *http.Request, store *RunStore) WorkspaceView {
	v := store.workspace()
	if id, ok := teleportOperator(r); ok {
		v.User, v.Access, v.Roles = id.User, "teleport", id.Granted
	}
	return v
}

// dashboardWrite admits a write from this machine's dashboard page or from a
// Teleport operator on the published page.
func dashboardWrite(w http.ResponseWriter, r *http.Request) bool {
	if !localSameOrigin(r) && !teleportSameOrigin(r) {
		http.Error(w, "swarms can only be launched or controlled from a dashboard on this machine or by a Teleport operator", http.StatusForbidden)
		return false
	}
	// A JSON content type forces a CORS preflight, which this server never answers.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	if err := refuseLaptopLiveStore(); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return false
	}
	return true
}

// dashboardActor names who made a dashboard write, for the run journal.
func dashboardActor(r *http.Request) string {
	if id, ok := teleportOperator(r); ok {
		return id.User
	}
	return "local operator"
}

// createExperimentHandler creates a new experiment file and never edits or
// removes existing ones.
func createExperimentHandler(w http.ResponseWriter, r *http.Request) {
	if !localSameOrigin(r) && !teleportSameOrigin(r) {
		http.Error(w, "experiments can only be created from a dashboard on this machine or by a Teleport operator", http.StatusForbidden)
		return
	}
	// A JSON content type forces a CORS preflight, which this server never answers.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	if err := refuseLaptopLiveStore(); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	var d ExperimentDraft
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		http.Error(w, "invalid experiment: "+err.Error(), http.StatusBadRequest)
		return
	}
	_, err := CreateExperimentDraft(d)
	switch {
	case errors.Is(err, errExperimentExists):
		http.Error(w, "An experiment with this name already exists.", http.StatusConflict)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"id": strings.TrimSpace(d.ID)})
}

// localSameOrigin rejects remote clients (--allow-remote), DNS-rebound hosts
// and cross-site pages posting to the loopback dashboard. Teleport forwards
// from loopback too, so its requests must pass teleportSameOrigin instead.
func localSameOrigin(r *http.Request) bool {
	if r.Header.Get(teleportJWTHeader) != "" {
		return false
	}
	client, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !loopbackHost(client) {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !loopbackHost(host) {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	return true
}

// teleportSameOrigin admits verified operators posting from the published
// dashboard page itself. The operator's Teleport session cookie would also
// ride along on a cross-site post, so the browser's Origin must match the
// public host Teleport forwarded.
func teleportSameOrigin(r *http.Request) bool {
	if _, ok := teleportOperator(r); !ok {
		return false
	}
	public := strings.TrimSuffix(strings.ToLower(r.Header.Get("X-Forwarded-Host")), ":443")
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || public == "" || u.Scheme != "https" || strings.TrimSuffix(strings.ToLower(u.Host), ":443") != public {
		return false
	}
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "same-origin"
}

func writeJSON(w http.ResponseWriter, v any) {
	writeJSONStatus(w, http.StatusOK, v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

// HTTP refreshes and streaming updates expose the same snapshot and access rules.
func dashboardSnapshot(r *http.Request, store *RunStore, runs *launcher) map[string]any {
	views := store.Live()
	if views == nil {
		views = []RunView{}
	}
	return map[string]any{"runs": views, "workspace": workspaceFor(r, store), "launches": runs.Launches()}
}

func streamEvents(w http.ResponseWriter, r *http.Request, store *RunStore, runs *launcher) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not available", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if _, err := fmt.Fprintf(w, "retry: 2000\n\n"); err != nil {
		return
	}

	sendLive := func() error {
		payload := dashboardSnapshot(r, store, runs)
		if err := writeSSE(w, "live", payload); err != nil {
			return err
		}
		if len(payload["runs"].([]RunView)) == 0 {
			if err := writeSSE(w, "run-update", RunView{State: "idle"}); err != nil {
				return err
			}
		}
		fl.Flush()
		return nil
	}
	if err := sendLive(); err != nil {
		return
	}
	lastSent := time.Now()
	keep := time.NewTicker(2 * time.Second)
	defer keep.Stop()
	liveStamp := func() string { return fmt.Sprintf("%d;%s", runs.version.Load(), store.liveStamp()) }
	stamp := liveStamp()
	tick := time.NewTicker(700 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keep.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			fl.Flush()
		case <-tick.C:
			next := liveStamp()
			if next == stamp && time.Since(lastSent) < 10*time.Second {
				continue
			}
			stamp = next
			if err := sendLive(); err != nil {
				return
			}
			lastSent = time.Now()
		}
	}
}

func writeSSE(w io.Writer, event string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	return err
}
