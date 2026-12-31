# OpsDesk

面向企业内部服务故障处理场景的 AI 智能工单与异步故障诊断平台（Go + PostgreSQL + Redis + RabbitMQ）。

- 现行开发规格：[docs/SPEC.md](docs/SPEC.md)
- 架构与设计地图：[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- 交互式架构演示：[docs/playground.html](docs/playground.html)
- 后续迭代计划与进度记录：[docs/ROADMAP.md](docs/ROADMAP.md)
- 实测与评测报告：[真实模型验证（A5）](docs/real-model-verification.md) · [B4/B5 动态轨迹与对照](docs/b5-fixed-vs-agent-comparison.md) · [C6 15 例评测报告](docs/c6-eval-report.md) · [E5 多实例压测报告](docs/e5-benchmark-report.md)

当前实现基线：`v0.4.0`（仓库已有 Tag `v0.1.1`、`v0.2.0`、`v0.4.0`；BUG-01～04 为 `v0.4.0` 之后的收尾修复，未创建新的 Git Tag；阶段 F 尚未开发）。版本演进与历史基线以 [docs/SPEC.md](docs/SPEC.md) 和 [docs/ROADMAP.md](docs/ROADMAP.md) 为准。

## 运行路径与能力边界

| 路径 | 入口 | 工具 / 数据来源 | 关键依赖 | 说明 |
|---|---|---|---|---|
| 默认 Worker | `cmd/worker` | 默认 `fixture` 模式注册核心 3 工具（`get_ticket`、`query_service_metrics`、`get_runbook`）；可选 `scenario` 模式加载服务端固定合成场景并注册完整 6 工具；LLM 支持 `mock` 与 `openai` | 真实 PostgreSQL、RabbitMQ；API/Redis 构成完整服务链路 | 真实异步任务链路；fixture 下 DemoMock 生成合法 v0.2 报告；scenario 下仅用于受控合成演示且要求工单根服务与场景一致，不读取评测答案；仍需人工验证模型结论，`search_knowledge` 未装配 |
| Scenario / Eval | `cmd/eval`、`internal/agent` 的 scenario 测试入口 | 通过 `NewScenarioRegistry` 注册 6 个只读工具；观测来自合成 `Scenario`；真实模型可选用 `-llm=openai`，默认 `mock` 只返回固定通用报告 | 评测本身不要求 PostgreSQL/RabbitMQ；真实模型需配置 `LLM_*` | 运行 fixed baseline 与动态 Agent；多服务拓扑受 `TaskScope` 授权约束；`mock` 只验证跑分链路，不代表模型质量 |
| 知识库 / `search_knowledge` | `cmd/ingest`、`internal/repo/knowledge.go`、`internal/agent/knowledge_tool.go` 及 PostgreSQL 集成测试 | 版本化 Markdown 文档与章节分块；`pg_trgm` 检索与授权过滤；`knowledge_chunk` 辅助事实 | PostgreSQL（集成验收需要 `pg_trgm`） | 独立入库/检索/工具验收已完成；默认 Worker 缺少可信用户知识 scope 来源，保持 fail-closed 不装配 |
| Bench | `cmd/bench` | 生产 `OutboxPublisher` / `JobConsumer` 核心实现 + 固定 `200ms` 模拟执行器 | 真实 PostgreSQL 隔离 schema 与 RabbitMQ 独立队列 | 单个 Go 进程内创建多组逻辑 Worker 协程并共享连接池；不调用 Agent Loop/真实 LLM，不代表多主机或多 OS 进程生产部署 |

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
  - **工具集合与装配边界**：实现核心 3 工具（`get_ticket`、`query_service_metrics`、`get_runbook`）+ 场景调查 3 工具（`get_service_dependencies`、`query_service_logs`、`get_recent_deployments`），基于 `TaskScope` 实现“用户授权 ∩ 2 跳可达依赖 + 工具级策略”前置拦截（共享数据库仅允许聚合指标与手册）。Worker 默认 `fixture` 模式只注册核心 3 工具；`OBSERVATION_MODE=scenario` + `SCENARIO_ID` 时 Worker 启动加载固定合成场景并使用 `NewScenarioRegistry` 注册完整 6 工具，Eval 复用同一场景授权构造；`search_knowledge` 为独立授权辅助工具，仍未装配到 Worker。
  - **预算、重复保护与上下文工程**：每轮最多 10 次工具调用、10 次模型请求、单次 LLM 15s / Tool 5s 超时、满工具预算收敛；默认输出 Token 预算为 `2048`，Worker、Eval Agent 与 Fixed Workflow 共用同一默认来源（显式正数仍可覆盖）；拦截相同工具与规范化参数重复调用（超时保留 1 次有界重试）；日志聚合去重 + `16 KiB` 输入预算裁剪（保 `facts` 与 `tool_call_id` 配对完整）。
  - **结构化事实引用与 v0.2 报告协议**：成功工具输出自动提取 `facts` 并绑定 `job/attempt/step/fact_id` 四元组回填原值；v0.2 引用有 Facts 的步骤必须提交有效 `fact_id`，索引异常不降级为自由文本兼容；支持 `report_version`、`diagnosis_status`（`SUPPORTED` / `SUSPECTED` / `INCONCLUSIVE` / `NO_ANOMALY`）与 `cause_code`；`NO_ANOMALY` 还要求不存在未恢复的当前观测查询失败。新生成报告统一强制 v0.2，不再接受旧五字段降级；历史已存储的五字段报告仍原样可读，历史终态报告不可变。
  - **全链路轻量追踪与脱敏审计**：`job_steps` + `job_llm_calls` 均经租约栅栏写入，按共享 `event_seq` 重建模型与工具交替时间线；合法输入规范化、非法输入脱敏记录类别与字节数、未知工具名归一为 `unknown_tool`、工单与日志凭证自动脱敏。
- **离线评测体系（`internal/eval` + `cmd/eval`）**：15 例版本化场景（`dev` 10 + `holdout` 5，运行时与标准答案物理隔离），量化对比固定流程 vs 自主决策 Agent（历史 C6 归档模型为 `deepseek-flash`，R2 严格根因准确率 Agent `66.7%` vs Fixed `22.2%`，详见 [docs/c6-eval-report.md](docs/c6-eval-report.md)；样本仅 15 个合成案例，且历史 R2 两组输出预算不一致，不能外推为线上准确率或已统一预算复测）。
- **运维知识库与授权检索（v0.3）**：
  - 版本化入库：`knowledge_documents`（`uk_knowledge_doc_one_active` 部分唯一索引保证单活跃版本）+ `knowledge_chunks`，支持 `cmd/ingest` 幂等入库、SHA-256 变更判定与版本激活/回滚。
  - 授权检索与工具契约：基于 PostgreSQL 原生 `pg_trgm` GIN 索引在 SQL 层前置过滤 `status='active'`、`access_scope` 与服务范围（基线 `Recall@3=1.000`、`MRR=0.938`）；`search_knowledge` 工具默认 fail-closed 拦截越权并把结果标记为非观测证据 `untrusted_knowledge: true`，`knowledge_chunk` 不属于当前观测事实。该工具已有独立 PostgreSQL 集成验收记录，但默认 Worker 因缺少可信用户知识 `access_scope` 授权来源而保持未装配，不能从工单服务名、正文或模型参数推导访问权限；这不代表默认 Worker 已完成端到端知识检索。
- **多实例并发验证与压测（v0.4）**：基于真实 PostgreSQL + RabbitMQ 的故障注入与多实例验收测试（重复投递单次抢占、多 Reaper 单次恢复、Outbox 租约接管、优雅停机收敛与超时重投）。`cmd/bench` 在单个 Go 进程内运行 1/2/4 组逻辑 Worker（每组包含 Publisher 与 Consumer 协程，共享隔离 schema 的连接池），使用真实 PostgreSQL/RabbitMQ 与固定 `200ms` 模拟执行器，历史实测吞吐 `9.36 -> 17.81 -> 31.42 jobs/s`、本次测试范围内 `0` 重复有效执行（详见 [docs/e5-benchmark-report.md](docs/e5-benchmark-report.md)；该结果不代表多主机部署或真实模型推理吞吐，也不提供外部 API Exactly Once 保证）。
- **Redis 缓存与分级降级**：终态报告 1h Cache-Aside（先查 PG 校验归属与 `SUCCEEDED`）、Lua 原子固定窗口限流；Redis 故障时普通接口降级单机内存限流、报告回源 PG、`POST diagnose` fail-closed 返回 `503`。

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

本流程面向首次接触项目的开发者，默认使用 `LLM_MODE=mock`，不需要付费模型 API Key，也不需要手工查询数据库。所有示例均在仓库根目录的 Bash 中执行。默认值可能被已有 `.env` 或当前 Shell 环境变量覆盖，使用前请确认本地配置。

### 环境要求

推荐环境：Linux，或 Windows 上的 WSL2（Debian / Ubuntu）Linux Shell。不要在同一个流程中混用 PowerShell 与 Bash 示例。

需要：仓库 `go.mod` 要求的 Go 版本（当前为 `1.27.5`）、Docker 与 Docker Compose 插件、GNU Make、OpenSSL、`curl`、`jq`（仅用于 README 演示，不是项目运行时依赖）。默认端口：API `8080`、PostgreSQL `5432`、Redis `6379`、RabbitMQ `5672` 与管理界面 `15672`，默认绑定 `127.0.0.1`。

```sh
go version
docker --version
docker compose version
make --version
openssl version
curl --version | head -n 1
jq --version
ss -ltnp | grep -E ':(5432|6379|5672|15672|8080)\b' || true
```

如果 `.env` 中设置了 `HTTP_ADDR`、`POSTGRES_PORT`、`RABBITMQ_PORT` 等环境变量，实际端口以本地配置为准。

### 1. 初始化依赖、数据库与测试用户

```sh
make init
make seed
docker compose ps
```

`make init` 依据 [Makefile](Makefile) 实际执行：`.env` 不存在时生成随机数据库密码、RabbitMQ 密码和 alice / bob 测试 API Key；执行 `docker compose up -d --wait` 启动 PostgreSQL、Redis、RabbitMQ 并等待健康检查；执行数据库迁移，创建当前 8 张业务表。`make seed` 读取 `.env` 中的 `SEED_API_KEY_ALICE` 与 `SEED_API_KEY_BOB`，只把 SHA-256 哈希写入 `users` 表，创建 `alice` / `bob`。已存在的同名用户使用 `ON CONFLICT (username) DO NOTHING`，不会自动覆盖或轮换密钥。

不要随意删除或重新生成已有环境的 `.env`，否则新的测试密钥可能与原数据库 Volume 中的哈希不匹配；不要打印、提交或分享 `.env` 内容。`docker compose ps` 应显示三个依赖服务均为 `healthy`。

### 2. 启动 API 与 Worker

在两个独立终端中分别启动两个常驻进程，不要在同一个终端中顺序执行。

终端 A（API）：

```sh
make api
```

终端 B（Worker）：

```sh
make worker
```

`cmd/api` 提供 REST API、API Key 鉴权、工单与任务提交、幂等仲裁、Outbox 写入、报告缓存与限流。`cmd/worker` 运行 Outbox Publisher、Job Consumer 与 Lease Reaper，负责发布任务消息、执行 Agent 诊断、写入步骤/模型调用追踪与租约恢复。只启动 API 而未启动 Worker 时，诊断任务可能一直停留在 `PENDING(0)`。

### 3. 终端 C：加载配置、预检并验证身份

在第三个终端 C 中执行以下内容。不要开启 `set -x`，不要把 API Key 通过 `echo`、`env` 或日志打印出来。演示只访问固定的本地 OpsDesk API 地址，**不继承环境中的通用 `BASE_URL`**；如需自定义 API 端口，仅手动修改 `OPSDESK_BASE_URL` 这一行。它与真实模型的 `LLM_BASE_URL` 是两个独立配置。演示中的 `curl` 不使用 `-L`，不会自动跟随重定向。

```sh
# 终端 C：加载本地配置（不打印密钥）
set +x
if [ ! -f ./.env ]; then
  echo "未找到 .env；请先在仓库根目录执行 make init。" >&2
else
  set -a
  . ./.env
  set +a
fi

# 默认只访问本机 OpsDesk API；不要使用其他项目的通用 BASE_URL
OPSDESK_BASE_URL="http://127.0.0.1:8080"
OPSDESK_CONNECT_TIMEOUT=3
OPSDESK_MAX_TIME=10

opsdesk_api() {
  local method="$1" path="$2"
  shift 2
  HTTP_STATUS=""
  HTTP_BODY=""
  local connect_timeout="${OPSDESK_CONNECT_TIMEOUT:-3}"
  local max_time="${OPSDESK_MAX_TIME:-10}"
  if [ -z "${SEED_API_KEY_ALICE:-}" ]; then
    echo "SEED_API_KEY_ALICE 未设置；请先执行 make init 与 make seed，并重新加载 .env。" >&2
    return 1
  fi
  local raw
  if ! raw="$(curl -sS --connect-timeout "$connect_timeout" --max-time "$max_time" \
      -X "$method" "${OPSDESK_BASE_URL}${path}" \
      -H "X-API-Key: ${SEED_API_KEY_ALICE}" "$@" \
      -w $'\n%{http_code}')"; then
    echo "curl 请求失败或超时：${method} ${path}" >&2
    return 1
  fi
  HTTP_STATUS="${raw##*$'\n'}"
  HTTP_BODY="${raw%$'\n'*}"
}

opsdesk_preflight() {
  local required
  for required in curl jq openssl; do
    if ! command -v "$required" >/dev/null 2>&1; then
      echo "缺少命令：${required}；请安装后再执行演示流程。" >&2
      return 1
    fi
  done
  if [ -z "${OPSDESK_BASE_URL:-}" ]; then
    echo "OPSDESK_BASE_URL 未设置；请先执行本节的终端 C 初始化。" >&2
    return 1
  fi
  if [ -z "${SEED_API_KEY_ALICE:-}" ]; then
    echo "SEED_API_KEY_ALICE 未设置；请先执行 make init 与 make seed，并重新加载 .env。" >&2
    return 1
  fi
  if ! curl -fsS --connect-timeout "${OPSDESK_CONNECT_TIMEOUT:-3}" \
      --max-time "${OPSDESK_MAX_TIME:-10}" \
      "${OPSDESK_BASE_URL}/healthz" | jq -e '.status == "ok"' >/dev/null; then
    echo "前置检查失败：/healthz 不可用（它只证明 API 进程存活，不能证明数据库、Redis、RabbitMQ 与 Worker 正常）。" >&2
    return 1
  fi
  if ! opsdesk_api GET /api/v1/whoami; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "200" ] \
      || ! jq -e '.user_id | type == "number" and . > 0' <<<"$HTTP_BODY" >/dev/null; then
    echo "前置检查失败：/api/v1/whoami 返回异常（HTTP ${HTTP_STATUS:-N/A}）。" >&2
    return 1
  fi
  echo "预检通过：本地 API、curl/jq/openssl 与 alice 身份可用。"
  return 0
}

if opsdesk_preflight; then
  echo "可以继续执行下一节演示。"
else
  echo "预检未通过；修复前不要执行创建工单或诊断步骤。" >&2
fi
```

`GET /healthz` 是公开的 API 存活检查；即使它返回 `{"status":"ok"}`，也不能单独证明数据库、Redis、RabbitMQ 和 Worker 全部能够处理任务。

### 4. 端到端诊断：创建工单、提交、幂等重放、等待完成

主流程函数会自动完成：创建 `inference-worker` 工单、校验 `201` 与初始 `OPEN(0)`、生成随机幂等键提交诊断（`202`）、验证幂等重放、确认工单自动进入 `IN_PROGRESS(1)`、轮询任务，并在 `SUCCEEDED(2)` 后读取 Trace、Steps、Report。它不会自动关闭工单。所有函数都在当前 Shell 中定义并返回；失败时只 `return`，不执行 `exit` 或 `set -e`。

主流程开始时执行 `opsdesk_preflight`：缺少 `curl`/`jq`/`openssl`、环境变量缺失、`/healthz` 或 `/api/v1/whoami` 失败时，函数直接返回，不会发送创建工单请求。每次调用都会清空上一次遗留的 `TICKET_ID`/`JOB_ID` 等状态；若诊断请求因网络超时失败，函数停止且不会自动换新幂等键重试同一次诊断，已生成的 `IDEMPOTENCY_KEY` 保留在当前 Shell 供原请求人工重试。

轮询示例使用**近似** 180 秒客户端预算：每 2 秒查询一次，单次 HTTP 连接超时最多 3 秒、总超时最多 10 秒，并会按剩余预算缩短请求超时与 sleep；受命令调度、解析等开销影响，实际耗时可能略高于 180 秒，不构成严格时间保证。超过预算后停止等待，任务本身仍可能在后台执行。

<details>
<summary>展开查看完整 Bash 演示函数（opsdesk_wait_job / opsdesk_demo）</summary>

```sh
opsdesk_wait_job() {
  local deadline=$(( $(date +%s) + 180 ))
  local job_status job_attempt job_max job_error
  local now remaining request_timeout connect_timeout sleep_time
  while :; do
    now="$(date +%s)"
    remaining=$(( deadline - now ))
    if [ "$remaining" -le 0 ]; then
      break
    fi
    request_timeout=10
    if [ "$remaining" -lt "$request_timeout" ]; then
      request_timeout="$remaining"
    fi
    connect_timeout=3
    if [ "$request_timeout" -lt "$connect_timeout" ]; then
      connect_timeout="$request_timeout"
    fi
    if ! OPSDESK_MAX_TIME="$request_timeout" OPSDESK_CONNECT_TIMEOUT="$connect_timeout" \
        opsdesk_api GET "/api/v1/jobs/${JOB_ID}"; then
      return 1
    fi
    if [ "$HTTP_STATUS" = "429" ]; then
      echo "轮询触发 429 限流，等待 5 秒后重试..." >&2
      remaining=$(( deadline - $(date +%s) ))
      if [ "$remaining" -le 0 ]; then
        break
      fi
      sleep_time=5
      if [ "$remaining" -lt "$sleep_time" ]; then
        sleep_time="$remaining"
      fi
      sleep "$sleep_time"
      continue
    fi
    if [ "$HTTP_STATUS" != "200" ]; then
      echo "查询任务失败：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
      return 1
    fi
    if ! job_status="$(jq -er '.status' <<<"$HTTP_BODY" 2>/dev/null)"; then
      echo "任务状态 JSON 解析失败：${HTTP_BODY}" >&2
      return 1
    fi
    job_attempt="$(jq -r '.attempt' <<<"$HTTP_BODY")"
    job_max="$(jq -r '.max_attempts' <<<"$HTTP_BODY")"
    printf 'Job %s status=%s attempt=%s/%s\n' "$JOB_ID" "$job_status" "$job_attempt" "$job_max"
    case "$job_status" in
      2) return 0 ;;
      3)
        job_error="$(jq -r '.error_message // "unknown"' <<<"$HTTP_BODY")"
        echo "任务 FAILED：${job_error}；请查看 Trace 与 Worker 日志。" >&2
        return 2
        ;;
      0|1)
        remaining=$(( deadline - $(date +%s) ))
        if [ "$remaining" -le 0 ]; then
          break
        fi
        sleep_time=2
        if [ "$remaining" -lt "$sleep_time" ]; then
          sleep_time="$remaining"
        fi
        sleep "$sleep_time"
        ;;
      *) echo "未知任务状态：${job_status}" >&2; return 1 ;;
    esac
  done
  echo "等待任务超时（近似 180 秒客户端预算，实际可能因命令开销略有增加）；任务可能仍在后台执行。" >&2
  return 3
}

opsdesk_demo() {
  set +x
  TICKET_ID=""
  JOB_ID=""
  REPLAY_JOB_ID=""
  IDEMPOTENCY_KEY=""
  if ! opsdesk_preflight; then
    echo "前置检查失败；未创建工单。" >&2
    return 1
  fi

  # 1. 创建工单：验证 HTTP 201、正整数 id、初始 status=0(OPEN)
  if ! opsdesk_api POST /api/v1/tickets \
      -H 'Content-Type: application/json' \
      -d '{"title":"worker oom","description":"gpu memory full","service_name":"inference-worker","priority":1}'; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "201" ]; then
    echo "创建工单失败：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  if ! TICKET_ID="$(jq -er '.id' <<<"$HTTP_BODY")" || ! [[ "$TICKET_ID" =~ ^[1-9][0-9]*$ ]]; then
    echo "工单响应缺少合法正整数 id：${HTTP_BODY}" >&2
    return 1
  fi
  if ! jq -e '.status == 0' <<<"$HTTP_BODY" >/dev/null; then
    echo "新工单初始状态不是 OPEN(0)。" >&2
    return 1
  fi
  echo "TICKET_ID=${TICKET_ID} （status=0 OPEN）"

  # 2. 发起诊断：每次新的诊断意图生成新的幂等键；网络失败不自动换键重试
  if ! IDEMPOTENCY_KEY="$(openssl rand -hex 16)"; then
    echo "生成幂等键失败。" >&2
    return 1
  fi
  if ! opsdesk_api POST "/api/v1/tickets/${TICKET_ID}/diagnose" \
      -H "Idempotency-Key: ${IDEMPOTENCY_KEY}"; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "202" ]; then
    echo "发起诊断失败：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  if ! JOB_ID="$(jq -er '.id' <<<"$HTTP_BODY")" || ! [[ "$JOB_ID" =~ ^[1-9][0-9]*$ ]]; then
    echo "诊断响应缺少合法正整数 job id：${HTTP_BODY}" >&2
    return 1
  fi
  if ! jq -e --argjson ticket "$TICKET_ID" '.ticket_id == $ticket' <<<"$HTTP_BODY" >/dev/null; then
    echo "诊断响应的 ticket_id 与当前工单不一致。" >&2
    return 1
  fi
  echo "JOB_ID=${JOB_ID} （首次提交）"

  # 3. 幂等重放：同一用户、工单、请求内容与幂等键应返回同一 Job ID
  if ! opsdesk_api POST "/api/v1/tickets/${TICKET_ID}/diagnose" \
      -H "Idempotency-Key: ${IDEMPOTENCY_KEY}"; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "202" ]; then
    echo "幂等重放失败：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  if ! REPLAY_JOB_ID="$(jq -er '.id' <<<"$HTTP_BODY")"; then
    echo "幂等重放响应缺少 job id：${HTTP_BODY}" >&2
    return 1
  fi
  if [ "$REPLAY_JOB_ID" != "$JOB_ID" ]; then
    echo "幂等重放返回了不同 Job：首次=${JOB_ID}，重放=${REPLAY_JOB_ID}" >&2
    return 1
  fi
  echo "幂等重放 Job ID 一致：${REPLAY_JOB_ID}"

  # 4. 提交事务已将 OPEN 工单自动转为 IN_PROGRESS(1)；不要提前手动 PATCH
  if ! opsdesk_api GET "/api/v1/tickets/${TICKET_ID}"; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "200" ] || ! jq -e '.status == 1' <<<"$HTTP_BODY" >/dev/null; then
    echo "工单未进入 IN_PROGRESS(1)：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  echo "TICKET status=1 IN_PROGRESS"

  # 5. 轮询 Job；只有 SUCCEEDED 才继续读取报告
  if ! opsdesk_wait_job; then
    echo "任务未成功；已停止，不读取报告，也不自动关闭工单。" >&2
    return 1
  fi

  # 6. Trace：模型与工具共享 event_seq 时间线
  if ! opsdesk_api GET "/api/v1/jobs/${JOB_ID}/trace"; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "200" ] || ! jq -e '.events | type == "array"' <<<"$HTTP_BODY" >/dev/null; then
    echo "Trace 读取失败：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  jq -r '
    "job_id=\(.job_id) events=\(.events | length)",
    (.events[] |
      if .llm_call != null then
        "attempt=\(.attempt_no) seq=\(.event_seq) type=\(.type) call=\(.llm_call.call_no) model=\(.llm_call.model) duration_ms=\(.llm_call.duration_ms) finish=\(.llm_call.finish_reason) prompt_tokens=\(.llm_call.prompt_tokens) completion_tokens=\(.llm_call.completion_tokens)"
      else
        "attempt=\(.attempt_no) seq=\(.event_seq) type=\(.type) step=\(.step.step_no) tool=\(.step.tool_name) status=\(.step.status) duration_ms=\(.step.duration_ms)"
      end)
  ' <<<"$HTTP_BODY"

  # 7. Steps：工具审计步骤
  if ! opsdesk_api GET "/api/v1/jobs/${JOB_ID}/steps"; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "200" ] || ! jq -e 'type == "array"' <<<"$HTTP_BODY" >/dev/null; then
    echo "Steps 读取失败：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  jq -r '.[] | "attempt=\(.attempt_no) step=\(.step_no) seq=\(.event_seq) tool=\(.tool_name) status=\(.status) duration_ms=\(.duration_ms)"' <<<"$HTTP_BODY"

  # 8. Report：仅 SUCCEEDED 后读取；未成功时接口返回 409
  if ! opsdesk_api GET "/api/v1/jobs/${JOB_ID}/report"; then
    return 1
  fi
  if [ "$HTTP_STATUS" = "409" ]; then
    echo "报告暂不可读取（409）：任务尚未成功。" >&2
    return 1
  fi
  if [ "$HTTP_STATUS" != "200" ]; then
    echo "报告读取失败：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  if ! jq -e . >/dev/null <<<"$HTTP_BODY"; then
    echo "报告不是合法 JSON。" >&2
    return 1
  fi
  jq '{
    summary,
    suspected_root_cause,
    evidence_count: (.evidence | length),
    needs_human_confirmation,
    report_version: (.report_version // null),
    diagnosis_status: (.diagnosis_status // null),
    cause_code: (.cause_code // null)
  }' <<<"$HTTP_BODY"
  echo "演示完成：TICKET_ID=${TICKET_ID} JOB_ID=${JOB_ID}；请人工确认后执行下一节关闭工单。"
}

opsdesk_demo
```

</details>

说明：

- 当前版本的诊断接口没有诊断选项请求体，服务端固定使用规范请求体 `{}`；幂等请求哈希由 `ticket_id` 与规范请求体计算。
- 发起诊断的事务会在首次创建任务时把 `OPEN(0)` 工单自动更新为 `IN_PROGRESS(1)`；请不要在主流程中提前手动 PATCH。
- 幂等重放只保证同一用户、同一工单、同一请求内容与同一 `Idempotency-Key` 返回同一个 Job ID；两次响应中的 `status`、`attempt`、`updated_at` 可能因为异步执行而不同。
- 幂等重放仍会经过 `/api/v1` 默认限流与诊断限流中间件，因此会消耗配额。默认每用户每分钟 3 次、全局每分钟 10 次诊断请求，默认接口限流为每用户每分钟 60 次；以 `.env` 中实际配置为准，不要在默认演示中频繁触发额外诊断，避免 429。
- 新的诊断意图必须生成新的幂等键；同一次请求的网络超时重试必须复用原键。HTTP 超时不会触发自动重复提交；如诊断请求失败，函数已停止，不要生成新键重复提交同一意图。

### 5. 查看完整 Trace、Steps 与 Report JSON

主流程已经展示摘要。需要查看完整 JSON 时，在同一个终端 C 中执行：

```sh
if opsdesk_api GET "/api/v1/jobs/${JOB_ID}/trace" && [ "$HTTP_STATUS" = "200" ]; then
  jq . <<<"$HTTP_BODY"
else
  echo "Trace 读取失败：HTTP ${HTTP_STATUS:-N/A} ${HTTP_BODY:-}" >&2
fi

if opsdesk_api GET "/api/v1/jobs/${JOB_ID}/steps" && [ "$HTTP_STATUS" = "200" ]; then
  jq . <<<"$HTTP_BODY"
else
  echo "Steps 读取失败：HTTP ${HTTP_STATUS:-N/A} ${HTTP_BODY:-}" >&2
fi

if opsdesk_api GET "/api/v1/jobs/${JOB_ID}/report" && [ "$HTTP_STATUS" = "200" ]; then
  jq . <<<"$HTTP_BODY"
else
  echo "Report 读取失败（未成功时 409）：HTTP ${HTTP_STATUS:-N/A} ${HTTP_BODY:-}" >&2
fi
```

字段说明：

- Trace 顶层为 `{"job_id": ..., "events": [...]}`；每个事件包含 `attempt_no`、`event_seq`、`type`（`llm_call` 或 `tool_step`），相应数据位于 `llm_call` 或 `step` 字段。
- `attempt_no` 区分同一 Job 的不同执行轮次；`event_seq` 在同一 Job 的同一 attempt 内共享，用于重建模型调用与工具步骤的先后顺序；历史 `event_seq=0` 的步骤会排在正序事件之前。
- `llm_call` 包含 `call_no`、`model`、`prompt_version`、`duration_ms`、`finish_reason`、`error_category`、`prompt_tokens`、`completion_tokens` 等安全元数据；Token 未被 provider 报告时为 JSON `null`，不是真实 `0` Token 消耗。失败的模型调用也会出现在 Trace 中。
- `step` 包含 `step_no`、`tool_name`、`status`、`duration_ms`、脱敏后的 `input_json`/`output_json`；工具失败步骤也可能出现在 Trace 与 Steps 中。
- Job 状态编码为 `0=PENDING`、`1=RUNNING`、`2=SUCCEEDED`、`3=FAILED`；步骤 `status` 编码为 `0=SUCCESS`、`1=FAILED`，两者不要混用。

报告说明：

- 只有 Job 状态为 `SUCCEEDED(2)` 时，`GET /api/v1/jobs/:id/report` 才返回 `200`；`PENDING`/`RUNNING`/`FAILED` 返回 `409`。
- 默认 `LLM_MODE=mock` 使用 DemoMock，新报告始终符合 v0.2：包含 `report_version`、`diagnosis_status`、`cause_code`；结论与引用证据保持一致，有可引用事实的步骤使用相关真实 `fact_id`，关键观测缺失或失败时返回 `INCONCLUSIVE`，不会凭空引用事实或失败步骤。
- 新报告引用有 Facts 的成功步骤必须提交有效 `fact_id`，程序回填真实 `fact` 与 `detail`；`fact_id` 需要结合 `job_id + attempt_no + step_no + fact_id` 四元组追溯。确实无事实的成功步骤可使用 `step_no` + 非空 `detail`，它只是步骤级文本，不是已校验的 `Fact`。历史数据库中已存储的旧五字段报告仍可原样读取，不补造字段。
- 支持真实模型客户端只改变推理来源，不代表默认 Worker 使用真实业务监控数据；当前默认指标与手册来自内置 fixture。

### 6. 人工确认并关闭工单

只有在人工确认报告后，才执行 `opsdesk_close_ticket`。Job `SUCCEEDED` 不等于工单已解决，有效报告也可能仍然证据不足；模型不会自行关闭工单。

状态流转：`OPEN = 0` → `IN_PROGRESS = 1` → `RESOLVED = 2`。同状态重放允许；非法跨状态跳转（如 `OPEN` 直接到 `RESOLVED`）返回 `409`。

`opsdesk_close_ticket` 是独立函数，`opsdesk_demo` 不会调用它。它会在发送 PATCH 前重新查询并校验：`TICKET_ID`/`JOB_ID` 是合法正整数；Job 响应为 HTTP 200、合法 JSON、id 与 ticket_id 匹配且状态为 `SUCCEEDED(2)`；工单响应为 HTTP 200、合法 JSON、id 匹配；工单已是 `RESOLVED(2)` 时只提示不重复修改，只有 `IN_PROGRESS(1)` 才继续；随后通过 `read -r` 要求输入 `yes`，否则不发送 PATCH。这些前置条件是 README 演示流程的保护，后端工单状态机仍以 [SPEC](docs/SPEC.md) 为准，不修改后端业务规则。

<details>
<summary>展开查看 opsdesk_close_ticket 函数定义</summary>

```sh
opsdesk_close_ticket() {
  set +x
  if ! [[ "${TICKET_ID:-}" =~ ^[1-9][0-9]*$ ]] || ! [[ "${JOB_ID:-}" =~ ^[1-9][0-9]*$ ]]; then
    echo "TICKET_ID 或 JOB_ID 未设置或不是正整数；请先在当前终端完成诊断流程。" >&2
    return 1
  fi

  if ! opsdesk_api GET "/api/v1/jobs/${JOB_ID}"; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "200" ]; then
    echo "关闭前检查失败：查询 Job 返回 HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  if ! jq -e --argjson job "$JOB_ID" --argjson ticket "$TICKET_ID" \
      '.id == $job and .ticket_id == $ticket' <<<"$HTTP_BODY" >/dev/null; then
    echo "关闭前检查失败：Job 响应 JSON 非法或 id/ticket_id 不匹配。" >&2
    return 1
  fi
  if ! jq -e '.status == 2' <<<"$HTTP_BODY" >/dev/null; then
    echo "关闭前检查失败：Job 不是 SUCCEEDED(2)，不允许关闭工单。" >&2
    return 1
  fi

  if ! opsdesk_api GET "/api/v1/tickets/${TICKET_ID}"; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "200" ]; then
    echo "关闭前检查失败：查询工单返回 HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  local ticket_status
  if ! ticket_status="$(jq -er --argjson ticket "$TICKET_ID" 'select(.id == $ticket) | .status' <<<"$HTTP_BODY" 2>/dev/null)"; then
    echo "关闭前检查失败：工单响应 JSON 非法或 id 不匹配。" >&2
    return 1
  fi
  if [ "$ticket_status" = "2" ]; then
    echo "工单已经关闭（RESOLVED=2），无需重复 PATCH。"
    return 0
  fi
  if [ "$ticket_status" != "1" ]; then
    echo "关闭前检查失败：工单当前状态为 ${ticket_status}，演示流程仅允许从 IN_PROGRESS(1) 人工确认关闭。" >&2
    return 1
  fi

  local confirm=""
  if ! IFS= read -r -p "确认将工单 ${TICKET_ID} 标记为 RESOLVED(2)？输入 yes 继续：" confirm; then
    echo "未读取到确认输入，已取消关闭。" >&2
    return 1
  fi
  if [ "$confirm" != "yes" ]; then
    echo "未输入 yes，已取消关闭。" >&2
    return 1
  fi

  if ! opsdesk_api PATCH "/api/v1/tickets/${TICKET_ID}" \
      -H 'Content-Type: application/json' \
      -d '{"status":2}'; then
    return 1
  fi
  if [ "$HTTP_STATUS" != "200" ]; then
    echo "关闭工单失败：HTTP ${HTTP_STATUS} ${HTTP_BODY}" >&2
    return 1
  fi
  if ! jq -e --argjson ticket "$TICKET_ID" '.id == $ticket and .status == 2' <<<"$HTTP_BODY" >/dev/null; then
    echo "关闭工单后校验失败：响应 id 不匹配或 status 不是 RESOLVED(2)。" >&2
    return 1
  fi
  jq '{id, status, updated_at}' <<<"$HTTP_BODY"
  echo "工单已由人工确认并关闭（RESOLVED=2）。"
  return 0
}
```

</details>

完成上一节诊断并在展开的函数定义执行后，只有在你人工确认后才运行下面这一行：

```sh
opsdesk_close_ticket
```

该函数不会在任务失败、超时或报告尚未读取时由主流程自动调用。

### 7. 停止服务

1. 在终端 A 和终端 B 中按 `Ctrl+C` 停止 `make api` 与 `make worker`。
2. 执行以下命令停止依赖容器；`make down` 默认保留既有数据卷，不会删除数据：

```sh
make down
```

之后再次启动依赖可使用 `make up`（只启动容器），或 `make init`（启动并执行迁移）。不要使用删除 Volume 的方式作为默认排错步骤。

## 独立 Mock 评测

默认 Mock 评测不需要数据库、RabbitMQ 或真实模型。分别运行 fixed 与 agent：

```sh
go run ./cmd/eval -mode=fixed -split=all -llm=mock
go run ./cmd/eval -mode=agent -split=all -llm=mock
```

只查看输出 JSON 中的汇总时可以使用：

```sh
go run ./cmd/eval -mode=fixed -split=all -llm=mock | jq '.summary'
go run ./cmd/eval -mode=agent -split=all -llm=mock | jq '.summary'
```

输出文档包含 `mode`、`split`、`llm`、`model`、`cases` 与 `summary`；`summary` 包含任务成功、严格根因、证据、必要事实、不确定收敛、预算耗尽、Token 与 P95 等聚合字段。`mock` 返回固定的通用 `INCONCLUSIVE` 报告，仅用于验证评测程序流程，不能将其分数当作真实模型质量结果。

| 参数 | 可选值 | 默认值 | 说明 |
|---|---|---|---|
| `-mode` | `fixed` / `agent` | `agent` | fixed 为固定六步流程基线，agent 为动态 Agent |
| `-split` | `dev` / `holdout` / `all` | `dev` | 选择评测划分；默认只运行 dev |
| `-llm` | `mock` / `openai` | `mock` | `openai` 需要配置 `LLM_*` 并可能产生费用 |
| `-out` | 文件路径 | 空（写到 stdout） | 将脱敏结果 JSON 写到指定文件；使用新路径，避免覆盖历史归档 |

## 进阶命令与可选真实模型

<details>
<summary>展开查看依赖数据库/压测/知识库命令与真实模型配置</summary>

其他命令（按需执行，部分需要数据库或已启动依赖）：

- `make check`：运行 `go test ./...`、`go test -race ./...` 与 `go vet ./...`，不需要启动依赖容器。
- `make integration`：通过 `docker compose exec postgres` 在独立事务 schema 中回放 `000001`～`000005` 迁移及降级脚本，验证 8 张表、关键列与完整回滚；依赖 PostgreSQL 容器已启动。
- `make acceptance`：Makefile 目标依赖 `up` 与 `migrate`，会确保依赖容器启动并执行迁移，然后运行带 `-race` 的集成验收测试；需要可用的 Docker 与 `.env`。
- `make migrate` / `make rollback`：应用或回退一次数据库迁移，需要 PostgreSQL 已启动并加载 `.env`。

`cmd/ingest`（需要 PostgreSQL 与 `.env`）：

```sh
set -a; . ./.env; set +a
go run ./cmd/ingest testdata/knowledge
go run ./cmd/ingest rollback order-504-runbook 1
```

第一条命令按 Markdown frontmatter/章节分块幂等入库 `testdata/knowledge`；第二条命令会激活指定 `doc_key` 的历史版本，属于按需执行的版本切换示例。

`cmd/bench`（需要 PostgreSQL、RabbitMQ 与 `.env`）：

```sh
set -a; . ./.env; set +a
go run ./cmd/bench -workers=4 -concurrency=2 -jobs=60 -delay=200ms
```

`cmd/bench` 的 `-workers` 只接受 `1`、`2`、`4`（默认 1）；`-concurrency` 默认 2，范围 1～1000；`-jobs` 默认 60；`-delay` 默认 200ms，必须大于 0 且小于 45s。

真实模型评测需要配置 `LLM_BASE_URL`、`LLM_API_KEY`、`LLM_MODEL`，可能产生费用；不要覆盖 `testdata/eval_results/` 中的历史归档，建议使用临时输出目录：

```sh
set -a; . ./.env; set +a
OUT_DIR="$(mktemp -d)"
echo "结果目录：${OUT_DIR}"
go run ./cmd/eval -mode=fixed -split=all -llm=openai -out="${OUT_DIR}/fixed.json"
go run ./cmd/eval -mode=agent -split=all -llm=openai -out="${OUT_DIR}/agent.json"
```

真实模型调用只替换 LLM 推理，工具观测仍来自合成场景/fixture；历史 C6 数据与方法说明见 [docs/c6-eval-report.md](docs/c6-eval-report.md)。

### 切换真实 OpenAI 兼容模型（可选）

在本地 `.env`（已忽略，切勿提交）中配置以下变量后重启 `make worker`。真实模型调用可能产生费用，且不会让默认工具观测变成真实生产监控数据。`LLM_BASE_URL` 是模型服务地址，与本地的 `OPSDESK_BASE_URL` 无关：

```dotenv
LLM_MODE=openai
LLM_BASE_URL=https://<your-openai-compatible-endpoint>/v1
LLM_API_KEY=<your-api-key>
LLM_MODEL=<model-name>
```

</details>

### 切换 Worker 场景观测模式（可选，受控合成演示）

默认 `OBSERVATION_MODE=fixture` 保持当前三工具与 DemoMock/OpenAI 行为，不需要场景文件。要在真实异步任务链中演示已有六工具合成场景，在本地 `.env` 或启动 Worker 的 Shell 中设置：

```dotenv
OBSERVATION_MODE=scenario
SCENARIO_ID=case-001
# 模型仍可选 mock 或已配置的 openai；Mock 仅验证链路，不代表真实模型诊断质量
```

- Worker 启动时只从服务端固定目录 `testdata/scenarios` 加载 `case-001.json` 等合法场景；非法模式、缺少/非法 `SCENARIO_ID`、文件缺失、场景数据非法或场景拓扑缺少根服务都会直接启动失败，不会静默回退 fixture。HTTP API 与场景参数不允许指定文件路径。
- 场景模式使用真实 Job 的 JobID、TicketID、TicketSnapshot 与 AttemptNo；真实工单快照的 `service_name` 必须等于配置场景的根服务（现有场景为 `gateway-api`），不一致时任务以安全、不可重试错误失败，不执行场景工具、不生成报告。该模式仅用于预先配置好的合成故障演示，不会根据任意自然语言工单自动匹配真实事故，也不新增场景管理 API。
- 同一部署队列中的所有 Worker 应使用一致的 `OBSERVATION_MODE` 与 `SCENARIO_ID`；运行中改配置可能影响后续 Attempt 的观测来源。每个任务仍独立创建作用域、事实索引、步骤与审计状态，不跨 Job 共享可变状态；Worker 只读取运行观测，不接触 `eval_specs.json`、标准答案或评分规则。
- 六工具注册不等于要求模型固定调用全部六个工具；Agent 仍按观测动态选择，真实模型可选用现有 `LLM_MODE=openai` 配置。`LLM_MODE=mock` 的 DemoMock 在 scenario 模式下仍只执行最小的 `get_ticket` → 指标 + 手册脚本，只消费场景工具返回并输出保守 v0.2 报告；完整六工具链路通过真实模型或脚本化 Mock 验收验证。`search_knowledge` 知识库仍为独立辅助模块，未接入 Worker。

## 常见问题与排错

<details>
<summary>展开查看常见问题</summary>

| 现象 | 可能原因与处理 |
|---|---|
| Docker 未启动或 `make init` 失败 | 先运行 `docker info` 确认 Docker 可用；再运行 `docker compose ps` / `docker compose logs` 排查。 |
| 容器未通过健康检查 | 运行 `docker compose ps` 查看状态；用 `docker compose logs postgres redis rabbitmq` 定位日志；健康检查未通过时不要继续执行依赖数据库的命令。 |
| 默认端口被占用 | 运行 `ss -ltnp` 检查 `5432`、`6379`、`5672`、`15672`、`8080`；停止占用进程，或按本地环境调整配置后再启动。如修改了 API 端口，请同步手动修改终端 C 的 `OPSDESK_BASE_URL`。 |
| `.env` 不存在或配置未加载 | `make init` 会在 `.env` 缺失时创建；手工运行 `go run` 前使用 `set -a; . ./.env; set +a`。`config.Load` 要求数据库密码，Worker 还要求 RabbitMQ 密码。 |
| `jq: command not found` | 安装 `jq`，或改用其他 JSON 工具；`jq` 只用于 README 演示，不是 OpsDesk 运行时依赖。终端 C 预检与 `opsdesk_demo` 会阻止在缺少 `jq` 时创建工单。 |
| `healthz` 正常但诊断一直 `PENDING` | 检查终端 B 的 Worker 是否启动、依赖容器是否健康；Outbox Publisher 与 Job Consumer 都在 Worker 进程中，只启动 API 不会推进任务。 |
| 任务长期 `PENDING` 或 `RUNNING` | 查看 `docker compose ps`、Worker 日志、`GET /api/v1/jobs/:id` 与 Trace；检查 RabbitMQ 投递、Outbox 发布与租约状态。任务总执行超时 45s、租约 60s。 |
| 任务自动重试 | 可重试 LLM 错误会按 5s / 30s 延迟重试，最多 3 次 attempt；用 `GET /api/v1/jobs/:id` 查看 `attempt`/`max_attempts`/`error_message`，Trace 查看每次模型与工具调用。 |
| `401` | `X-API-Key` 缺失或无效；确认在终端 C 加载了当前 `.env`。`cmd/seed` 对已存在用户名使用 `ON CONFLICT DO NOTHING`，不会自动轮换密钥；不要打印或提交密钥。 |
| `404` | 资源不存在，或当前 API Key 不属于该工单/任务；跨用户访问统一返回 404 以隐藏归属。检查 `TICKET_ID`/`JOB_ID` 与用户密钥。 |
| `409` 诊断为幂等冲突 | 同一用户复用了相同 `Idempotency-Key` 但工单不同或请求不匹配；新的诊断意图生成新键，网络超时重试复用原键。 |
| `409` 工单状态流转冲突 | 合法值为 `0/1/2`；`PATCH` 只允许同状态重放或前进一步（`OPEN -> IN_PROGRESS -> RESOLVED`），如 `OPEN` 直接到 `RESOLVED` 会返回 409；超出枚举的状态值会返回 400。 |
| `409` 报告暂不可读 | Job 尚未 `SUCCEEDED`（`PENDING`/`RUNNING`/`FAILED`）时读取 `/report` 返回 409；先轮询 Job 状态，任务失败时查看 Trace 与 Worker 日志。 |
| `429` 限流 | 默认接口限流每用户每分钟 60 次；诊断限流每用户每分钟 3 次、全局每分钟 10 次（以 `.env` 为准）。幂等重放也经过诊断限流中间件，会消耗配额；等到下一个时间窗口再试，不要高速重试。 |
| `503` 诊断接口在 Redis 故障时返回 | `POST /diagnose` 的诊断限流在 Redis 不可用时 fail-closed，返回 `{"error":"rate limiter unavailable"}`；普通接口降级内存限流，报告缓存回源 PostgreSQL。恢复 Redis 后重试。 |
| 真实模型配置错误或调用失败 | 检查 `LLM_MODE`、`LLM_BASE_URL`、`LLM_API_KEY`、`LLM_MODEL`；Worker 启动时会校验配置，运行中失败可在 Job 的 `error_message`、Trace 与 Worker 日志中查看安全错误类别。不要把密钥写入日志或 Issue。 |

注意：如果重新生成 `.env` 但保留了原数据库 Volume，新生成的测试 API Key 可能与数据库中的旧哈希不匹配；`make seed` 不会自动重置已有用户名。不要将删除数据卷作为默认排错方式，也不要覆盖现有 `.env`。

</details>

## CI 与交付

向 `main` 推送、提交 PR 或手动触发 GitHub Actions 时，流水线执行 `go mod tidy -diff`、`go mod verify`、`gofmt` 检查、`make check`、依赖容器健康检查、迁移与回滚重放验证以及 `make acceptance` 核心验收测试；`main` 验证通过后打包并上传 Linux amd64 迁移产物和 SHA-256 校验文件。
