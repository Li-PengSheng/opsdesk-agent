// Package scenario loads deterministic, externally supplied investigation observations.
// Case expectations deliberately use a separate type and file so runtime Scenario
// values cannot expose benchmark labels or expected conclusions to an Agent.
package scenario

import "time"

// Scenario is the runtime observation view injected by a test or evaluation harness.
// It must not contain a case identifier, scenario name, or expected diagnosis.
type Scenario struct {
	SchemaVersion string                               `json:"schema_version"`
	ReferenceTime time.Time                            `json:"reference_time"`
	Ticket        Ticket                               `json:"ticket"`
	Topology      map[string][]string                  `json:"topology"`
	Metrics       map[string]ServiceMetricsObservation `json:"metrics"`
	Logs          map[string]ServiceLogsObservation    `json:"logs"`
	Deployments   map[string][]DeploymentRecord        `json:"deployments"`
	Runbooks      map[string]string                    `json:"runbooks"`
}

// Ticket is the identical shared user-facing ticket supplied in every B1 case.
type Ticket struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	ServiceName string `json:"service_name"`
	Priority    int    `json:"priority"`
}

// ServiceMetricsObservation contains observed values or an explicit unavailable state.
type ServiceMetricsObservation struct {
	Timeout     bool                     `json:"timeout,omitempty"`
	Unavailable bool                     `json:"unavailable,omitempty"`
	Windows     map[string]MetricsWindow `json:"windows,omitempty"`
	Samples     []MetricSample           `json:"samples,omitempty"`
}

// MetricSample is one timestamped observation used to derive arbitrary supported windows.
type MetricSample struct {
	Timestamp              time.Time          `json:"timestamp"`
	QPS                    float64            `json:"qps"`
	P95LatencyMS           int64              `json:"p95_latency_ms"`
	P99LatencyMS           int64              `json:"p99_latency_ms"`
	ErrorRate5xx           float64            `json:"error_rate_5xx"`
	ConnectionPoolUsagePct float64            `json:"connection_pool_usage_percent"`
	ConnectionWaiters      int                `json:"connection_waiters"`
	Signals                map[string]float64 `json:"signals,omitempty"`
}

// MetricsWindow contains the metrics observed over one named time window.
type MetricsWindow struct {
	QPS                      float64            `json:"qps,omitempty"`
	P95LatencyMS             int64              `json:"p95_latency_ms,omitempty"`
	P99LatencyMS             int64              `json:"p99_latency_ms,omitempty"`
	ErrorRate5xx             float64            `json:"error_rate_5xx,omitempty"`
	ConnectionPoolUsagePct   float64            `json:"connection_pool_usage_percent,omitempty"`
	ConnectionWaiters        int                `json:"connection_waiters,omitempty"`
	ConnectionWaitQueueTrend string             `json:"connection_wait_queue_trend,omitempty"`
	Signals                  map[string]float64 `json:"signals,omitempty"`
}

// ServiceLogsObservation contains grouped log evidence or an explicit missing-data state.
type ServiceLogsObservation struct {
	Unavailable   bool             `json:"unavailable,omitempty"`
	ErrorPatterns []LogObservation `json:"error_patterns,omitempty"`
}

// LogObservation groups a log pattern, its observed count, source instance group, and sample times.
type LogObservation struct {
	Pattern       string      `json:"pattern"`
	Count         int         `json:"count"`
	InstanceGroup string      `json:"instance_group,omitempty"`
	SampleTimes   []time.Time `json:"sample_times,omitempty"`
}

// DeploymentRecord records a version release and the instance distribution observed at that time.
type DeploymentRecord struct {
	Version    string               `json:"version"`
	ReleasedAt time.Time            `json:"released_at"`
	Instances  []DeploymentInstance `json:"instances"`
}

// DeploymentInstance summarizes the version and status of one instance group.
type DeploymentInstance struct {
	Version string `json:"version"`
	Count   int    `json:"count"`
	Status  string `json:"status"`
}

// CaseExpectation is evaluation-only ground truth and must never be passed to runtime agents.
type CaseExpectation struct {
	CaseID         string   `json:"case_id"`
	RootCauseLabel string   `json:"root_cause_label"`
	RequiredFacts  []string `json:"required_facts"`
	Notes          []string `json:"notes,omitempty"`
}
