---
doc_key: gateway-error-codes
version: 1
title: Gateway Error Code Reference
service: gateway-api
doc_type: error_code
access_scope: shared
status: active
source: internal-error-catalog
---

## HTTP 504

A 504 indicates a gateway upstream timeout: the gateway did not receive a timely response from an upstream dependency. It identifies a request symptom, not a root cause. Check current upstream latency, timeout logs, and release history before assigning a cause.

## HTTP 502

A 502 indicates an invalid upstream response. Correlate gateway logs with the downstream service's response status and deployment state.

## Interpretation limits

Error codes do not prove whether a dependency, network path, or recent release caused the failure. Use current observations and preserve their source and time window.
