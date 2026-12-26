package scenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrInvalidScenario indicates malformed scenario JSON or missing required observations.
	ErrInvalidScenario = errors.New("invalid scenario")
	// ErrInvalidCaseID indicates a case identifier that is unsafe as a scenario filename.
	ErrInvalidCaseID = errors.New("invalid scenario case ID")
	// ErrInvalidExpectations indicates malformed or incomplete evaluation-only answer data.
	ErrInvalidExpectations = errors.New("invalid scenario expectations")
)

// LoadScenario loads one observation-only scenario from dir. The case ID is restricted
// before path construction so it cannot escape the injected scenario directory.
func LoadScenario(dir, caseID string) (Scenario, error) {
	if !validCaseID(caseID) {
		return Scenario{}, fmt.Errorf("%w: %q", ErrInvalidCaseID, caseID)
	}

	path := filepath.Join(dir, caseID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return Scenario{}, fmt.Errorf("read scenario: %w", err)
	}

	var scenario Scenario
	if err := decodeStrict(data, &scenario); err != nil {
		return Scenario{}, fmt.Errorf("%w: decode: %v", ErrInvalidScenario, err)
	}
	if err := validateScenario(scenario); err != nil {
		return Scenario{}, err
	}
	return scenario, nil
}

// LoadExpectations loads isolated evaluation ground truth. Runtime Worker and Agent code
// must use LoadScenario instead; this function is for tests and evaluation tooling only.
func LoadExpectations(path string) (map[string]CaseExpectation, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read scenario expectations: %w", err)
	}

	var expectations map[string]CaseExpectation
	if err := decodeStrict(data, &expectations); err != nil {
		return nil, fmt.Errorf("%w: decode: %v", ErrInvalidExpectations, err)
	}
	if len(expectations) == 0 {
		return nil, fmt.Errorf("%w: no cases", ErrInvalidExpectations)
	}
	for key, expectation := range expectations {
		if !validCaseID(key) || expectation.CaseID != key || strings.TrimSpace(expectation.RootCauseLabel) == "" {
			return nil, fmt.Errorf("%w: invalid entry %q", ErrInvalidExpectations, key)
		}
		if len(expectation.RequiredFacts) == 0 {
			return nil, fmt.Errorf("%w: case %q has no required facts", ErrInvalidExpectations, key)
		}
		for _, fact := range expectation.RequiredFacts {
			if strings.TrimSpace(fact) == "" {
				return nil, fmt.Errorf("%w: case %q has an empty required fact", ErrInvalidExpectations, key)
			}
		}
	}
	return expectations, nil
}

func validCaseID(caseID string) bool {
	if caseID == "" || len(caseID) > 64 || strings.Contains(caseID, "..") {
		return false
	}
	for _, char := range caseID {
		if (char >= 'a' && char <= 'z') ||
			(char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '-' || char == '_' {
			continue
		}
		return false
	}
	return true
}

func decodeStrict(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func validateScenario(scenario Scenario) error {
	if strings.TrimSpace(scenario.SchemaVersion) == "" {
		return fmt.Errorf("%w: schema_version is required", ErrInvalidScenario)
	}
	if scenario.ReferenceTime.IsZero() {
		return fmt.Errorf("%w: reference_time is required", ErrInvalidScenario)
	}
	if strings.TrimSpace(scenario.Ticket.Title) == "" ||
		strings.TrimSpace(scenario.Ticket.Description) == "" ||
		strings.TrimSpace(scenario.Ticket.ServiceName) == "" || scenario.Ticket.Priority <= 0 {
		return fmt.Errorf("%w: ticket fields are required", ErrInvalidScenario)
	}
	if len(scenario.Topology) == 0 {
		return fmt.Errorf("%w: topology is required", ErrInvalidScenario)
	}
	for service, dependencies := range scenario.Topology {
		if strings.TrimSpace(service) == "" {
			return fmt.Errorf("%w: topology contains an empty service", ErrInvalidScenario)
		}
		for _, dependency := range dependencies {
			if strings.TrimSpace(dependency) == "" {
				return fmt.Errorf("%w: topology contains an empty dependency", ErrInvalidScenario)
			}
		}
	}
	return nil
}
