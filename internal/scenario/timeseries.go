package scenario

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

var (
	// ErrUnsupportedWindow indicates that a requested metrics window is not supported.
	ErrUnsupportedWindow = errors.New("unsupported metrics window")
	// ErrNoSamplesInWindow indicates that no sample falls inside the requested time range.
	ErrNoSamplesInWindow = errors.New("no samples in metrics window")
	// ErrInvalidReferenceTime indicates that aggregation was requested without a fixed reference time.
	ErrInvalidReferenceTime = errors.New("invalid metrics reference time")
)

// AggregateWindow computes metrics from samples in one supported time window.
// QPS and 5xx error rate are arithmetic means; latency percentiles, pool usage,
// and connection waiters are peaks. The window is strictly (refTime-duration, refTime],
// so a sample on the start boundary or after refTime is excluded.
func AggregateWindow(samples []MetricSample, refTime time.Time, window string) (MetricsWindow, error) {
	duration, ok := supportedWindow(window)
	if !ok {
		return MetricsWindow{}, fmt.Errorf("%w: %q (supported: 5m, 15m, 1h)", ErrUnsupportedWindow, window)
	}
	if refTime.IsZero() {
		return MetricsWindow{}, ErrInvalidReferenceTime
	}

	start := refTime.Add(-duration)
	selected := make([]MetricSample, 0, len(samples))
	for _, sample := range samples {
		if sample.Timestamp.After(start) && !sample.Timestamp.After(refTime) {
			selected = append(selected, sample)
		}
	}
	if len(selected) == 0 {
		return MetricsWindow{}, fmt.Errorf("%w: %s", ErrNoSamplesInWindow, window)
	}

	// Sorting makes the half-window trend calculation deterministic even when a
	// fixture or provider returns samples in a different order.
	sort.SliceStable(selected, func(i, j int) bool {
		return selected[i].Timestamp.Before(selected[j].Timestamp)
	})

	result := MetricsWindow{
		P95LatencyMS:           selected[0].P95LatencyMS,
		P99LatencyMS:           selected[0].P99LatencyMS,
		ConnectionPoolUsagePct: selected[0].ConnectionPoolUsagePct,
		ConnectionWaiters:      selected[0].ConnectionWaiters,
	}
	var qpsTotal, errorRateTotal float64
	// The midpoint belongs to the first half; the second half is strictly after it.
	midpoint := start.Add(duration / 2)
	var earlyWaiters, lateWaiters int64
	var earlyCount, lateCount int

	for _, sample := range selected {
		qpsTotal += sample.QPS
		errorRateTotal += sample.ErrorRate5xx
		if sample.P95LatencyMS > result.P95LatencyMS {
			result.P95LatencyMS = sample.P95LatencyMS
		}
		if sample.P99LatencyMS > result.P99LatencyMS {
			result.P99LatencyMS = sample.P99LatencyMS
		}
		if sample.ConnectionPoolUsagePct > result.ConnectionPoolUsagePct {
			result.ConnectionPoolUsagePct = sample.ConnectionPoolUsagePct
		}
		if sample.ConnectionWaiters > result.ConnectionWaiters {
			result.ConnectionWaiters = sample.ConnectionWaiters
		}
		if !sample.Timestamp.After(midpoint) {
			earlyWaiters += int64(sample.ConnectionWaiters)
			earlyCount++
		} else {
			lateWaiters += int64(sample.ConnectionWaiters)
			lateCount++
		}
	}

	count := float64(len(selected))
	result.QPS = qpsTotal / count
	result.ErrorRate5xx = errorRateTotal / count
	signalNames := make(map[string]struct{})
	for _, sample := range selected {
		for name := range sample.Signals {
			signalNames[name] = struct{}{}
		}
	}
	if len(signalNames) > 0 {
		orderedNames := make([]string, 0, len(signalNames))
		for name := range signalNames {
			orderedNames = append(orderedNames, name)
		}
		sort.Strings(orderedNames)
		result.Signals = make(map[string]float64, len(orderedNames))
		for _, name := range orderedNames {
			var total float64
			var samplesWithSignal int
			for _, sample := range selected {
				if value, ok := sample.Signals[name]; ok {
					total += value
					samplesWithSignal++
				}
			}
			result.Signals[name] = total / float64(samplesWithSignal)
		}
	}
	if earlyCount > 0 && lateCount > 0 {
		earlyMean := float64(earlyWaiters) / float64(earlyCount)
		lateMean := float64(lateWaiters) / float64(lateCount)
		switch {
		case lateMean > earlyMean:
			result.ConnectionWaitQueueTrend = "rising"
		case lateMean < earlyMean:
			result.ConnectionWaitQueueTrend = "recovering"
		default:
			result.ConnectionWaitQueueTrend = "stable"
		}
	}
	return result, nil
}

func supportedWindow(window string) (time.Duration, bool) {
	switch window {
	case "5m":
		return 5 * time.Minute, true
	case "15m":
		return 15 * time.Minute, true
	case "1h":
		return time.Hour, true
	default:
		return 0, false
	}
}
