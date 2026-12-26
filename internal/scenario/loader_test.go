package scenario

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func scenarioDir() string {
	return filepath.Join("..", "..", "testdata", "scenarios")
}

func TestLoadScenarioIsDeterministic(t *testing.T) {
	first, err := LoadScenario(scenarioDir(), "case-001")
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadScenario(scenarioDir(), "case-001")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("repeated loads differ:\nfirst:  %+v\nsecond: %+v", first, second)
	}
}

func TestScenariosShareTicketAndTopologyButHaveDifferentObservations(t *testing.T) {
	ids := []string{"case-001", "case-002", "case-003"}
	scenarios := make([]Scenario, 0, len(ids))
	for _, id := range ids {
		loaded, err := LoadScenario(scenarioDir(), id)
		if err != nil {
			t.Fatalf("LoadScenario(%q): %v", id, err)
		}
		scenarios = append(scenarios, loaded)
	}

	for i := 1; i < len(scenarios); i++ {
		if scenarios[i].SchemaVersion != scenarios[0].SchemaVersion {
			t.Errorf("%s schema version differs", ids[i])
		}
		if !scenarios[i].ReferenceTime.Equal(scenarios[0].ReferenceTime) {
			t.Errorf("%s reference time differs", ids[i])
		}
		if !reflect.DeepEqual(scenarios[i].Ticket, scenarios[0].Ticket) {
			t.Errorf("%s ticket differs: %+v vs %+v", ids[i], scenarios[i].Ticket, scenarios[0].Ticket)
		}
		if !reflect.DeepEqual(scenarios[i].Topology, scenarios[0].Topology) {
			t.Errorf("%s topology differs", ids[i])
		}
	}
	if got := scenarios[0].Ticket.Description; got != "订单接口最近十分钟大量 504" {
		t.Errorf("shared ticket description = %q", got)
	}
	if got := scenarios[0].Ticket.ServiceName; got != "gateway-api" {
		t.Errorf("shared service name = %q, want gateway-api", got)
	}

	for i := 0; i < len(scenarios); i++ {
		for j := i + 1; j < len(scenarios); j++ {
			if reflect.DeepEqual(scenarios[i].Metrics, scenarios[j].Metrics) {
				t.Errorf("%s and %s metrics unexpectedly match", ids[i], ids[j])
			}
			if reflect.DeepEqual(scenarios[i].Logs, scenarios[j].Logs) {
				t.Errorf("%s and %s logs unexpectedly match", ids[i], ids[j])
			}
			if reflect.DeepEqual(scenarios[i].Deployments, scenarios[j].Deployments) {
				t.Errorf("%s and %s deployments unexpectedly match", ids[i], ids[j])
			}
		}
	}
	if !scenarios[2].Metrics["gateway-api"].Timeout {
		t.Error("case-003 gateway-api metrics must record a timeout")
	}
	if !scenarios[2].Logs["order-service"].Unavailable {
		t.Error("case-003 order-service logs must be unavailable")
	}
}

// This regression guard keeps evaluation identifiers and root-cause labels out of
// the runtime observation view that may later be supplied to the Worker or Agent.
func TestScenarioJSONDoesNotLeakCaseIDsOrExpectedAnswers(t *testing.T) {
	for _, id := range []string{"case-001", "case-002", "case-003"} {
		loaded, err := LoadScenario(scenarioDir(), id)
		if err != nil {
			t.Fatalf("LoadScenario(%q): %v", id, err)
		}
		encoded, err := json.Marshal(loaded)
		if err != nil {
			t.Fatal(err)
		}
		text := string(encoded)
		for _, forbidden := range []string{
			"case-001", "case-002", "case-003",
			"连接池耗尽", "发布回归", "证据不足",
			"pool_exhausted", "deploy_regression", "insufficient",
		} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s serialized scenario leaks %q: %s", id, forbidden, text)
			}
		}
	}
}

// This regression guard prevents a caller-controlled case ID from escaping the
// injected scenario directory through path separators or traversal components.
func TestLoadScenarioRejectsUnsafeCaseID(t *testing.T) {
	for _, id := range []string{"../expectations", `..\expectations`, "..", "case/001", "case\\001", ""} {
		if _, err := LoadScenario(scenarioDir(), id); !errors.Is(err, ErrInvalidCaseID) {
			t.Errorf("LoadScenario(%q) error = %v, want ErrInvalidCaseID", id, err)
		}
	}
}

func TestLoadScenarioRejectsUnknownFieldsAndMissingInvariants(t *testing.T) {
	for name, body := range map[string]string{
		"unknown field":          `{"schema_version":"v0.2-b1","unexpected":true}`,
		"missing reference time": `{"schema_version":"v0.2-b1","ticket":{"title":"title","description":"description","service_name":"gateway-api","priority":1},"topology":{"gateway-api":[]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "case-x.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadScenario(dir, "case-x"); !errors.Is(err, ErrInvalidScenario) {
				t.Fatalf("LoadScenario() error = %v, want ErrInvalidScenario", err)
			}
		})
	}
}

func TestLoadExpectationsKeepsGroundTruthSeparate(t *testing.T) {
	expectations, err := LoadExpectations(filepath.Join("..", "..", "testdata", "expectations.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(expectations) != 3 {
		t.Fatalf("expectation count = %d, want 3", len(expectations))
	}
	if expectations["case-001"].RootCauseLabel != "pool_exhausted" ||
		expectations["case-002"].RootCauseLabel != "deploy_regression" ||
		expectations["case-003"].RootCauseLabel != "insufficient" {
		t.Errorf("unexpected ground truth labels: %+v", expectations)
	}
}
