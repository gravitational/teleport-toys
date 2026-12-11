package swarm

import (
	"fmt"
	"strings"
)

const factTextMax = 240

func isFactKind(kind string) bool {
	switch NormalizeKind(kind) {
	case KindDiscovery, KindFailedRoute, KindCandidate, KindClaim, KindHypothesis:
		return true
	default:
		return false
	}
}

// AllowIngest reports whether a board kind may enter the canonical log
// from a guest outbox. OBS/RESULT dumps and reports are dropped, and only the
// supervisor posts CLAIM.
func AllowIngest(kind string) bool {
	switch NormalizeKind(kind) {
	case KindJoin, KindDiscovery, KindFailedRoute, KindCandidate, KindHypothesis, KindAlert, KindAsk, KindAnswer, KindReply, KindAgree, KindChallenge, KindHandoff, KindBroadcast:
		return true
	default:
		return false
	}
}

// ValidateFact checks structured DISCOVERY / FAILED_ROUTE / CANDIDATE / CLAIM posts.
func ValidateFact(m Message) error {
	kind := NormalizeKind(m.Kind)
	if !isFactKind(kind) {
		return nil
	}
	if len(strings.TrimSpace(m.Text)) > factTextMax {
		return fmt.Errorf("%s text longer than %d chars", kind, factTextMax)
	}
	if m.Fact == nil {
		return fmt.Errorf("%s requires fact", kind)
	}
	f := m.Fact
	switch kind {
	case KindClaim:
		if strings.TrimSpace(f.Evidence) == "" && strings.TrimSpace(m.Text) == "" {
			return fmt.Errorf("CLAIM requires evidence")
		}
	case KindDiscovery:
		if strings.TrimSpace(f.Evidence) == "" && strings.TrimSpace(f.Type) == "" {
			return fmt.Errorf("DISCOVERY requires evidence or type")
		}
	case KindCandidate:
		if strings.TrimSpace(f.Method) == "" && strings.TrimSpace(f.Evidence) == "" {
			return fmt.Errorf("CANDIDATE requires method or evidence")
		}
	case KindFailedRoute:
		if strings.TrimSpace(f.Attempted) == "" && strings.TrimSpace(m.Text) == "" {
			return fmt.Errorf("FAILED_ROUTE requires attempted")
		}
	case KindHypothesis:
		if strings.TrimSpace(f.Evidence) == "" && strings.TrimSpace(m.Text) == "" {
			return fmt.Errorf("HYPOTHESIS requires evidence")
		}
	}
	return nil
}

func defaultFactID(kind string, i int) string {
	n := i + 1
	switch NormalizeKind(kind) {
	case KindDiscovery:
		return fmt.Sprintf("D:%d", n)
	case KindFailedRoute:
		return fmt.Sprintf("F:%d", n)
	case KindCandidate:
		return fmt.Sprintf("C:%d", n)
	case KindClaim:
		return fmt.Sprintf("K:%d", n)
	case KindHypothesis:
		return fmt.Sprintf("H:%d", n)
	default:
		return fmt.Sprintf("X:%d", n)
	}
}

func FormatFactLine(m Message) string {
	id := ""
	if m.Fact != nil {
		id = strings.TrimSpace(m.Fact.ID)
	}
	to := strings.TrimSpace(m.To)
	if to != "" {
		to = "->" + to
	}
	return clip(strings.TrimSpace(m.Kind+" "+m.From+" "+to+" "+id+" "+m.Text), 200)
}

func messageFromRecipient(from, recipient string) bool {
	from = strings.ToLower(sanitizeHandle(from))
	rec := strings.ToLower(sanitizeHandle(recipient))
	if rec == "" {
		return false
	}
	if from == rec {
		return true
	}
	if from == strings.ToLower(sanitizeHandle("RESEARCHER-"+recipient)) {
		return true
	}
	return false
}

// lifecycleJournalKind maps wrapper telemetry to a journal kind.
// An empty result means the message is not wrapper telemetry.
func lifecycleJournalKind(kind string) string {
	switch NormalizeKind(kind) {
	case KindResearcherStarted:
		return "researcher_started"
	case KindRoundStarted:
		return "round_started"
	case KindRoundFinished:
		return "round_finished"
	case KindResearcherFinished:
		return "researcher_finished"
	case KindRunnerFailover:
		return "runner_failover"
	default:
		return ""
	}
}

func journalKindFor(kind string) string {
	switch NormalizeKind(kind) {
	case KindDiscovery:
		return "discovery"
	case KindFailedRoute:
		return "failed-route"
	case KindCandidate:
		return "candidate"
	case KindClaim:
		return "claim"
	case KindHypothesis:
		return "hypothesis"
	default:
		return strings.ToLower(NormalizeKind(kind))
	}
}

func namespaceFactID(runID, from, local string) string {
	local = strings.TrimSpace(local)
	if local == "" {
		return ""
	}
	if strings.Contains(local, "/") {
		return local
	}
	if looksBoardID(local) {
		return local
	}
	from = sanitizeHandle(from)
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return from + "/" + local
	}
	return sanitizeHandle(runID) + "/" + from + "/" + local
}

func looksBoardID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

func namespaceMessageFacts(m *Message, runID string) {
	if m == nil || m.Fact == nil {
		return
	}
	if id := strings.TrimSpace(m.Fact.ID); id != "" {
		m.Fact.ID = namespaceFactID(runID, m.From, id)
	}
}

func factIndex(msgs []Message) map[string]string {
	idx := make(map[string]string)
	for _, m := range msgs {
		if m.Fact == nil {
			continue
		}
		id := strings.TrimSpace(m.ID)
		fid := strings.TrimSpace(m.Fact.ID)
		if id == "" || fid == "" {
			continue
		}
		idx[fid] = id
	}
	return idx
}

func lookupFactRef(ref string, idx map[string]string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", false
	}
	var matches []string
	suffix := "/" + ref
	for k, v := range idx {
		if k == ref || strings.HasSuffix(k, suffix) {
			matches = append(matches, v)
		}
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	return "", false
}

func rewriteBasedOn(m *Message, runID string, idx map[string]string) {
	if m == nil || m.Fact == nil || len(m.Fact.BasedOn) == 0 {
		return
	}
	based := make([]string, 0, len(m.Fact.BasedOn))
	for _, ref := range m.Fact.BasedOn {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		if boardID, ok := idx[ref]; ok {
			based = append(based, boardID)
			continue
		}
		ns := namespaceFactID(runID, m.From, ref)
		if boardID, ok := idx[ns]; ok {
			based = append(based, boardID)
			continue
		}
		if boardID, ok := lookupFactRef(ref, idx); ok {
			based = append(based, boardID)
			continue
		}
		if ns != "" {
			based = append(based, ns)
			continue
		}
		based = append(based, ref)
	}
	m.Fact.BasedOn = based
}
