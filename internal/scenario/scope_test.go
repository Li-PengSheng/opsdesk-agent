package scenario

import (
	"reflect"
	"testing"
)

func TestBuildTaskScopeAllowsTwoHopChainInDeterministicOrder(t *testing.T) {
	topology := map[string][]string{
		"gateway-api":   {"order-service"},
		"order-service": {"postgres"},
		"postgres":      {},
	}
	scope := BuildTaskScope(
		topology,
		"gateway-api",
		[]string{"postgres", "gateway-api", "order-service"},
		2,
		nil,
	)

	if got, want := scope.AllowedServicesForTool(ToolMetrics), []string{"gateway-api", "order-service", "postgres"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("allowed metrics services = %v, want %v", got, want)
	}
	if got, want := scope.FilteredDependencies("gateway-api"), []string{"order-service"}; !reflect.DeepEqual(got, want) {
		t.Errorf("gateway-api dependencies = %v, want %v", got, want)
	}
	if got, want := scope.FilteredDependencies("order-service"), []string{"postgres"}; !reflect.DeepEqual(got, want) {
		t.Errorf("order-service dependencies = %v, want %v", got, want)
	}
	if !scope.CanAccess("postgres", ToolMetrics) {
		t.Error("postgres metrics should be accessible within the authorized two-hop chain")
	}
}

func TestBuildTaskScopeTerminatesOnCyclesAndDeduplicatesAtEnqueue(t *testing.T) {
	scope := BuildTaskScope(
		map[string][]string{"A": {"B"}, "B": {"A", "A"}},
		"A",
		[]string{"A", "B"},
		10,
		nil,
	)
	if got, want := scope.AllowedServicesForTool(ToolMetrics), []string{"A", "B"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cycle scope = %v, want %v", got, want)
	}
	if got, want := scope.FilteredDependencies("B"), []string{"A"}; !reflect.DeepEqual(got, want) {
		t.Errorf("B dependencies = %v, want %v", got, want)
	}
}

func TestBuildTaskScopeEnforcesMaxHopsAndFiltersTopologyOutput(t *testing.T) {
	topology := map[string][]string{
		"A": {"B"},
		"B": {"C"},
		"C": {"D"},
		"D": {},
	}
	scope := BuildTaskScope(topology, "A", []string{"A", "B", "C", "D"}, 2, nil)
	if scope.CanAccess("D", ToolMetrics) {
		t.Error("D is three hops away and must not be allowed")
	}
	if got := scope.FilteredDependencies("C"); len(got) != 0 {
		t.Errorf("C dependencies = %v, want D filtered out", got)
	}
}

func TestBuildTaskScopeRejectsAuthorizedButUnreachableService(t *testing.T) {
	scope := BuildTaskScope(
		map[string][]string{"gateway-api": {"order-service"}},
		"gateway-api",
		[]string{"gateway-api", "order-service", "unrelated-service"},
		2,
		nil,
	)
	if scope.CanAccess("unrelated-service", ToolMetrics) {
		t.Error("user authorization alone must not grant an unreachable service")
	}
}

func TestFilteredDependenciesHidesUnauthorizedDownstream(t *testing.T) {
	scope := BuildTaskScope(
		map[string][]string{
			"gateway-api":   {"order-service"},
			"order-service": {"postgres"},
			"postgres":      {},
		},
		"gateway-api",
		[]string{"gateway-api", "order-service"},
		2,
		nil,
	)
	if got := scope.FilteredDependencies("order-service"); len(got) != 0 {
		t.Errorf("unauthorized postgres leaked in dependencies: %v", got)
	}
}

func TestToolPolicyCanNarrowSharedDatabaseAccess(t *testing.T) {
	scope := BuildTaskScope(
		map[string][]string{
			"gateway-api":   {"order-service"},
			"order-service": {"postgres"},
			"postgres":      {},
		},
		"gateway-api",
		[]string{"gateway-api", "order-service", "postgres"},
		2,
		map[string][]ToolKind{"postgres": {ToolMetrics}},
	)
	if !scope.CanAccess("postgres", ToolMetrics) {
		t.Error("postgres metrics should be allowed by its explicit policy")
	}
	if scope.CanAccess("postgres", ToolLogs) {
		t.Error("postgres logs must be denied by its explicit metrics-only policy")
	}
	if scope.CanAccess("postgres", ToolRunbook) {
		t.Error("postgres runbook must be denied by its explicit metrics-only policy")
	}
	if got, want := scope.AllowedServicesForTool(ToolMetrics), []string{"gateway-api", "order-service", "postgres"}; !reflect.DeepEqual(got, want) {
		t.Errorf("metrics services = %v, want %v", got, want)
	}
	if got, want := scope.AllowedServicesForTool(ToolLogs), []string{"gateway-api", "order-service"}; !reflect.DeepEqual(got, want) {
		t.Errorf("log services = %v, want %v", got, want)
	}
}

func TestToolPoliciesDefaultAllowKnownToolsButExplicitEmptyPolicyDenies(t *testing.T) {
	unrestricted := BuildTaskScope(map[string][]string{"A": {}}, "A", []string{"A"}, 0, nil)
	if !unrestricted.CanAccess("A", ToolLogs) || unrestricted.CanAccess("A", ToolKind("unknown")) {
		t.Error("default policy should allow known tools only")
	}

	restricted := BuildTaskScope(map[string][]string{"A": {}}, "A", []string{"A"}, 0, map[string][]ToolKind{"A": {}})
	if restricted.CanAccess("A", ToolMetrics) {
		t.Error("an explicit empty policy must deny all tools")
	}
}

func TestBuildTaskScopeFailsClosedForNegativeHopsAndCopiesInputs(t *testing.T) {
	topology := map[string][]string{"A": {"B"}, "B": {}}
	policies := map[string][]ToolKind{"A": {ToolMetrics, ToolDependencies}}
	scope := BuildTaskScope(topology, "A", []string{"A", "B"}, 1, policies)
	topology["A"][0] = "changed"
	policies["A"][0] = ToolLogs
	if !scope.CanAccess("A", ToolMetrics) || scope.CanAccess("A", ToolLogs) {
		t.Error("scope changed after caller mutated its input maps")
	}
	if got, want := scope.FilteredDependencies("A"), []string{"B"}; !reflect.DeepEqual(got, want) {
		t.Errorf("copied dependencies = %v, want %v", got, want)
	}

	negative := BuildTaskScope(topology, "A", []string{"A", "B"}, -1, nil)
	if got := negative.AllowedServicesForTool(ToolMetrics); len(got) != 0 {
		t.Errorf("negative maxHops allowed services = %v, want none", got)
	}
}

func TestBuildScenarioTaskScopeKeepsTwoHopsAndRestrictsSharedDataStores(t *testing.T) {
	sc := Scenario{
		Ticket: Ticket{ServiceName: "gateway-api"},
		Topology: map[string][]string{
			"gateway-api":   {"order-service"},
			"order-service": {"postgres"},
			"postgres":      {},
			"unreachable":   {},
		},
	}
	scope := BuildScenarioTaskScope(sc)
	if got, want := scope.AllowedServicesForTool(ToolMetrics), []string{"gateway-api", "order-service", "postgres"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("metrics services = %v, want %v", got, want)
	}
	if got, want := scope.AllowedServicesForTool(ToolLogs), []string{"gateway-api", "order-service"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("log services = %v, want shared postgres restricted; %v", got, want)
	}
	if got, want := scope.AllowedServicesForTool(ToolRunbook), []string{"gateway-api", "order-service", "postgres"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("runbook services = %v, want %v", got, want)
	}
	if got, want := scope.AllowedServicesForTool(ToolDeployments), []string{"gateway-api", "order-service"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("deployment services = %v, want shared postgres restricted; %v", got, want)
	}
	if scope.CanAccess("unreachable", ToolMetrics) {
		t.Fatal("unreachable service must not be authorized")
	}
}
