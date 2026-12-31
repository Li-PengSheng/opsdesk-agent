# OpsDesk

OpsDesk 是一个用 Go 编写的工单与异步故障诊断系统：React 工作台提交运维工单，Go API 将诊断任务写入 PostgreSQL 与 Transactional Outbox，经 RabbitMQ 投递给 Worker；Worker 在只读白名单工具与严格预算内执行 Agent Loop，记录步骤、模型调用与 Trace，并生成带 `fact_id` 证据引用的 v0.2 诊断报告。仓库同时提供一条命令启动完整容器化演示环境。

> 默认演示是**明确的本地脚本化模式**（`LLM_MODE=scripted`、`OBSERVATION_MODE=scenario`、`SCENARIO_ID=case-001`），观测数据来自合成场景，不调用收费 LLM，也不代表真实 AI 自主决策效果。PostgreSQL、Redis、RabbitMQ、Outbox、Worker 租约与六工具链路均为真实执行。

## 界面截图

以下截图来自本地 React 工作台连接真实 Go API / Worker 的运行页面，不包含真实 API Key 或私人数据。

| 工单中心 | 诊断工作台（Trace 与报告） |
| --- | --- |
| ![工单中心](docs/screenshots/01-tickets.png) | ![诊断工作台](docs/screenshots/03-workbench-1440.png) |

![点击证据定位步骤与事实](docs/screenshots/04-evidence-highlight.png)

## 系统架构

```mermaid
flowchart LR
    U[浏览器 React 19 工作台] -->|同源 /api /healthz| N[Nginx 正式构建与反向代理]
    N -->|X-API-Key / Idempotency-Key| API[cmd/api Gin HTTP]
    API --> RD[(Redis<br/>限流 / 报告缓存)]
    API --> PG[(PostgreSQL 18.7<br/>用户 / 工单 / 任务 / Outbox)]
    PG -->|SKIP LOCKED 租约认领| PUB[OutboxPublisher]
    PUB -->|Publisher Confirm| MQ[RabbitMQ 4.4]
    MQ -->|Manual Ack / 原子抢占| CON[JobConsumer + Worker]
    CON --> AGENT[Agent Loop<br/>六工具 / 事实引用 / 审计]
    AGENT -->|步骤 / 模型调用 / 报告| PG
    PG --> API
    INIT[init: migrate up && seed] --> PG
    subgraph Docker["独立演示环境 docker-compose.demo.yml / opsdesk-demo"]
        PG
        RD
        MQ
        INIT
        API
        CON
        N
    end
```

## 核心技术亮点

- **事务幂等与 Transactional Outbox**：`(user_id, idempotency_key)` 唯一约束仲裁并发提交；锁工单并保存不可变快照，任务、Outbox 事件与状态更新同事务提交。Publisher 在事务外发布，Confirm 后按 `publish_token` 栅栏标记；语义为 at-least-once。
- **多实例抢占、租约与恢复**：Outbox 使用 `FOR UPDATE SKIP LOCKED` 与发布租约；Consumer 以 `status + attempt` 原子抢占并持有 `run_token + lease_until`，步骤、模型调用与终态写入均受同一栅栏保护；Reaper 按过期租约恢复，Consumer 停机先停止投递再限时 drain。
- **受控只读 Agent**：最多 10 次工具调用 / 10 次模型请求、45 秒总超时、16 KiB 工具输出上限；六工具场景模式按任务范围授权，只读白名单 + 参数校验 + 审计脱敏。
- **事实与严格报告**：程序从工具输出提取 `facts` 并注入固定 `fact_id`，模型只提交 `step_no + fact_id`，由程序回填原值与 `detail`；v0.2 报告强制校验状态、原因码、证据与观测缺口，禁止跨 Attempt/失败步骤/伪造事实。
- **可靠降级**：Redis 故障时普通接口降级为有界内存限流、报告回源 PostgreSQL；`POST diagnose` fail-closed 返回 503。Web 与 API 同源代理，不开放任意来源 CORS。
- **可复现交付**：多阶段 Go 与前端镜像、非 root 运行、独立演示 Compose project / Network / Volume / 随机凭据，以及 Nginx SPA history fallback 与缓存策略。

## Docker Compose 快速启动

宿主只需要 **Docker、Docker Compose v2、GNU Make**，以及基础工具 **OpenSSL、curl**；不需要安装 Go、Node、npm、PostgreSQL、Redis 或 RabbitMQ。首次构建需要网络拉取基础镜像与前端 npm 依赖。

```sh
git clone https://github.com/Li-PengSheng/opsdesk-agent.git
cd opsdesk-agent
make demo
make demo-key
```

然后打开 <http://127.0.0.1:8080>，点击「连接 API Key」，粘贴 `make demo-key` 在当前终端输出的本地演示密钥。密钥保存在本地 `.env.demo`，重启时保持有效；不要将 `.env.demo` 或密钥提交到 Git、分享给他人或写入截图、日志与聊天记录。

`make demo` 会：

1. 在 `.env.demo` 不存在时用 `openssl rand` 生成随机 PostgreSQL 密码、RabbitMQ 密码与 Alice/Bob API Key，并以 `umask 077`（权限 600）保存；已有文件不会被覆盖。
2. 构建 Go 后端镜像（`api`、`worker`、`migrate`、`seed`）与 React 正式产物 Nginx 镜像。
3. 以独立 project `opsdesk-demo` 启动 `postgres`、`redis`、`rabbitmq`、`init`、`api`、`worker`、`web` 七个服务；健康检查就绪后运行 `init`（`migrate up && seed`），成功后退出。
4. 等待健康检查，核对 `init` 退出码为 0，并验证 Web、`/healthz` 与未认证 API 返回 401。
5. Worker 固定使用 `LLM_MODE=scripted`、`OBSERVATION_MODE=scenario`、`SCENARIO_ID=case-001`，不会继承开发 `.env` 或 Shell 中的 OpenAI 配置，不发起收费请求。

常用命令：

```sh
make demo-ps                  # 查看演示系统状态
make demo-logs                # 查看全部演示服务日志；可加 SERVICE=worker
make demo-key                 # 显示默认 alice 的本地演示 API Key
make demo-key DEMO_USER=bob   # 显示 bob 的本地演示 API Key
make demo-down                # 停止并移除演示容器，保留演示数据卷与 .env.demo
```

- 默认入口为 `127.0.0.1:8080`；如端口被占用，使用 `export DEMO_HTTP_PORT=18080` 后执行同一组 `make` 命令即可，不会自动停止或占用已有服务。
- 重复执行 `make demo` 复用构建缓存、凭据与数据卷，不会重复创建用户、删除工单、轮换密钥、重置历史任务或清空队列。
- 若演示数据卷已存在但 `.env.demo` 丢失，`make demo` 会报错并说明恢复/清理方式，不会静默覆盖密钥或自动删除数据卷。
- 仅使用 `docker-compose.yml` 的原有开发/验收流程（`make init`、`make up`、`make acceptance`）保持独立，不会启动演示 Worker，也不会消费开发或验收队列。
- 彻底清理演示数据的方法与风险见 [本地开发与详细验证指南](docs/DEVELOPMENT.md#彻底清理演示环境会删除演示数据)。

## 一次完整诊断操作流程

1. 在终端执行 `make demo-key`，复制当前终端显示的 Alice 本地演示密钥。
2. 浏览器打开 <http://127.0.0.1:8080>，点击「输入 API Key 并连接」，粘贴密钥（密钥仅保存在页面内存）。
3. 在「工单中心」点击「新建工单」，选择 **case-001 gateway-api 场景工单** 模板（服务名 `gateway-api`），点击「创建并诊断」。
4. 进入 `/tickets/:ticketId/jobs/:jobId` 诊断工作台，等待任务从 `PENDING` → `RUNNING` → `SUCCEEDED`；报告显示 `SUPPORTED / pool_exhausted`。
5. 工作台时间线展示真实执行的 **17 个 Trace 事件**：8 个工具步骤、覆盖 6 种工具、9 次脚本化模型调用；右侧证据包含 Step 8 `s8_f1`（`postgres` 连接池使用率 `99%`）与 Step 7 `s7_f1`（`order-service` 日志错误组 `db connection pool wait timeout`，`164` 次）。
6. 点击证据卡片，中栏自动筛选工具步骤、展开并高亮对应 Step 与 `fact_id`；刷新工作台 URL 后重新输入 API Key 可从真实 API 恢复工单、任务、Trace 与报告。
7. 确认诊断结果后，在左侧点击「人工确认关闭工单」并再次确认，工单变为 `RESOLVED`；已关闭工单不能再次诊断（409），已有任务报告仍可读取。

脚本化演示只驱动 `case-001` 的调用序列，全部观测来自工具返回与合成场景文件；它不是生产监控，也不是真实模型自主诊断。

## 关键验证结果与边界

| 类别 | 已验证结果 | 说明/限制 |
| --- | --- | --- |
| 容器化全链路（Step 6） | 真实浏览器 → Nginx → API → PostgreSQL/Outbox → RabbitMQ → Worker → 六工具 → 报告/Trace/证据定位；8 工具步骤、6 种工具、9 次脚本化模型调用、17 个 Trace 事件 | 使用独立演示 project 与临时凭据；观测来自 `case-001` 合成场景，不代表真实模型效果 |
| 容器生命周期与隔离 | 重复 `make demo` 保留 2 个演示用户与既有工单/报告；`make demo-down` 后重启数据仍在；API 与 Worker SIGTERM 退出码 0；演示与开发 Compose 的 Network/Volume/队列隔离 | 本地 Docker 演示，不代表生产集群或高可用部署 |
| 自动化回归 | `make check`、`make integration`、`make acceptance`、`npm ci && npm run lint && npm run build` 通过；验收覆盖幂等、Outbox 租约、Worker 租约恢复、优雅停机、越权与 Redis/MQ 故障降级 | acceptance 使用真实依赖与 Mock/脚本化模型，不调用真实 LLM |
| 历史 Mock Eval | Fixed/Agent 各执行 15 例 | 仅验证评测链路；静态 `INCONCLUSIVE` Mock 不构成质量成绩 |
| 历史真实模型评测（C6） | 15 例（dev 10 / holdout 5），历史 `deepseek-flash` 配置：R2 严格根因 Agent `6/9` vs Fixed `2/9`，必要事实召回 `23/27` vs `4/27` | 旧协议、旧预算不一致，当前版本未复测；见 [c6-eval-report.md](docs/c6-eval-report.md) |
| 历史多实例压测（E5） | 单进程 1/2/4 组逻辑 Worker、各 60 任务：9.36 / 17.81 / 31.42 jobs/s，测试范围 0 失败 / 0 重复有效执行 | 本机 PG/RabbitMQ + 固定 200ms 模拟执行器，不是多主机或真实 LLM 吞吐；见 [e5-benchmark-report.md](docs/e5-benchmark-report.md) |
| 知识检索基线 | 8 条自编正例查询 Recall@3 `8/8`、MRR `0.938` | 小型自编语料、`pg_trgm` 关键词检索；知识库是独立辅助模块，未接入默认 Worker |

边界说明：

- 观测数据为合成 fixture / Scenario，未接入真实 Prometheus、日志、Kubernetes 或生产监控。
- 工具只读；系统不执行自动运维修复，也不自动关闭工单，业务处置仍由人工确认。
- 默认演示是脚本化演示，不是真实模型自主决策；真实 `LLM_MODE=openai` 仅为显式另行配置的能力，需要用户自行承担费用并复核结果。
- `LLM_MODE=scripted` 只支持 `case-001`；同一队列不应混用不同观测/场景配置的 Worker。
- 本地 Docker Compose 演示不代表生产集群部署，不包含 Kubernetes、服务网格或监控栈。

## 开发与详细文档

- 架构与设计决策：[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- 开发规格（唯一事实来源）：[docs/SPEC.md](docs/SPEC.md)
- 迭代计划、历史实验与进度记录：[docs/ROADMAP.md](docs/ROADMAP.md)
- 本地开发、手动启动、长 `curl`/`jq` 流程与清理说明：[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)
- 交互式原理演示：[docs/playground.html](docs/playground.html)
- 历史实验报告：[C6 评测](docs/c6-eval-report.md)、[B5 对照](docs/b5-fixed-vs-agent-comparison.md)、[E5 压测](docs/e5-benchmark-report.md)、[真实模型验证](docs/real-model-verification.md)

本地开发最短路径（需要 Go / Node 等工具）：`make init` → `make seed` → `make api` → 另一终端启动 Worker → `cd web && npm ci && npm run dev`。完整步骤和显式 Worker 模式见 [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)。
