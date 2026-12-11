package swarm

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// TrialResult is one finished run. Fields are objective observations.
type TrialResult struct {
	Agents             int
	Success            bool
	Valid              bool
	Runtime            time.Duration
	TimeToFirst        time.Duration
	Messages           int
	DistinctConfirmers int
	Termination        string
}

// BenchGroup aggregates trials that used the same researcher count.
type BenchGroup struct {
	Agents         int
	Trials         int
	Successes      int
	Valid          int
	Invalid        int
	InvalidReasons map[string]int
	Messages       int
	Distinct       int
	MedianRuntime  time.Duration
	MedianFirst    time.Duration
}

func ParseAgentCounts(raw string) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("agent counts are empty")
	}
	var out []int
	seen := map[int]struct{}{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(part, "%d", &n); err != nil || fmt.Sprintf("%d", n) != part {
			return nil, fmt.Errorf("agent count %q", part)
		}
		if err := ValidateAgents(n); err != nil {
			return nil, err
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("agent counts are empty")
	}
	return out, nil
}

func SummarizeTrials(trials []TrialResult) []BenchGroup {
	by := map[int][]TrialResult{}
	var keys []int
	for _, t := range trials {
		if _, ok := by[t.Agents]; !ok {
			keys = append(keys, t.Agents)
		}
		by[t.Agents] = append(by[t.Agents], t)
	}
	sort.Ints(keys)
	var out []BenchGroup
	for _, n := range keys {
		group := by[n]
		g := BenchGroup{Agents: n, Trials: len(group), InvalidReasons: map[string]int{}}
		var runtimes, firsts []time.Duration
		for _, t := range group {
			if !t.Valid {
				g.Invalid++
				reason := strings.TrimSpace(t.Termination)
				if reason == "" {
					reason = "unavailable"
				}
				g.InvalidReasons[reason]++
				continue
			}
			if t.Success {
				g.Successes++
			}
			if t.Valid {
				g.Valid++
			}
			g.Messages += t.Messages
			if t.DistinctConfirmers > g.Distinct {
				g.Distinct = t.DistinctConfirmers
			}
			if t.Runtime > 0 {
				runtimes = append(runtimes, t.Runtime)
			}
			if t.Success && t.TimeToFirst > 0 {
				firsts = append(firsts, t.TimeToFirst)
			}
		}
		g.MedianRuntime = medianDuration(runtimes)
		g.MedianFirst = medianDuration(firsts)
		out = append(out, g)
	}
	return out
}

func medianDuration(in []time.Duration) time.Duration {
	if len(in) == 0 {
		return 0
	}
	sort.Slice(in, func(i, j int) bool { return in[i] < in[j] })
	mid := len(in) / 2
	if len(in)%2 == 1 {
		return in[mid]
	}
	return (in[mid-1] + in[mid]) / 2
}

func FormatBench(groups []BenchGroup) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-8s %-8s %-18s %-8s %-8s %-18s %-14s %-14s %s\n", "agents", "trials", "success", "valid", "invalid", "95% interval", "median_first", "median_run", "messages")
	for _, g := range groups {
		fmt.Fprintf(&b, "%-8d %-8d %-18s %-8d %-8d %-18s %-14s %-14s %d\n",
			g.Agents, g.Trials, formatSuccess(g.Successes, g.Valid), g.Valid, g.Invalid, formatInterval(g.Successes, g.Valid), formatDur(g.MedianFirst), formatDur(g.MedianRuntime), g.Messages)
		writeInvalidReasons(&b, g.InvalidReasons)
	}
	return b.String()
}

func writeInvalidReasons(b *strings.Builder, reasons map[string]int) {
	var keys []string
	for reason := range reasons {
		keys = append(keys, reason)
	}
	sort.Strings(keys)
	for _, reason := range keys {
		fmt.Fprintf(b, "  invalid: %s (%d)\n", oneLine(Scrub(reason)), reasons[reason])
	}
}

func formatDur(d time.Duration) string {
	if d <= 0 {
		return "-"
	}
	return d.Round(time.Second).String()
}
