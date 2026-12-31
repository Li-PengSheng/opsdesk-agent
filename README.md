# OpsDesk

OpsDesk 是一个用 Go 编写的工单与异步故障诊断项目：用户通过 HTTP 提交运维工单，服务端将诊断任务写入 PostgreSQL 与 Transactional Outbox，经 RabbitMQ 投递给 Worker；Worker 中的只读 Agent 在受控范围内调用查询工具，记录每一步审计与模型调用，并生成带 `fact_id` 证据引用的严格 v0.2 JSON 报告与时间线。当前工具数据来自合成观测（内置 fixture 或服务端配置的场景），支持离线 Mock 与 OpenAI 兼容模型，不连接真实生产监控。

- React 诊断工作台位于 `web/`：先启动 API 和 Worker，再在 `web/` 运行 `npm ci && npm run dev`，打开 http://127.0.0.1:5173，输入本地测试用户 API Key 即可在浏览器中创建工单、提交诊断、查看 Trace 并点击报告证据回到对应事实。切换观测模式前先停止原 Worker，避免混用队列。
- 开发规格：[docs/SPEC.md](docs/SPEC.md)
- 架构与设计决策：[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- 后续计划与历史记录：[docs/ROADMAP.md](docs/ROADMAP.md)
- 交互式原理演示：[docs/playground.html](docs/playground.html)

## 系统架构

```mermaid
flowchart LR
    U[React Web / curl] -->|X-API-Key| API[cmd/api HTTP API]
    API -->|用户/工单/任务/Outbox| PG[(PostgreSQL 18.7)]
    API --> RD[(Redis 限流/报告缓存)]
    PG -->|SKIP LOCKED 认领 Outbox| PUB[OutboxPublisher]
    PUB -->|Publisher Confirm| MQ[RabbitMQ]
    MQ -->|Manual Ack| CON[JobConsumer]
    CON --> WORKER[Worker + internal/worker.Executor]
    WORKER --> AGENT[Agent Runtime<br/>Loop / Registry / StepRecorder]
    AGENT --> TOOLS[只读工具<br/>fixture 3 工具 / scenario 6 工具]
    TOOLS -->|合成观测| AGENT
    AGENT -->|步骤/模型调用/报告| PG
    PG --> API
    EVAL[cmd/eval Fixed/Agent 15 例] -.-> SC[合成 Scenario 与独立评分]
    KB[internal/knowledge<br/>pg_trgm 检索] -.->|独立模块，未接入 Worker| AGENT
```

## 核心设计

- **幂等提交与事务 Outbox**：`(user_id, idempotency_key)` 唯一约束仲裁并发提交；锁用户工单并保存不可变快照，任务、Outbox 事件与状态更新在同一 PostgreSQL 事务提交。Publisher 在事务外发布并在 Confirm 后按 `publish_token` 栅栏更新状态，投递语义为 at-least-once。
- **多实例抢占、租约与恢复**：Outbox 使用 `FOR UPDATE SKIP LOCKED` 加发布租约；Consumer 以 `status + attempt` 原子抢占并持有 `run_token + lease_until`，步骤、模型调用、完成/失败/重试写入均受同一栅栏保护。租约过期由 Reaper 恢复；MQ 连接整体失败时只重试当前事件并批量释放未尝试事件，避免逐条重复拨号；Consumer 停机先停止投递，再在宽限期内 drain。
- **受控工具与预算**：只读白名单工具按任务范围绑定服务；`TaskScope` 取“授权服务 ∩ 2 跳拓扑可达服务”，共享数据源仅允许聚合指标与手册查询。每轮最多 10 次工具/10 次模型请求、45s 总超时、16 KiB 工具输出与上下文预算；非法参数、未知工具和重复调用有固定错误脱敏与审计边界。
- **事实引用与严格报告**：成功工具输出由程序提取 `facts` 并注入固定 `fact_id`；模型只提交 `step_no + fact_id`，程序校验 `(job, attempt, step, fact)` 作用域、回填原始值与 `detail`。v0.2 报告强制 `report_version="v0.2"`、`diagnosis_status`、`cause_code` 与证据规则；失败步骤不可引用，`NO_ANOMALY` 不得忽略未恢复观测失败；历史已存旧报告只读兼容、不改写。
- **Fixed 与 Agent 对照**：两者共享工具执行、脱敏、事实附加、审计与报告校验（`internal/agent/execution.go`、`report.go`），仅调度方式不同；`cmd/eval` 用 15 个合成案例对比固定六步流程与动态 Agent，运行时不向模型暴露场景 ID 或评分答案。

## 快速开始

环境基线：Go `1.27.5`、PostgreSQL `18.7`、Redis `8.2`、RabbitMQ `4.4.2`（Docker Compose），以及 GNU Make、Bash、OpenSSL、`curl`、`jq`。默认端口均绑定 `127.0.0.1`。

```sh
# 仓库根目录执行：生成 .env（随机本地密钥）、启动依赖容器并迁移
make init
make seed
docker compose ps
```

终端 A 启动 API：

```sh
make api
```

终端 B 启动默认 fixture Mock Worker。注意 Makefile 的 `make worker` 会在内部重新 `source .env`，可能覆盖调用前设置的变量；为避免 `.env` 中的 `LLM_MODE=openai` 或其他模式被意外使用，直接先加载 `.env`、再显式覆盖为 Mock：

```sh
set -a; . ./.env; set +a
OBSERVATION_MODE=fixture LLM_MODE=mock go run ./cmd/worker
```

终端 C 启动 React 前端（Vite 将 `/api` 与 `/healthz` 代理到 `http://127.0.0.1:8080`；首次需 `npm ci`）：

```sh
cd web
npm ci
npm run dev
```

浏览器打开 http://127.0.0.1:5173 ，点击「连接 API Key」并输入 `.env` 中的 `SEED_API_KEY_ALICE` 或 `SEED_API_KEY_BOB`。密钥仅保存在当前页面内存，刷新后需重新输入；页面 URL 中的工单/任务 ID 会在重新连接后通过真实 API 恢复。

也可以继续用 curl 提交一条最小工单并查询报告（不会自动关闭工单）：

```sh
set -a; . ./.env; set +a
BASE="http://127.0.0.1:8080"
TICKET_ID=$(curl -sS -X POST "$BASE/api/v1/tickets" \
  -H "X-API-Key: $SEED_API_KEY_ALICE" -H 'Content-Type: application/json' \
  -d '{"title":"worker oom","description":"gpu memory full","service_name":"inference-worker","priority":1}' \
  | jq -er '.id')
JOB_ID=$(curl -sS -X POST "$BASE/api/v1/tickets/$TICKET_ID/diagnose" \
  -H "X-API-Key: $SEED_API_KEY_ALICE" -H "Idempotency-Key: $(openssl rand -hex 16)" \
  | jq -er '.id')
for _ in $(seq 1 30); do
  STATUS=$(curl -sS "$BASE/api/v1/jobs/$JOB_ID" -H "X-API-Key: $SEED_API_KEY_ALICE" | jq -er '.status')
  if [ "$STATUS" = 2 ] || [ "$STATUS" = 3 ]; then break; fi
  sleep 2
done
echo "TICKET_ID=$TICKET_ID JOB_ID=$JOB_ID STATUS=$STATUS"
curl -sS "$BASE/api/v1/jobs/$JOB_ID/report" -H "X-API-Key: $SEED_API_KEY_ALICE" \
  | jq '{report_version, diagnosis_status, cause_code, evidence}'
```

可用 `GET /api/v1/jobs/$JOB_ID/steps` 与 `/trace` 查看工具审计与共享 `event_seq` 时间线；`GET /api/v1/tickets/$TICKET_ID/jobs` 按创建时间倒序查询该工单的历史诊断任务（支持 `limit`/`offset`，只返回安全投影字段）。需要人工确认后，才通过 `PATCH /api/v1/tickets/$TICKET_ID` 发送 `{"status":2}` 关闭工单。

## 完整六工具调查演示

现有 `testdata/scenarios/case-001.json` 的根服务为 `gateway-api`。启动受控场景 Worker：

```sh
set -a; . ./.env; set +a
OBSERVATION_MODE=scenario SCENARIO_ID=case-001 LLM_MODE=scripted go run ./cmd/worker
```

此时在前端或 curl 提交 `service_name="gateway-api"` 的真实工单即可走场景模式。`LLM_MODE=scripted` 是明确的本地脚本化演示模式（模型名记为 `scripted-scenario-demo`，前端标注为「脚本化演示」），只支持 `case-001`，不调用真实付费模型，也必须配置 `OBSERVATION_MODE=scenario` 与 `SCENARIO_ID=case-001`，不兼容配置会在 Worker 启动时失败。它复用真实 Agent Loop、六工具 Registry、FactIndex、StepRecorder/LLMCallRecorder 与租约栅栏，按真实工具结果动态选择报告证据；关键观测缺失时保守输出 `INCONCLUSIVE`。它不代表真实 AI 自主诊断效果。

约束与边界：

- 场景只从服务端固定目录 `testdata/scenarios` 加载单一配置 ID；非法/缺失配置会启动失败，不会回退 fixture；工单根服务不匹配时任务以安全、不可重试错误失败。
- Worker 仍使用真实 JobID、TicketID、TicketSnapshot、AttemptNo 与租约身份；每次任务创建独立 `TaskScope`、六工具 Registry、事实索引与审计状态，不暴露评测答案。
- 原有 `LLM_MODE=mock`（DemoMock 只执行最小的 `get_ticket → 指标 + 手册` 三工具脚本）与 `LLM_MODE=openai` 保持兼容；当前版本没有重新验证真实模型效果，完整六工具链路由脚本化模式与端到端验收验证。

完整六工具异步验收（真实 PostgreSQL + RabbitMQ + Redis，隔离 schema，脚本化模型）：

```sh
set -a; . ./.env; set +a
go test -tags=integration -race -count=1 \
  -run '^TestAcceptance_WorkerScenarioHTTPEndToEnd$|^TestAcceptance_WorkerScenarioJobIsolationAndFixtureMode$' \
  -v ./internal/acceptance
```

该验收中的 `case-001` 真实执行结果：8 个工具步骤、覆盖 6 种工具、9 次脚本化模型请求、17 个 Trace 事件。报告为 `SUPPORTED / pool_exhausted`，引用 `postgres` 的 `connection_pool_usage_percent=99%`（step 8，`s8_f1`）与 `order-service` 的日志错误组 `db connection pool wait timeout`（count 164，step 7，`s7_f1`），引用均可回溯到持久化步骤输出。该数值来自单个受控合成案例，不是生产事故数据，也不是模型准确率。

## 测试与实验

前端本地检查在 `web/` 执行：`npm ci && npm run lint && npm run build`（TypeScript strict 类型检查 + Vite 构建 + ESLint）。后端检查仍为 `make check`、`make integration`、`make acceptance`。

| 类别 | 结果 | 原始依据 | 版本/模式与限制 |
|---|---|---|---|
| 当前工程测试 | `make check`、`make integration`、`make acceptance` 通过；acceptance 为真实依赖 `-race` | 本仓库测试与 [Makefile](Makefile)；`internal/acceptance/worker_scenario_test.go` | 当前工作树；Mock/脚本化模型，不代表真实模型效果 |
| 当前六工具场景验收 | 8 步、6 工具、9 次模型调用、17 个 Trace 事件；`postgres` 连接池 99%，`order-service` 等待超时 164 次 | `internal/acceptance/worker_scenario_test.go` | 当前版本 `case-001`，隔离 schema，受控合成数据 |
| 当前 Mock Eval | Fixed/Agent 各执行 15 例 | `go run ./cmd/eval -mode=fixed\|agent -split=all -llm=mock` | 仅验证评测链路；静态 `INCONCLUSIVE` Mock 不构成质量成绩 |
| 历史真实模型评测（C6） | 15 例（dev 10 / holdout 5）；R2 严格根因 `Agent 6/9` vs `Fixed 2/9`，必要事实召回 `23/27` vs `4/27` | [c6-eval-report.md](docs/c6-eval-report.md)、`testdata/eval_results/*.json` | 历史 `deepseek-flash` 配置；协议与预算早于 Step 1/2，R2 两组预算不一致，未在当前版本复测 |
| 历史 Fixed/Agent 对照（B5） | 3 例 6 组；动态 Agent 在 `case-001/003` 下钻成功，`case-002` 偶发报告校验失败 | [b5-fixed-vs-agent-comparison.md](docs/b5-fixed-vs-agent-comparison.md) | 历史 `deepseek-chat`、3 例合成数据，旧证据协议 |
| 历史真实模型工具验证（A5） | 4 类场景、4 个 Job 均成功，覆盖脱敏与范围拒绝 | [real-model-verification.md](docs/real-model-verification.md) | 历史 v0.1.1、3 工具、旧预算；不代表当前版本复测 |
| 历史多实例压测（E5） | 单进程 1/2/4 组逻辑 Worker、各 60 任务：9.36 / 17.81 / 31.42 jobs/s，P95 5.98 / 3.11 / 1.69s；测试范围内 0 失败/0 重复有效执行 | [e5-benchmark-report.md](docs/e5-benchmark-report.md) | 本机 14 核、真实 PG/RabbitMQ、固定 200ms 模拟执行器；非多主机、非真实 LLM 吞吐 |
| 知识检索基线 | 8 条自编正例查询 Recall@3 `8/8`、MRR `0.938` | [docs/ROADMAP.md](docs/ROADMAP.md) 的 D2/D3 记录与 `internal/knowledge` | 小型自编语料、`pg_trgm` 关键词检索；独立模块未接入 Worker |

`govulncheck` 当前环境未安装，未作为本轮通过项。

## 能力边界与文档

- 观测数据为合成 fixture/Scenario，尚未接入真实 Prometheus、日志或 Kubernetes；诊断结果需人工复核，系统不执行修复操作，也不自动关闭工单。
- 默认 Worker 为 fixture 三工具；`scenario` 模式是在单一预配置合成场景中演示六工具，不支持按任意工单自动匹配真实事故，同一队列的所有 Worker 应保持相同场景配置，不提供场景管理 API。
- 知识库与 `search_knowledge` 是独立辅助模块，尚未接入 Worker。
- 详细规格与实现记录：[SPEC](docs/SPEC.md)、[ARCHITECTURE](docs/ARCHITECTURE.md)、[ROADMAP](docs/ROADMAP.md)、[C6 评测](docs/c6-eval-report.md)、[E5 压测](docs/e5-benchmark-report.md)、[B5 对照](docs/b5-fixed-vs-agent-comparison.md)、[真实模型验证](docs/real-model-verification.md)。
