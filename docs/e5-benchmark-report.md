# OpsDesk v0.4 多实例调度压测与容量报告（E5）

本报告记录 OpsDesk v0.4 在启用多实例 Outbox 抢占（`FOR UPDATE SKIP LOCKED` + 发布租约与令牌栅栏）与多实例 Job Consumer 并发消费后，针对 1、2、4 个独立 Worker 实例的真实本地压测结果与瓶颈分析。

> **测试范围声明**：本次压测复用真实 PostgreSQL 18.7（独立隔离 schema）、真实 RabbitMQ 4.4.2（专属队列、Publisher Confirm、Manual Ack）以及生产 `OutboxPublisher` / `JobConsumer` 代码，执行器使用固定 `200ms` 模拟延迟（不含真实外部 LLM 推理与网络抖动），用于验证多实例并发调度吞吐、排队延迟及零重复有效执行，不代表真实外部模型 API 的吞吐上限。

---

## 一、压测环境与复现命令

| 项目 | 配置 |
|---|---|
| 压测日期 | `2026-12-27` |
| CPU / `GOMAXPROCS` | `14` 核 / `14` |
| 依赖组件 | PostgreSQL `18.7` + RabbitMQ `4.4.2`（Docker Compose 本机运行） |
| 负载规模 | 每组一次性提交 `60` 个异步诊断任务（突发队列模型） |
| 单任务模拟耗时 | `200ms` 固定延迟 |
| 单实例并发 / Prefetch | `concurrency = 2`（随实例数扩展总并发：`2 / 4 / 8`） |

复现命令：

```sh
set -a; . ./.env; set +a
go run ./cmd/bench -workers=1 -concurrency=2 -jobs=60 -delay=200ms
go run ./cmd/bench -workers=2 -concurrency=2 -jobs=60 -delay=200ms
go run ./cmd/bench -workers=4 -concurrency=2 -jobs=60 -delay=200ms
```

---

## 二、1 / 2 / 4 Worker 实测结果对照

| Worker 实例数 | 总并发上限 | 成功 / 失败 / 在途 | 重复有效执行 | 总耗时 | 实测吞吐 | 理论上限（`cap / 0.2s`） | 扩展效率 | P50 延迟 | P95 延迟 |
|---:|---:|---|---:|---:|---:|---:|---:|---:|---:|
| `1` | `2` | `60 / 0 / 0` | `0` | `6,410.3ms` | **`9.36 jobs/s`** | `10.0 jobs/s` | `93.6%` | `3,212.6ms` | `5,977.9ms` |
| `2` | `4` | `60 / 0 / 0` | `0` | `3,369.8ms` | **`17.81 jobs/s`**（`1.90×`） | `20.0 jobs/s` | `89.0%` | `1,779.8ms` | `3,106.4ms` |
| `4` | `8` | `60 / 0 / 0` | `0` | `1,909.5ms` | **`31.42 jobs/s`**（`3.36×`） | `40.0 jobs/s` | `78.6%` | `974.8ms` | `1,689.8ms` |

---

## 三、瓶颈与容量分析

1. **正确性验证（零重复有效执行）**：
   - 在 `1 / 2 / 4` 个独立 `OutboxPublisher` + `JobConsumer` 同时竞争 `outbox_events` 与 `diagnosis_jobs` 时，三组共 `180` 个任务全部 `SUCCEEDED`，`failed = 0`、`still_in_flight = 0`、`duplicate_effective_executions = 0`，验证了 `FOR UPDATE SKIP LOCKED` + `publish_token` 与 `status/attempt` 原子抢占在并发扩容下的数据一致性。
2. **吞吐扩展与延迟压降**：
   - 实例从 `1 → 4`（总并发 `2 → 8`）后，实测吞吐从 `9.36 → 31.42 jobs/s`（`3.36×`），P95 端到端排队+执行延迟从 `5.98s` 降至 `1.69s`（下降 `71.7%`）。
3. **为什么 4 Worker 效率从 93.6% 略降至 78.6%？**
   - **尾批半满效应（Tail Batching）**：`60` 条任务对 `8` 并发需要 `ceil(60/8) = 8` 个波次，但第 8 波只有 `4` 条任务（`60 mod 8 = 4`），仅尾波次就拉低理论峰值约 `6.25%`（理想满载最短耗时 `8 × 200ms = 1,600ms`）；
   - **固定启动与调度开销占比上升**：Outbox 首轮 `SKIP LOCKED` 批量抢占、RabbitMQ Publisher Confirm 往返以及 PG 状态回写共约 `250~300ms` 固定开销，在 `6.41s` 中仅占 `~4%`，但在 `1.91s` 中占比上升至 `~16%`；
   - **真实模型场景下的容量建议**：接入真实 LLM（单任务 `5~9s`、外部供应商有 RPM/TPM 限流）时，系统瓶颈会从本地 PG/MQ 转向外部 LLM 配额；生产部署需按 `总在途上限 = workers × concurrency` 结合 Redis 全局限流共同做背压控制，而不是无限堆高 Worker 数。
