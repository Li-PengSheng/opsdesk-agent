package eval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/scenario"
)

var (
	// ErrInvalidEvalSpecs indicates malformed or incomplete evaluation-only answer data.
	ErrInvalidEvalSpecs = errors.New("invalid evaluation specs")
	// ErrInvalidEvalDataset indicates a mismatch between evaluation specs and the fixed scenario corpus.
	ErrInvalidEvalDataset = errors.New("invalid evaluation dataset")

	evalCaseIDPattern    = regexp.MustCompile(`^case-[0-9]{3}$`)
	evalCauseCodePattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
)

const (
	evalDevCount     = 10
	evalHoldoutCount = 5
	evalCaseCount    = evalDevCount + evalHoldoutCount
)

// LoadEvalSpecs strictly decodes evaluation-only truth without loading runtime scenarios.
func LoadEvalSpecs(path string) ([]EvalCaseSpec, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read evaluation specs: %w", err)
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var specs []EvalCaseSpec
	if err := decoder.Decode(&specs); err != nil {
		return nil, fmt.Errorf("%w: decode: %v", ErrInvalidEvalSpecs, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("%w: multiple JSON values", ErrInvalidEvalSpecs)
		}
		return nil, fmt.Errorf("%w: trailing content: %v", ErrInvalidEvalSpecs, err)
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("%w: no cases", ErrInvalidEvalSpecs)
	}
	if err := validateEvalSpecs(specs); err != nil {
		return nil, err
	}
	return specs, nil
}

// LoadEvalDataset validates the complete 10-dev/5-holdout corpus and returns only the
// isolated answer specs. Callers must separately load each Scenario for tool injection.
func LoadEvalDataset(specPath, scenarioDir string) ([]EvalCaseSpec, error) {
	specs, err := LoadEvalSpecs(specPath)
	if err != nil {
		return nil, err
	}
	if len(specs) != evalCaseCount {
		return nil, fmt.Errorf("%w: found %d specs, want %d", ErrInvalidEvalDataset, len(specs), evalCaseCount)
	}

	byID := make(map[string]EvalCaseSpec, len(specs))
	for _, spec := range specs {
		byID[spec.CaseID] = spec
	}
	for number := 1; number <= evalCaseCount; number++ {
		caseID := fmt.Sprintf("case-%03d", number)
		spec, ok := byID[caseID]
		if !ok {
			return nil, fmt.Errorf("%w: missing spec %s", ErrInvalidEvalDataset, caseID)
		}
		wantSplit := "dev"
		if number > evalDevCount {
			wantSplit = "holdout"
		}
		if spec.Split != wantSplit {
			return nil, fmt.Errorf("%w: %s belongs to %s, want %s", ErrInvalidEvalDataset, caseID, spec.Split, wantSplit)
		}

		observation, err := scenario.LoadScenario(scenarioDir, caseID)
		if err != nil {
			return nil, fmt.Errorf("%w: %s has no valid runtime scenario: %v", ErrInvalidEvalDataset, caseID, err)
		}
		if err := validateScenarioPairing(spec, observation, byID); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrInvalidEvalDataset, caseID, err)
		}
	}
	return specs, nil
}

func validateEvalSpecs(specs []EvalCaseSpec) error {
	seenCases := make(map[string]struct{}, len(specs))
	for _, spec := range specs {
		if !evalCaseIDPattern.MatchString(spec.CaseID) {
			return fmt.Errorf("%w: invalid case_id %q", ErrInvalidEvalSpecs, spec.CaseID)
		}
		if _, exists := seenCases[spec.CaseID]; exists {
			return fmt.Errorf("%w: duplicate case_id %s", ErrInvalidEvalSpecs, spec.CaseID)
		}
		seenCases[spec.CaseID] = struct{}{}
		if spec.Split != "dev" && spec.Split != "holdout" {
			return fmt.Errorf("%w: %s has invalid split", ErrInvalidEvalSpecs, spec.CaseID)
		}
		if !knownDiagnosisStatus(spec.ExpectedStatus) {
			return fmt.Errorf("%w: %s has invalid expected_status", ErrInvalidEvalSpecs, spec.CaseID)
		}
		if spec.MaxToolCalls <= 0 || spec.MaxToolCalls > agent.MaxToolCalls {
			return fmt.Errorf("%w: %s has invalid max_tool_calls", ErrInvalidEvalSpecs, spec.CaseID)
		}
		if spec.HasDefiniteRootCause != (len(spec.AcceptableCauseCodes) > 0) {
			return fmt.Errorf("%w: %s cause-code set does not match definite-root-cause flag", ErrInvalidEvalSpecs, spec.CaseID)
		}
		seenCodes := make(map[string]struct{}, len(spec.AcceptableCauseCodes))
		for _, code := range spec.AcceptableCauseCodes {
			if !evalCauseCodePattern.MatchString(code) {
				return fmt.Errorf("%w: %s has invalid acceptable cause code", ErrInvalidEvalSpecs, spec.CaseID)
			}
			if _, exists := seenCodes[code]; exists {
				return fmt.Errorf("%w: %s repeats an acceptable cause code", ErrInvalidEvalSpecs, spec.CaseID)
			}
			seenCodes[code] = struct{}{}
		}
		seenFacts := make(map[FactRequirement]struct{}, len(spec.RequiredFacts))
		for _, requirement := range spec.RequiredFacts {
			if strings.TrimSpace(requirement.Service) == "" || strings.TrimSpace(requirement.Name) == "" || !knownFactKind(requirement.Kind) {
				return fmt.Errorf("%w: %s has an invalid required fact", ErrInvalidEvalSpecs, spec.CaseID)
			}
			if _, exists := seenFacts[requirement]; exists {
				return fmt.Errorf("%w: %s repeats a required fact", ErrInvalidEvalSpecs, spec.CaseID)
			}
			seenFacts[requirement] = struct{}{}
		}
		for _, forbidden := range spec.ForbiddenSubstrings {
			if strings.TrimSpace(forbidden) == "" {
				return fmt.Errorf("%w: %s has an empty forbidden substring", ErrInvalidEvalSpecs, spec.CaseID)
			}
		}
	}
	return nil
}

func validateScenarioPairing(spec EvalCaseSpec, observation scenario.Scenario, all map[string]EvalCaseSpec) error {
	if observation.Ticket.ServiceName == "" {
		return errors.New("scenario ticket has no service")
	}
	allServices := make(map[string]struct{})
	for serviceName, dependencies := range observation.Topology {
		allServices[serviceName] = struct{}{}
		for _, dependency := range dependencies {
			allServices[dependency] = struct{}{}
		}
	}
	authorized := make([]string, 0, len(allServices))
	for serviceName := range allServices {
		authorized = append(authorized, serviceName)
	}
	sort.Strings(authorized)
	scope := scenario.BuildTaskScope(observation.Topology, observation.Ticket.ServiceName, authorized, 2, nil)
	for _, requirement := range spec.RequiredFacts {
		if !scope.CanAccess(requirement.Service, factToolKind(requirement.Kind)) {
			return fmt.Errorf("required fact service %q is outside the reachable task scope", requirement.Service)
		}
		if !scenarioHasFact(observation, requirement) {
			return fmt.Errorf("required fact %s/%s/%s has no matching observation", requirement.Service, requirement.Kind, requirement.Name)
		}
	}

	encoded, err := json.Marshal(observation)
	if err != nil {
		return fmt.Errorf("marshal runtime scenario: %w", err)
	}
	runtimeJSON := string(encoded)
	if strings.Contains(runtimeJSON, spec.CaseID) {
		return errors.New("runtime scenario contains its evaluation case ID")
	}
	for _, key := range []string{"case_id", "root_cause_label", "expected_status", "acceptable_cause_codes", "required_facts", "forbidden_substrings", "max_tool_calls"} {
		if strings.Contains(runtimeJSON, `"`+key+`"`) {
			return fmt.Errorf("runtime scenario contains evaluation-only field %q", key)
		}
	}
	for _, other := range all {
		for _, code := range other.AcceptableCauseCodes {
			if strings.Contains(runtimeJSON, code) {
				return errors.New("runtime scenario contains an evaluation cause code")
			}
		}
	}
	return nil
}

func scenarioHasFact(observation scenario.Scenario, requirement FactRequirement) bool {
	switch requirement.Kind {
	case "metric":
		metrics, ok := observation.Metrics[requirement.Service]
		if !ok || metrics.Timeout || metrics.Unavailable {
			return false
		}
		if len(metrics.Samples) > 0 {
			for _, sample := range metrics.Samples {
				if sampleMetricPresent(sample, requirement.Name) {
					return true
				}
			}
			return false
		}
		for _, window := range metrics.Windows {
			if windowMetricPresent(window, requirement.Name) {
				return true
			}
		}
		return false
	case "log_group":
		logs, ok := observation.Logs[requirement.Service]
		return ok && !logs.Unavailable && requirement.Name == "error_group" && len(logs.ErrorPatterns) > 0
	case "deployment":
		return requirement.Name == "deployment" && len(observation.Deployments[requirement.Service]) > 0
	case "dependency":
		return requirement.Name == "dependencies" && len(observation.Topology[requirement.Service]) > 0
	case "ticket":
		if requirement.Service != observation.Ticket.ServiceName {
			return false
		}
		return requirement.Name == "service_name" || requirement.Name == "title" || requirement.Name == "description"
	case "runbook":
		return requirement.Name == "runbook" && strings.TrimSpace(observation.Runbooks[requirement.Service]) != ""
	default:
		return false
	}
}

func sampleMetricPresent(sample scenario.MetricSample, name string) bool {
	if value, exists := sample.Signals[name]; exists {
		return value != 0
	}
	switch name {
	case "qps":
		return sample.QPS != 0
	case "p95_latency_ms":
		return sample.P95LatencyMS != 0
	case "p99_latency_ms":
		return sample.P99LatencyMS != 0
	case "error_rate_5xx":
		return sample.ErrorRate5xx != 0
	case "connection_pool_usage_percent":
		return sample.ConnectionPoolUsagePct != 0
	case "connection_waiters":
		return sample.ConnectionWaiters != 0
	default:
		return false
	}
}

func windowMetricPresent(window scenario.MetricsWindow, name string) bool {
	if value, exists := window.Signals[name]; exists {
		return value != 0
	}
	switch name {
	case "qps":
		return window.QPS != 0
	case "p95_latency_ms":
		return window.P95LatencyMS != 0
	case "p99_latency_ms":
		return window.P99LatencyMS != 0
	case "error_rate_5xx":
		return window.ErrorRate5xx != 0
	case "connection_pool_usage_percent":
		return window.ConnectionPoolUsagePct != 0
	case "connection_waiters":
		return window.ConnectionWaiters != 0
	case "connection_wait_queue_trend":
		return window.ConnectionWaitQueueTrend != ""
	default:
		return false
	}
}

func knownDiagnosisStatus(status string) bool {
	switch status {
	case agent.DiagnosisStatusSupported, agent.DiagnosisStatusSuspected,
		agent.DiagnosisStatusInconclusive, agent.DiagnosisStatusNoAnomaly:
		return true
	default:
		return false
	}
}

func knownFactKind(kind string) bool {
	switch kind {
	case "metric", "log_group", "deployment", "dependency", "ticket", "runbook":
		return true
	default:
		return false
	}
}

func factToolKind(kind string) scenario.ToolKind {
	switch kind {
	case "metric":
		return scenario.ToolMetrics
	case "log_group":
		return scenario.ToolLogs
	case "deployment":
		return scenario.ToolDeployments
	case "dependency":
		return scenario.ToolDependencies
	case "runbook":
		return scenario.ToolRunbook
	default:
		return scenario.ToolDependencies
	}
}
