package swarm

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
