---
doc_key: postgres-pool-postmortem
version: 1
title: Postgres Connection Pool Incident Review
service: postgres
doc_type: postmortem
access_scope: shared
status: active
source: internal-postmortem
---

## Impact

A connection-pool saturation event increased request wait time for dependent services. The incident review records the observed timeline and recovery actions without asserting that the same symptom always has the same cause.

## Contributing conditions

The pool wait queue grew while connection usage approached its configured limit. The timeline also recorded database 锁等待 (lock waits) alongside connection-pool wait timeouts. Alerting on both signals provided better context than a single utilization threshold.

## Follow-up

Review pool sizing against measured concurrency and retain a time-bounded dashboard for future comparisons.
