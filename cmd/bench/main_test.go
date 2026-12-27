package main

import (
	"sync/atomic"
	"testing"
	"time"

	"opsdesk-agent/internal/repo"
)

func TestPercentileMSUsesNearestRank(t *testing.T) {
	samples := []time.Duration{5 * time.Millisecond, 1 * time.Millisecond, 4 * time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond}
	p50 := percentileMS(samples, 0.50)
	p95 := percentileMS(samples, 0.95)
	if p50 == nil || *p50 != 3 {
		t.Fatalf("P50 = %v, want 3ms", p50)
	}
	if p95 == nil || *p95 != 5 {
		t.Fatalf("P95 = %v, want 5ms", p95)
	}
	if samples[0] != 5*time.Millisecond {
		t.Fatalf("percentile calculation mutated input order: %v", samples)
	}
}

func TestPercentileMSReturnsNilWithoutSamples(t *testing.T) {
	if got := percentileMS(nil, 0.95); got != nil {
		t.Fatalf("P95 with no samples = %v, want nil", *got)
	}
}

func TestMakeReportCountsTerminalInflightAndDuplicateExecutions(t *testing.T) {
	started := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	firstCalls, duplicateCalls := &atomic.Int32{}, &atomic.Int32{}
	firstCalls.Store(1)
	duplicateCalls.Store(2)
	jobs := []jobTiming{
		{id: 1, createdAt: started, executions: firstCalls},
		{id: 2, createdAt: started, executions: duplicateCalls},
		{id: 3, createdAt: started, executions: &atomic.Int32{}},
	}
	states := map[int64]jobState{
		1: {status: repo.JobStatusSucceeded, updatedAt: started.Add(500 * time.Millisecond)},
		2: {status: repo.JobStatusFailed, updatedAt: started.Add(time.Second)},
		3: {status: repo.JobStatusRunning, updatedAt: started.Add(2 * time.Second)},
	}
	result := makeReport(options{workers: 2, concurrency: 3, jobs: 3, delay: 200 * time.Millisecond}, jobs, states, started, started.Add(10*time.Second))
	if result.Results.Succeeded != 1 || result.Results.Failed != 1 || result.Results.InFlight != 1 {
		t.Fatalf("terminal counts = succeeded:%d failed:%d in_flight:%d", result.Results.Succeeded, result.Results.Failed, result.Results.InFlight)
	}
	if result.Results.DuplicateEffectiveExecs != 1 {
		t.Fatalf("duplicate effective executions = %d, want 1", result.Results.DuplicateEffectiveExecs)
	}
	if result.Results.ThroughputJobsPerSecond != 0.2 {
		t.Fatalf("throughput = %v jobs/s, want 0.2", result.Results.ThroughputJobsPerSecond)
	}
	if result.Results.P50LatencyMS == nil || *result.Results.P50LatencyMS != 500 || result.Results.P95LatencyMS == nil || *result.Results.P95LatencyMS != 500 {
		t.Fatalf("success latency P50/P95 = %v/%v, want 500/500 ms", result.Results.P50LatencyMS, result.Results.P95LatencyMS)
	}
	if result.Config.TotalConcurrency != 6 || result.Config.Delay != "200ms" {
		t.Fatalf("reported config = %+v", result.Config)
	}
}
