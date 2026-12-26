package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opsdesk-agent/internal/scenario"
)

func TestLoadEvalDatasetValidatesFifteenSplitScenariosWithoutAnswerLeak(t *testing.T) {
	testdata := filepath.Join("..", "..", "testdata")
	specs, err := LoadEvalDataset(filepath.Join(testdata, "eval_specs.json"), filepath.Join(testdata, "scenarios"))
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 15 {
		t.Fatalf("evaluation case count = %d, want 15", len(specs))
	}

	byID := make(map[string]EvalCaseSpec, len(specs))
	devIDs, holdoutIDs := make(map[string]struct{}), make(map[string]struct{})
	for _, spec := range specs {
		if _, exists := byID[spec.CaseID]; exists {
			t.Fatalf("duplicate case ID %q", spec.CaseID)
		}
		byID[spec.CaseID] = spec
		if spec.Split == "dev" {
			devIDs[spec.CaseID] = struct{}{}
		} else {
			holdoutIDs[spec.CaseID] = struct{}{}
		}
	}
	if len(devIDs) != 10 || len(holdoutIDs) != 5 {
		t.Fatalf("split counts dev/holdout = %d/%d, want 10/5", len(devIDs), len(holdoutIDs))
	}
	for id := range devIDs {
		if _, overlaps := holdoutIDs[id]; overlaps {
			t.Errorf("case %s appears in both splits", id)
		}
	}

	for number := 1; number <= 15; number++ {
		caseID := caseIDForTest(number)
		spec, exists := byID[caseID]
		if !exists {
			t.Fatalf("missing spec %s", caseID)
		}
		wantSplit := "dev"
		if number > 10 {
			wantSplit = "holdout"
		}
		if spec.Split != wantSplit {
			t.Errorf("%s split = %q, want %q", caseID, spec.Split, wantSplit)
		}
		runtimeScenario, err := scenario.LoadScenario(filepath.Join(testdata, "scenarios"), caseID)
		if err != nil {
			t.Fatalf("load %s runtime scenario: %v", caseID, err)
		}
		encoded, err := json.Marshal(runtimeScenario)
		if err != nil {
			t.Fatal(err)
		}
		runtimeJSON := string(encoded)
		for otherNumber := 1; otherNumber <= 15; otherNumber++ {
			if strings.Contains(runtimeJSON, caseIDForTest(otherNumber)) {
				t.Errorf("%s runtime scenario leaks an evaluation case ID", caseID)
				break
			}
		}
		for _, field := range []string{"case_id", "root_cause_label", "expected_status", "acceptable_cause_codes", "required_facts", "forbidden_substrings", "max_tool_calls"} {
			if strings.Contains(runtimeJSON, `"`+field+`"`) {
				t.Errorf("%s runtime scenario contains evaluation-only field %q", caseID, field)
			}
		}
		for _, expectation := range specs {
			for _, code := range expectation.AcceptableCauseCodes {
				if strings.Contains(runtimeJSON, code) {
					t.Errorf("%s runtime scenario leaks an expected cause code", caseID)
				}
			}
		}
	}
}

func TestLoadEvalSpecsRejectsMalformedOrDuplicateEntries(t *testing.T) {
	valid := `{"case_id":"case-001","split":"dev","expected_status":"SUPPORTED","has_definite_root_cause":true,"acceptable_cause_codes":["known_cause"],"required_facts":[],"forbidden_substrings":[],"max_tool_calls":10}`
	tests := []struct {
		name string
		data string
	}{
		{name: "unknown field", data: `[{"case_id":"case-001","extra":true}]`},
		{name: "duplicate case ID", data: `[` + valid + `,` + valid + `]`},
		{name: "invalid split", data: `[{"case_id":"case-001","split":"test","expected_status":"SUPPORTED","has_definite_root_cause":false,"acceptable_cause_codes":[],"required_facts":[],"forbidden_substrings":[],"max_tool_calls":10}]`},
		{name: "wrong cause code shape", data: `[{"case_id":"case-001","split":"dev","expected_status":"SUPPORTED","has_definite_root_cause":true,"acceptable_cause_codes":["Upper Case"],"required_facts":[],"forbidden_substrings":[],"max_tool_calls":10}]`},
		{name: "trailing JSON value", data: `[` + valid + `] {}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "specs.json")
			if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadEvalSpecs(path); !errors.Is(err, ErrInvalidEvalSpecs) {
				t.Fatalf("LoadEvalSpecs() error = %v, want ErrInvalidEvalSpecs", err)
			}
		})
	}
}

func TestLoadEvalDatasetRejectsIncorrectDevHoldoutAssignment(t *testing.T) {
	testdata := filepath.Join("..", "..", "testdata")
	data, err := os.ReadFile(filepath.Join(testdata, "eval_specs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var specs []EvalCaseSpec
	if err := json.Unmarshal(data, &specs); err != nil {
		t.Fatal(err)
	}
	for i := range specs {
		if specs[i].CaseID == "case-011" {
			specs[i].Split = "dev"
		}
	}
	invalidPath := filepath.Join(t.TempDir(), "eval_specs.json")
	invalid, err := json.Marshal(specs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(invalidPath, invalid, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEvalDataset(invalidPath, filepath.Join(testdata, "scenarios")); !errors.Is(err, ErrInvalidEvalDataset) {
		t.Fatalf("LoadEvalDataset() error = %v, want ErrInvalidEvalDataset", err)
	}
}

func caseIDForTest(number int) string {
	return fmt.Sprintf("case-%03d", number)
}
