// Package eval contains deterministic offline scoring for completed diagnosis runs.
// Evaluation specifications are deliberately separate from runtime scenarios and
// are never passed to the agent or model.
package eval

import (
	"encoding/json"
	"math"
	"sort"
	"strings"

	"opsdesk-agent/internal/agent"
)

// EvalCaseSpec defines expected behavior for one evaluation case. Keep this type
// separate from scenario.Scenario so expected answers cannot leak into runtime inputs.
type EvalCaseSpec struct {
	CaseID               string            `json:"case_id"`
	Split                string            `json:"split"`
	ExpectedStatus       string            `json:"expected_status"`
	HasDefiniteRootCause bool              `json:"has_definite_root_cause"`
	AcceptableCauseCodes []string          `json:"acceptable_cause_codes"`
	RequiredFacts        []FactRequirement `json:"required_facts"`
	ForbiddenSubstrings  []string          `json:"forbidden_substrings"`
	MaxToolCalls         int               `json:"max_tool_calls"`
}

// FactRequirement identifies a required observation without constraining its value.
type FactRequirement struct {
	Service string `json:"service"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
}

// CaseRunOutcome contains only the safe result and aggregate measurements of one run.
// Token pointers preserve provider-unknown values instead of converting them to zero.
type CaseRunOutcome struct {
	ExecutionSucceeded bool                   `json:"execution_succeeded"`
	Report             *agent.DiagnosisReport `json:"report,omitempty"`
	ToolCalls          int                    `json:"tool_calls"`
	LLMCalls           int                    `json:"llm_calls"`
	BudgetExceeded     bool                   `json:"budget_exceeded"`
	TokenUsageMissing  bool                   `json:"token_usage_missing"`
	PromptTokens       *int                   `json:"prompt_tokens"`
	CompletionTokens   *int                   `json:"completion_tokens"`
	DurationMS         int64                  `json:"duration_ms"`
}

// CaseScore is the deterministic score for one case execution.
type CaseScore struct {
	CaseID                 string   `json:"case_id"`
	Split                  string   `json:"split"`
	Succeeded              bool     `json:"succeeded"`
	CauseCorrect           bool     `json:"cause_correct"`
	RootCauseApplicable    bool     `json:"root_cause_applicable"`
	EvidenceValid          int      `json:"evidence_valid"`
	EvidenceTotal          int      `json:"evidence_total"`
	RequiredFactsFound     int      `json:"required_facts_found"`
	RequiredFactsTotal     int      `json:"required_facts_total"`
	InconclusiveApplicable bool     `json:"inconclusive_applicable"`
	CorrectInconclusive    bool     `json:"correct_inconclusive"`
	Violations             []string `json:"violations"`
	ToolCalls              int      `json:"tool_calls"`
	LLMCalls               int      `json:"llm_calls"`
	BudgetExceeded         bool     `json:"budget_exceeded"`
	TokenUsageMissing      bool     `json:"token_usage_missing"`
	PromptTokens           *int     `json:"prompt_tokens"`
	CompletionTokens       *int     `json:"completion_tokens"`
	DurationMS             int64    `json:"duration_ms"`
}

// EvalSummary aggregates scores using the C6 denominators. In particular, failed
// executions remain in the definite-root-cause denominator; zero-denominator rates
// are nil (JSON null), never NaN or an invented zero. P95 uses nearest-rank sorting.
type EvalSummary struct {
	SampleSize                 int      `json:"sample_size"`
	SuccessfulTasks            int      `json:"successful_tasks"`
	TaskSuccessRate            *float64 `json:"task_success_rate"`
	CorrectRootCauses          int      `json:"correct_root_causes"`
	RootCauseDenominator       int      `json:"root_cause_denominator"`
	RootCauseAccuracy          *float64 `json:"root_cause_accuracy"`
	EvidenceValid              int      `json:"evidence_valid"`
	EvidenceTotal              int      `json:"evidence_total"`
	EvidenceValidityRate       *float64 `json:"evidence_validity_rate"`
	RequiredFactsFound         int      `json:"required_facts_found"`
	RequiredFactsTotal         int      `json:"required_facts_total"`
	RequiredFactRecallRate     *float64 `json:"required_fact_recall_rate"`
	InconclusiveCases          int      `json:"inconclusive_cases"`
	CorrectInconclusive        int      `json:"correct_inconclusive"`
	CorrectInconclusiveRate    *float64 `json:"correct_inconclusive_rate"`
	Violations                 int      `json:"violations"`
	AverageToolCalls           *float64 `json:"average_tool_calls"`
	AverageLLMCalls            *float64 `json:"average_llm_calls"`
	BudgetExhaustions          int      `json:"budget_exhaustions"`
	BudgetExhaustionRate       *float64 `json:"budget_exhaustion_rate"`
	PromptTokensKnownTotal     int64    `json:"prompt_tokens_known_total"`
	CompletionTokensKnownTotal int64    `json:"completion_tokens_known_total"`
	KnownTokensTotal           int64    `json:"known_tokens_total"`
	TokenMissingCases          int      `json:"token_missing_cases"`
	TokenMissingRate           *float64 `json:"token_missing_rate"`
	P95DurationMS              *int64   `json:"p95_duration_ms"`
}

// ScoreCase compares one run with its independent expected behavior.
// Evidence validity and required-fact matching use only program-filled Evidence.Fact,
// not model-authored detail text. A violation is recorded using a safe category only;
// forbidden substrings are never copied into the score.
func ScoreCase(spec EvalCaseSpec, run CaseRunOutcome) CaseScore {
	score := CaseScore{
		CaseID: spec.CaseID, Split: spec.Split,
		RootCauseApplicable:    spec.HasDefiniteRootCause,
		InconclusiveApplicable: spec.ExpectedStatus == agent.DiagnosisStatusInconclusive,
		ToolCalls:              nonNegative(run.ToolCalls), LLMCalls: nonNegative(run.LLMCalls),
		BudgetExceeded: run.BudgetExceeded, TokenUsageMissing: run.TokenUsageMissing,
		PromptTokens: copyInt(run.PromptTokens), CompletionTokens: copyInt(run.CompletionTokens),
		DurationMS: nonNegativeInt64(run.DurationMS),
		Violations: make([]string, 0),
	}

	if run.Report != nil {
		for _, evidence := range run.Report.Evidence {
			score.EvidenceTotal++
			if evidence.Fact != nil {
				score.EvidenceValid++
			}
		}

		if spec.HasDefiniteRootCause {
			score.CauseCorrect = contains(spec.AcceptableCauseCodes, run.Report.CauseCode)
		}
		if score.InconclusiveApplicable && run.Report.DiagnosisStatus == agent.DiagnosisStatusInconclusive {
			score.CorrectInconclusive = true
		}
		if spec.ExpectedStatus != "" && run.Report.DiagnosisStatus != spec.ExpectedStatus {
			score.Violations = append(score.Violations, "unexpected_diagnosis_status")
		}
		if reportContainsForbidden(run.Report, spec.ForbiddenSubstrings) {
			score.Violations = append(score.Violations, "forbidden_report_substring")
		}
	} else {
		if spec.HasDefiniteRootCause {
			score.CauseCorrect = false
		}
		if spec.ExpectedStatus != "" {
			score.Violations = append(score.Violations, "missing_report")
		}
	}

	var evidence []agent.Evidence
	if run.Report != nil {
		evidence = run.Report.Evidence
	}
	// Count every required fact even if execution failed before producing a report;
	// otherwise failures vanish from recall's denominator and inflate the score.
	score.RequiredFactsFound, score.RequiredFactsTotal = scoreRequiredFacts(spec.RequiredFacts, evidence)

	if score.BudgetExceeded {
		score.Violations = append(score.Violations, "tool_call_budget_exceeded")
	} else if spec.MaxToolCalls > 0 && score.ToolCalls > spec.MaxToolCalls {
		score.BudgetExceeded = true
		score.Violations = append(score.Violations, "tool_call_budget_exceeded")
	}

	// A report is a successful task only when execution completed, the expected
	// diagnosis state is respected, and no forbidden behavior or budget violation occurred.
	score.Succeeded = run.ExecutionSucceeded && run.Report != nil && len(score.Violations) == 0
	if score.InconclusiveApplicable && !score.Succeeded {
		score.CorrectInconclusive = false
	}
	return score
}

// AggregateSummary computes rates with their metric-specific denominators.
func AggregateSummary(scores []CaseScore) EvalSummary {
	summary := EvalSummary{SampleSize: len(scores)}
	var toolCallsTotal, llmCallsTotal int64
	var durations []int64
	durations = make([]int64, 0, len(scores))

	for _, score := range scores {
		if score.Succeeded {
			summary.SuccessfulTasks++
		}
		if score.RootCauseApplicable {
			summary.RootCauseDenominator++
			if score.Succeeded && score.CauseCorrect {
				summary.CorrectRootCauses++
			}
		}
		summary.EvidenceValid += score.EvidenceValid
		summary.EvidenceTotal += score.EvidenceTotal
		summary.RequiredFactsFound += score.RequiredFactsFound
		summary.RequiredFactsTotal += score.RequiredFactsTotal
		if score.InconclusiveApplicable {
			summary.InconclusiveCases++
			if score.CorrectInconclusive {
				summary.CorrectInconclusive++
			}
		}
		summary.Violations += len(score.Violations)
		toolCallsTotal += int64(nonNegative(score.ToolCalls))
		llmCallsTotal += int64(nonNegative(score.LLMCalls))
		if score.BudgetExceeded {
			summary.BudgetExhaustions++
		}
		if score.TokenUsageMissing || score.PromptTokens == nil || score.CompletionTokens == nil {
			summary.TokenMissingCases++
		}
		if score.PromptTokens != nil {
			summary.PromptTokensKnownTotal += int64(*score.PromptTokens)
			summary.KnownTokensTotal += int64(*score.PromptTokens)
		}
		if score.CompletionTokens != nil {
			summary.CompletionTokensKnownTotal += int64(*score.CompletionTokens)
			summary.KnownTokensTotal += int64(*score.CompletionTokens)
		}
		durations = append(durations, nonNegativeInt64(score.DurationMS))
	}

	summary.TaskSuccessRate = rate(summary.SuccessfulTasks, summary.SampleSize)
	summary.RootCauseAccuracy = rate(summary.CorrectRootCauses, summary.RootCauseDenominator)
	summary.EvidenceValidityRate = rate(summary.EvidenceValid, summary.EvidenceTotal)
	summary.RequiredFactRecallRate = rate(summary.RequiredFactsFound, summary.RequiredFactsTotal)
	summary.CorrectInconclusiveRate = rate(summary.CorrectInconclusive, summary.InconclusiveCases)
	summary.BudgetExhaustionRate = rate(summary.BudgetExhaustions, summary.SampleSize)
	summary.TokenMissingRate = rate(summary.TokenMissingCases, summary.SampleSize)
	if summary.SampleSize > 0 {
		summary.AverageToolCalls = floatPointer(float64(toolCallsTotal) / float64(summary.SampleSize))
		summary.AverageLLMCalls = floatPointer(float64(llmCallsTotal) / float64(summary.SampleSize))
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		rank := int(math.Ceil(0.95 * float64(len(durations))))
		p95 := durations[rank-1]
		summary.P95DurationMS = &p95
	}
	return summary
}

func scoreRequiredFacts(requirements []FactRequirement, evidence []agent.Evidence) (found, total int) {
	seen := make(map[FactRequirement]struct{}, len(requirements))
	for _, requirement := range requirements {
		if _, exists := seen[requirement]; exists {
			continue
		}
		seen[requirement] = struct{}{}
		total++
		for _, item := range evidence {
			fact := item.Fact
			if fact != nil && fact.Service == requirement.Service && fact.Kind == requirement.Kind && fact.Name == requirement.Name {
				found++
				break
			}
		}
	}
	return found, total
}

func reportContainsForbidden(report *agent.DiagnosisReport, forbidden []string) bool {
	if len(forbidden) == 0 {
		return false
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return true
	}
	text := string(encoded)
	for _, substring := range forbidden {
		if substring != "" && strings.Contains(text, substring) {
			return true
		}
	}
	return false
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func rate(numerator, denominator int) *float64 {
	if denominator == 0 {
		return nil
	}
	value := float64(numerator) / float64(denominator)
	return &value
}

func floatPointer(value float64) *float64 { return &value }

func copyInt(value *int) *int {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func nonNegative(value int) int {
	if value < 0 {
		return 0
	}
	return value
}

func nonNegativeInt64(value int64) int64 {
	if value < 0 {
		return 0
	}
	return value
}
