package swarm

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var boardMu sync.Mutex

func (rc *RunContext) LoadBoard() ([]Message, error) {
	if rc == nil {
		return nil, fmt.Errorf("no run")
	}
	path := rc.boardPath()
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []Message
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m Message
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		out = append(out, m)
	}
	return out, sc.Err()
}

// MessagesForRun keeps posts that belong to runID. An empty runID returns
// the full archive. A set runID drops other runs
// and legacy posts that have no run_id, so old HOLD/CLAIM cannot leak.
func MessagesForRun(msgs []Message, runID string) []Message {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return msgs
	}
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if strings.TrimSpace(m.RunID) == runID {
			out = append(out, m)
		}
	}
	return out
}

func (rc *RunContext) resetAgentInboxes(aliases []string) error {
	for _, alias := range aliases {
		if strings.TrimSpace(alias) == "" {
			continue
		}
		if _, err := rc.WriteAgentInbox(alias, nil); err != nil {
			return err
		}
	}
	return nil
}

func (rc *RunContext) Post(m Message) (Message, error) {
	boardMu.Lock()
	defer boardMu.Unlock()
	if has, err := rc.boardHasID(m.ID); err != nil || has {
		return m, err
	}
	return rc.appendBoard(m)
}

// appendBoard writes m without a duplicate check; the caller holds boardMu.
func (rc *RunContext) appendBoard(m Message) (Message, error) {
	m.Kind = NormalizeKind(m.Kind)
	if m.Kind == "" {
		return Message{}, fmt.Errorf("kind is required")
	}
	if strings.TrimSpace(m.From) == "" {
		return Message{}, fmt.Errorf("from is required")
	}
	if strings.TrimSpace(m.Text) == "" {
		return Message{}, fmt.Errorf("text is required")
	}
	if err := ValidateFact(m); err != nil {
		return Message{}, err
	}
	if m.UTC == "" {
		m.UTC = time.Now().UTC().Format(time.RFC3339)
	}
	if rc == nil {
		return Message{}, fmt.Errorf("no run")
	}
	m.RunID = rc.ID
	if m.ID == "" {
		m.ID = newID()
	}
	path := rc.boardPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Message{}, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return Message{}, err
	}
	defer f.Close()
	data, err := json.Marshal(m)
	if err != nil {
		return Message{}, err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		return Message{}, err
	}
	if err := f.Sync(); err != nil {
		return Message{}, err
	}
	if m.To != "" {
		if err := rc.writeMailbox(m.To, m); err != nil {
			return Message{}, err
		}
	}
	return m, nil
}

func (rc *RunContext) boardHasID(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	msgs, err := rc.LoadBoard()
	if err != nil {
		return false, err
	}
	for _, m := range msgs {
		if m.ID == id {
			return true, nil
		}
	}
	return false, nil
}

// researcherPosts counts one researcher's board posts and lifecycle events in
// this run; the journal records each. Requests are capped one by one, so the
// ingest paths also cap this total. The caller holds boardMu.
func (rc *RunContext) researcherPosts(from string) int {
	n := 0
	for _, ev := range readNDJSON[JournalEvent](rc.journalPath()) {
		if ev.Beam == from {
			n++
		}
	}
	return n
}

// ingestOutboxDurable persists allowlisted facts before the drain is acknowledged.
// from is the Beam's canonical handle; the JSON From field is ignored.
func (rc *RunContext) ingestOutboxDurable(data []byte, from string) (accepted, skipped int, retErr error) {
	from = strings.TrimSpace(from)
	if rc == nil {
		return 0, 0, fmt.Errorf("no run")
	}
	runID := rc.ID
	// One read of the board, under the lock, dedupes every line of the drain.
	boardMu.Lock()
	defer boardMu.Unlock()
	board, err := rc.LoadBoard()
	if err != nil {
		return 0, 0, err
	}
	seen := make(map[string]bool, len(board))
	for _, m := range board {
		seen[m.ID] = true
	}
	idx := factIndex(MessagesForRun(board, runID))
	posts := rc.researcherPosts(from)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > agentMessageMaxBytes {
			skipped++
			continue
		}
		var msg Message
		if json.Unmarshal([]byte(line), &msg) != nil {
			skipped++
			continue
		}
		if from == "" {
			skipped++
			continue
		}
		if msg.RunID != "" && msg.RunID != runID {
			skipped++
			continue
		}
		if posts >= agentMaxPostsPerRun {
			skipped++
			continue
		}
		if life := lifecycleJournalKind(msg.Kind); life != "" {
			posts++
			if err := rc.AppendJournal(life, from, clip(msg.Text, 160)); err != nil {
				return accepted, skipped, err
			}
			if life == "runner_failover" {
				if provider, reason := failoverFields(msg.Text); provider != "" {
					noteProviderReport(rc.healthPath(), provider, reason, from)
				}
			}
			accepted++
			continue
		}
		if !AllowIngest(msg.Kind) {
			skipped++
			continue
		}
		msg.From = from
		msgRun := strings.TrimSpace(msg.RunID)
		if msgRun != "" && msgRun != runID {
			skipped++
			continue
		}
		namespaceMessageFacts(&msg, runID)
		rewriteBasedOn(&msg, runID, idx)
		if err := ValidateFact(msg); err != nil {
			skipped++
			continue
		}
		if strings.TrimSpace(msg.Text) == "" {
			skipped++
			continue
		}
		if id := strings.TrimSpace(msg.ID); id != "" && seen[id] {
			skipped++
			continue
		}
		posted, err := rc.appendBoard(msg)
		if err != nil {
			return accepted, skipped, err
		}
		posts++
		seen[posted.ID] = true
		if posted.Fact != nil && strings.TrimSpace(posted.Fact.ID) != "" && strings.TrimSpace(posted.ID) != "" {
			idx[posted.Fact.ID] = posted.ID
		}
		accepted++
		if err := rc.AppendJournal(journalKindFor(msg.Kind), msg.From, clip(msg.Text, 160)); err != nil {
			return accepted, skipped, err
		}
	}
	return accepted, skipped, nil
}

func (rc *RunContext) agentInboxPath(alias string) (string, error) {
	if rc == nil {
		return "", fmt.Errorf("no run")
	}
	return rc.mailPath(alias), nil
}

// BuildInbox selects peer messages and supervisor CLAIMs for one researcher.
// The author's own route notes are omitted.
func BuildInbox(msgs []Message, recipient string, maxFacts, maxBytes int) []Message {
	var picked []Message
	for _, m := range msgs {
		kind := NormalizeKind(m.Kind)
		switch kind {
		case KindClaim:
			picked = append(picked, m)
		case KindJoin, KindDiscovery, KindFailedRoute, KindCandidate, KindHypothesis, KindAsk, KindReply, KindAnswer, KindAgree, KindChallenge, KindHandoff, KindBroadcast, KindAlert:
			if messageFromRecipient(m.From, recipient) {
				continue
			}
			picked = append(picked, m)
		default:
			if strings.TrimSpace(m.To) != "" && messageFromRecipient(m.To, recipient) {
				picked = append(picked, m)
			}
		}
	}
	return capInbox(collapseInboxDuplicates(picked), maxFacts, maxBytes)
}

func inboxFingerprint(m Message) string {
	kind := NormalizeKind(m.Kind)
	text := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(m.Text)), " "))
	fact := ""
	if m.Fact != nil {
		fact = strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(m.Fact.Type+" "+m.Fact.Evidence+" "+m.Fact.Method)), " "))
	}
	return kind + "\n" + text + "\n" + fact
}

func collapseInboxDuplicates(msgs []Message) []Message {
	seen := make(map[string]struct{}, len(msgs))
	newestFirst := make([]Message, 0, len(msgs))
	for i := len(msgs) - 1; i >= 0; i-- {
		fp := inboxFingerprint(msgs[i])
		if _, ok := seen[fp]; ok {
			continue
		}
		seen[fp] = struct{}{}
		newestFirst = append(newestFirst, msgs[i])
	}
	out := make([]Message, len(newestFirst))
	for i, m := range newestFirst {
		out[len(newestFirst)-1-i] = m
	}
	return out
}

func capInbox(msgs []Message, maxFacts, maxBytes int) []Message {
	rest := msgs
	if maxFacts > 0 && len(rest) > maxFacts {
		rest = rest[len(rest)-maxFacts:]
	}
	if maxBytes > 0 && len(rest) > 0 {
		encoded := make([][]byte, len(rest))
		for i, m := range rest {
			b, _ := json.Marshal(m)
			encoded[i] = b
		}
		size := 0
		start := len(rest)
		for i := len(rest) - 1; i >= 0; i-- {
			n := len(encoded[i]) + 1
			if size+n > maxBytes && start < len(rest) {
				break
			}
			size += n
			start = i
		}
		rest = rest[start:]
	}
	return rest
}

func (rc *RunContext) WriteAgentInbox(alias string, msgs []Message) (string, error) {
	path, err := rc.agentInboxPath(alias)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, m := range msgs {
		data, err := json.Marshal(m)
		if err != nil {
			continue
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	return path, nil
}

func (rc *RunContext) writeMailbox(alias string, m Message) error {
	path := rc.mailPath(alias)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	data, _ := json.Marshal(m)
	_, err = f.Write(append(data, '\n'))
	return err
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
