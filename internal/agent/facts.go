package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Fact is one normalized, addressable observation extracted from a successful tool result.
type Fact struct {
	FactID     string `json:"fact_id"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Value      any    `json:"value"`
	Unit       string `json:"unit,omitempty"`
	ObservedAt string `json:"observed_at,omitempty"`
	Service    string `json:"service,omitempty"`
	Source     string `json:"source"`
}

// FormatValue formats the original fact value with its unit and avoids noisy decimal padding.
func (f Fact) FormatValue() string {
	value := formatFactValue(f.Value)
	return value + f.Unit
}

func formatFactValue(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return v
	case json.Number:
		return v.String()
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int8:
		return strconv.FormatInt(int64(v), 10)
	case int16:
		return strconv.FormatInt(int64(v), 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint:
		return strconv.FormatUint(uint64(v), 10)
	case uint8:
		return strconv.FormatUint(uint64(v), 10)
	case uint16:
		return strconv.FormatUint(uint64(v), 10)
	case uint32:
		return strconv.FormatUint(uint64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	default:
		encoded, err := json.Marshal(value)
		if err == nil {
			return string(encoded)
		}
		return fmt.Sprint(value)
	}
}

// ExtractStepFacts deterministically extracts addressable facts from one supported tool result.
// Fact IDs follow the explicit append order and are stable for the same step and output.
func ExtractStepFacts(stepNo int32, toolName string, output json.RawMessage) []Fact {
	if stepNo < 1 || !json.Valid(output) {
		return nil
	}

	var facts []Fact
	appendFact := func(kind, name string, value any, unit, observedAt, service, source string) {
		facts = append(facts, Fact{
			FactID:     fmt.Sprintf("s%d_f%d", stepNo, len(facts)+1),
			Kind:       kind,
			Name:       name,
			Value:      value,
			Unit:       unit,
			ObservedAt: observedAt,
			Service:    service,
			Source:     source,
		})
	}

	switch toolName {
	case "query_service_metrics":
		var result struct {
			Source      string `json:"source"`
			ServiceName string `json:"service_name"`
			Window      string `json:"window"`
			Metrics     struct {
				QPS                      *float64           `json:"qps"`
				P95LatencyMS             *int64             `json:"p95_latency_ms"`
				P99LatencyMS             *int64             `json:"p99_latency_ms"`
				ErrorRate5xx             *float64           `json:"error_rate_5xx"`
				ConnectionPoolUsagePct   *float64           `json:"connection_pool_usage_percent"`
				ConnectionWaiters        *int               `json:"connection_waiters"`
				ConnectionWaitQueueTrend *string            `json:"connection_wait_queue_trend"`
				CPUUsagePercent          *float64           `json:"cpu_usage_percent"`
				MemoryUsagePercent       *float64           `json:"memory_usage_percent"`
				GPUMemoryPercent         *float64           `json:"gpu_memory_percent"`
				QueueDepth               *int               `json:"queue_depth"`
				Signals                  map[string]float64 `json:"signals"`
			} `json:"metrics"`
		}
		if json.Unmarshal(output, &result) != nil {
			return nil
		}
		source := supportedFactSource(result.Source, "fixture")
		metric := result.Metrics
		// Preserve the existing direct->signals order and IDs. New default-fixture
		// fields are appended after signals; dedupe by name so a non-zero signal keeps
		// precedence without emitting duplicate/conflicting facts, while zero
		// signals do not reserve a name. Missing, null, and default-zero fields are
		// intentionally skipped to match the existing fixture compatibility policy.
		emitted := make(map[string]struct{}, len(metric.Signals)+11)
		appendMetric := func(name string, value any, unit string) {
			if _, exists := emitted[name]; exists {
				return
			}
			emitted[name] = struct{}{}
			appendFact("metric", name, value, unit, result.Window, result.ServiceName, source)
		}
		if metric.QPS != nil && *metric.QPS != 0 {
			appendMetric("qps", *metric.QPS, "qps")
		}
		if metric.P95LatencyMS != nil && *metric.P95LatencyMS != 0 {
			appendMetric("p95_latency_ms", *metric.P95LatencyMS, "ms")
		}
		if metric.P99LatencyMS != nil && *metric.P99LatencyMS != 0 {
			appendMetric("p99_latency_ms", *metric.P99LatencyMS, "ms")
		}
		if metric.ErrorRate5xx != nil && *metric.ErrorRate5xx != 0 {
			appendMetric("error_rate_5xx", *metric.ErrorRate5xx, "ratio")
		}
		if metric.ConnectionPoolUsagePct != nil && *metric.ConnectionPoolUsagePct != 0 {
			appendMetric("connection_pool_usage_percent", *metric.ConnectionPoolUsagePct, "%")
		}
		if metric.ConnectionWaiters != nil && *metric.ConnectionWaiters != 0 {
			appendMetric("connection_waiters", *metric.ConnectionWaiters, "count")
		}
		if metric.ConnectionWaitQueueTrend != nil && *metric.ConnectionWaitQueueTrend != "" {
			appendMetric("connection_wait_queue_trend", *metric.ConnectionWaitQueueTrend, "")
		}
		signalNames := make([]string, 0, len(metric.Signals))
		for name := range metric.Signals {
			signalNames = append(signalNames, name)
		}
		sort.Strings(signalNames)
		for _, name := range signalNames {
			value := metric.Signals[name]
			if value != 0 {
				appendMetric(name, value, "")
			}
		}
		if metric.CPUUsagePercent != nil && *metric.CPUUsagePercent != 0 {
			appendMetric("cpu_usage_percent", *metric.CPUUsagePercent, "%")
		}
		if metric.MemoryUsagePercent != nil && *metric.MemoryUsagePercent != 0 {
			appendMetric("memory_usage_percent", *metric.MemoryUsagePercent, "%")
		}
		if metric.GPUMemoryPercent != nil && *metric.GPUMemoryPercent != 0 {
			appendMetric("gpu_memory_percent", *metric.GPUMemoryPercent, "%")
		}
		if metric.QueueDepth != nil && *metric.QueueDepth != 0 {
			appendMetric("queue_depth", *metric.QueueDepth, "count")
		}

	case "query_service_logs":
		var result struct {
			Source      string `json:"source"`
			ServiceName string `json:"service_name"`
			Window      string `json:"window"`
			ErrorGroups []struct {
				Pattern       string `json:"pattern"`
				Count         int    `json:"count"`
				InstanceGroup string `json:"instance_group"`
			} `json:"error_groups"`
		}
		if json.Unmarshal(output, &result) != nil {
			return nil
		}
		source := supportedFactSource(result.Source, "fixture")
		for _, group := range result.ErrorGroups {
			value := struct {
				Pattern       string `json:"pattern"`
				Count         int    `json:"count"`
				InstanceGroup string `json:"instance_group"`
				Window        string `json:"window"`
			}{group.Pattern, group.Count, group.InstanceGroup, result.Window}
			appendFact("log_group", "error_group", value, "", result.Window, result.ServiceName, source)
		}

	case "get_recent_deployments":
		var result struct {
			Source      string `json:"source"`
			ServiceName string `json:"service_name"`
			Deployments []struct {
				Version    string `json:"version"`
				ReleasedAt string `json:"released_at"`
			} `json:"deployments"`
		}
		if json.Unmarshal(output, &result) != nil {
			return nil
		}
		source := supportedFactSource(result.Source, "fixture")
		for _, deployment := range result.Deployments {
			value := struct {
				Version    string `json:"version"`
				ReleasedAt string `json:"released_at"`
			}{deployment.Version, deployment.ReleasedAt}
			appendFact("deployment", "deployment", value, "", deployment.ReleasedAt, result.ServiceName, source)
		}

	case "get_service_dependencies":
		var result struct {
			Source       string          `json:"source"`
			ServiceName  string          `json:"service_name"`
			Dependencies json.RawMessage `json:"dependencies"`
		}
		if json.Unmarshal(output, &result) != nil || len(result.Dependencies) == 0 {
			return nil
		}
		var dependencies []string
		if json.Unmarshal(result.Dependencies, &dependencies) != nil {
			return nil
		}
		if dependencies == nil {
			dependencies = []string{}
		}
		appendFact("dependency", "dependencies", dependencies, "", "", result.ServiceName, supportedFactSource(result.Source, "fixture"))

	case "get_ticket":
		var result struct {
			ServiceName *string `json:"service_name"`
			Title       *string `json:"title"`
			Description *string `json:"description"`
		}
		if json.Unmarshal(output, &result) != nil {
			return nil
		}
		serviceName := ""
		if result.ServiceName != nil {
			serviceName = *result.ServiceName
			appendFact("ticket", "service_name", serviceName, "", "", serviceName, "ticket_snapshot")
		}
		if result.Title != nil {
			appendFact("ticket", "title", *result.Title, "", "", serviceName, "ticket_snapshot")
		}
		if result.Description != nil {
			appendFact("ticket", "description", *result.Description, "", "", serviceName, "ticket_snapshot")
		}

	case "get_runbook":
		var result struct {
			ServiceName string `json:"service_name"`
			Runbook     string `json:"runbook"`
		}
		if json.Unmarshal(output, &result) != nil {
			return nil
		}
		if result.Runbook != "" {
			appendFact("runbook", "runbook", result.Runbook, "", "", result.ServiceName, "fixture")
		}

	case "search_knowledge":
		// Knowledge citations remain auxiliary; C2 deliberately excludes this kind from current observations.
		var result struct {
			Matches []struct {
				DocKey      string `json:"doc_key"`
				Version     int    `json:"version"`
				SectionPath string `json:"section_path"`
				Service     string `json:"service"`
				Source      string `json:"source"`
				Snippet     string `json:"snippet"`
			} `json:"matches"`
		}
		if json.Unmarshal(output, &result) != nil {
			return nil
		}
		for _, match := range result.Matches {
			value := struct {
				DocKey      string `json:"doc_key"`
				Version     int    `json:"version"`
				SectionPath string `json:"section_path"`
				Service     string `json:"service"`
				Source      string `json:"source"`
				Snippet     string `json:"snippet"`
			}{match.DocKey, match.Version, match.SectionPath, match.Service, match.Source, match.Snippet}
			appendFact("knowledge_chunk", "knowledge_chunk", value, "", "", match.Service, "live")
		}
	}
	return facts
}

func supportedFactSource(source, fallback string) string {
	switch source {
	case "fixture", "live":
		return source
	default:
		return fallback
	}
}

func isJSONObject(output json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(output, &object) == nil && object != nil
}

func attachExtractedFacts(stepNo int32, toolName string, output json.RawMessage) (json.RawMessage, []Fact, error) {
	if !isJSONObject(output) {
		return output, nil, nil
	}
	facts := ExtractStepFacts(stepNo, toolName, output)
	if len(facts) == 0 {
		return output, nil, nil
	}
	attached, err := AttachFactsToToolOutput(output, facts)
	if err != nil {
		return nil, nil, errInvalidToolOutput
	}
	if len(attached) > maxToolResultBytes {
		return nil, nil, ErrToolResultTooLarge
	}
	return attached, facts, nil
}

// AttachFactsToToolOutput preserves a tool's JSON object fields and adds its extracted facts array.
func AttachFactsToToolOutput(output json.RawMessage, facts []Fact) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(output, &object); err != nil || object == nil {
		if err == nil {
			err = fmt.Errorf("tool output must be a JSON object")
		}
		return nil, fmt.Errorf("attach facts: %w", err)
	}
	if facts == nil {
		facts = []Fact{}
	}
	encodedFacts, err := json.Marshal(facts)
	if err != nil {
		return nil, fmt.Errorf("marshal facts: %w", err)
	}
	object["facts"] = encodedFacts
	attached, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("marshal tool output with facts: %w", err)
	}
	return attached, nil
}

// FactCitation is the pair a report uses to reference one extracted fact.
type FactCitation struct {
	StepNo int    `json:"step_no"`
	FactID string `json:"fact_id"`
}

// FactStepState describes whether a successful step has citable facts in one FactIndex.
type FactStepState uint8

const (
	// FactStepNotRegistered means the index has no trusted registration for the step.
	FactStepNotRegistered FactStepState = iota
	// FactStepNoFacts means the step succeeded and was registered with zero citable facts.
	FactStepNoFacts
	// FactStepHasFacts means the step has at least one registered citable fact.
	FactStepHasFacts
)

// FactIndex stores facts for exactly one job attempt and never accepts failed-step facts.
type FactIndex struct {
	jobID          int64
	attemptNo      int32
	facts          map[factIndexKey]Fact
	stepFactCounts map[int32]int
}

type factIndexKey struct {
	stepNo int32
	factID string
}

// NewFactIndex creates an empty in-memory fact index bound to one job and attempt.
func NewFactIndex(jobID int64, attemptNo int32) *FactIndex {
	return &FactIndex{
		jobID:          jobID,
		attemptNo:      attemptNo,
		facts:          make(map[factIndexKey]Fact),
		stepFactCounts: make(map[int32]int),
	}
}

// RecordStep records facts and the step registration only when the supplied job,
// attempt, success status, and all fact IDs are canonical and unique for this index.
// It validates the whole batch before writing so an invalid or duplicate fact can
// never leave partial facts or turn the step into a legitimate factless step; a
// successful step with zero facts is registered explicitly so report parsing can
// distinguish it from an unregistered/abnormal step.
func (i *FactIndex) RecordStep(jobID int64, attemptNo, stepNo int32, status int16, facts []Fact) {
	if i == nil || jobID != i.jobID || attemptNo != i.attemptNo || stepNo < 1 || status != stepStatusSuccess {
		return
	}
	if _, already := i.stepFactCounts[stepNo]; already {
		// One step number is registered once per attempt; ignore repeats rather
		// than letting a later recording flip a factful step to factless.
		return
	}
	seen := make(map[string]struct{}, len(facts))
	for _, fact := range facts {
		if !validFactIDForStep(stepNo, fact.FactID) {
			return
		}
		if _, duplicate := seen[fact.FactID]; duplicate {
			return
		}
		seen[fact.FactID] = struct{}{}
	}
	for _, fact := range facts {
		i.facts[factIndexKey{stepNo: stepNo, factID: fact.FactID}] = fact
	}
	i.stepFactCounts[stepNo] = len(facts)
}

func validFactIDForStep(stepNo int32, factID string) bool {
	prefix := fmt.Sprintf("s%d_f", stepNo)
	if !strings.HasPrefix(factID, prefix) {
		return false
	}
	ordinal := strings.TrimPrefix(factID, prefix)
	if ordinal == "" || ordinal[0] == '0' {
		return false
	}
	for _, ch := range ordinal {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	_, err := strconv.Atoi(ordinal)
	return err == nil
}

// StepFactState returns whether stepNo is a registered successful step with facts.
// It rejects an unavailable index, a scope mismatch, an invalid/out-of-range step,
// or an unregistered/abnormal step instead of returning a factless fallback that
// could let free-text detail bypass fact validation.
func (i *FactIndex) StepFactState(jobID int64, attemptNo int32, stepNo int) (FactStepState, error) {
	if i == nil || jobID != i.jobID || attemptNo != i.attemptNo || stepNo < 1 || int64(stepNo) > int64(^uint32(0)>>1) {
		return FactStepNotRegistered, fmt.Errorf("%w: fact index scope mismatch", ErrInvalidDiagnosisReport)
	}
	count, registered := i.stepFactCounts[int32(stepNo)]
	if !registered {
		return FactStepNotRegistered, fmt.Errorf("%w: step facts not registered", ErrInvalidDiagnosisReport)
	}
	if count > 0 {
		return FactStepHasFacts, nil
	}
	return FactStepNoFacts, nil
}

// Lookup returns a fact only when all job, attempt, step, and fact identifiers match the index.
func (i *FactIndex) Lookup(jobID int64, attemptNo, stepNo int32, factID string) (Fact, bool) {
	if i == nil || jobID != i.jobID || attemptNo != i.attemptNo || stepNo < 1 || factID == "" {
		return Fact{}, false
	}
	fact, ok := i.facts[factIndexKey{stepNo: stepNo, factID: factID}]
	return fact, ok
}

// ResolveCitations validates unique citations against this attempt and returns their original facts.
func (i *FactIndex) ResolveCitations(jobID int64, attemptNo int32, refs []FactCitation) ([]Fact, error) {
	if i == nil || jobID != i.jobID || attemptNo != i.attemptNo {
		return nil, fmt.Errorf("%w: fact index scope mismatch", ErrInvalidDiagnosisReport)
	}
	resolved := make([]Fact, 0, len(refs))
	seen := make(map[factIndexKey]struct{}, len(refs))
	for _, ref := range refs {
		if ref.StepNo < 1 || int64(ref.StepNo) > int64(^uint32(0)>>1) || ref.FactID == "" {
			return nil, fmt.Errorf("%w: invalid fact citation", ErrInvalidDiagnosisReport)
		}
		key := factIndexKey{stepNo: int32(ref.StepNo), factID: ref.FactID}
		if _, duplicate := seen[key]; duplicate {
			return nil, fmt.Errorf("%w: duplicate fact citation step_no=%d fact_id=%q", ErrInvalidDiagnosisReport, ref.StepNo, ref.FactID)
		}
		seen[key] = struct{}{}
		fact, ok := i.Lookup(jobID, attemptNo, key.stepNo, key.factID)
		if !ok {
			return nil, fmt.Errorf("%w: unknown fact citation step_no=%d fact_id=%q", ErrInvalidDiagnosisReport, ref.StepNo, ref.FactID)
		}
		resolved = append(resolved, fact)
	}
	return resolved, nil
}
