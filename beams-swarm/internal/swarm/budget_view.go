package swarm

// Older runtimes could leave an untouched ledger even after a provider ran.
// Annotate that gap without inventing request counts, prices, or billed spend.
func budgetWithUsage(b *BudgetSnapshot, u Usage) *BudgetSnapshot {
	if b == nil || b.Requests != 0 || b.Denied != 0 || b.EstimatedUSD != 0 || u.Attempts <= 0 || b.UntrackedInvocations >= u.Attempts {
		return b
	}
	copy := *b
	copy.UntrackedInvocations = u.Attempts
	if copy.StopReason == "" {
		copy.StopReason = "budget_gateway_untracked"
	}
	return &copy
}

func recordBudgetAccounting(rec RunRecord) RunRecord {
	rec.Researchers = append([]ResearcherRecord(nil), rec.Researchers...)
	untracked := 0
	for i := range rec.Researchers {
		r := &rec.Researchers[i]
		r.Budget = budgetWithUsage(r.Budget, r.Usage)
		if r.Budget != nil {
			untracked += r.Budget.UntrackedInvocations
		}
	}
	if rec.Summary != nil {
		s := *rec.Summary
		s.Budget = budgetWithUsage(s.Budget, s.Usage)
		rec.Summary = &s
		if s.Budget != nil {
			untracked += s.Budget.UntrackedInvocations
		}
	}
	if rec.Budget != nil && untracked > rec.Budget.UntrackedInvocations {
		b := *rec.Budget
		b.UntrackedInvocations = untracked
		rec.Budget = &b
	}
	return rec
}

// BudgetPolicyView exposes configured allowances without publishing runner
// configuration or model pricing. Usage remains a separate measured snapshot.
type BudgetPolicyView struct {
	AgentBudgetUSD float64 `json:"agent_budget_usd,omitempty"`
}

func budgetPolicyView(p *BudgetPolicy) *BudgetPolicyView {
	if p == nil {
		return nil
	}
	return &BudgetPolicyView{AgentBudgetUSD: p.AgentBudgetUSD}
}

func summaryPolicyView(s SummaryPolicy) *SummaryPolicy {
	if !s.Enabled {
		return nil
	}
	s.Master = Scrub(s.Master)
	if s.Master == "" {
		s.Master = "first"
	}
	return &s
}
