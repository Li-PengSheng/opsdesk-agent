---
doc_key: inference-gpu-runbook
version: 1
title: Inference GPU Saturation Runbook
service: inference-worker
doc_type: runbook
access_scope: shared
status: active
source: internal-runbook
---

## GPU pressure triage

For inference-worker, compare GPU memory utilization with inference queue depth and request latency over the same interval. GPU OOM errors and high utilization are distinct observations; utilization alone does not establish that requests are failing.

### Instance-level comparison

Check whether queue delay and out-of-memory errors are concentrated on a subset of workers. Compare affected instances with healthy peers before escalating.

## Recovery guidance

Capture current metrics and logs for the incident record. Scaling or restarting workers is an operational action and requires human approval.
