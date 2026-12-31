package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
)

const (
	// ReportVersionV2 identifies the v0.2 structured diagnosis report protocol.
	ReportVersionV2 = "v0.2"
	// DiagnosisStatusSupported means current observations satisfy the reported diagnosis.
	DiagnosisStatusSupported = "SUPPORTED"
	// DiagnosisStatusSuspected means evidence is relevant but the cause remains unconfirmed.
	DiagnosisStatusSuspected = "SUSPECTED"
	// DiagnosisStatusInconclusive means available observations cannot establish a conclusion.
	DiagnosisStatusInconclusive = "INCONCLUSIVE"
	// DiagnosisStatusNoAnomaly means successful current observations found no anomaly.
	DiagnosisStatusNoAnomaly = "NO_ANOMALY"
)

var (
	causeCodePattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

	// ErrInvalidDiagnosisReport indicates that the model returned a malformed or unsupported report.
	ErrInvalidDiagnosisReport = errors.New("invalid diagnosis report")
)

// DiagnosisReport is the validated, structured result returned by the Agent Loop.
type DiagnosisReport struct {
	Summary                string     `json:"summary"`
	SuspectedRootCause     string     `json:"suspected_root_cause"`
	Evidence               []Evidence `json:"evidence"`
	RecommendedActions     []string   `json:"recommended_actions"`
	NeedsHumanConfirmation bool       `json:"needs_human_confirmation"`
	ReportVersion          string     `json:"report_version"`
	DiagnosisStatus        string     `json:"diagnosis_status"`
	CauseCode              string     `json:"cause_code"`
}

// Evidence cites a successful tool step; Fact is populated only by resolving a model citation.
type Evidence struct {
	StepNo int    `json:"step_no"`
	FactID string `json:"fact_id,omitempty"`
	Detail string `json:"detail"`
	Fact   *Fact  `json:"fact,omitempty"`
}

func parseDiagnosisReport(
	content string,
	succeededSteps map[int]bool,
	factIndex *FactIndex,
	jobID int64,
	attemptNo int32,
	observationGaps *observationGapTracker,
) (DiagnosisReport, error) {
	// The private fact-free rawEvidence wire type is intentional: DisallowUnknownFields
	// must reject a model-supplied "fact" object rather than trusting fabricated values.
	type rawEvidence struct {
		StepNo int    `json:"step_no"`
		FactID string `json:"fact_id"`
		Detail string `json:"detail"`
	}
	// Keep the boolean pointer only at the decode boundary so omitted/null differs from false.
	var raw struct {
		Summary                string          `json:"summary"`
		SuspectedRootCause     string          `json:"suspected_root_cause"`
		Evidence               []rawEvidence   `json:"evidence"`
		RecommendedActions     []string        `json:"recommended_actions"`
		NeedsHumanConfirmation *bool           `json:"needs_human_confirmation"`
		ReportVersion          json.RawMessage `json:"report_version"`
		DiagnosisStatus        json.RawMessage `json:"diagnosis_status"`
		CauseCode              json.RawMessage `json:"cause_code"`
	}

	dec := json.NewDecoder(strings.NewReader(content))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return DiagnosisReport{}, fmt.Errorf("%w: invalid JSON", ErrInvalidDiagnosisReport)
	}

	// Reject a second JSON value or any non-whitespace trailing content.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return DiagnosisReport{}, fmt.Errorf("%w: trailing content", ErrInvalidDiagnosisReport)
	}

	if raw.NeedsHumanConfirmation == nil {
		return DiagnosisReport{}, fmt.Errorf("%w: needs_human_confirmation is required", ErrInvalidDiagnosisReport)
	}
	if strings.TrimSpace(raw.Summary) == "" {
		return DiagnosisReport{}, fmt.Errorf("%w: summary is required", ErrInvalidDiagnosisReport)
	}
	if strings.TrimSpace(raw.SuspectedRootCause) == "" {
		return DiagnosisReport{}, fmt.Errorf("%w: suspected_root_cause is required", ErrInvalidDiagnosisReport)
	}
	if len(raw.RecommendedActions) == 0 {
		return DiagnosisReport{}, fmt.Errorf("%w: recommended_actions is required", ErrInvalidDiagnosisReport)
	}
	for _, action := range raw.RecommendedActions {
		if strings.TrimSpace(action) == "" {
			return DiagnosisReport{}, fmt.Errorf("%w: recommended action is empty", ErrInvalidDiagnosisReport)
		}
	}

	// New reports are always v0.2: every protocol field must be explicitly present and valid.
	// There is deliberately no fallback to the historical five-field shape, because probing
	// field presence would let a model opt out of strict evidence validation by omission.
	reportVersion, err := decodeReportProtocolString(raw.ReportVersion, "report_version")
	if err != nil {
		return DiagnosisReport{}, err
	}
	if reportVersion != ReportVersionV2 {
		return DiagnosisReport{}, fmt.Errorf("%w: unsupported report_version", ErrInvalidDiagnosisReport)
	}
	diagnosisStatus, err := decodeReportProtocolString(raw.DiagnosisStatus, "diagnosis_status")
	if err != nil {
		return DiagnosisReport{}, err
	}
	if !isDiagnosisStatus(diagnosisStatus) {
		return DiagnosisReport{}, fmt.Errorf("%w: invalid diagnosis_status", ErrInvalidDiagnosisReport)
	}
	causeCode, err := decodeReportProtocolString(raw.CauseCode, "cause_code")
	if err != nil {
		return DiagnosisReport{}, err
	}
	if !causeCodePattern.MatchString(causeCode) {
		return DiagnosisReport{}, fmt.Errorf("%w: invalid cause_code", ErrInvalidDiagnosisReport)
	}

	evidence := make([]Evidence, len(raw.Evidence))
	citations := make([]FactCitation, 0, len(raw.Evidence))
	citationPositions := make([]int, 0, len(raw.Evidence))
	for idx, candidate := range raw.Evidence {
		if candidate.FactID == "" {
			// Only a registered successful step with no citable facts may use detail-only
			// evidence; it stays step-level evidence and never satisfies current-observation rules.
			if !validReportStepNo(candidate.StepNo) || !succeededSteps[candidate.StepNo] || strings.TrimSpace(candidate.Detail) == "" {
				return DiagnosisReport{}, fmt.Errorf("%w: invalid evidence", ErrInvalidDiagnosisReport)
			}
			state, err := factIndex.StepFactState(jobID, attemptNo, candidate.StepNo)
			if err != nil {
				return DiagnosisReport{}, err
			}
			switch state {
			case FactStepNoFacts:
			case FactStepHasFacts:
				return DiagnosisReport{}, fmt.Errorf("%w: evidence for step with facts requires fact_id", ErrInvalidDiagnosisReport)
			default:
				// Never downgrade an unknown index state into a factless path.
				return DiagnosisReport{}, fmt.Errorf("%w: fact index state unavailable", ErrInvalidDiagnosisReport)
			}
			evidence[idx] = Evidence{StepNo: candidate.StepNo, Detail: candidate.Detail}
			continue
		}
		citations = append(citations, FactCitation{StepNo: candidate.StepNo, FactID: candidate.FactID})
		citationPositions = append(citationPositions, idx)
	}

	if len(citations) > 0 {
		resolved, err := factIndex.ResolveCitations(jobID, attemptNo, citations)
		if err != nil {
			return DiagnosisReport{}, err
		}
		for idx, fact := range resolved {
			factCopy := fact
			position := citationPositions[idx]
			// Rebuild detail from the verified Fact; any model-supplied detail is ignored.
			evidence[position] = Evidence{
				StepNo: citations[idx].StepNo,
				FactID: citations[idx].FactID,
				Detail: formatFactEvidenceDetail(fact),
				Fact:   &factCopy,
			}
		}
	}

	hasCurrentObservation := false
	for _, item := range evidence {
		if item.Fact != nil && isCurrentObservationFact(item.Fact.Kind) {
			hasCurrentObservation = true
			break
		}
	}
	switch diagnosisStatus {
	case DiagnosisStatusSupported:
		if !hasCurrentObservation {
			return DiagnosisReport{}, fmt.Errorf("%w: %s requires current observation evidence", ErrInvalidDiagnosisReport, diagnosisStatus)
		}
	case DiagnosisStatusNoAnomaly:
		if !hasCurrentObservation {
			return DiagnosisReport{}, fmt.Errorf("%w: %s requires current observation evidence", ErrInvalidDiagnosisReport, diagnosisStatus)
		}
		// Other successful observations cannot hide a current-attempt query
		// that failed and was never recovered; report rejection keeps the
		// model from turning incomplete coverage into a healthy conclusion.
		if observationGaps.hasUnresolved() {
			return DiagnosisReport{}, fmt.Errorf("%w: %s cannot ignore unresolved observation failures", ErrInvalidDiagnosisReport, diagnosisStatus)
		}
	case DiagnosisStatusSuspected:
		if len(evidence) == 0 {
			return DiagnosisReport{}, fmt.Errorf("%w: SUSPECTED requires evidence", ErrInvalidDiagnosisReport)
		}
	case DiagnosisStatusInconclusive:
		// Missing or conflicting observations are valid reasons to stop without evidence.
	}

	return DiagnosisReport{
		Summary:                raw.Summary,
		SuspectedRootCause:     raw.SuspectedRootCause,
		Evidence:               evidence,
		RecommendedActions:     raw.RecommendedActions,
		NeedsHumanConfirmation: *raw.NeedsHumanConfirmation,
		ReportVersion:          reportVersion,
		DiagnosisStatus:        diagnosisStatus,
		CauseCode:              causeCode,
	}, nil
}

func decodeReportProtocolString(raw json.RawMessage, field string) (string, error) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return "", fmt.Errorf("%w: %s is required and must be a string", ErrInvalidDiagnosisReport, field)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%w: %s must be a string", ErrInvalidDiagnosisReport, field)
	}
	return value, nil
}

func isDiagnosisStatus(status string) bool {
	switch status {
	case DiagnosisStatusSupported, DiagnosisStatusSuspected, DiagnosisStatusInconclusive, DiagnosisStatusNoAnomaly:
		return true
	default:
		return false
	}
}

func isCurrentObservationFact(kind string) bool {
	switch kind {
	case "metric", "log_group", "deployment", "dependency":
		return true
	default:
		return false
	}
}

func formatFactEvidenceDetail(fact Fact) string {
	label := fact.Name
	if fact.Service != "" {
		label = fact.Service + " " + label
	}
	return label + "=" + fact.FormatValue()
}

// validReportStepNo rejects values that cannot round-trip to a positive int32
// step key; otherwise a large model-supplied step_no could truncate into an
// existing step and match the wrong evidence.
func validReportStepNo(stepNo int) bool {
	return stepNo >= 1 && int64(stepNo) <= math.MaxInt32
}
