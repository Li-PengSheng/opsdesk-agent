package scenario

import (
	"sort"
	"strings"
)

// ToolKind identifies one read-only data category used to evaluate task scope.
type ToolKind string

const (
	// ToolMetrics names the service metrics query.
	ToolMetrics ToolKind = "query_service_metrics"
	// ToolLogs names the service log query.
	ToolLogs ToolKind = "query_service_logs"
	// ToolDeployments names the recent deployment query.
	ToolDeployments ToolKind = "get_recent_deployments"
	// ToolRunbook names the built-in runbook lookup.
	ToolRunbook ToolKind = "get_runbook"
	// ToolDependencies names the service dependency lookup.
	ToolDependencies ToolKind = "get_service_dependencies"
)

// TaskScope is the immutable service-and-tool authorization view for one task.
type TaskScope struct {
	allowedServices []string
	allowedSet      map[string]struct{}
	topology        map[string][]string
	toolPolicies    map[string]map[ToolKind]struct{}
}

// BuildTaskScope intersects user authorization with the bounded dependency graph.
// Breadth-first order follows topology slice order; nodes are marked visited when
// enqueued so cycles and duplicate edges cannot cause repeated work or unstable results.
func BuildTaskScope(
	topology map[string][]string,
	ticketService string,
	userAuthorized []string,
	maxHops int,
	toolPolicies map[string][]ToolKind,
) TaskScope {
	scope := TaskScope{
		allowedSet:   make(map[string]struct{}),
		topology:     cloneTopology(topology),
		toolPolicies: cloneToolPolicies(toolPolicies),
	}
	if maxHops < 0 || ticketService == "" {
		return scope
	}

	authorized := make(map[string]struct{}, len(userAuthorized))
	for _, service := range userAuthorized {
		if service != "" {
			authorized[service] = struct{}{}
		}
	}

	type graphNode struct {
		service string
		hops    int
	}
	queue := []graphNode{{service: ticketService}}
	visited := map[string]struct{}{ticketService: {}}
	reachable := []string{ticketService}
	for next := 0; next < len(queue); next++ {
		current := queue[next]
		if current.hops >= maxHops {
			continue
		}
		for _, dependency := range scope.topology[current.service] {
			if dependency == "" {
				continue
			}
			if _, seen := visited[dependency]; seen {
				continue
			}
			// Mark at enqueue time: cycles and converging paths must not enqueue a
			// service twice or make the allowed order depend on traversal timing.
			visited[dependency] = struct{}{}
			reachable = append(reachable, dependency)
			queue = append(queue, graphNode{service: dependency, hops: current.hops + 1})
		}
	}

	for _, service := range reachable {
		if _, ok := authorized[service]; !ok {
			continue
		}
		scope.allowedServices = append(scope.allowedServices, service)
		scope.allowedSet[service] = struct{}{}
	}
	return scope
}

// BuildScenarioTaskScope builds the runtime authorization scope for one loaded scenario:
// the configured ticket root service plus reachable topology services up to two hops.
// Shared data stores remain restricted to metrics and runbook tools.
func BuildScenarioTaskScope(sc Scenario) TaskScope {
	serviceSet := make(map[string]struct{})
	for serviceName, dependencies := range sc.Topology {
		serviceSet[serviceName] = struct{}{}
		for _, dependency := range dependencies {
			serviceSet[dependency] = struct{}{}
		}
	}
	services := make([]string, 0, len(serviceSet))
	policies := make(map[string][]ToolKind)
	for serviceName := range serviceSet {
		services = append(services, serviceName)
		if isSharedDataStore(serviceName) {
			policies[serviceName] = []ToolKind{ToolMetrics, ToolRunbook}
		}
	}
	sort.Strings(services)
	return BuildTaskScope(sc.Topology, sc.Ticket.ServiceName, services, 2, policies)
}

func isSharedDataStore(serviceName string) bool {
	name := strings.ToLower(serviceName)
	return strings.Contains(name, "postgres") || strings.Contains(name, "mysql") ||
		strings.Contains(name, "redis") || strings.Contains(name, "database") || strings.HasSuffix(name, "-db")
}

// CanAccess reports whether service is in this task's reachable authorized set and
// whether the selected read-only tool is permitted by any service-specific policy.
// Services without an explicit policy allow only the known standard tool kinds;
// an explicit empty policy denies every tool for that service.
func (scope TaskScope) CanAccess(service string, tool ToolKind) bool {
	if _, allowed := scope.allowedSet[service]; !allowed {
		return false
	}
	if !knownToolKind(tool) {
		return false
	}
	policy, restricted := scope.toolPolicies[service]
	if !restricted {
		return true
	}
	_, allowed := policy[tool]
	return allowed
}

// FilteredDependencies returns downstream services only when the caller may query
// dependencies for service, and removes every node outside this task's authorized set.
func (scope TaskScope) FilteredDependencies(service string) []string {
	if !scope.CanAccess(service, ToolDependencies) {
		return []string{}
	}

	dependencies := make([]string, 0, len(scope.topology[service]))
	seen := make(map[string]struct{}, len(scope.topology[service]))
	for _, dependency := range scope.topology[service] {
		if _, allowed := scope.allowedSet[dependency]; !allowed {
			continue
		}
		if _, duplicate := seen[dependency]; duplicate {
			continue
		}
		seen[dependency] = struct{}{}
		dependencies = append(dependencies, dependency)
	}
	return dependencies
}

// AllowedServicesForTool returns services in deterministic breadth-first order that
// are authorized for tool. The returned slice is a copy and can be safely modified.
func (scope TaskScope) AllowedServicesForTool(tool ToolKind) []string {
	services := make([]string, 0, len(scope.allowedServices))
	for _, service := range scope.allowedServices {
		if scope.CanAccess(service, tool) {
			services = append(services, service)
		}
	}
	return services
}

func cloneTopology(topology map[string][]string) map[string][]string {
	cloned := make(map[string][]string, len(topology))
	for service, dependencies := range topology {
		cloned[service] = append([]string(nil), dependencies...)
	}
	return cloned
}

func cloneToolPolicies(policies map[string][]ToolKind) map[string]map[ToolKind]struct{} {
	cloned := make(map[string]map[ToolKind]struct{}, len(policies))
	for service, tools := range policies {
		allowed := make(map[ToolKind]struct{}, len(tools))
		for _, tool := range tools {
			allowed[tool] = struct{}{}
		}
		cloned[service] = allowed
	}
	return cloned
}

func knownToolKind(tool ToolKind) bool {
	switch tool {
	case ToolMetrics, ToolLogs, ToolDeployments, ToolRunbook, ToolDependencies:
		return true
	default:
		return false
	}
}
