package service

import (
	"context"
	"log/slog"
	"time"

	"opsdesk-agent/internal/repo"
)

// LeaseReaper periodically recovers jobs left RUNNING after a worker lost its lease.
type LeaseReaper struct {
	jobs         *repo.JobRepo
	pollInterval time.Duration
	batchSize    int
}

// NewLeaseReaper returns a reaper using the SPEC polling interval and bounded batch size.
func NewLeaseReaper(jobs *repo.JobRepo) *LeaseReaper {
	return &LeaseReaper{
		jobs:         jobs,
		pollInterval: 15 * time.Second,
		batchSize:    50,
	}
}

func leaseRetryDelay(attempt int32) time.Duration {
	if attempt <= 1 {
		return 5 * time.Second
	}
	return 30 * time.Second
}

// ReapOnce scans and conditionally recovers one bounded batch; stale snapshots are harmless no-ops.
func (r *LeaseReaper) ReapOnce(ctx context.Context) error {
	jobs, err := r.jobs.ListExpiredRunningJobs(ctx, r.batchSize)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if _, err := r.jobs.ReapExpiredJob(ctx, job, leaseRetryDelay(job.Attempt)); err != nil {
			return err
		}
	}
	return nil
}

// Run immediately reaps once, then polls until cancellation; transient database errors are logged and retried.
func (r *LeaseReaper) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.pollInterval)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return nil
		}
		if err := r.ReapOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			slog.Error("lease reaper tick failed", "err", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return nil
		}
	}
}
