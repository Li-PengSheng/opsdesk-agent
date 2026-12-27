---
doc_key: order-504-runbook
version: 1
title: Order Service 504 Runbook (Legacy)
service: order-service
doc_type: runbook
access_scope: order
status: deprecated
source: internal-runbook
---

## Initial triage

Check the gateway error rate, request latency, and order-service health before changing traffic. Correlate representative 504 request IDs with the service logs.

## Database connectivity

Review database connection errors and pool wait timeouts. If the database is reachable, capture the current pool usage and waiting request count for the incident record.

## Escalation

This legacy procedure does not include release-aware checks. Confirm the deployed version with the service owner before applying any mitigation.
