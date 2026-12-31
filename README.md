# OpsDesk

面向企业内部服务故障处理场景的 AI 智能工单与异步故障诊断平台（Go + PostgreSQL + Redis + RabbitMQ）。

- 现行开发规格：[docs/SPEC.md](docs/SPEC.md)
- 架构与设计地图：[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- 交互式架构演示：[docs/playground.html](docs/playground.html)
- 后续迭代计划与进度记录：[docs/ROADMAP.md](docs/ROADMAP.md)
- 实测与评测报告：[真实模型验证（A5）](docs/real-model-verification.md) · [B4/B5 动态轨迹与对照](docs/b5-fixed-vs-agent-comparison.md) · [C6 15 例评测报告](docs/c6-eval-report.md) · [E5 多实例压测报告](docs/e5-benchmark-report.md)

## 已实现能力（v0.4.0）

- **单仓双进程架构与工具集**：`cmd/api`（Gin REST API）+ `cmd/worker`（Outbox Publisher、Job Consumer、Lease Reaper 三个常驻协程）+ 离线/验证入口 `cmd/eval`（15 例评测）、`cmd/ingest`（运维知识库入库与回滚）、`cmd/bench`（多实例吞吐压测）。
- **鉴权与越权防护**：`X-API-Key` 按 SHA-256 查 `users` 映射 `user_id`；所有单资源查询与修改（含 `/steps`、`/trace` 与已缓存报告）强制归属校验，跨用户访问统一返回 `404`。
- **工单 CRUD 与状态机**：原生 `pgx/v5` SQL，联合索引分页（`created_at DESC, id DESC`），`PATCH` 严格限制 `OPEN(0) -> IN_PROGRESS(1) -> RESOLVED(2)` 或同状态重放。
- **幂等提交 + Transactional Outbox**：以 `uk_jobs_user_idem (user_id, idempotency_key)` 唯一约束仲裁并发，同事务锁定并快照工单、创建任务与 Outbox 事件；已关闭工单禁止新建但允许同请求幂等重放。
- **多实例可靠异步执行与优雅停机（v0.4）**：
  - Outbox Publisher：支持多实例并发，`FOR UPDATE SKIP LOCKED` 短事务批量认领至 `PUBLISHING(2)` 并签发 `publish_token` + `lease_until`，事务外以 `mandatory + persistent + Publisher Confirm` 发布，令牌栅栏更新 `SENT(1)` 或持续指数退避（上限 60s），断连自动恢复。
  - Job Consumer：有限 prefetch、manual ack、基于 `status + attempt` 的原子抢占、45s 执行超时与 60s 租约、`run_token + lease_until` 栅栏回写、可重试 LLM 错误延迟重试（5s / 30s）；停机时先 `basic.cancel` 停止接新并等待在途任务优雅收敛（默认 10s），超时后取消会话并交由 MQ 重投或租约恢复接管。
  - Lease Reaper：每 15s 扫描过期租约任务，条件重置并补发 Outbox，达到上限标记 `FAILED`；多实例并发扫描下每轮仅产生一次有效恢复。
- **Go 原生 Agent Runtime 与只读工具（v0.2）**：
  - **6 个只读工具**：核心 3 工具（`get_ticket`、`query_service_metrics`、`get_runbook`）+ 场景调查 3 工具（`get_service_dependencies`、`query_service_logs`、`get_recent_deployments`），基于 `TaskScope` 实现“用户授权 ∩ 2 跳可达依赖 + 工具级策略”前置拦截（共享数据库仅允许聚合指标与手册）。
  - **预算、重复保护与上下文工程**：每轮最多 10 次工具调用、10 次模型请求、单次 LLM 15s / Tool 5s 超时、满工具预算收敛；拦截相同工具与规范化参数重复调用（超时保留 1 次有界重试）；日志聚合去重 + `16 KiB` 输入预算裁剪（保 `facts` 与 `tool_call_id` 配对完整）。
  - **结构化事实引用与 v0.2 报告协议**：成功工具输出自动提取 `facts` 并绑定 `job/attempt/step/fact_id` 四元组回填原值，禁止伪造/跨步/失败步骤引用；支持 `report_version`、`diagnosis_status`（`SUPPORTED` / `SUSPECTED` / `INCONCLUSIVE` / `NO_ANOMALY`）与 `cause_code`，历史 v0.1 终态报告保持不可变兼容。
  - **全链路轻量追踪与脱敏审计**：`job_steps` + `job_llm_calls` 均经租约栅栏写入，按共享 `event_seq` 重建模型与工具交替时间线；合法输入规范化、非法输入脱敏记录类别与字节数、未知工具名归一为 `unknown_tool`、工单与日志凭证自动脱敏。
- **离线评测体系（`internal/eval` + `cmd/eval`）**：15 例版本化场景（`dev` 10 + `holdout` 5，运行时与标准答案物理隔离），量化对比固定流程 vs 自主决策 Agent（历史 C6 归档模型为 `deepseek-flash`，R2 严格根因准确率 Agent `66.7%` vs Fixed `22.2%`，详见 [docs/c6-eval-report.md](docs/c6-eval-report.md)；样本仅 15 个合成案例，且历史 R2 两组输出预算不一致，不能外推为线上准确率或已统一预算复测）。
- **运维知识库与授权检索（v0.3）**：
  - 版本化入库：`knowledge_documents`（`uk_knowledge_doc_one_active` 部分唯一索引保证单活跃版本）+ `knowledge_chunks`，支持 `cmd/ingest` 幂等入库、SHA-256 变更判定与版本激活/回滚。
  - 授权检索与工具契约：基于 PostgreSQL 原生 `pg_trgm` GIN 索引在 SQL 层前置过滤 `status='active'`、`access_scope` 与服务范围（基线 `Recall@3=1.000`、`MRR=0.938`）；`search_knowledge` 工具默认 fail-closed 拦截越权并把结果标记为非观测证据 `untrusted_knowledge: true`（`cmd/worker` 暂未装配，待引入可信用户 scope 授权表后再接入）。
- **多实例并发验证与压测（v0.4）**：基于真实 PostgreSQL + RabbitMQ 的故障注入与多实例验收测试（重复投递单次抢占、多 Reaper 单次恢复、Outbox 租约接管、优雅停机收敛与超时重投），并在 1/2/4 Worker 下实测吞吐 `9.36 -> 17.81 -> 31.42 jobs/s`、`0` 重复有效执行（详见 [docs/e5-benchmark-report.md](docs/e5-benchmark-report.md)）。
- **Redis 缓存与分级降级**：终态报告 1h Cache-Aside（先查 PG 校验归属与 `SUCCEEDED`）、Lua 原子固定窗口限流；Redis 故障时普通接口降级单机内存限流、报告回源 PG、`POST diagnose` fail-closed 返回 `503`。

## REST API 契约（9 个核心接口）

所有 `/api/v1/*` 接口需携带 Header `X-API-Key: <key>`；`GET /healthz` 用于存活检查。

| 方法 | 路径 | 说明 |
|---|---|---|
| `POST` | `/api/v1/tickets` | 创建工单（`201`） |
| `GET` | `/api/v1/tickets` | 当前用户工单分页列表（`status`、`limit`、`offset`） |
| `GET` | `/api/v1/tickets/:id` | 获取工单详情 |
| `PATCH` | `/api/v1/tickets/:id` | 更新工单状态（如人工确认关闭 `status=2`） |
| `POST` | `/api/v1/tickets/:id/diagnose` | 发起异步诊断（必传 `Idempotency-Key`），返回 `202` |
| `GET` | `/api/v1/jobs/:id` | 查询任务状态（`0:PENDING` `1:RUNNING` `2:SUCCEEDED` `3:FAILED`） |
| `GET` | `/api/v1/jobs/:id/steps` | 查询 Agent 工具调用审计步骤 |
| `GET` | `/api/v1/jobs/:id/trace` | 查询按 `attempt_no` / `event_seq` 重建的模型与工具统一时间线 |
| `GET` | `/api/v1/jobs/:id/report` | 获取最终诊断报告（未成功返回 `409`） |

## 快速开始

需要 Go `1.27.5`、Docker Compose 插件、Make 和 OpenSSL。所有容器端口默认绑定 `127.0.0.1`（PG `5432`、Redis `6379`、RabbitMQ `5672` / 管理界面 `15672`）。

```sh
# 1. 初始化 .env、启动 PG/Redis/RabbitMQ 并执行数据库迁移
make init

# 2. 写入两个本地测试用户（alice / bob，密钥存储在 .env，库中仅存 SHA-256 哈希）
make seed

# 3. 分别在两个终端启动 API 和 Worker（默认 LLM_MODE=mock 离线演示模式）
make api
make worker
```

发起一次端到端诊断示例：

```sh
set -a; . ./.env; set +a

# 创建工单
curl -s -X POST http://127.0.0.1:8080/api/v1/tickets \
  -H "X-API-Key: ${SEED_API_KEY_ALICE}" -H 'Content-Type: application/json' \
  -d '{"title":"worker oom","description":"gpu memory full","service_name":"inference-worker","priority":1}'

# 触发异步诊断（将 <TICKET_ID> 替换为上一步返回的 id）
curl -s -X POST http://127.0.0.1:8080/api/v1/tickets/<TICKET_ID>/diagnose \
  -H "X-API-Key: ${SEED_API_KEY_ALICE}" \
  -H "Idempotency-Key: demo-001"

# 等待 2-3 秒后查询状态、审计步骤和诊断报告（将 <JOB_ID> 替换为上一步返回的 id）
curl -s http://127.0.0.1:8080/api/v1/jobs/<JOB_ID> -H "X-API-Key: ${SEED_API_KEY_ALICE}"
curl -s http://127.0.0.1:8080/api/v1/jobs/<JOB_ID>/steps -H "X-API-Key: ${SEED_API_KEY_ALICE}"
curl -s http://127.0.0.1:8080/api/v1/jobs/<JOB_ID>/report -H "X-API-Key: ${SEED_API_KEY_ALICE}"
```

### 切换真实 OpenAI 兼容模型（可选）

在本地 `.env`（已忽略，切勿提交）中配置以下变量后重启 `make worker`：

```sh
LLM_MODE=openai
LLM_BASE_URL=https://<your-openai-compatible-endpoint>/v1
LLM_API_KEY=<your-api-key>
LLM_MODEL=<model-name>
```

## 开发与测试命令

- `make check`：运行单元测试、`go test -race ./...` 和 `go vet ./...`。
- `make integration`：在独立事务 schema 中验证 `000001`～`000005` 五份迁移建表（8 张表、含 `pg_trgm` 与 `outbox_events` 租约列/索引）、关键列检查与完整回滚。
- `make acceptance`：运行带 `-race` 的全套端到端验收测试（幂等与冲突、MQ 重复/旧消息防护、多实例单次抢占与多 Reaper 恢复、Outbox `SKIP LOCKED` 租约与故障恢复、优雅停机收敛与超时重投、旧报告缓存字节一致、跨用户越权拦截、MQ/Redis 故障降级、租约失效拒写 `job_llm_calls`、LLM 超时自动重试、`search_knowledge` 授权与版本过滤；需依赖容器已启动）。
- `go run ./cmd/eval -mode=fixed|agent -split=dev|holdout|all -llm=mock|openai`：运行 15 例离线评测并输出脱敏明细与汇总 JSON。
- `go run ./cmd/ingest -dir=testdata/knowledge`：将 Markdown 运维知识库按标题分块并幂等入库（支持 `-activate` / `-rollback` 版本切换）。
- `go run ./cmd/bench -workers=4 -concurrency=2 -jobs=60 -delay=200ms`：在隔离 PG schema 与独立队列中运行多实例吞吐与执行去重压测。
- `make migrate` / `make rollback`：应用或回退一次数据库迁移。
- `make up` / `make down`：启动或停止依赖容器（保留数据卷）。

## CI 与交付

向 `main` 推送、提交 PR 或手动触发 GitHub Actions 时，流水线执行模块与格式校验、`make check`、依赖容器健康检查、迁移与回滚重放验证以及 `make acceptance` 核心验收测试；`main` 验证通过后打包输出 Linux amd64 迁移产物和 SHA-256 校验文件。
