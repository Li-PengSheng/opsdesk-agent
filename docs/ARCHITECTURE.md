# OpsDesk 架构与设计地图

> 本文档用于快速建立全局心智模型、查阅关键设计决策（ADR）与定位源码。完整开发约束以 [docs/SPEC.md](SPEC.md) 为准；后续演进计划见 [docs/ROADMAP.md](ROADMAP.md)；动态交互演示请直接在浏览器打开 [docs/playground.html](playground.html)。

> 当前实现基线为 `v0.4.0` 及后续 Step 1～6 工程推进，未创建新的 Git Tag。Step 5 已用 `web/` 的 React + TypeScript + Vite + Tailwind CSS 工作台替代旧静态工作台，并新增只读工单诊断历史接口与 `LLM_MODE=scripted` 本地演示模式；Step 6 增加独立 Docker Compose 全系统演示环境、Go/Web 多阶段镜像、Nginx 同源代理与容器化迁移配置（见 [docs/SPEC.md](SPEC.md) 6.23）。F2 演示录像与 F3 发布材料仍暂缓，详见 [docs/ROADMAP.md](ROADMAP.md)。

---

## 1. 一刀切开：两层套在一起的系统

理解 OpsDesk 后半段（M4–M5）最简单的方式，是把它拆成**外层**与**内层**两个系统：

- **外层：可靠的异步任务平台**（API、PG、Outbox、RabbitMQ、JobConsumer、LeaseReaper、Redis）
  - 只关心：防重复提交、不丢消息、防并发重复抢占、失败延迟重试、崩溃租约恢复、结果缓存与限流。
- **内层：AI Agent 执行器**（`internal/agent/` + `job_steps`）
  - 只关心：维护 `messages[]` 对话上下文、把工具 Schema 交给模型、校验并执行白名单工具、落审计步骤、校验最终 JSON 报告。

**两者的主要执行入口**位于 `internal/service/job_consumer.go`（同时通过 `agent.StepRecorder` 回调以及 `agent.ErrRetryableLLM` / `repo.ErrJobLeaseLost` 错误契约完成跨层协作）：

```go
type JobExecutor func(ctx context.Context, job repo.ClaimedJob) ([]byte, error)
```

在 `cmd/worker/main.go` 中，两者才被真正组装起来：`JobConsumer` 抢占租约后调用 `c.exec(execCtx, claimed)`，由 `internal/worker.Executor` 按 `OBSERVATION_MODE` 构造 fixture 三工具或 scenario 六工具 `Registry`、选择 `LLMClient`、注入租约栅栏 `StepRecorder`/`LLMCallRecorder` 并运行 `agent.Loop.RunForJob`。v0.4 起同一 API/Worker 双进程架构支持启动多个 Worker 实例。

---

## 2. 系统全景与一次诊断的生命线

```mermaid
sequenceDiagram
    autonumber
    actor U as Client
    participant API as cmd/api (Gin)
    participant RD as Redis 8.2
    participant PG as PostgreSQL 18.7
    participant PUB as OutboxPublisher
    participant MQ as RabbitMQ 4.4
    participant CON as JobConsumer + Agent

    U->>API: POST /api/v1/tickets/:id/diagnose (X-API-Key, Idempotency-Key)
    API->>PG: Auth 查 users.api_key_hash
    API->>RD: DefaultRateLimit (60/m) + DiagnoseRateLimit (3/m, 10/m)
    Note over API,RD: Redis 不可用时 diagnose fail-closed 返回 503
    API->>PG: READ COMMITTED 事务: 锁工单 -> 插 job -> 插 outbox -> OPEN转IN_PROGRESS
    API-->>U: 202 Accepted (HTTP 请求至此结束)

    PUB->>PG: 每 2s SKIP LOCKED 认领 PENDING/过期租约 -> PUBLISHING (token, lease)
    PUB->>MQ: 事务外 mandatory + persistent + Publisher Confirm
    PUB->>PG: 确认后按 token 栅栏 MarkSentFenced (status=1)

    MQ-->>CON: Manual Ack 投递 {"job_id", "expected_attempt"}
    CON->>PG: ClaimJob (status=0 AND attempt=expected -> RUNNING, token, 60s租约)
    CON->>CON: Agent Loop (总超时 45s, 最多 10 次 LLM / 10 次 Tool, 默认输出 2048 tokens)
    CON->>PG: 每步经租约栅栏写 job_steps / job_llm_calls (共享 event_seq)
    CON->>PG: CompleteJob (验 status=1 + token + lease>NOW -> SUCCEEDED)
    CON->>RD: 仅 RowsAffected=1 时 best-effort 写报告缓存 (TTL 1h)
    CON->>MQ: Ack

    U->>API: GET /api/v1/jobs/:id/report
    API->>RD: DefaultRateLimit (Redis 挂则降级内存限流)
    API->>PG: GetStatusByID 校验归属(404) + SUCCEEDED(409)
    API->>RD: 读 opsdesk:report:job:<id> (miss/异常回源 PG)
    API-->>U: 200 OK (结构化 JSON 报告)
```

---

## 3. 任务状态机与时间参数总表

```mermaid
stateDiagram-v2
    [*] --> PENDING: SubmitDiagnosis (attempt=0)
    PENDING --> RUNNING: ClaimJob (attempt+1, run_token, lease=60s)
    RUNNING --> SUCCEEDED: CompleteJob (验 token + lease>NOW)
    RUNNING --> PENDING: RetryJob (ErrRetryableLLM 且 attempt<max, 5s/30s Outbox)
    RUNNING --> FAILED: FailJob (不可重试或达上限)
    RUNNING --> PENDING: LeaseReaper (lease<=NOW 且 attempt<max, 补 Outbox)
    RUNNING --> FAILED: LeaseReaper (lease<=NOW 且 attempt>=max)
    SUCCEEDED --> [*]
    FAILED --> [*]
```

| 参数 | 值 | 所在代码 | 为什么这样定 |
|---|---|---|---|
| 单次 Tool 超时 | `5s` | `internal/agent/loop.go` | 防止单个工具卡死耗尽整轮预算 |
| 单次 LLM 超时 | `15s` | `internal/agent/loop.go` | 避免上游模型长尾阻塞整个 Worker 槽位 |
| Agent 总超时 | `45s` | `internal/service/job_consumer.go` | **必须严格小于 60s 租约**，留出 15s 缓冲完成 DB 回写与 Ack |
| Worker 租约 (`lease_until`) | `60s` | `internal/service/job_consumer.go` | 崩溃失联的判定窗口，配合 `run_token` 防止僵尸覆盖 |
| Lease Reaper 轮询 | `15s` | `internal/service/lease_reaper.go` | 平衡恢复及时性与 PG 扫表开销（走 `idx_jobs_status_lease`） |
| 可重试延迟 | `5s` / `30s` | `internal/service/job_consumer.go` / `lease_reaper.go` | 给上游限流/抖动留恢复窗口，统一由 Outbox `available_at` 调度 |
| 终态报告缓存 TTL | `1h` | `internal/cache/redis.go` | `SUCCEEDED` 报告不可变，适合长 TTL Cache-Aside |
| 默认输出 Token 预算 | `2048` | `internal/agent/loop.go` | Worker、Eval Agent 与 Fixed Workflow 共用默认来源，避免运行时与实验预算漂移；显式正数可覆盖 |

---

## 4. 运行入口、观测来源与能力边界

| 路径 | 入口 | 工具 / 观测数据 | 能力与边界 |
|---|---|---|---|
| HTTP API | `cmd/api` | Gin 路由 + PostgreSQL（用户/工单/任务/报告）+ Redis（限流与终态报告缓存） | 标准库 `http.Server` 固定读/写/空闲超时，收到 SIGINT/SIGTERM 后以独立 10s 宽限期 `Shutdown`，超时再 `Close`；监控/观测数据仍不可由 API 选择路径 |
| 默认 Worker | `cmd/worker` | 默认 `OBSERVATION_MODE=fixture` 使用 3 个内置 fixture 工具；`OBSERVATION_MODE=scenario` + `SCENARIO_ID` 启动时加载 `testdata/scenarios` 下固定场景并使用同一 `NewScenarioRegistry` 六工具；LLM 支持默认 `mock` 与 `openai` | 使用真实 PostgreSQL、RabbitMQ 与异步任务链路；scenario 模式要求真实工单服务与场景根服务一致，按场景 TaskScope 授权且不读取评测答案；DemoMock 仍只调用三工具最小脚本，完整六工具链路由真实模型/脚本化 Mock 验证；`search_knowledge` 仍未装配 |
| Scenario / Eval | `cmd/eval`、`internal/agent` scenario 测试入口 | `NewScenarioRegistry` 注册 6 个只读工具；观测来自合成 `Scenario`；固定参考时间与 2 跳 `TaskScope` 授权 | 支持 fixed 固定六步基线与动态 Agent；默认 `mock` 仅验证评测程序流程，不代表真实模型质量；真实模型需显式配置 `LLM_*` 与费用风险 |
| 知识库 / `search_knowledge` | `cmd/ingest`、`internal/repo/knowledge.go`、`internal/agent/knowledge_tool.go` | 版本化 Markdown 文档与章节分块、`pg_trgm` 检索、授权过滤与 `knowledge_chunk` 辅助事实 | 独立 PostgreSQL 集成验收覆盖入库/版本/授权检索/工具；默认 Worker 缺少可信用户知识 `access_scope` 来源，保持 fail-closed 不装配；不从工单服务名或模型参数推导 scope |
| Bench | `cmd/bench` | 生产 `OutboxPublisher` / `JobConsumer` 核心实现 + 固定 `200ms` 模拟执行器；真实 PostgreSQL 隔离 schema 与 RabbitMQ 独立队列 | 单个 Go 进程内创建 1/2/4 组逻辑 Worker 协程并共享连接池；不调用 Agent Loop/外部 LLM；不代表多主机、多 OS 进程或真实模型吞吐 |

### 4.1 Docker Compose 全系统演示与镜像交付（Step 6）

开发与验收继续使用 `docker-compose.yml`（仅 PostgreSQL / Redis / RabbitMQ，固定端口与开发卷）。演示使用独立完整的 `docker-compose.demo.yml`（project `opsdesk-demo`，可用 `DEMO_PROJECT` 覆盖），不复用开发网络、队列、Volume 或 `.env`。

| 服务 | 镜像/构建 | 内部端口 | 宿主机端口 | 健康检查 | 依赖 | 数据持久化 |
|---|---|---|---|---|---|---|
| `postgres` | `postgres:18.7` | 5432 | 无 | `pg_isready` | 无 | `demo_pg18:/var/lib/postgresql` |
| `redis` | `redis:8.2`（固定 digest） | 6379 | 无 | `redis-cli ping` | 无 | 无（独立实例缓存） |
| `rabbitmq` | `rabbitmq:4.4.2-management` | 5672 / 15672（仅内部） | 无 | `rabbitmq-diagnostics -q ping` | 无 | `demo_mq44:/var/lib/rabbitmq` |
| `init` | `Dockerfile` 的 `runtime` 阶段（`opsdesk-demo-backend:local`） | 无 | 无 | 无（一次性退出码） | `postgres` healthy | 无（执行迁移/Seed） |
| `api` | 同上 | 8080 | 无 | 镜像内 `wget` 访问 `/healthz` | `postgres`、`redis` healthy + `init` 成功退出 | 仅通过 PostgreSQL |
| `worker` | 同上 | 无业务端口 | 无 | 不伪造 `/healthz` | `postgres`、`redis`、`rabbitmq` healthy + `init` 成功退出 | 仅通过 PostgreSQL/RabbitMQ |
| `web` | `web/Dockerfile`（`opsdesk-demo-web:local`） | 80 | `127.0.0.1:${DEMO_HTTP_PORT:-8080}` | 镜像内 `wget` 访问 `/healthz` | `api` healthy | 无（静态产物） |

- **Go 镜像**：`golang:1.27.5` 构建 `api`、`worker`、`migrate`、`seed` 四个静态二进制；`alpine:3.22` 运行阶段仅复制二进制、CA 证书、`db/migrations` 与 `testdata/scenarios`，以 UID 10001 非 root 运行，`CMD ["/app/api"]` exec 形式保证主进程接收 SIGTERM。`Dockerfile` 只复制必要路径，配合 `.dockerignore` 排除 `.env*`、`.git`、评测答案、历史结果、知识库与前端源码。
- **Web 镜像**：`node:24.22.3-alpine` 执行 `npm ci` 与 `npm run build`；`nginx:1.31.10-alpine` 仅复制 `dist` 与 `web/nginx.conf`。Nginx 将 `/api/` 代理到 `http://api:8080/api/`、`/healthz` 代理到 `http://api:8080/healthz`，默认转发 `X-API-Key` / `Idempotency-Key` / `Content-Type` 且不记录请求头；SPA 深链接回退 index，缺失 API/静态资源保持 404，`/assets/` 长缓存、`index.html` 不缓存，API 响应 `Cache-Control: no-store`。
- **初始化与迁移**：`init` 使用 `restart: "no"` 和 `/app/migrate up && /app/seed`；`cmd/migrate` 复用 `internal/config` 的 `POSTGRES_HOST/PORT/USER/DB/PASSWORD` 与 URL 编码，DSN 使用 `pgx5://` 且不包含密码，密码经 `PGPASSWORD` 传递；不依赖 LLM/MQ/Redis。Seed 保持 `ON CONFLICT (username) DO NOTHING`，重复初始化不增用户、不轮换密钥。
- **凭据与默认保护**：`make demo` 若 `.env.demo` 不存在则以 `umask 077` 生成随机凭据（权限 600）；存在演示 Volume 但缺少 `.env.demo` 时明确报错，不静默重建/删除卷。Worker 的 `LLM_MODE=scripted`、`OBSERVATION_MODE=scenario`、`SCENARIO_ID=case-001` 为 Compose 字面值，不注入 `LLM_*` 密钥，默认不调用收费模型。`make demo-key` 仅在主动执行时输出指定用户本地演示密钥。
- **生命周期**：`api` 与 `worker` 设置 `stop_grace_period: 20s` 覆盖既有 10s 关闭/drain 宽限期；Makefile 保留全部开发/验收目标，并新增 `demo`、`demo-key`、`demo-ps`、`demo-logs`、`demo-down`。`make demo` 验证 `init` 退出码 0 与 Web/`/healthz`/未认证 401；`make demo-down` 保留数据卷与凭据文件。

---

## 5. 关键设计决策（ADR 精要）

1. **为什么不用“先 SELECT 再 INSERT”做幂等？**
   并发下两个相同 `Idempotency-Key` 会同时查到不存在并冲突。改用 `ON CONFLICT (user_id, idempotency_key) DO NOTHING RETURNING id` 由数据库唯一索引仲裁；且**必须先抢插再检查工单是否 `RESOLVED`**，这样工单关闭后，原请求的幂等重放依然能成功返回已有任务。
2. **为什么引入 Transactional Outbox 而不是提交接口直接发 RabbitMQ？**
   跨 DB 和 MQ 没有分布式事务。把 `diagnosis_jobs` 和 `outbox_events` 写进同一个 PG 事务，提交后由 `OutboxPublisher`（支持多实例并发）通过短事务 `FOR UPDATE SKIP LOCKED` 认领到 `PUBLISHING(2)` 并签发 `publish_token + lease_until`，在事务外发 MQ，收到 Confirm 后按令牌栅栏标 `SENT(1)`。MQ 宕机时事件留在 PG 持续指数退避（上限 60s，不标 DEAD），恢复后自动补发；批次建立连接整体失败时只重试当前事件并批量释放其余未尝试事件（不增加其 attempts），避免逐条拨号；若 Publisher 确认后崩溃未标 `SENT`，租约到期重发也由消费端 `ClaimJob` 幂等兜底。
3. **为什么消息里要同时带 `job_id` 和 `expected_attempt`？**
   区分三个容易混淆的字段：
   - `attempt`：数据库里该任务已经开始执行过几次；
   - `expected_attempt`：这条 MQ 消息是针对哪一轮调度发出的（初发 `0`，第 1 次失败后重试发 `1`）；
   - `run_token` + `lease_until`：当前正在运行的 Worker 是否仍持有有效所有权。
   没有 `expected_attempt`，一条延迟到达的旧消息（`0`）可能会把正处于延迟等待期的重试任务提前抢跑。
4. **为什么连写 `job_steps` 审计表都要加租约栅栏？**
   如果旧 Worker 卡死超过 60s 被 Reaper 回收并交给了新 Worker，旧 Worker 突然苏醒后继续写 `job_steps` 会污染审计记录并继续烧大模型配额。`InsertStepFenced` 在短事务内锁任务行校验 `status=1 AND run_token=$2 AND lease_until>NOW()`，失败返回 `ErrJobLeaseLost`，`Agent Loop` 立即中止。
5. **为什么 Redis 故障时“查报告/普通接口”降级放行，而 `POST /diagnose` 返回 `503`？**
   读操作和普通工单 CRUD 成本低，Redis 挂了回源 PG / 切单机有界 `MemoryLimiter(10_000)` 以**保可用**；`POST /diagnose` 会触发高成本大模型调用，Redis 挂了失去全局配额保护，必须 **fail-closed 返回 `503` 保成本**。且查报告永远先经 PG `GetStatusByID` 验归属，绝不让缓存绕过越权防护。
6. **Agent 报告校验与人工确认的能力边界是什么？**
   需要区分四件独立的事：
   - **结构与事实校验（`parseDiagnosisReport` + `FactIndex` + `observationGapTracker`）**：校验 JSON 合法性、拒绝未知字段与尾部垃圾、校验字段类型与必填项、`evidence[].step_no` 必须指向成功执行的步骤且 `fact_id` 经 `(job_id, attempt_no, step_no, fact_id)` 四元组回填原值，禁止编造/跨步/失败步骤证据；新报告统一为 v0.2，校验 `report_version`（必须为 `v0.2`）、`diagnosis_status`（`SUPPORTED`/`SUSPECTED`/`INCONCLUSIVE`/`NO_ANOMALY`）与观测证据的匹配关系，并落实第 9、10 条的观测缺口与事实引用严格规则；但**无法替代人工复核业务处置决策**。
   - **`needs_human_confirmation` 字段**：解码层使用 `*bool` 强制要求模型显式返回布尔值（缺省或 `null` 均拒收），显式保留 `true`/`false`。
   - **工单业务分离**：诊断任务 `SUCCEEDED` 不会自动关闭工单，最终仍需用户人工核实后通过 `PATCH /api/v1/tickets/:id` 置为 `RESOLVED`。
   - **重试预算上限**：`MaxLLMCalls=10` / `MaxToolCalls=10` 是**单次 attempt** 的计数预算（满工具预算时以 `Tools: nil` 收敛一次）；若触发可重试错误最多执行 3 次 attempt，实际还受单轮 `45s` 执行超时与错误路径约束。

7. **为什么 Worker、Eval Agent 与 Fixed Workflow 要共用默认输出 Token 预算？**
   - 三处入口曾分别硬编码 `1024` 或依赖 `NewLoop` 默认值，导致默认 Agent 使用 `1024` 而 Fixed Workflow 使用 `2048`，运行时行为与 Fixed/Agent 对照预算不一致。
   - 现在 `internal/agent/loop.go` 的 `defaultMaxTokens = 2048` 是唯一默认来源；Worker 与 Eval Agent 通过非正数参数复用 `NewLoop` 默认回退，Fixed Workflow 使用同一默认常量；显式正数预算仍可作为自定义/测试覆盖。
   - 该调整只统一默认来源，不改变工具/模型调用次数、超时或租约；历史 C6 归档不等同于统一预算后的重新评测结果。

8. **评测报告的可信度边界是什么？**
   - C6 四份归档 JSON 的顶层与逐次调用模型均为 `deepseek-flash`；历史 R2 中 Fixed 使用默认 `2048`，而 Agent 入口仍显式传入 `1024`，两组预算并不一致。
   - 历史 C6 仅包含 15 个合成案例（`dev` 10 + `holdout` 5），`finish_reason=length` 消失与指标变化不能被单独归因于 Token 上限调整；详细统计、局限性见 [c6-eval-report.md](c6-eval-report.md)。
   - 当前文档不宣称已完成统一预算、新 Prompt 或新证据协议下的真实模型复测。

9. **为什么 NO_ANOMALY 需要未恢复观测缺口追踪？**
   - `internal/agent/observation_gap.go` 的 `observationGapTracker` 在每次 `RunForJob` / `RunFixedWorkflowForJob` 内独立创建，只保存在内存中，不跨 Job/Attempt 共享，不写入数据库、审计或模型消息。
   - 查询身份为工具名 + 规范化 JSON 参数（对象键顺序与空白不影响）。实际观测查询失败（超时、`ErrToolDataUnavailable`、执行错误、无效输出、事实提取/附加失败）形成缺口；同一查询后续合法成功仅解除自身缺口；其他服务/窗口/工具成功不能清除原失败；合法空结果属于成功；重复调用拦截不创建也不清除缺口；未授权/非法参数请求不视为实际观测查询。
   - `NO_ANOMALY` 必须同时具备当前观测事实且不存在未恢复缺口；该机制只能防止已知未恢复查询失败被忽略，不能证明模型调查了所有潜在故障。

10. **v0.2 事实引用严格校验如何工作？**
   - Agent Loop 与 Fixed Workflow 通过 `internal/agent/execution.go` 共用工具超时、`ExecuteAudited`、脱敏输出、事实附加、审计写入、成功步骤登记与观测缺口更新；`internal/agent/report.go` 集中报告类型、严格协议解码与事实回填。二者只保留各自的调度、预算与收敛差异。
   - `FactIndex` 在 `job/attempt/step/fact` 四元组之外维护成功步骤事实状态：`FactStepNotRegistered`、`FactStepNoFacts`、`FactStepHasFacts`；失败步骤、作用域错误、非法或重复 Fact ID 不登记，已成功步骤不可被后续登记覆盖。Fact ID 规范形式为 `s<stepNo>_f<positiveOrdinal>`，同一批先完整校验再统一写入。
   - v0.2 报告引用已登记有 Facts 的步骤必须使用有效 `fact_id`；只有 `FactStepNoFacts` 的成功步骤允许 `step_no + 非空 detail` 兼容；索引为空、作用域不匹配、未登记或异常状态必须拒绝，不降级为自由文本。
   - 每条 evidence 独立校验，任意非法证据导致整份报告拒绝；程序从索引回填原始 `Fact` 并生成 `detail`，模型提供的 `detail` 不生效；模型提交 `fact` 对象继续拒绝；新生成报告必须显式包含全部 v0.2 协议字段，旧五字段降级路径已删除，仅历史已存储报告保持原样读取且不补造字段。
   - **能力边界**：可验证程序登记的事实引用与证据一致性，不能证明模型对事实的解释一定正确，不能直接证明真实根因与事实之间存在因果关系，也不能宣称完全消除模型幻觉。

11. **工单状态并发更新如何避免回退？**
   - 手动 `PATCH` 使用 `UPDATE tickets ... WHERE user_id=$ AND id=$ AND status=<old>` 的条件更新（CAS），不新增 `version` 列或全局锁。
   - 条件未命中时在当前用户范围内重读：已到目标状态按同状态幂等重放返回，被推进到更高状态返回 409，不存在/非本人保持 404；提交诊断事务在 `GetByIDForUpdate` 行锁下同样用带旧状态条件的 `UpdateStatusTx`，避免 OPEN → IN_PROGRESS 覆盖并发人工推进。

12. **API 如何优雅停机？**
   - `cmd/api` 使用标准库 `http.Server` 托管 Gin，固定 `ReadHeaderTimeout/ReadTimeout/WriteTimeout/IdleTimeout`；同步 `net.Listen` 使端口占用立即报错，`SIGINT/SIGTERM` 触发 `Shutdown`（独立 10s 宽限期）；正常 `Shutdown` 完成保证在途请求结束后释放连接池与 Redis。超时后 `Close` 只强制关闭连接并让 `Serve` 返回，不等待也不保证所有 Handler goroutine 已结束；`http.ErrServerClosed` 按正常关闭处理。

13. **Worker 如何在保持默认 fixture 的前提下支持六工具场景演示？**
   - `internal/worker.Executor` 提取自 `cmd/worker` 最小执行装配：fixture 模式复用原有三工具；scenario 模式加载服务端固定目录中的单个合法 `Scenario`，用共享 `scenario.BuildScenarioTaskScope` 构造两跳授权与共享存储工具策略，再调用 `agent.NewScenarioRegistry`。`cmd/eval` 复用同一 TaskScope 构造函数，Worker 不依赖 `internal/eval`。
   - 每个真实 Job 使用 DB 中的 JobID/TicketID/TicketSnapshot/AttemptNo/run_token 执行，构造独立 TaskScope/Registry/FactIndex/步骤与观察状态；真实工单服务必须与场景根服务一致，否则作为不可重试安全失败结束，避免 fixture 回退或伪造成功。
   - 场景工具构造器复制 map/slice，共享场景保持只读；Worker 只读运行观测结构，不接触评测答案文件，也不把场景 ID/路径写入模型消息。DemoMock 在 scenario 模式下仍只做三工具最小脚本，六工具完整验证通过脚本化 Mock 端到端验收与真实模型路径实现。

14. **Step 5 React 工作台与脚本化演示的边界是什么？**
    - `web/` 是独立 React 19 + TypeScript strict + Vite + Tailwind CSS + React Router + Lucide React 工程，使用原生 Fetch；Vite 仅代理 `/api` 与 `/healthz` 到本地 Go API，不开放任意 CORS。API Key 沿用 `X-API-Key`，只保存在页面内存，刷新后通过 URL 中的工单/任务 ID 与重新输入的密钥恢复。
    - 前端只新增 `GET /api/v1/tickets/:id/jobs` 这一只读接口：先校验工单归属，再以 `ticket_id + user_id` 约束分页查询并返回安全投影，按 `created_at DESC, id DESC` 排序；不修改数据库、任务状态机、消息格式或缓存语义。
    - 诊断提交在用户明确操作时为每个意图生成新 `Idempotency-Key`；同一次网络不确定重试复用原 Key，创建与诊断拆成两个请求并处理“工单已创建、诊断失败”的部分成功。轮询使用有界 `setTimeout`，可见性暂停、终态停止、429 退避，认证失效或切换用户时取消请求并清空旧数据。
    - 证据回溯严格按最终成功 AttemptNo 定位 Tool Step，再按 `fact_id` 定位 `output_json.facts` 并高亮；禁止跨 Attempt 仅按 StepNo 匹配。报告区分四种 v0.2 状态，历史报告只读兼容且不伪造协议字段。
    - `LLM_MODE=scripted` 只支持 `case-001` 且要求 `OBSERVATION_MODE=scenario`，实现复用既有 `LLMClient`、Agent Loop、审计与 FactIndex；调用序列根据真实工具结果与工具授权 schema 推导，最终报告引用真实 `fact_id`，缺失关键观测时保守 `INCONCLUSIVE`，不读取 `eval_specs.json`。旧 `mock`（DemoMock 三工具）与 `openai` 行为保持兼容。

15. **Step 6 为什么使用独立演示 Compose 文件而不是覆盖合并开发文件？**
    - 开发/验收 Compose 只需三个基础设施服务并绑定固定本机端口；演示需要七个服务、独立 project/network/volume、随机 `.env.demo`、Nginx 入口和固定脚本化 Worker 配置。用完整 `docker-compose.demo.yml` 比维护覆盖文件合并更直观，也避免误改开发端口映射、环境变量、Volume 名称或让开发 `make up/acceptance` 启动演示 Worker。
    - `init` 与业务服务通过 `service_completed_successfully` 串联，迁移失败时不启动依赖不完整的 API/Worker；`make demo` 用 Compose `--wait` 实测兼容一次性 init 正常退出（exit 0），随后额外核对 init 退出码与外部 Web/API 探活，避免把“容器运行”误当作“系统可用”。
    - 迁移程序改用 `config.DatabaseURL()` 派生无密码 `pgx5://` DSN + `PGPASSWORD`，同时保留本地默认地址与 `ErrNoChange` 语义；这样同一二进制在 `127.0.0.1` 本地与 `postgres` 容器服务名下行为一致且不会在错误日志中回显密码。
    - 演示 Worker 的 `LLM_MODE` 等变量在 Compose 中固定为字面值，故意不从宿主环境插值，避免用户开发 `.env` 或 Shell 中的 `LLM_MODE=openai` 意外触发收费模型；演示默认边界明确为合成场景 + 脚本化演示。

---

## 6. 源码快速导航与对应验证测试

| 想理解的机制 | 核心源码位置 | 对应自动化测试 |
|---|---|---|
| API Key 哈希鉴权 | `internal/middleware/auth.go` | `go test -v ./internal/middleware -run TestAuth` |
| 限流与分级降级 | `internal/middleware/ratelimit.go`, `internal/cache/redis.go` | `go test -v ./internal/middleware ./internal/cache` |
| 幂等 + Outbox 事务与多实例并发 | `internal/service/job.go`, `internal/repo/job.go`, `internal/repo/outbox.go` | `TestAcceptance_IdempotencyAndConflict`, `TestAcceptance_OutboxPublishLeaseAndTokenFence` |
| 工单状态 CAS 与并发提交 | `internal/service/ticket.go`, `internal/repo/ticket.go`, `internal/service/job.go` | `TestAcceptance_TicketStatusCASAndTransitions` |
| API HTTP 生命周期与优雅停机 | `cmd/api/main.go` | `go test -v ./cmd/api` |
| MQ Confirm / Outbox 故障恢复 | `internal/mq/rabbitmq.go`, `internal/service/outbox_publisher.go` | `TestAcceptance_MQAndRedisFaultTolerance`, `TestAcceptance_OutboxCrashRecoveryAndDuplicateDelivery` |
| 原子抢占 / 优雅停机 / 缓存回写 | `internal/service/job_consumer.go`, `internal/repo/job.go` | `TestAcceptance_MultiConsumerSingleClaimPerAttempt`, `TestAcceptance_JobConsumerGracefulShutdown*` |
| 租约恢复与防僵尸写入 | `internal/service/lease_reaper.go`, `internal/repo/job_step.go`, `internal/repo/job_llm_call.go` | `TestAcceptance_WorkerCrashLeaseRecovery`, `TestAcceptance_MultiReaperSingleRecoveryAndStaleTokenFence` |
| 6 个只读工具与 `TaskScope` 授权 | `internal/agent/tools.go`, `internal/agent/tools_v2.go`, `internal/scenario/scope.go` | `go test -v ./internal/agent ./internal/scenario` |
| 知识库分块、版本回滚与授权检索 | `internal/knowledge/chunker.go`, `internal/repo/knowledge.go`, `internal/agent/knowledge_tool.go` | `TestSearchKnowledgeToolUsesRepositoryAuthorizationAndVersionFilters` |
| LLM 协议、上下文预算与事实索引 | `internal/agent/openai.go`, `internal/agent/context_budget.go`, `internal/agent/facts.go` | `go test -v ./internal/agent -run 'TestOpenAI\|TestTrimMessages\|TestFact'` |
| Agent Loop、总预算与 v0.2 报告校验 | `internal/agent/loop.go`, `internal/agent/report.go`, `internal/agent/facts.go` | `go test -v ./internal/agent -run 'TestLoopRun\|TestDefaultOutputTokenBudget\|TestV2'` |
| Agent/Fixed 共享步骤执行与审计 | `internal/agent/execution.go`, `internal/agent/fixed_workflow.go` | `go test -v ./internal/agent -run 'TestLoopRun\|TestRunFixedWorkflow'` |
| 离线 DemoMock 与脚本化模式 | `internal/agent/demo_mock.go`, `internal/agent/scripted_demo.go`, `internal/agent/llm.go` | `go test -v ./internal/agent -run 'TestScriptedDemo\|TestDemoMock\|TestLoopRun'` |
| React 工作台与只读历史接口 | `web/src/`, `internal/handler/job.go`, `internal/service/job.go`, `internal/repo/job.go` | `cd web && npm run lint && npm run build`；`TestAcceptance_TicketJobHistoryOwnershipPagination` |
| Worker 场景装配与端到端链路 | `internal/worker/executor.go`, `internal/scenario/scope.go`, `cmd/worker/main.go` | `TestAcceptance_WorkerScenarioHTTPEndToEnd`, `TestAcceptance_WorkerScenarioJobIsolationAndFixtureMode` |
| 观测缺口与 NO_ANOMALY 边界 | `internal/agent/observation_gap.go`, `internal/agent/observation_gap_test.go` | `go test -v ./internal/agent -run 'TestNoAnomaly\|TestObservationGap\|TestFixedWorkflow.*ObservationGap'` |
| 离线评测与多实例压测 | `internal/eval/scorer.go`, `cmd/eval/main.go`, `cmd/bench/main.go` | `go test -v ./internal/eval ./cmd/bench` |
| Docker 交付、迁移 DSN 与代理配置 | `Dockerfile`, `docker-compose.demo.yml`, `cmd/migrate/main.go`, `web/Dockerfile`, `web/nginx.conf`, `Makefile` | `go test ./cmd/migrate`；`make demo` 隔离 project 验收（构建/启动/浏览器/重启/异常） |
| 跨用户 404 越权防护 | `internal/repo/ticket.go`, `internal/service/job.go` | `TestAcceptance_CrossUserAccessDenied` |

运行全套端到端集成验收测试：`make acceptance`（基于本地 Docker Compose 的真实 PG、Redis、RabbitMQ 与 Mock LLM，带 `-race`）。
