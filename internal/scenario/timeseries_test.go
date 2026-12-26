package scenario

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestAggregateWindowTrendShapesAcrossWindows(t *testing.T) {
	reference := time.Date(2026, time.December, 26, 10, 0, 0, 0, time.UTC)
	minutesAgo := []int{50, 30, 15, 8, 3, 1}
	shapes := []struct {
		name     string
		qps      []float64
		errors   []float64
		p95      []int64
		p99      []int64
		pool     []float64
		waiters  []int
		trend    string
		expected map[string]MetricsWindow
	}{
		{
			name:    "worsening",
			qps:     []float64{100, 200, 300, 400, 500, 700},
			errors:  []float64{0.01, 0.02, 0.03, 0.04, 0.05, 0.07},
			p95:     []int64{10, 20, 30, 40, 50, 70},
			p99:     []int64{20, 40, 60, 80, 100, 140},
			pool:    []float64{10, 20, 30, 40, 50, 70},
			waiters: []int{1, 2, 3, 4, 5, 7},
			trend:   "rising",
			expected: map[string]MetricsWindow{
				"5m":  {QPS: 600, P95LatencyMS: 70, P99LatencyMS: 140, ErrorRate5xx: 0.06, ConnectionPoolUsagePct: 70, ConnectionWaiters: 7, ConnectionWaitQueueTrend: "rising"},
				"15m": {QPS: 1600.0 / 3, P95LatencyMS: 70, P99LatencyMS: 140, ErrorRate5xx: 0.16 / 3, ConnectionPoolUsagePct: 70, ConnectionWaiters: 7, ConnectionWaitQueueTrend: "rising"},
				"1h":  {QPS: 2200.0 / 6, P95LatencyMS: 70, P99LatencyMS: 140, ErrorRate5xx: 0.22 / 6, ConnectionPoolUsagePct: 70, ConnectionWaiters: 7, ConnectionWaitQueueTrend: "rising"},
			},
		},
		{
			name:    "recovering",
			qps:     []float64{700, 600, 500, 400, 300, 100},
			errors:  []float64{0.07, 0.06, 0.05, 0.04, 0.03, 0.01},
			p95:     []int64{70, 60, 50, 40, 30, 10},
			p99:     []int64{140, 120, 100, 80, 60, 20},
			pool:    []float64{70, 60, 50, 40, 30, 10},
			waiters: []int{7, 6, 5, 4, 3, 1},
			trend:   "recovering",
			expected: map[string]MetricsWindow{
				"5m":  {QPS: 200, P95LatencyMS: 30, P99LatencyMS: 60, ErrorRate5xx: 0.02, ConnectionPoolUsagePct: 30, ConnectionWaiters: 3, ConnectionWaitQueueTrend: "recovering"},
				"15m": {QPS: 800.0 / 3, P95LatencyMS: 40, P99LatencyMS: 80, ErrorRate5xx: 0.08 / 3, ConnectionPoolUsagePct: 40, ConnectionWaiters: 4, ConnectionWaitQueueTrend: "recovering"},
				"1h":  {QPS: 2600.0 / 6, P95LatencyMS: 70, P99LatencyMS: 140, ErrorRate5xx: 0.26 / 6, ConnectionPoolUsagePct: 70, ConnectionWaiters: 7, ConnectionWaitQueueTrend: "recovering"},
			},
		},
		{
			name:    "stable",
			qps:     []float64{100, 100, 100, 100, 100, 100},
			errors:  []float64{0.02, 0.02, 0.02, 0.02, 0.02, 0.02},
			p95:     []int64{20, 20, 20, 20, 20, 20},
			p99:     []int64{30, 30, 30, 30, 30, 30},
			pool:    []float64{40, 40, 40, 40, 40, 40},
			waiters: []int{4, 4, 4, 4, 4, 4},
			trend:   "stable",
			expected: map[string]MetricsWindow{
				"5m":  {QPS: 100, P95LatencyMS: 20, P99LatencyMS: 30, ErrorRate5xx: 0.02, ConnectionPoolUsagePct: 40, ConnectionWaiters: 4, ConnectionWaitQueueTrend: "stable"},
				"15m": {QPS: 100, P95LatencyMS: 20, P99LatencyMS: 30, ErrorRate5xx: 0.02, ConnectionPoolUsagePct: 40, ConnectionWaiters: 4, ConnectionWaitQueueTrend: "stable"},
				"1h":  {QPS: 100, P95LatencyMS: 20, P99LatencyMS: 30, ErrorRate5xx: 0.02, ConnectionPoolUsagePct: 40, ConnectionWaiters: 4, ConnectionWaitQueueTrend: "stable"},
			},
		},
	}

	for _, shape := range shapes {
		shape := shape
		t.Run(shape.name, func(t *testing.T) {
			samples := make([]MetricSample, 0, len(minutesAgo))
			for i, ago := range minutesAgo {
				samples = append(samples, MetricSample{
					Timestamp:              reference.Add(-time.Duration(ago) * time.Minute),
					QPS:                    shape.qps[i],
					P95LatencyMS:           shape.p95[i],
					P99LatencyMS:           shape.p99[i],
					ErrorRate5xx:           shape.errors[i],
					ConnectionPoolUsagePct: shape.pool[i],
					ConnectionWaiters:      shape.waiters[i],
				})
			}

			for _, window := range []string{"5m", "15m", "1h"} {
				got, err := AggregateWindow(samples, reference, window)
				if err != nil {
					t.Fatalf("AggregateWindow(%s): %v", window, err)
				}
				assertMetricsWindow(t, window, got, shape.expected[window])
			}
		})
	}
}

func TestAggregateWindowExcludesStartBoundaryAndFutureSamples(t *testing.T) {
	reference := time.Date(2026, time.December, 26, 10, 0, 0, 0, time.UTC)
	samples := []MetricSample{
		{Timestamp: reference.Add(-5 * time.Minute), QPS: 1000},
		{Timestamp: reference.Add(-4 * time.Minute), QPS: 10},
		{Timestamp: reference, QPS: 20},
		{Timestamp: reference.Add(time.Second), QPS: 9000},
	}

	got, err := AggregateWindow(samples, reference, "5m")
	if err != nil {
		t.Fatal(err)
	}
	if got.QPS != 15 {
		t.Errorf("QPS = %v, want 15 after excluding boundary and future samples", got.QPS)
	}
}

// TestAggregateWindowAveragesExtensionSignals verifies window-averaged metrics beyond the fixed core fields.
func TestAggregateWindowAveragesExtensionSignals(t *testing.T) {
	reference := time.Date(2026, time.December, 26, 10, 0, 0, 0, time.UTC)
	samples := []MetricSample{
		{Timestamp: reference.Add(-4 * time.Minute), Signals: map[string]float64{"queue_depth": 4, "cache_hit_rate_percent": 80}},
		{Timestamp: reference.Add(-time.Minute), Signals: map[string]float64{"queue_depth": 8, "cache_hit_rate_percent": 40, "gpu_utilization_percent": 99}},
	}
	got, err := AggregateWindow(samples, reference, "5m")
	if err != nil {
		t.Fatal(err)
	}
	if got.Signals["queue_depth"] != 6 || got.Signals["cache_hit_rate_percent"] != 60 || got.Signals["gpu_utilization_percent"] != 99 {
		t.Errorf("averaged signals = %+v, want queue=6 cache_hit=60 gpu=99", got.Signals)
	}
}

func TestAggregateWindowRejectsEmptySamplesAndUnsupportedWindows(t *testing.T) {
	reference := time.Date(2026, time.December, 26, 10, 0, 0, 0, time.UTC)
	if _, err := AggregateWindow(nil, reference, "5m"); !errors.Is(err, ErrNoSamplesInWindow) {
		t.Errorf("empty samples error = %v, want ErrNoSamplesInWindow", err)
	}
	if _, err := AggregateWindow(nil, reference, "30m"); !errors.Is(err, ErrUnsupportedWindow) {
		t.Errorf("unsupported window error = %v, want ErrUnsupportedWindow", err)
	}
	if _, err := AggregateWindow(nil, time.Time{}, "5m"); !errors.Is(err, ErrInvalidReferenceTime) {
		t.Errorf("zero reference time error = %v, want ErrInvalidReferenceTime", err)
	}
}

// This regression guard keeps the newly added raw series consistent with the existing 15m fixture
// while ensuring shorter and longer windows can expose different incident trajectories.
func TestB1ScenarioSamplesProduceDifferentFiveMinuteAndOneHourMetrics(t *testing.T) {
	reference := time.Date(2026, time.December, 26, 10, 0, 0, 0, time.UTC)
	for _, caseID := range []string{"case-001", "case-002"} {
		t.Run(caseID, func(t *testing.T) {
			scenario, err := LoadScenario(scenarioDir(), caseID)
			if err != nil {
				t.Fatal(err)
			}
			observation := scenario.Metrics["gateway-api"]
			samples := observation.Samples
			if len(samples) != 6 {
				t.Fatalf("raw sample count = %d, want 6", len(samples))
			}
			fifteenMinutes, err := AggregateWindow(samples, reference, "15m")
			if err != nil {
				t.Fatal(err)
			}
			assertMetricsWindow(t, "15m", fifteenMinutes, observation.Windows["15m"])

			fiveMinutes, err := AggregateWindow(samples, reference, "5m")
			if err != nil {
				t.Fatal(err)
			}
			oneHour, err := AggregateWindow(samples, reference, "1h")
			if err != nil {
				t.Fatal(err)
			}
			if fiveMinutes.QPS == oneHour.QPS || fiveMinutes.ErrorRate5xx == oneHour.ErrorRate5xx {
				t.Errorf("5m and 1h should differ: 5m=%+v 1h=%+v", fiveMinutes, oneHour)
			}
		})
	}
}

func assertMetricsWindow(t *testing.T, window string, got, want MetricsWindow) {
	t.Helper()
	if !closeFloat(got.QPS, want.QPS) || !closeFloat(got.ErrorRate5xx, want.ErrorRate5xx) ||
		got.P95LatencyMS != want.P95LatencyMS || got.P99LatencyMS != want.P99LatencyMS ||
		!closeFloat(got.ConnectionPoolUsagePct, want.ConnectionPoolUsagePct) ||
		got.ConnectionWaiters != want.ConnectionWaiters ||
		got.ConnectionWaitQueueTrend != want.ConnectionWaitQueueTrend {
		t.Errorf("%s aggregate = %+v, want %+v", window, got, want)
	}
}

func closeFloat(got, want float64) bool {
	return math.Abs(got-want) < 1e-9
}
