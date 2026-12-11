package swarm

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	agentTransportPath        = "/api/agent/exchange"
	agentTransportHeader      = "X-Swarm-Capability"
	agentTransportFresh       = 25 * time.Second
	agentTransportInterval    = 250 * time.Millisecond
	agentTransportLongPoll    = 15 * time.Second
	agentTransportHTTPTimeout = 22 * time.Second
	agentTransportMaxBody     = 20 << 20
	agentCapabilityGrace      = 10 * time.Minute
	// The guest replays an unacknowledged outbox whole; an honest one stays far below this.
	agentTransportMaxOutbox = 1000
	// One honest outbox line is under 1 KiB.
	agentMessageMaxBytes = 4 << 10
	// shortcut: later posts from that researcher are dropped, raise it if long runs reach it.
	agentMaxPostsPerRun = 2000

	beamIDTrait    = "teleport.internal/beams/id"
	beamAliasTrait = "teleport.internal/beams/alias"
)

type AgentTransportConfig struct {
	URL      string `json:"url,omitempty"`
	Token    string `json:"token,omitempty"`
	RunID    string `json:"run_id,omitempty"`
	Alias    string `json:"alias,omitempty"`
	BeamUUID string `json:"beam_uuid,omitempty"`
	Expires  string `json:"expires,omitempty"`
}

func (c AgentTransportConfig) enabled() bool {
	return strings.TrimSpace(c.URL) != "" &&
		strings.TrimSpace(c.Token) != "" &&
		safeRunID(strings.TrimSpace(c.RunID)) &&
		strings.TrimSpace(c.Alias) != ""
}

type agentTransportRecord struct {
	RunID       string `json:"run_id"`
	Alias       string `json:"alias"`
	BeamUUID    string `json:"beam_uuid,omitempty"`
	TokenSHA256 string `json:"token_sha256"`
	Created     string `json:"created"`
	Expires     string `json:"expires"`
	LastSeen    string `json:"last_seen,omitempty"`
}

type agentExchangeRequest struct {
	RunID       string            `json:"run_id"`
	Alias       string            `json:"alias"`
	BeamUUID    string            `json:"beam_uuid,omitempty"`
	BoardOffset int               `json:"board_offset,omitempty"`
	State       string            `json:"state,omitempty"`
	Outbox      []Message         `json:"outbox,omitempty"`
	Observer    *ObserverSnapshot `json:"observer,omitempty"`
	Result      *workOut          `json:"result,omitempty"`
}

type agentExchangeResponse struct {
	RunID          string          `json:"run_id"`
	Alias          string          `json:"alias"`
	Ack            bool            `json:"ack"`
	BoardOffset    int             `json:"board_offset,omitempty"`
	State          string          `json:"state,omitempty"`
	ObserverOffset int64           `json:"observer_offset,omitempty"`
	Control        RunControl      `json:"control"`
	Inbox          []Message       `json:"inbox,omitempty"`
	ProviderHealth json.RawMessage `json:"provider_health,omitempty"`
	Artifacts      []AgentArtifact `json:"artifacts,omitempty"`
}

func agentTransportRecordPath(rc *RunContext, alias string) string {
	return filepath.Join(rc.Dir, "transport", sanitizeHandle(alias)+".json")
}

func readAgentTransportRecord(rc *RunContext, alias string) (agentTransportRecord, error) {
	var rec agentTransportRecord
	data, err := os.ReadFile(agentTransportRecordPath(rc, alias))
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, err
	}
	return rec, nil
}

func writeAgentTransportRecord(rc *RunContext, rec agentTransportRecord) error {
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return atomicObserverWrite(agentTransportRecordPath(rc, rec.Alias), append(data, '\n'))
}

func newAgentCapability() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func capabilitySHA256(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

func capabilityMatches(wantHash, token string) bool {
	got := capabilitySHA256(token)
	return subtle.ConstantTimeCompare([]byte(wantHash), []byte(got)) == 1
}

func transportExpiry(rc *RunContext) time.Time {
	now := time.Now().UTC()
	expiry := now.Add(24 * time.Hour)
	if rc != nil {
		if ctrl, err := rc.LoadControl(); err == nil {
			if deadline, err := time.Parse(time.RFC3339, strings.TrimSpace(ctrl.Deadline)); err == nil {
				expiry = deadline.Add(agentCapabilityGrace)
			}
		}
	}
	if max := now.Add(24 * time.Hour); expiry.After(max) {
		expiry = max
	}
	return expiry
}

func transportExpired(rec agentTransportRecord, now time.Time) bool {
	expires, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.Expires))
	return err != nil || !expires.After(now)
}

// prepareAgentTransport creates a capability bound to one Beam and one run.
// Teleport signs the calling Beam's identity; the controller binds its Beam ID
// to this record.
func (c *Supervisor) prepareAgentTransport(m Member) AgentTransportConfig {
	if c == nil || c.Run == nil || !onControllerBeam() {
		return AgentTransportConfig{}
	}
	if c.transports == nil {
		c.transports = map[string]AgentTransportConfig{}
	}
	if cfg := c.transports[m.Alias]; cfg.enabled() {
		return cfg
	}
	swarm, err := LoadSwarmRecord()
	if err != nil || strings.TrimSpace(swarm.Dashboard) == "" {
		return AgentTransportConfig{}
	}
	u, err := url.Parse(strings.TrimSpace(swarm.Dashboard))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return AgentTransportConfig{}
	}
	token, err := newAgentCapability()
	if err != nil {
		return AgentTransportConfig{}
	}
	expires := transportExpiry(c.Run).Format(time.RFC3339Nano)
	rec := agentTransportRecord{
		RunID:       c.Run.ID,
		Alias:       m.Alias,
		BeamUUID:    m.UUID,
		TokenSHA256: capabilitySHA256(token),
		Created:     time.Now().UTC().Format(time.RFC3339Nano),
		Expires:     expires,
	}
	if err := writeAgentTransportRecord(c.Run, rec); err != nil {
		return AgentTransportConfig{}
	}
	cfg := AgentTransportConfig{
		URL:      strings.TrimRight(swarm.Dashboard, "/") + agentTransportPath,
		Token:    token,
		RunID:    c.Run.ID,
		Alias:    m.Alias,
		BeamUUID: m.UUID,
		Expires:  expires,
	}
	c.transports[m.Alias] = cfg
	return cfg
}

func (c *Supervisor) agentTransportLive(alias string) bool {
	if c == nil || c.Run == nil {
		return false
	}
	rec, err := readAgentTransportRecord(c.Run, alias)
	if err != nil || rec.RunID != c.Run.ID || strings.TrimSpace(rec.LastSeen) == "" || transportExpired(rec, time.Now()) {
		return false
	}
	if run, err := c.Run.LoadRecord(); err == nil && strings.TrimSpace(run.TerminatedAt) != "" {
		return false
	}
	seen, err := time.Parse(time.RFC3339Nano, rec.LastSeen)
	return err == nil && time.Since(seen) >= 0 && time.Since(seen) < agentTransportFresh
}

func signedTraitMatches(id teleportIdentity, key, want string) bool {
	want = strings.TrimSpace(want)
	for _, value := range id.Traits[key] {
		if want != "" && strings.EqualFold(strings.TrimSpace(value), want) {
			return true
		}
	}
	return false
}

func agentExchangeHandler(auth *teleportAuth) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if auth == nil || strings.TrimSpace(r.Header.Get(teleportJWTHeader)) == "" {
			http.Error(w, "Teleport identity is required.", http.StatusUnauthorized)
			return
		}
		id, err := auth.verify(r.Context(), r.Header.Get(teleportJWTHeader))
		if err != nil {
			http.Error(w, "Teleport identity could not be verified.", http.StatusUnauthorized)
			return
		}
		var req agentExchangeRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, agentTransportMaxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "invalid agent exchange", http.StatusBadRequest)
			return
		}
		req.RunID = strings.TrimSpace(req.RunID)
		req.Alias = strings.TrimSpace(req.Alias)
		req.BeamUUID = strings.TrimSpace(req.BeamUUID)
		if !safeRunID(req.RunID) || req.Alias == "" || req.BoardOffset < 0 {
			http.Error(w, "invalid agent identity", http.StatusBadRequest)
			return
		}
		// A researcher calls as its own Beam, bot-beam-<uuid>, with that uuid in a signed trait.
		if !rosterIdentityOK(id.User, auth.user, req.BeamUUID) || !signedTraitMatches(id, beamIDTrait, req.BeamUUID) {
			http.Error(w, "Teleport Beam identity does not match researcher capability", http.StatusForbidden)
			return
		}
		if len(req.Outbox) > agentTransportMaxOutbox {
			http.Error(w, fmt.Sprintf("agent outbox has more than %d messages", agentTransportMaxOutbox), http.StatusRequestEntityTooLarge)
			return
		}
		rc, err := OpenRun(req.RunID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		runRec, err := rc.LoadRecord()
		if err != nil {
			http.Error(w, "run state unavailable", http.StatusConflict)
			return
		}
		if strings.TrimSpace(runRec.TerminatedAt) != "" {
			http.Error(w, "run is terminated", http.StatusGone)
			return
		}
		tr, err := readAgentTransportRecord(rc, req.Alias)
		if err != nil || tr.RunID != req.RunID || tr.Alias != req.Alias ||
			tr.BeamUUID != req.BeamUUID ||
			transportExpired(tr, time.Now()) ||
			!capabilityMatches(tr.TokenSHA256, r.Header.Get(agentTransportHeader)) {
			http.Error(w, "agent capability rejected", http.StatusForbidden)
			return
		}
		if exchangeRequestIdle(req) && req.State != "" {
			waitAgentStateChange(r.Context(), rc, req.State, agentTransportLongPoll)
		}
		if len(rc.Members) > 0 {
			memberOK := false
			for _, m := range rc.Members {
				if m.Alias == req.Alias && m.UUID == req.BeamUUID {
					memberOK = true
					break
				}
			}
			if !memberOK {
				http.Error(w, "researcher is not a member of this run", http.StatusForbidden)
				return
			}
		}

		var exp *Experiment
		if len(runRec.Experiment) > 0 {
			var parsed Experiment
			if json.Unmarshal(runRec.Experiment, &parsed) == nil {
				exp = &parsed
			}
		}
		supervisor := &Supervisor{Run: rc, Experiment: exp}
		if len(req.Outbox) > 0 {
			var body bytes.Buffer
			enc := json.NewEncoder(&body)
			for _, msg := range req.Outbox {
				_ = enc.Encode(msg)
			}
			if supervisor.communicationOn() {
				if _, _, err := rc.ingestOutboxDurable(body.Bytes(), researcherHandle(req.Alias)); err != nil {
					http.Error(w, "could not persist agent outbox", http.StatusInternalServerError)
					return
				}
			} else if err := supervisor.ingestLifecycle(body.Bytes(), researcherHandle(req.Alias)); err != nil {
				http.Error(w, "could not persist agent lifecycle", http.StatusInternalServerError)
				return
			}
		}
		if req.Result != nil {
			req.Result.Beam = req.Alias
			req.Result.UUID = req.BeamUUID
			data, err := json.MarshalIndent(req.Result, "", "  ")
			if err != nil || atomicObserverWrite(filepath.Join(rc.researcherDir(req.Alias), "work-result.json"), append(data, '\n')) != nil {
				http.Error(w, "could not persist researcher result", http.StatusInternalServerError)
				return
			}
		}

		observerOffset := int64(0)
		if req.Observer != nil {
			dest := filepath.Join(rc.researcherDir(req.Alias), "events.ndjson")
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				http.Error(w, "could not prepare observation store", http.StatusInternalServerError)
				return
			}
			if err := supervisor.persistObserverSnapshot(req.Alias, dest, *req.Observer); err != nil {
				http.Error(w, "could not persist observation snapshot", http.StatusBadRequest)
				return
			}
			observerOffset = req.Observer.Offset
		}

		msgs, err := rc.LoadBoard()
		if err != nil {
			http.Error(w, "could not read board", http.StatusInternalServerError)
			return
		}
		runMsgs := MessagesForRun(msgs, rc.ID)
		boardOffset := req.BoardOffset
		if boardOffset > len(runMsgs) {
			boardOffset = 0
		}
		inbox := []Message{}
		if supervisor.communicationOn() && boardOffset < len(runMsgs) {
			inbox = BuildInbox(runMsgs[boardOffset:], req.Alias, inboxFactCap, inboxByteCap)
		}
		boardOffset = len(runMsgs)

		control, err := rc.LoadControl()
		if err != nil {
			http.Error(w, "could not read run control", http.StatusInternalServerError)
			return
		}
		var health json.RawMessage
		if data, err := os.ReadFile(rc.healthPath()); err == nil && json.Valid(data) {
			health = append(json.RawMessage(nil), data...)
		}

		tr.LastSeen = time.Now().UTC().Format(time.RFC3339Nano)
		if err := writeAgentTransportRecord(rc, tr); err != nil {
			http.Error(w, "could not acknowledge agent", http.StatusInternalServerError)
			return
		}
		writeJSON(w, agentExchangeResponse{
			RunID:          rc.ID,
			Alias:          req.Alias,
			Ack:            true,
			BoardOffset:    boardOffset,
			State:          agentStateToken(rc),
			ObserverOffset: observerOffset,
			Control:        control,
			Inbox:          inbox,
			ProviderHealth: health,
			Artifacts:      loadAgentArtifactManifests(rc),
		})
	}
}

// capSubagentWorkers keeps subagents already recorded under dir and admits new
// ones only while fewer than the experiment's max_total are known. The
// researcher reports its own subagents, so this is what bounds them.
func (c *Supervisor) capSubagentWorkers(dir string, workers []WorkerObservation) []WorkerObservation {
	limit := 0
	if c.Experiment != nil {
		limit = c.Experiment.subagentPolicy().MaxTotal
	}
	known := map[string]bool{}
	entries, _ := os.ReadDir(filepath.Join(dir, "subagents"))
	for _, e := range entries {
		known[e.Name()] = true
	}
	kept := make([]WorkerObservation, 0, len(workers))
	seen := map[string]bool{}
	for _, w := range workers {
		id := w.Record.ID
		if seen[id] {
			continue
		}
		if !known[id] {
			if len(known) >= limit {
				continue
			}
			known[id] = true
		}
		seen[id] = true
		kept = append(kept, w)
	}
	return kept
}

func startGuestTransport(cfg AgentTransportConfig) context.CancelFunc {
	if !cfg.enabled() {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	client := &http.Client{Timeout: agentTransportHTTPTimeout}
	go func() {
		delay := time.Duration(0)
		for {
			if delay > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
			}
			if err := guestTransportExchangeWithClient(ctx, client, cfg); err != nil {
				delay = minDuration(5*time.Second, maxDuration(time.Second, delay*2))
				if delay == 0 {
					delay = time.Second
				}
				continue
			}
			delay = agentTransportInterval
		}
	}()
	return cancel
}

func guestTransportExchange(ctx context.Context, cfg AgentTransportConfig) error {
	return guestTransportExchangeWithClient(ctx, &http.Client{Timeout: agentTransportHTTPTimeout}, cfg)
}

func guestTransportExchangeWithClient(ctx context.Context, client *http.Client, cfg AgentTransportConfig) error {
	if err := guestDrainOutbox(); err != nil {
		return err
	}
	drainPath := filepath.Join(guestBoardDir, "outbox.drain")
	outbox := readNDJSON[Message](drainPath)
	offsetState := filepath.Join(guestRunDir, "transport.offset")
	offset := readOffset(offsetState)
	snapshot, err := guestObserverSnapshot(cfg.RunID, offset)
	if err != nil {
		return err
	}
	reportHashState := filepath.Join(guestRunDir, "transport.report.sha256")
	if previous, err := os.ReadFile(reportHashState); err == nil && strings.TrimSpace(string(previous)) == snapshot.ReportHash {
		snapshot.Report = ""
	}
	boardOffset := readIntState(filepath.Join(guestRunDir, "transport.board.offset"))
	stateData, _ := os.ReadFile(filepath.Join(guestRunDir, "transport.state"))
	state := strings.TrimSpace(string(stateData))

	var result *workOut
	if data, err := os.ReadFile(guestResultPath(cfg.RunID)); err == nil {
		var parsed workOut
		if json.Unmarshal(data, &parsed) == nil {
			result = &parsed
		}
	}
	reqBody, err := json.Marshal(agentExchangeRequest{
		RunID: cfg.RunID, Alias: cfg.Alias, BeamUUID: cfg.BeamUUID,
		BoardOffset: boardOffset, State: state, Outbox: outbox, Observer: &snapshot, Result: result,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(reqBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(agentTransportHeader, cfg.Token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("agent transport: %s: %s", resp.Status, strings.TrimSpace(string(detail)))
	}
	var reply agentExchangeResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&reply); err != nil {
		return err
	}
	if !reply.Ack || reply.RunID != cfg.RunID || reply.Alias != cfg.Alias {
		return fmt.Errorf("agent transport: invalid acknowledgement")
	}
	if err := writeGuestControl(reply.Control); err != nil {
		return err
	}
	if err := appendGuestInbox(reply.Inbox); err != nil {
		return err
	}
	if err := atomicGuestWrite(filepath.Join(guestRunDir, "transport.board.offset"), []byte(fmt.Sprintf("%d\n", reply.BoardOffset))); err != nil {
		return err
	}
	if reply.State != "" {
		if err := atomicGuestWrite(filepath.Join(guestRunDir, "transport.state"), []byte(reply.State+"\n")); err != nil {
			return err
		}
	}
	if len(reply.ProviderHealth) > 0 {
		if !json.Valid(reply.ProviderHealth) {
			return fmt.Errorf("agent transport: invalid provider health")
		}
		if err := atomicGuestWrite(filepath.Join(guestRunDir, "provider-health-run.json"), append(reply.ProviderHealth, '\n')); err != nil {
			return err
		}
	}
	if err := syncGuestArtifacts(ctx, client, cfg, reply.Artifacts); err != nil {
		return err
	}
	if reply.ObserverOffset < offset && !snapshot.Reset {
		return fmt.Errorf("agent transport: observation acknowledgement moved backwards")
	}
	if err := atomicGuestWrite(offsetState, []byte(fmt.Sprintf("%d\n", reply.ObserverOffset))); err != nil {
		return err
	}
	if snapshot.ReportHash != "" && !snapshot.ReportTruncated {
		if err := atomicGuestWrite(reportHashState, []byte(snapshot.ReportHash+"\n")); err != nil {
			return err
		}
	}
	if len(outbox) > 0 {
		if err := os.Remove(drainPath); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func exchangeRequestIdle(req agentExchangeRequest) bool {
	if len(req.Outbox) > 0 || req.Result != nil {
		return false
	}
	if req.Observer == nil {
		return true
	}
	return len(req.Observer.Events) == 0 && strings.TrimSpace(req.Observer.Report) == "" && len(req.Observer.Workers) == 0
}

func agentStateToken(rc *RunContext) string {
	if rc == nil {
		return ""
	}
	h := sha256.New()
	for _, path := range []string{rc.boardPath(), rc.controlPath(), rc.healthPath(), artifactManifestDir(rc)} {
		info, err := os.Stat(path)
		if err != nil {
			_, _ = io.WriteString(h, path+"|missing\n")
			continue
		}
		_, _ = io.WriteString(h, fmt.Sprintf("%s|%d|%d\n", path, info.Size(), info.ModTime().UnixNano()))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func waitAgentStateChange(ctx context.Context, rc *RunContext, known string, maxWait time.Duration) {
	if maxWait <= 0 || known == "" || agentStateToken(rc) != known {
		return
	}
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case <-tick.C:
			if agentStateToken(rc) != known {
				return
			}
		}
	}
}

func guestResultPath(runID string) string {
	return filepath.Join(guestRunDir, "result-"+sanitizeHandle(runID)+".json")
}

func readIntState(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &n); err != nil || n < 0 {
		return 0
	}
	return n
}

func writeGuestControl(control RunControl) error {
	if strings.TrimSpace(control.State) == "" {
		return fmt.Errorf("agent transport: empty control state")
	}
	return atomicGuestJSON(filepath.Join(guestRunDir, "control.json"), control)
}

func appendGuestInbox(messages []Message) error {
	if len(messages) == 0 {
		return nil
	}
	path := filepath.Join(guestBoardDir, "inbox.ndjson")
	existing := readNDJSON[Message](path)
	seen := map[string]bool{}
	out := make([]Message, 0, len(existing)+len(messages))
	for _, msg := range append(existing, messages...) {
		if msg.ID != "" && seen[msg.ID] {
			continue
		}
		if msg.ID != "" {
			seen[msg.ID] = true
		}
		out = append(out, msg)
	}
	if len(out) > 200 {
		out = out[len(out)-200:]
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, msg := range out {
		if err := enc.Encode(msg); err != nil {
			return err
		}
	}
	return atomicGuestWrite(path, b.Bytes())
}

func atomicGuestJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicGuestWrite(path, append(data, '\n'))
}

func atomicGuestWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".swarm-transport-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}
