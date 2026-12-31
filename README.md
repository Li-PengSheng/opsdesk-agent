# OpsDesk

面向企业内部服务故障处理场景的 AI 智能工单与异步故障诊断平台（Go + PostgreSQL + Redis + RabbitMQ）。

- 现行开发规格：[docs/SPEC.md](docs/SPEC.md)
- 架构与设计地图：[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- 交互式架构演示：[docs/playground.html](docs/playground.html)
- 后续迭代计划与进度记录：[docs/ROADMAP.md](docs/ROADMAP.md)
- 实测与评测报告：[真实模型验证（A5）](docs/real-model-verification.md) · [B4/B5 动态轨迹与对照](docs/b5-fixed-vs-agent-comparison.md) · [C6 15 例评测报告](docs/c6-eval-report.md) · [E5 多实例压测报告](docs/e5-benchmark-report.md)

当前实现基线：`v0.4.0`（仓库已有 Tag `v0.1.1`、`v0.2.0`、`v0.4.0`；BUG-01～04 为 `v0.4.0` 之后的收尾修复，未创建新的 Git Tag；阶段 F 尚未开发）。版本演进与历史基线以 [docs/SPEC.md](docs/SPEC.md) 和 [docs/ROADMAP.md](docs/ROADMAP.md) 为准。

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
  - **工具集合与装配边界**：实现核心 3 工具（`get_ticket`、`query_service_metrics`、`get_runbook`）+ 场景调查 3 工具（`get_service_dependencies`、`query_service_logs`、`get_recent_deployments`），基于 `TaskScope` 实现“用户授权 ∩ 2 跳可达依赖 + 工具级策略”前置拦截（共享数据库仅允许聚合指标与手册）。默认 Worker 只注册核心 3 工具；完整 6 工具由 Scenario/Eval 的 `NewScenarioRegistry` 装配，`search_knowledge` 为独立授权辅助工具（未装配到默认 Worker）。
  - **预算、重复保护与上下文工程**：每轮最多 10 次工具调用、10 次模型请求、单次 LLM 15s / Tool 5s 超时、满工具预算收敛；默认输出 Token 预算为 `2048`，Worker、Eval Agent 与 Fixed Workflow 共用同一默认来源（显式正数仍可覆盖）；拦截相同工具与规范化参数重复调用（超时保留 1 次有界重试）；日志聚合去重 + `16 KiB` 输入预算裁剪（保 `facts` 与 `tool_call_id` 配对完整）。
  - **结构化事实引用与 v0.2 报告协议**：成功工具输出自动提取 `facts` 并绑定 `job/attempt/step/fact_id` 四元组回填原值；v0.2 引用有 Facts 的步骤必须提交有效 `fact_id`，索引异常不降级为自由文本兼容；支持 `report_version`、`diagnosis_status`（`SUPPORTED` / `SUSPECTED` / `INCONCLUSIVE` / `NO_ANOMALY`）与 `cause_code`；`NO_ANOMALY` 还要求不存在未恢复的当前观测查询失败。历史 v0.1 五字段报告保持既有兼容，历史终态报告不可变。
  - **全链路轻量追踪与脱敏审计**：`job_steps` + `job_llm_calls` 均经租约栅栏写入，按共享 `event_seq` 重建模型与工具交替时间线；合法输入规范化、非法输入脱敏记录类别与字节数、未知工具名归一为 `unknown_tool`、工单与日志凭证自动脱敏。
- **离线评测体系（`internal/eval` + `cmd/eval`）**：15 例版本化场景（`dev` 10 + `holdout` 5，运行时与标准答案物理隔离），量化对比固定流程 vs 自主决策 Agent（历史 C6 归档模型为 `deepseek-flash`，R2 严格根因准确率 Agent `66.7%` vs Fixed `22.2%`，详见 [docs/c6-eval-report.md](docs/c6-eval-report.md)；样本仅 15 个合成案例，且历史 R2 两组输出预算不一致，不能外推为线上准确率或已统一预算复测）。
- **运维知识库与授权检索（v0.3）**：
  - 版本化入库：`knowledge_documents`（`uk_knowledge_doc_one_active` 部分唯一索引保证单活跃版本）+ `knowledge_chunks`，支持 `cmd/ingest` 幂等入库、SHA-256 变更判定与版本激活/回滚。
  - 授权检索与工具契约：基于 PostgreSQL 原生 `pg_trgm` GIN 索引在 SQL 层前置过滤 `status='active'`、`access_scope` 与服务范围（基线 `Recall@3=1.000`、`MRR=0.938`）；`search_knowledge` 工具默认 fail-closed 拦截越权并把结果标记为非观测证据 `untrusted_knowledge: true`，`knowledge_chunk` 不属于当前观测事实。该工具已有独立 PostgreSQL 集成验收记录，但默认 Worker 因缺少可信用户知识 `access_scope` 授权来源而保持未装配，不能从工单服务名、正文或模型参数推导访问权限；这不代表默认 Worker 已完成端到端知识检索。
- **多实例并发验证与压测（v0.4）**：基于真实 PostgreSQL + RabbitMQ 的故障注入与多实例验收测试（重复投递单次抢占、多 Reaper 单次恢复、Outbox 租约接管、优雅停机收敛与超时重投）。`cmd/bench` 在单个 Go 进程内运行 1/2/4 组逻辑 Worker（每组包含 Publisher 与 Consumer 协程，共享隔离 schema 的连接池），使用真实 PostgreSQL/RabbitMQ 与固定 `200ms` 模拟执行器，历史实测吞吐 `9.36 -> 17.81 -> 31.42 jobs/s`、本次测试范围内 `0` 重复有效执行（详见 [docs/e5-benchmark-report.md](docs/e5-benchmark-report.md)；该结果不代表多主机部署或真实模型推理吞吐，也不提供外部 API Exactly Once 保证）。
- **Redis 缓存与分级降级**：终态报告 1h Cache-Aside（先查 PG 校验归属与 `SUCCEEDED`）、Lua 原子固定窗口限流；Redis 故障时普通接口降级单机内存限流、报告回源 PG、`POST diagnose` fail-closed 返回 `503`。

## 运行路径与能力边界

| 路径 | 入口 | 工具 / 数据来源 | 关键依赖 | 说明 |
|---|---|---|---|---|
| 默认 Worker | `cmd/worker` | 核心 3 工具（`get_ticket`、`query_service_metrics`、`get_runbook`）；指标与手册为内置 fixture；LLM 支持默认 `mock` 与已实现的 `openai` 客户端 | 真实 PostgreSQL、RabbitMQ；API/Redis 构成完整服务链路 | 使用真实异步任务链路；默认 DemoMock 仍走历史五字段报告；未装配完整 6 工具场景调查或 `search_knowledge` |
| Scenario / Eval | `cmd/eval`、`internal/agent` 的 scenario 测试入口 | 通过 `NewScenarioRegistry` 注册 6 个只读工具；观测来自合成 `Scenario`；真实模型可选用 `-llm=openai`，默认 `mock` 只返回固定通用报告 | 评测本身不要求 PostgreSQL/RabbitMQ；真实模型需配置 `LLM_*` | 运行 fixed baseline 与动态 Agent；多服务拓扑受 `TaskScope` 授权约束；`mock` 只验证跑分链路，不代表模型质量 |
| 知识库 / `search_knowledge` | `cmd/ingest`、`internal/repo/knowledge.go`、`internal/agent/knowledge_tool.go` 及 PostgreSQL 集成测试 | 版本化 Markdown 文档与章节分块；`pg_trgm` 检索与授权过滤；`knowledge_chunk` 辅助事实 | PostgreSQL（集成验收需要 `pg_trgm`） | 独立入库/检索/工具验收已完成；默认 Worker 缺少可信用户知识 scope 来源，保持 fail-closed 不装配 |
| Bench | `cmd/bench` | 生产 `OutboxPublisher` / `JobConsumer` 核心实现 + 固定 `200ms` 模拟执行器 | 真实 PostgreSQL 隔离 schema 与 RabbitMQ 独立队列 | 单个 Go 进程内创建多组逻辑 Worker 协程并共享连接池；不调用 Agent Loop/真实 LLM，不代表多主机或多 OS 进程生产部署 |

## REST API 契约（9 个核心接口）

所有 `/api/v1/*` 接口需携带 Header `X-API-Key: <key>`；`GET /healthz` 用于公开存活检查；`GET /api/v1/whoami` 为辅助身份查询接口（同样位于鉴权与默认限流组内）。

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
- `go run ./cmd/ingest testdata/knowledge`：将 Markdown 运维知识库按标题分块并幂等入库；`go run ./cmd/ingest rollback <doc_key> <version>` 显式激活历史版本。
- `go run ./cmd/bench -workers=4 -concurrency=2 -jobs=60 -delay=200ms`：在隔离 PG schema 与独立队列中运行多实例吞吐与执行去重压测。
- `make migrate` / `make rollback`：应用或回退一次数据库迁移。
- `make up` / `make down`：启动或停止依赖容器（保留数据卷）。

## CI 与交付

向 `main` 推送、提交 PR 或手动触发 GitHub Actions 时，流水线执行 `go mod tidy -diff`、`go mod verify`、`gofmt` 检查、`make check`、依赖容器健康检查、迁移与回滚重放验证以及 `make acceptance` 核心验收测试；`main` 验证通过后打包并上传 Linux amd64 迁移产物和 SHA-256 校验文件。
