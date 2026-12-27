---
doc_key: order-504-runbook
version: 2
title: Order Service 504 Runbook
service: order-service
doc_type: runbook
access_scope: order
status: active
source: internal-runbook
---

## 故障定位

先比较 gateway-api 的 5xx 与 order-service 的延迟，再按请求时间关联下游日志。查询结果必须来自当前任务允许访问的服务。

### 升级后 504 排查

Compare the affected instances with the previous stable release. Inspect rollout timestamps, request 超时 (timeout) counts, and whether 504 errors cluster on new instances before attributing the regression to the release. For 订单服务升级后报 504, compare the new rollout with the previous stable release.

### 数据库连接池检查

Compare 连接池 (connection-pool) usage and waiters over short and long windows. A high pool watermark together with rising waiters supports a pool-saturation hypothesis; a runbook alone is not evidence of a live incident.

## 人工处置边界

保存时间窗口、服务版本和引用的观测步骤。任何流量切换、回滚或数据库变更都必须由值班人员审批并执行。
