package permission

import "encoding/json"

// Gate is one of a policy trace entry's role/condition gate outcomes.
type Gate int

const (
	GateOpen Gate = iota
	GatePassed
	GateFailed
)

func (g Gate) String() string {
	switch g {
	case GateOpen:
		return "open"
	case GatePassed:
		return "passed"
	default:
		return "failed"
	}
}

func (g Gate) MarshalJSON() ([]byte, error) {
	return json.Marshal(g.String())
}

// PolicyTraceEntry is one policy considered during an explain() call, and why.
type PolicyTraceEntry struct {
	PolicyID        string       `json:"policyId"`
	Effect          PolicyEffect `json:"effect"`
	RoleGate        Gate         `json:"roleGate"`
	ConditionGate   Gate         `json:"conditionGate"`
	ConditionReason string       `json:"conditionReason,omitempty"`
}

func (e PolicyTraceEntry) matched() bool {
	return e.RoleGate != GateFailed && e.ConditionGate != GateFailed
}

// PolicyExplanation is the full result of ExplainPolicies — same camelCase wire shape as
// PolicyTraceEntry.
type PolicyExplanation struct {
	Allowed            bool               `json:"allowed"`
	PoliciesConsidered []PolicyTraceEntry `json:"policiesConsidered"`
}

// ExplainPolicies is a read-only trace of every policy considered and why, for the admin-gated
// policy simulator.
func ExplainPolicies(
	policyRows []PolicyRow,
	ctx *RequestContext,
	subject JsonObject,
	hasSubject bool,
) PolicyExplanation {
	if len(policyRows) == 0 {
		return PolicyExplanation{Allowed: true}
	}

	entries := make([]PolicyTraceEntry, 0, len(policyRows))
	for _, row := range policyRows {
		entries = append(entries, traceOf(row, ctx, subject, hasSubject))
	}

	anyMatchingDeny, anyMatchingAllow := false, false
	for _, e := range entries {
		if e.matched() {
			if e.Effect == EffectDeny {
				anyMatchingDeny = true
			} else {
				anyMatchingAllow = true
			}
		}
	}
	allowed := !anyMatchingDeny && anyMatchingAllow

	return PolicyExplanation{
		Allowed:            allowed,
		PoliciesConsidered: entries,
	}
}

// traceOf says how one policy fared: its role gate, and its condition when the roles let it that far.
func traceOf(
	row PolicyRow,
	ctx *RequestContext,
	subject JsonObject,
	hasSubject bool,
) PolicyTraceEntry {
	rolePassed := RoleGatePassed(row.Roles, row.HasRoles, ctx.Roles)
	entry := PolicyTraceEntry{
		PolicyID:      row.ID.String(),
		Effect:        row.Effect,
		RoleGate:      GateOpen,
		ConditionGate: GateOpen,
	}
	if row.HasRoles && len(row.Roles) > 0 {
		entry.RoleGate = GateFailed
		if rolePassed {
			entry.RoleGate = GatePassed
		}
	}
	if !rolePassed || row.Condition == nil {
		return entry
	}
	conditionSubject := ctx.ToValue()
	if row.Subject == "record" && hasSubject {
		conditionSubject, _ = json.Marshal(subject)
	}
	result := EvaluateCondition(*row.Condition, conditionSubject, ctx)
	if result.IsPassed() {
		entry.ConditionGate = GatePassed
		return entry
	}
	entry.ConditionGate = GateFailed
	entry.ConditionReason, _ = result.Reason()
	return entry
}
