# OpsDesk

面向企业内部服务故障处理场景的 AI 智能工单与异步故障诊断平台（Go + PostgreSQL + Redis + RabbitMQ）。

- 现行开发规格：[docs/SPEC.md](docs/SPEC.md)
- 架构与设计地图：[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- 交互式架构演示：[docs/playground.html](docs/playground.html)
- 后续迭代计划（尚未实施）：[docs/ROADMAP.md](docs/ROADMAP.md)

## 已实现能力（v0.1.1）

- **单仓双进程架构**：`cmd/api`（Gin REST API）+ `cmd/worker`（Outbox Publisher、Job Consumer、Lease Reaper 三个常驻协程）。
- **鉴权与越权防护**：`X-API-Key` 按 SHA-256 查 `users` 映射 `user_id`；所有单资源查询与修改强制归属校验，跨用户访问（含已缓存报告）统一返回 `404`。
- **工单 CRUD 与状态机**：原生 `pgx/v5` SQL，联合索引分页（`created_at DESC, id DESC`），`PATCH` 严格限制 `OPEN(0) -> IN_PROGRESS(1) -> RESOLVED(2)` 或同状态重放。
- **幂等提交 + Transactional Outbox**：以 `uk_jobs_user_idem (user_id, idempotency_key)` 唯一约束仲裁并发，同事务锁定并快照工单、创建任务与 Outbox 事件；已关闭工单禁止新建但允许同请求幂等重放。
- **可靠异步执行与崩溃恢复**：
  - Outbox Publisher：单实例轮询、单 in-flight、`mandatory + persistent + Publisher Confirm`、失败持续指数退避（上限 60s）并支持断连自动恢复。
  - Job Consumer：有限 prefetch、manual ack、基于 `status + attempt` 的原子抢占、45s 执行超时与 60s 租约、`run_token + lease_until` 栅栏回写、可重试 LLM 错误延迟重试（5s / 30s）。
  - Lease Reaper：每 15s 扫描过期租约任务，条件重置并补发 Outbox，达到上限标记 `FAILED`。
- **Go 原生 Agent Loop 与只读工具（v0.1.1 已加固）**：
  - 3 个只读白名单工具：`get_ticket`（读固定快照、校验 `ticket_id` 并脱敏敏感凭证）、`query_service_metrics`（内置 `fixture` 数据集）、`get_runbook`（服务白名单映射）；指标与手册工具按可信工单快照绑定当前任务服务范围（fail-closed，在读取底层数据前拦截跨服务查询）。
  - 预算硬限制（最多 6 次工具调用、7 次模型请求、单次 LLM 15s / Tool 5s 超时）、租约栅栏写入 `job_steps` 审计表（合法输入规范化、非法输入仅记录错误类别与字节数、未知工具名归一为 `unknown_tool`）。
  - 结构化诊断报告强校验：禁止 `evidence` 引用失败步骤，严格区分 `needs_human_confirmation` 缺失/`null` 与显式 `false`/`true`。
  - 内置离线 `MockLLMClient`（用于工程验收测试）和标准 OpenAI 兼容 `OpenAIClient`（通过 `LLM_MODE=openai` 开启；已完成 `deepseek-chat` 典型故障、过载、证据不足与不可信工单 4 类场景的真实模型工具调用实测，脱敏记录见 [docs/real-model-verification.md](docs/real-model-verification.md)）。
- **Redis 缓存与分级降级**：终态报告 1h Cache-Aside（先查 PG 校验归属与 `SUCCEEDED`）、Lua 原子固定窗口限流；Redis 故障时普通接口降级单机内存限流、报告回源 PG、`POST diagnose` fail-closed 返回 `503`。

## REST API 契约（8 个核心接口）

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
- `make integration`：在独立事务 schema 中验证建表、表数检查与回滚。
- `make acceptance`：运行带 `-race` 的 6 项核心端到端验收测试（幂等与冲突、MQ 重复/旧消息防护、LLM 超时自动重试、Worker 崩溃租约恢复、跨用户越权拦截、MQ/Redis 故障降级；需依赖容器已启动）。
- `make migrate` / `make rollback`：应用或回退一次数据库迁移（回退初始版本会删除五张表及数据）。
- `make up` / `make down`：启动或停止依赖容器（保留数据卷）。

## CI 与交付

向 `main` 推送、提交 PR 或手动触发 GitHub Actions 时，流水线执行模块与格式校验、`make check`、依赖容器健康检查、迁移与回滚重放验证以及 `make acceptance` 核心验收测试；`main` 验证通过后打包输出 Linux amd64 迁移产物和 SHA-256 校验文件。
