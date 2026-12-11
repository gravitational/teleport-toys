package swarm

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type EventWindow struct {
	Total int `json:"total"`
	Shown int `json:"shown"`
}

type DeliveryView struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Hash   string `json:"sha256"`
	Status string `json:"status"`
	UTC    string `json:"utc"`
}

func scrubFingerprint(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		out[Scrub(key)] = Scrub(value)
	}
	return out
}

// Delivery is a transport observation. It never asserts that a model has read,
// understood or independently confirmed the bytes.
func deliveryViews(journal []JournalEvent) []DeliveryView {
	by := map[string]DeliveryView{}
	var order []string
	for _, ev := range journal {
		if ev.Kind != "artifact-delivered" && ev.Kind != "artifact-published" {
			continue
		}
		fields := strings.Fields(ev.Text)
		v := DeliveryView{UTC: ev.UTC, From: aliasKey(ev.Beam)}
		if ev.Kind == "artifact-delivered" && len(fields) == 4 {
			v.From, v.To, v.Hash, v.Status = aliasKey(fields[1]), aliasKey(ev.Beam), fields[3], "copied"
		} else if ev.Kind == "artifact-published" && len(fields) == 4 {
			v.Hash, v.Status = fields[3], "distributed"
		} else {
			continue
		}
		key := v.From + ":" + v.To + ":" + v.Hash
		if _, ok := by[key]; !ok {
			order = append(order, key)
		}
		by[key] = v
	}
	var out []DeliveryView
	for _, key := range order {
		out = append(out, by[key])
	}
	return out
}

func (s *RunStore) attachObserverTelemetry(v *RunView, rec RunRecord, active bool) {
	dir := filepath.Join(s.root, "runs", rec.RunID)
	control := loadControlFile(filepath.Join(dir, "control.json"))
	recorded := map[string]ResearcherRecord{}
	for _, r := range rec.Researchers {
		recorded[aliasKey(r.Alias)] = r
	}
	for i := range v.Researchers {
		a := &v.Researchers[i]
		root := filepath.Join(dir, "researchers", a.Alias)
		events := readNDJSON[RunnerEvent](filepath.Join(root, "events.ndjson"))
		a.Activity = researcherActivity(events, a.Alias, v.Journal, v.Messages)
		a.Recent = recentFromActivity(a.Activity)
		a.Subagents = subagentViews(events)
		if !active || (a.State != "running" && a.State != "hold") {
			for i := range a.Subagents {
				if a.Subagents[i].State == "running" {
					a.Subagents[i].State = "stopped"
				}
			}
		}
		a.SubagentCount = max(a.SubagentCount, len(a.Subagents))
		a.Execution, a.RootUsage = collectTelemetry(events, time.Now().UTC())
		deadlineExecution := a.Execution
		if a.Execution.Phase == "failed" && recorded[a.Alias].ExitStatus == "deadline" {
			for _, event := range events {
				if event.Attempt == a.Execution.Attempt && event.Type == "ended" && event.Phase == "failed" && stamp(event.Time) == a.Execution.Finished && event.Text == "budget stopped: budget_usage_unavailable" {
					// Older runners labeled a missing usage footer as failed
					// even when the research deadline interrupted the request.
					deadlineExecution.Phase = "timeout"
				}
			}
		}
		// The experiment clock is an expected stop. Keep provider/turn
		// timeouts as errors unless the recorded research deadline explains it.
		if researchDeadlineEnded(deadlineExecution, rec, control) {
			a.Execution.Phase = "deadline"
		}
		receipt := readObserverReceipt(filepath.Join(root, "observer.json"), rec.RunID)
		a.Budget = latestBudget(receipt.Budget, recorded[a.Alias].Budget)
		if f, err := os.Open(filepath.Join(root, "report.md")); err == nil {
			data, err := io.ReadAll(io.LimitReader(f, observerBatchLimit+1))
			_ = f.Close()
			if err == nil {
				a.ReportTruncated = len(data) > observerBatchLimit
				if a.ReportTruncated {
					data = data[:observerBatchLimit]
				}
				a.Report = Scrub(string(data))
				a.ReportHash = fmt.Sprintf("%x", sha256.Sum256(data))
			}
		}
		a.ReportTruncated = a.ReportTruncated || receipt.ReportTruncated
		if a.ReportTruncated {
			a.ReportHash = ""
		}
		a.Connection = connectionFromReceipt(receipt, active, time.Now().UTC())
		a.Execution.EventGap = a.Execution.EventGap || receipt.Reset
		if receipt.Reset {
			a.Execution.ResponseTPS = nil
			a.Execution.TimingComplete = false
		}
		a.ResultSequence = observerResultSequence(events)
		if a.Execution.Provider != "" {
			a.Provider = a.Execution.Provider
		}
		if a.Execution.Model != "" {
			a.Model = a.Execution.Model
		}
		if a.Execution.Effort != "" {
			a.Effort = a.Execution.Effort
		}
		if a.State != "verified" {
			switch a.Execution.Phase {
			case "finished", "cancelled", "deadline":
				a.State = "finished"
			case "failed", "timeout":
				a.State = "error"
			}
		}
		if a.Execution.Phase == "unknown" {
			a.Execution.Source = "journal"
			switch a.State {
			case "running", "hold":
				a.Execution.Phase = "working"
			case "finished":
				a.Execution.Phase = "finished"
			case "error":
				a.Execution.Phase = "failed"
			}
		}
		if a.ResultSequence == "" && a.FinishedAt != "" {
			a.ResultSequence = a.FinishedAt
		}
		if len(receipt.Workers) > 0 {
			a.Subagents = nil
			for _, worker := range receipt.Workers {
				r := worker.Record
				if r.RunID != rec.RunID || !safeName(r.ID) {
					continue
				}
				a.WorkerUsage = a.WorkerUsage.add(worker.Usage)
				resultHash := ""
				if r.Result != "" {
					resultHash = fmt.Sprintf("%x", sha256.Sum256([]byte(r.Result)))
				}
				execution := worker.Execution
				execution.Provider, execution.Model = Scrub(execution.Provider), Scrub(execution.Model)
				execution.Effort, execution.Version = Scrub(execution.Effort), Scrub(execution.Version)
				execution.Session, execution.CurrentTool = Scrub(execution.Session), Scrub(execution.CurrentTool)
				a.Subagents = append(a.Subagents, SubagentView{
					ID: r.ID, State: r.State, Provider: Scrub(r.Provider.Provider),
					Model: Scrub(r.Provider.Model), Effort: Scrub(r.Provider.Effort),
					ParentWorker: Scrub(r.ParentWorker), Task: Scrub(r.Task),
					Result: Scrub(r.Result), Error: Scrub(r.Error),
					ResultHash: resultHash,
					Started:    r.Started, Finished: r.Finished,
					Usage: worker.Usage, Execution: execution,
				})
			}
			a.SubagentCount = max(a.SubagentCount, len(a.Subagents))
		}
		// Final root records already include descendants. Never add the worker
		// breakdown a second time, even if the last live snapshot was incomplete.
		if r, ok := recorded[a.Alias]; ok && r.Finished != "" {
			a.Usage, a.WorkerUsage = r.Usage, r.SubagentUsage
			a.RootUsage = usageWithoutWorkers(r.Usage, r.SubagentUsage)
		} else {
			a.Usage = a.RootUsage.add(a.WorkerUsage)
		}
		a.TokenStatus, a.CostStatus = a.Usage.TokenStatus(), a.Usage.CostStatus()
		a.Budget = budgetWithUsage(a.Budget, a.Usage)
		sort.SliceStable(a.Subagents, func(i, j int) bool { return a.Subagents[i].Started < a.Subagents[j].Started })
	}
}

func researchDeadlineEnded(e ExecutionView, rec RunRecord, control RunControl) bool {
	if e.Phase != "timeout" && e.Phase != "cancelled" {
		return false
	}
	if control.RunID != rec.RunID || control.Reason == "operator_stop" || (rec.TerminationReason != "" && rec.TerminationReason != "deadline") {
		return false
	}
	if control.Reason != "deadline" && rec.TerminationReason != "deadline" {
		return false
	}
	deadline, finished := parseUTC(control.Deadline), parseUTC(e.Finished)
	return !deadline.IsZero() && !finished.IsZero() && !finished.Before(deadline)
}

func usageWithoutWorkers(total, workers Usage) Usage {
	total.InputTokens = max(0, total.InputTokens-workers.InputTokens)
	total.OutputTokens = max(0, total.OutputTokens-workers.OutputTokens)
	total.CacheReadTokens = max(0, total.CacheReadTokens-workers.CacheReadTokens)
	total.CacheWriteTokens = max(0, total.CacheWriteTokens-workers.CacheWriteTokens)
	total.TotalTokens = max(0, total.TotalTokens-workers.TotalTokens)
	total.CostUSD = max(0, total.CostUSD-workers.CostUSD)
	total.Attempts = max(0, total.Attempts-workers.Attempts)
	total.ReportedAttempts = max(0, total.ReportedAttempts-workers.ReportedAttempts)
	total.CostedAttempts = max(0, total.CostedAttempts-workers.CostedAttempts)
	return total
}

func aggregateViewUsage(agents []AgentView) Usage {
	var u Usage
	for _, a := range agents {
		u = u.add(a.Usage)
	}
	return u
}

// Published artifacts and worker results are addressable through the existing
// read-only, scrubbed file API. Symlinks are excluded from the index.
func (s *RunStore) evidenceArtifacts(runID string) []Artifact {
	dir := filepath.Join(s.root, "runs", runID, "researchers")
	var out []Artifact
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || !safeRel(rel) {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) == 2 && parts[1] == "report.md" || len(parts) > 2 && parts[1] == "artifacts" || len(parts) == 4 && parts[1] == "subagents" && parts[3] == "result.md" {
			out = append(out, Artifact{Name: filepath.ToSlash(rel), Bytes: info.Size()})
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
