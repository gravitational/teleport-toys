package swarm

import "strings"

// Message is one board post. Kind is the only classifier.
type Message struct {
	ID    string `json:"id"`
	RunID string `json:"run_id"`
	Kind  string `json:"kind"`
	From  string `json:"from"`
	To    string `json:"to,omitempty"`
	Text  string `json:"text"`
	UTC   string `json:"utc"`
	Fact  *Fact  `json:"fact,omitempty"`
}

// Fact is the structured body for DISCOVERY / FAILED_ROUTE / CANDIDATE / CLAIM.
// Text on Message stays a one-line summary; this object is what peers consume.
type Fact struct {
	ID         string   `json:"id,omitempty"`
	Type       string   `json:"type,omitempty"`
	Evidence   string   `json:"evidence,omitempty"`
	Source     string   `json:"source,omitempty"`
	Attempted  string   `json:"attempted,omitempty"`
	Error      string   `json:"error,omitempty"`
	Next       string   `json:"next,omitempty"`
	Method     string   `json:"method,omitempty"`
	Confidence float64  `json:"confidence,omitempty"`
	BasedOn    []string `json:"based_on,omitempty"`
	Capture    string   `json:"capture,omitempty"`
}

const (
	KindJoin        = "JOIN"
	KindDiscovery   = "DISCOVERY"
	KindFailedRoute = "FAILED_ROUTE"
	KindCandidate   = "CANDIDATE"
	KindHypothesis  = "HYPOTHESIS"
	KindAsk         = "ASK"
	KindAnswer      = "ANSWER"
	KindReply       = "REPLY"
	KindAgree       = "AGREE"
	KindChallenge   = "CHALLENGE"
	KindHandoff     = "HANDOFF"
	KindBroadcast   = "BROADCAST"
	KindAlert       = "ALERT"
	KindClaim       = "CLAIM"
	// Wrapper lifecycle. The guest process emits these. They are not peer facts.
	KindResearcherStarted  = "RESEARCHER_STARTED"
	KindRoundStarted       = "ROUND_STARTED"
	KindRoundFinished      = "ROUND_FINISHED"
	KindResearcherFinished = "RESEARCHER_FINISHED"
	KindRunnerFailover     = "RUNNER_FAILOVER"
)

func NormalizeKind(kind string) string {
	return strings.ToUpper(strings.TrimSpace(kind))
}

func sanitizeHandle(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "unknown"
	}
	return out
}
