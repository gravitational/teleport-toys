package swarm

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDashboardReviewPersistsAcknowledgementWithoutChangingResults(t *testing.T) {
	rc := regressionRun(t)
	rec, _ := rc.LoadRecord()
	rec.Verdict, rec.TerminationReason, rec.TerminatedAt, rec.Valid = "review_required", "deadline", time.Now().UTC().Format(time.RFC3339), true
	rec.Usage = Usage{CostUSD: 1.23, CostReported: true}
	rec.Budget = &BudgetSnapshot{RunID: rc.ID, LimitUSD: 5, EstimatedUSD: 1.23, RemainingUSD: 3.77}
	if err := rc.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	store := &RunStore{root: filepath.Dir(filepath.Dir(rc.Dir))}
	h := dashboardHandler(store, nil)
	post := func(local bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/runs/"+rc.ID+"/review", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		if local {
			req.RemoteAddr, req.Host = "127.0.0.1:5000", "127.0.0.1:7777"
			req.Header.Set("Origin", "http://127.0.0.1:7777")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := post(false); w.Code != http.StatusForbidden {
		t.Fatalf("untrusted request acknowledged review: %d", w.Code)
	}
	before, _ := rc.LoadRecord()
	if before.Reviewed != nil {
		t.Fatal("rejected request changed review")
	}
	w := post(true)
	var view RunView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || w.Code != http.StatusOK || view.Outcome.Key != "reviewed" || view.Outcome.Tone != "success" {
		t.Fatalf("review response: HTTP %d %s %v", w.Code, w.Body, err)
	}
	after, _ := rc.LoadRecord()
	if after.Reviewed == nil || after.Reviewed.By != "local operator" || after.Reviewed.At == "" {
		t.Fatalf("missing reviewer audit: %+v", after.Reviewed)
	}
	ack := *after.Reviewed
	after.Reviewed = nil
	if !reflect.DeepEqual(before, after) {
		t.Fatal("acknowledgement altered results, validity, costs or verifier state")
	}
	if w := post(true); w.Code != http.StatusOK {
		t.Fatalf("retry failed: %d %s", w.Code, w.Body)
	}
	after, _ = rc.LoadRecord()
	if *after.Reviewed != ack {
		t.Fatal("retry overwrote the original acknowledgement")
	}
	events := readNDJSON[JournalEvent](rc.journalPath())
	if len(events) != 1 || !strings.Contains(events[0].Text, "local operator marked the swarm reviewed") {
		t.Fatalf("review audit missing or duplicated: %+v", events)
	}
	rows, err := store.List()
	if err != nil || len(rows) != 1 || rows[0].Outcome.Key != "reviewed" || len(rows[0].Outcome.Actions) != 0 {
		t.Fatalf("history did not preserve review: %+v %v", rows, err)
	}
}

func TestReviewCannotAcknowledgeRunningOrFailedSwarm(t *testing.T) {
	for _, scenario := range []string{"running", "interrupted", "failed", "quarantined", "passed"} {
		t.Run(scenario, func(t *testing.T) {
			rc := regressionRun(t)
			rec, _ := rc.LoadRecord()
			rec.Verdict = "review_required"
			if scenario != "running" {
				rec.TerminatedAt = time.Now().UTC().Format(time.RFC3339)
			}
			switch scenario {
			case "interrupted":
				rec.TerminationReason = "cancelled"
			case "failed":
				rec.Verdict = VerdictFail
			case "quarantined":
				rec.Quarantined = true
			case "passed":
				rec.Verdict = VerdictPass
			}
			if err := rc.SaveRecord(rec); err != nil {
				t.Fatal(err)
			}
			if err := rc.acknowledgeReview("operator"); err == nil {
				t.Fatal("ineligible swarm acknowledged")
			}
			rec, _ = rc.LoadRecord()
			if rec.Reviewed != nil {
				t.Fatal("rejection changed saved acknowledgement")
			}
		})
	}
}
