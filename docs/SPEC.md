---
title: OpsDesk — AI 智能工单与异步故障诊断平台（项目说明文档 v0.4.0）
tags:
  - OpsDesk
  - Go
  - PostgreSQL
  - Agent
  - 项目设计
updated: 2026-12-31
---

# OpsDesk — AI 智能工单与异步故障诊断平台（v0.4.0 规格说明书）

> [!info] 文档定位
> 本文档是 **OpsDesk（仓库名：`opsdesk-agent`）** 的开发规格唯一事实来源（Single Source of Truth；既记录现行约束，也保留历史演进上下文）。具体实现与验收以源码、测试和实验归档为准；主体功能已冻结，Step 1～3 工程收口已完成，Step 5 将旧静态工作台替换为 React + TypeScript + Vite + Tailwind CSS 前端工作台（见 6.21），并新增只读工单诊断历史接口与脚本化六工具演示模式（见 6.22）。Step 6 仅增加 Docker Compose 全系统交付、独立演示环境、Nginx 同源代理和迁移配置修复（见 6.23），不新增业务功能。连接仅使用现有 X-API-Key 鉴权，密钥只驻留页面内存；前端提供工单中心与诊断工作台，按最终成功 AttemptNo + step_no + fact_id 回溯证据。不改任务状态机、权限归属、消息协议与可靠性语义。
> 无论是人类开发，还是交给 AI 编程助手（Cursor / Claude Code / Antigravity 等）辅助编码，**一律严格遵循本文档的选型、表结构、一致性契约与边界限制，禁止擅自扩展技术栈或过度设计。**

### 版本基线说明

- **当前项目实现基线：`v0.4.0`**。仓库已有历史 Tag `v0.1.1`、`v0.2.0`、`v0.4.0`；后续正确性修复、工程精简与 Worker 场景模式位于 `v0.4.0` 之后的提交历史，未创建新的 Git Tag，也不声明 `v1.0.0` 已发布。
- `v0.1`：历史 MVP 基线（初始五表、3 个只读工具、单 Worker 进程）。
- `v0.1.1`：历史加固基线（失败步骤引用、审计脱敏、任务范围与真实模型验证）。
- `v0.2`：结构化报告协议、事实引用、上下文预算、调用追踪与 15 例离线评测。
- `v0.3`：版本化知识文档入库、`pg_trgm` 检索与 `search_knowledge` 工具边界（默认 Worker 未装配）。
- `v0.4`：多实例 Outbox 抢占与发布租约、Consumer 优雅停机、多实例故障注入与 E5 1/2/4 逻辑 Worker 压测。

历史版本号在各自章节与进度记录中保留原义；本文档的当前基线以 `v0.4.0` 及后续收尾修复为准。

---

## 一、项目目标与定位

### 1.1 解决什么问题
面向企业内部服务故障处理场景：用户提交服务异常工单，后端通过异步任务驱动 AI Agent 自动收集工单上下文、查询服务监控指标、检索排障手册（Runbook）并生成结构化诊断报告，最终由人工确认并关闭工单。

### 1.2 工程与求职定位
* **对业务后端**：完整覆盖关系型数据库建模（PostgreSQL）、联合索引分页、唯一约束幂等、Transactional Outbox、RabbitMQ 异步消费与重试、Redis 限流/缓存与分级降级、用户资源越权防护。
* **对 AI 应用工程**：完整覆盖 Go 原生 `Agent Loop`、只读 `Tool Calling` 白名单与参数校验、步骤级可观测审计（`job_steps`）、基于 Mock LLM 的异常场景可复现测试。
* **工期约束（历史 v0.1 计划）**：单人 **2 周** 完成可运行、可测试、可演示的 v0.1 MVP；后续阶段演进见 [ROADMAP.md](ROADMAP.md)。

---

## 二、最终锁定技术栈（禁止擅自新增）

| 模块 | 选型 | 说明 |
|---|---|---|
| 语言 | Go 1.27.5 | 唯一后端语言 |
| Web 框架 | Gin v1.12.0 | REST API 路由与中间件 |
| 数据库 | PostgreSQL 18.7 | 唯一持久化事实来源（不使用 GORM） |
| 数据库驱动 | `jackc/pgx/v5` v5.11.0 + `pgxpool` | 原生手写 SQL，显式控制事务与错误 |
| 数据库迁移 | `golang-migrate/migrate/v4` v4.20.1 | 管理 SQL DDL 版本化迁移 |
| 缓存与限流 | Redis 8.2.x Extended (`redis/go-redis/v9` v9.23.0) | 接口限流 + 终态诊断报告 Cache-Aside 缓存 |
| 消息队列 | RabbitMQ 4.4.2 (`rabbitmq/amqp091-go` v1.15.0) | 异步诊断任务分发 |
| AI 能力 | OpenAI 兼容 Tool Calling API | 抽象为 `LLMClient` 接口，支持 Mock 测试 |
| 部署运行 | Docker Compose | 开发依赖启动 PG + Redis + RabbitMQ；独立 `docker-compose.demo.yml` 提供全系统演示（见 6.23） |
| 测试 | Go `testing` + 集成测试 | 覆盖核心并发、幂等、崩溃恢复与越权场景 |

### 版本基线（2026-12-17）

- Go 1.27.5 是当前稳定补丁；PG 19 已发布，但选成熟的 18.7（支持至 2030）；Redis 8.2 Extended 支持至 2030-09-01；RabbitMQ 4.4 当前仍有社区支持。稳定性优先，不要求所有组件追最新主版本。
- 目标镜像：`golang:1.27.5`、`postgres:18.7`、`redis:8.2`、`rabbitmq:4.4.2-management`。初始化时实际拉取、核对可用 tag 和架构，锁定补丁或 digest；不使用 latest。PG 18+ 数据卷挂载 /var/lib/postgresql，不沿用旧 /var/lib/postgresql/data。PG、MQ 配置持久化卷及健康检查。
- 使用 Docker Compose plugin（docker compose）。Go 依赖固定到 go.mod/go.sum，CI 与 Dockerfile 同工具链。以上为官方发布资料核对的起始基线，尚未验证镜像及依赖组合。
- 官方版本链接：[Go](https://go.dev/dl/) · [PostgreSQL](https://www.postgresql.org/support/versioning/) · [Redis](https://redis.io/docs/latest/operate/oss_and_stack/install/version-mgmt/) · [RabbitMQ](https://www.rabbitmq.com/release-information) · [Gin](https://github.com/gin-gonic/gin/releases) · [pgx](https://github.com/jackc/pgx/releases) · [go-redis](https://github.com/redis/go-redis/releases) · [amqp091-go](https://github.com/rabbitmq/amqp091-go/releases) · [migrate](https://github.com/golang-migrate/migrate/releases)。

### 坚决不做（历史 v0.1 范围冻结）
* ❌ 不做多 Agent 协作、不引入 LangChain/LangGraph 等重型框架
* ❌ 不做 RAG、向量数据库（pgvector 等）和复杂知识库（v0.3 仅引入 Markdown + PostgreSQL `pg_trgm` 关键词知识库，不引入向量数据库或重型 RAG 框架）
* ❌ 不做 Kubernetes 部署、不拆微服务、不用 Kafka
* ❌ 不做 RBAC 复杂权限系统、不做模型微调（历史 v0.1 曾计划只做极简静态 HTML；Step 5 已明确授权 React + TypeScript + Vite + Tailwind CSS 正式前端，见 6.21）
* ❌ 不配 RabbitMQ 死信队列/延时插件（延时重试统一由 Outbox `available_at` 扫表完成）

---

## 三、系统架构与进程拓扑

采用**单仓 API + Worker 双进程**架构（v0.4 起 Worker 支持多实例并发；另提供离线/验证入口 `cmd/eval`、`cmd/ingest`、`cmd/bench`）：

```text
[Client / 静态页]
       │  HTTP (X-API-Key)
       ▼
┌─────────────────────────────────────────┐
│ cmd/api (Gin HTTP Server)               │
│  - 鉴权 & 资源归属校验                    │
│  - Redis 限流 / 终态报告缓存              │
│  - 工单 CRUD + 幂等创建任务 + Outbox 事务 │
└───────┬─────────────────────────┬───────┘
        │                         │
        ▼ (pgxpool)               ▼ (Cache / RateLimit)
┌───────────────┐         ┌───────────────┐
│ PostgreSQL 18.7 │         │    Redis 8.2  │
└───────▲───────┘         └───────────────┘
        │
        │ (Outbox 轮询 / 状态抢占 / 租约扫描 / 结果回写)
┌───────┴─────────────────────────────────┐
│ cmd/worker (每个实例 3 个协程；可多实例)  │
│  1. Outbox Publisher (轮询并保留抢占租约)  │
│  2. Job Consumer (消费 MQ -> Agent Loop) │
│  3. Lease Reaper (扫描过期租约 -> 重置重试)│
└───────▲─────────────────────────────────┘
        │ AMQP (Publish Confirm / Manual Ack)
┌───────┴───────┐
│  RabbitMQ 4.4 │
└───────────────┘
```

### 当前仓库目录概览
```text
opsdesk-agent/
├── db/
│   ├── migrations/               # 000001～000005 版本化 SQL 迁移
│   └── migrations_test.sql       # 8 张表/关键列/回滚校验 SQL
├── cmd/
│   ├── api/                      # Gin HTTP 服务
│   ├── worker/                   # Outbox Publisher + Job Consumer + Lease Reaper
│   ├── eval/                     # 15 例 fixed/agent 离线评测入口
│   ├── bench/                    # 多实例同进程调度压测入口
│   ├── ingest/                   # 知识库导入与 rollback 版本切换
│   ├── migrate/                  # 迁移执行入口
│   └── seed/                     # 本地测试用户 seed
├── internal/
│   ├── config/ db/ middleware/ handler/ service/ repo/ mq/ cache/
│   ├── agent/                    # Loop、execution、report、工具、facts、观测缺口、DemoMock
│   ├── worker/                   # Worker 共享执行器、场景加载与 fixture/scenario 装配
│   ├── scenario/                 # 合成场景、TaskScope、时序聚合
│   ├── eval/                     # 离线评分与汇总
│   └── knowledge/                # Markdown frontmatter 解析与章节切分
├── testdata/                     # 场景、知识库、评测答案与历史归档
├── web/                          # React + TypeScript + Vite + Tailwind CSS 前端与 Dockerfile/nginx.conf
├── docs/
│   ├── SPEC.md                   # 唯一正式规格（本文件）
│   └── DEVELOPMENT.md            # 本地开发与详细 curl/清理指南
├── Dockerfile                    # 多阶段 Go 后端镜像（api/worker/migrate/seed）
├── docker-compose.yml            # 本地开发/验收基础设施
├── docker-compose.demo.yml       # 独立全系统演示环境
├── Makefile
└── README.md
```

---

## 四、PostgreSQL 数据库设计（当前 8 张业务表）

> 状态约定统一使用 `SMALLINT`，由 Go 代码中的常量枚举映射（知识库状态使用 `TEXT` 枚举）。
>
> 当前数据库由 `000001`～`000005` 五份迁移演进而来，共 8 张业务表：`users`、`tickets`、`diagnosis_jobs`、`job_steps`、`outbox_events`、`job_llm_calls`、`knowledge_documents`、`knowledge_chunks`。

| 迁移 | 作用 |
|---|---|
| `000001_init` | 创建初始五表：`users`、`tickets`、`diagnosis_jobs`、`job_steps`、`outbox_events` |
| `000002_job_llm_calls` | 为 `job_steps` 增加 `event_seq`，新增 LLM 调用审计表 `job_llm_calls` |
| `000003_knowledge_base` | 新增版本化知识文档表 `knowledge_documents` 与分块表 `knowledge_chunks` |
| `000004_knowledge_trgm` | 安装 `pg_trgm`，为知识章节路径与正文建立 GIN trigram 索引 |
| `000005_outbox_claiming` | 为 `outbox_events` 增加 `PUBLISHING(2)` 状态、`publish_token`、`lease_until`、租约约束与部分索引 |

以下 4.1～4.5 保留初始五表的历史基线 DDL（`000001`）；`000002`、`000005` 的增量变更在各节标注，知识库表在 4.7～4.9 说明。部分代码块是“当前合并结构示意”，不是单一迁移文件的原文。

### 4.1 `users`（用户与 API Key 映射）
```sql
CREATE TABLE users (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    username    VARCHAR(64) NOT NULL UNIQUE,
    api_key_hash CHAR(64) NOT NULL UNIQUE, -- SHA-256 of high-entropy API key
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
-- 显式本地 seed 命令从环境变量读取两个测试用户 API Key，存 hash；迁移不含密钥
```

### 4.2 `tickets`（工单业务实体）
* 状态枚举：`0 = OPEN`，`1 = IN_PROGRESS`，`2 = RESOLVED`
* **业务分离原则**：诊断任务执行成功（`diagnosis_jobs.status = SUCCEEDED`）不代表工单自动关闭，必须由用户人工确认后将工单置为 `RESOLVED`。

```sql
CREATE TABLE tickets (
    id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id       BIGINT NOT NULL REFERENCES users(id),
    title         VARCHAR(200) NOT NULL,
    description   TEXT NOT NULL,
    service_name  VARCHAR(64) NOT NULL,
    priority      SMALLINT NOT NULL DEFAULT 2 CHECK (priority BETWEEN 1 AND 3), -- 1:高 2:中 3:低
    status        SMALLINT NOT NULL DEFAULT 0 CHECK (status IN (0,1,2)), -- 0:OPEN 1:IN_PROGRESS 2:RESOLVED
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (id, user_id)
);

-- 覆盖“按用户 + 状态 + 时间倒序分页”查询
CREATE INDEX idx_tickets_user_status_time
    ON tickets (user_id, status, created_at DESC, id DESC);
CREATE INDEX idx_tickets_user_time ON tickets (user_id, created_at DESC, id DESC);
```

### 4.3 `diagnosis_jobs`（异步诊断任务核心表）
* 状态枚举：`0 = PENDING`，`1 = RUNNING`，`2 = SUCCEEDED`，`3 = FAILED`

```sql
CREATE TABLE diagnosis_jobs (
    id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    ticket_id        BIGINT NOT NULL,
    user_id          BIGINT NOT NULL REFERENCES users(id),
    idempotency_key  VARCHAR(64) NOT NULL,
    request_hash     CHAR(64) NOT NULL,
    status           SMALLINT NOT NULL DEFAULT 0 CHECK (status IN (0,1,2,3)),
    attempt          INT NOT NULL DEFAULT 0,
    max_attempts     INT NOT NULL DEFAULT 3 CHECK (max_attempts BETWEEN 1 AND 3),
    run_token        UUID,
    lease_until      TIMESTAMPTZ,
    ticket_snapshot  JSONB NOT NULL,
    result           JSONB,
    error_message    TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uk_jobs_user_idem UNIQUE (user_id, idempotency_key),
    FOREIGN KEY (ticket_id, user_id) REFERENCES tickets(id, user_id),
    CHECK (attempt >= 0 AND attempt <= max_attempts),
    CHECK ((status = 1 AND run_token IS NOT NULL AND lease_until IS NOT NULL)
        OR (status <> 1 AND run_token IS NULL AND lease_until IS NULL)),
    CHECK ((status = 2 AND result IS NOT NULL) OR (status <> 2 AND result IS NULL))
);

CREATE INDEX idx_jobs_ticket_time ON diagnosis_jobs (ticket_id, created_at DESC);
CREATE INDEX idx_jobs_status_lease ON diagnosis_jobs (status, lease_until);
```

`error_message` 只保存固定安全错误类别，不保存任意 provider、工具或 executor 的原始错误文本；原始错误也不得直接写入日志。重试判定仍基于原始 error 的类型，不基于展示文本。

### 4.4 `job_steps`（Agent 工具调用审计表）
* 状态枚举：`0 = SUCCESS`，`1 = FAILED`
* **安全约束**：禁止写入任何 `api_key`、`Authorization` Header 或敏感凭证。
* `input_json` 只保存已验证参数重新序列化得到的白名单 JSON；非法参数或未知工具只保存脱敏摘要 `{"sanitized":true,"reason":"invalid_tool_arguments|unknown_tool","raw_bytes":N}`，其中 `N` 是原始参数的字节数，绝不保存或截取原始输入。未知工具的 `tool_name` 必须固定为 `unknown_tool`，避免模型提供的名称进入审计记录。

```sql
CREATE TABLE job_steps (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id       BIGINT NOT NULL REFERENCES diagnosis_jobs(id),
    attempt_no   INT NOT NULL,
    step_no      INT NOT NULL,
    event_seq    INT NOT NULL DEFAULT 0, -- 000002 增加；0 表示迁移前的历史事件
    tool_name    VARCHAR(64) NOT NULL,
    input_json   JSONB NOT NULL,
    output_json  JSONB NOT NULL,
    status       SMALLINT NOT NULL CHECK (status IN (0,1)),
    duration_ms  INT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uk_job_steps_unique UNIQUE (job_id, attempt_no, step_no)
);
```

### 4.5 `outbox_events`（可靠事件发布表）
* 状态枚举：`0 = PENDING`，`1 = SENT`，`2 = PUBLISHING`（故障持续退避，不静默丢弃）

以下为当前合并结构示意：`000001` 初始状态仅含 `0/1`，`000005` 增加 `PUBLISHING(2)`、发布令牌/租约、租约约束与部分索引（见 5.2）。

```sql
CREATE TABLE outbox_events (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id            BIGINT NOT NULL REFERENCES diagnosis_jobs(id),
    payload           JSONB NOT NULL,
    status            SMALLINT NOT NULL DEFAULT 0 CHECK (status IN (0,1,2)),
    available_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    publish_attempts  INT NOT NULL DEFAULT 0,
    last_error        TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    sent_at           TIMESTAMPTZ,
    publish_token     UUID,
    lease_until       TIMESTAMPTZ,
    CONSTRAINT ck_outbox_publish_lease CHECK (
        (status = 2 AND publish_token IS NOT NULL AND lease_until IS NOT NULL)
        OR (status <> 2 AND publish_token IS NULL AND lease_until IS NULL)
    )
);

CREATE INDEX idx_outbox_publish ON outbox_events (status, available_at, id);
CREATE INDEX idx_outbox_publishing_lease ON outbox_events (status, lease_until, id) WHERE status = 2;
```

### 4.6 `job_llm_calls`（安全的模型调用元数据）

`000002_job_llm_calls` 为 `job_steps` 增加 `event_seq INT NOT NULL DEFAULT 0`，历史步骤保留 0；并创建以下表。LLM 调用记录只存请求序号、模型/Prompt 版本、耗时、provider usage、finish reason 与安全错误类别，不存 prompt/message 内容、私有推理或认证头。

```sql
CREATE TABLE job_llm_calls (
    id                 BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id             BIGINT NOT NULL REFERENCES diagnosis_jobs(id),
    attempt_no         INT NOT NULL CHECK (attempt_no > 0),
    call_no            INT NOT NULL CHECK (call_no > 0),
    event_seq          INT NOT NULL CHECK (event_seq > 0),
    model              TEXT NOT NULL,
    prompt_version     VARCHAR(32) NOT NULL,
    duration_ms        INT NOT NULL CHECK (duration_ms >= 0),
    prompt_tokens      INT,
    completion_tokens  INT,
    finish_reason      TEXT NOT NULL,
    error_category     VARCHAR(64) NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uk_job_llm_calls_call UNIQUE (job_id, attempt_no, call_no)
);

CREATE INDEX idx_job_llm_calls_timeline
    ON job_llm_calls (job_id, attempt_no, event_seq);
```

Token 列为 `NULL` 表示 provider 未报告用量，读取必须输出 JSON `null`，不得默认补 0。回滚顺序为先 `DROP TABLE job_llm_calls`，再移除 `job_steps.event_seq`；down migration 会删除这次新增的 LLM trace 行与事件序号，执行前需确认可丢弃该诊断追踪数据。原有 `job_steps` 与 `diagnosis_jobs` 数据不删除。

### 4.7 `knowledge_documents`（000003 知识文档版本表）

保存不可变文档版本与元数据；部分唯一索引保证每个 `doc_key` 至多一个 `active` 版本。字段与约束以 `000003_knowledge_base.up.sql` 为准：

```sql
CREATE TABLE knowledge_documents (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    doc_key      TEXT NOT NULL,
    version      INT NOT NULL CHECK (version > 0),
    title        TEXT NOT NULL,
    service      TEXT NOT NULL,
    doc_type     TEXT NOT NULL CHECK (doc_type IN ('runbook', 'postmortem', 'error_code', 'release_rule')),
    access_scope TEXT NOT NULL CHECK (length(btrim(access_scope)) > 0),
    status       TEXT NOT NULL CHECK (status IN ('active', 'deprecated')),
    source       TEXT NOT NULL,
    content_hash CHAR(64) NOT NULL CHECK (content_hash ~ '^[a-f0-9]{64}$'),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uk_knowledge_doc_version UNIQUE (doc_key, version)
);
CREATE UNIQUE INDEX uk_knowledge_doc_one_active ON knowledge_documents (doc_key) WHERE status = 'active';
CREATE INDEX idx_knowledge_documents_filter ON knowledge_documents (service, access_scope, status);
```

### 4.8 `knowledge_chunks`（000003 知识章节分块表）

```sql
CREATE TABLE knowledge_chunks (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    document_id  BIGINT NOT NULL REFERENCES knowledge_documents(id) ON DELETE CASCADE,
    chunk_index  INT NOT NULL CHECK (chunk_index > 0),
    section_path TEXT NOT NULL,
    content      TEXT NOT NULL,
    content_hash CHAR(64) NOT NULL CHECK (content_hash ~ '^[a-f0-9]{64}$'),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uk_knowledge_chunks_document_index UNIQUE (document_id, chunk_index)
);
```

### 4.9 知识检索索引（000004）

`000004_knowledge_trgm` 在 `public` schema 安装 `pg_trgm`（`IF NOT EXISTS`），并为 `knowledge_chunks.section_path` 与 `content` 建立 GIN trigram 索引：

```sql
CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;
CREATE INDEX idx_knowledge_chunks_section_path_trgm
    ON knowledge_chunks USING GIN (section_path public.gin_trgm_ops);
CREATE INDEX idx_knowledge_chunks_content_trgm
    ON knowledge_chunks USING GIN (content public.gin_trgm_ops);
```

降级只删除本迁移创建的两个索引，不删除共享扩展；检索语义见 6.17。

---

## 五、核心并发与数据一致性契约（开发必守）

### 5.1 幂等提交 + Transactional Outbox

- 校验身份、工单归属、参数及 Idempotency-Key 请求头；使用固定类型请求体规范化计算 SHA256(ticket_id + ":" + canonical_request_body)。
- 使用 READ COMMITTED 事务，锁定当前用户工单行并读取快照。已关闭工单禁止新建诊断，但同请求幂等重放仍可返回已有任务。
- 原子插入任务，唯一索引是并发正确性的最终保障。

```sql
INSERT INTO diagnosis_jobs (ticket_id, user_id, idempotency_key, request_hash, ticket_snapshot)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id, idempotency_key) DO NOTHING
RETURNING id;
```

- 返回 ID：若工单已关闭则回滚并返回 409；否则同事务插入 Outbox 事件，payload = {"job_id": id, "expected_attempt": 0}。OPEN 工单转 IN_PROGRESS，提交后才返回 202。
- 无返回 ID：结束事务，在新查询中按 user_id 与 key 查已有记录，hash 一致则返回已有 ID，hash 不一致返回 409。不允许先 SELECT 再无约束 INSERT。
- 任务使用提交时工单快照；编辑工单不会改变已创建任务的诊断输入。
- 工单状态更新使用基于旧状态的条件更新（CAS），SQL 同时约束 `id`、`user_id` 与 `expected old status`，不新增 `version` 字段，也不使用全局互斥锁。OPEN → IN_PROGRESS → RESOLVED 的状态机、同状态幂等重放和禁止跳级/回退保持不变。条件更新未命中时，必须在当前用户范围内重新读取：不存在或属于其他用户返回 404；已由并发请求推进到相同目标状态时按幂等重放返回当前记录；已被推进到更高状态返回 409，不得覆盖新状态。提交诊断事务中的 `GetByIDForUpdate` 行锁与 `UpdateStatusTx` 同样带旧状态条件，保证 OPEN → IN_PROGRESS 不会覆盖并发人工推进的状态。

### 5.2 Outbox Publisher（多实例抢占与租约栅栏）

多个 Publisher 每 2–5 秒轮询，按 id 升序用一条短事务 `WITH candidate ... FOR UPDATE SKIP LOCKED` 抢占最多 50 条：候选为到期的 PENDING，或租约已过期的 PUBLISHING。抢占时写 `status = PUBLISHING`、随机 UUID v4 `publish_token` 和 `lease_until`。事务提交后立即释放行锁；持久化状态与租约保证锁释放后其他实例不能在租约有效期内重领同一事件。租约到期后事件可被新实例接管并换发令牌。

MQ 网络 I/O 必须在数据库事务之外执行。每次扫描生成一个新的发布令牌，批内事件由该令牌持有者顺序发布；考虑一批最多 50 条、单次确认超时 5 秒，发布租约取 5 分钟，以覆盖批次串行处理窗口并留出余量。Publisher 使用 durable queue、persistent message、mandatory publish 以及 Publisher Confirm；必须处理不可路由 basic.return、Nack、连接断开与确认超时。确认成功后仅当 `id + status=PUBLISHING + publish_token + lease_until>NOW()` 同时匹配才置 SENT 并清空令牌/租约；单条发布失败只能用同一栅栏条件退避回 PENDING、递增失败次数并清空令牌/租约。旧令牌写入必须返回未更新，不能覆盖新持有者。

必须区分 MQ 连接整体不可用与单条消息发布失败：若当前批次建立/重建 MQ 连接失败，只对当前失败事件执行 fenced 重试并停止本批后续连接尝试；其余尚未尝试发送的事件通过带 `publish_token + status=PUBLISHING + lease_until>NOW() + id 集合` 条件的批量 SQL 释放回 PENDING，保持其 `publish_attempts` 不变、设置与连接错误退避一致的 `available_at` 和 `last_error`，并清空令牌/租约，避免把未尝试事件统计为多次失败或只能等待 5 分钟租约。已发送并确认、已单独安排重试或已失去所有权的行不得被批量释放回退；确认结果不确定的事件按至少一次语义保留重试可能。单条发布失败仍只安排该事件重试，后续事件可继续尝试连接。正常停机取消仍不批量修改未处理事件，保留 PUBLISHING 待租约到期接管。MQ 长期故障时每轮扫描至多一次连接失败即停止本批，不按批次事件数重复拨号；`pollInterval`、`publishTimeout` 与 `publishLease` 的实际恢复时延不做超出配置值的保证。

发布失败持续指数退避（上限 60 秒），超过 10 次记录告警日志，不能静默标 DEAD 使任务永久丢失。确认已成功但 SENT 写入失败或租约交接期间可能重复投递，语义仍是 at-least-once，消费者必须幂等；不得宣称 exactly-once。Publisher 收到停机取消后不再开始批内下一条发布；已抢占但尚未发送的事件保留 PUBLISHING，待租约到期后由其他实例接管。降级 `000005` 前须先停止所有 Publisher；down migration 会把遗留 PUBLISHING 事件复位为 PENDING 再移除租约列/索引并恢复旧状态约束，可能对已到达 Broker 的事件再次投递。

### 5.3 Worker 原子抢占与防僵尸覆盖

消息必须包含 job_id 和 expected_attempt（调度时已完成的尝试次数）。初次为 0，重试使用上一次 attempt，防止旧消息提前触发延迟重试。Consumer manual ack，有限 prefetch 与并发（默认 2）。

```sql
UPDATE diagnosis_jobs
SET status = 1, attempt = attempt + 1, run_token = $1,
    lease_until = NOW() + INTERVAL '60 seconds', updated_at = NOW()
WHERE id = $2 AND status = 0 AND attempt = $3 AND attempt < max_attempts
RETURNING ticket_id, user_id, attempt, max_attempts, ticket_snapshot;
```

- pgx.ErrNoRows 表示旧消息/已抢占/终态，Ack；数据库错误应 Nack/requeue 或断开等待重新投递，不得误 Ack。格式错误消息记录脱敏错误并拒绝。
- Agent 执行 context 总超时 45s，小于 60s 租约，所有外部调用遵守 context。最终更新必须同时验证状态、run_token 和租约未过期。
```sql
UPDATE diagnosis_jobs
SET status = 2, result = $1, error_message = NULL,
    run_token = NULL, lease_until = NULL, updated_at = NOW()
WHERE id = $2 AND status = 1 AND run_token = $3 AND lease_until > NOW();
```
- 成功且 RowsAffected=1：提交后 best-effort 写缓存，再 Ack。缓存失败不影响任务。数据库失败不 Ack；条件更新为 0 行且查询成功说明已失去所有权，可 Ack 旧消息。
- 可重试错误（网络、5xx、超时）且 attempt < max_attempts：同事务按相同状态、token、租约条件重置 PENDING，清空 token/lease，更新 updated_at；仅更新 1 行才插入 Outbox，payload.expected_attempt = 本次 attempt，available_at 延迟 5s / 30s。提交后 Ack。
- 不可重试或达到上限：按相同条件更新 FAILED，清空 token/lease，记录脱敏错误及 updated_at，提交后 Ack。
- 所有执行记录写入也要校验当前状态、token、租约（短事务锁定任务行，校验后插入），防止旧执行者污染审计。不得宣称模型调用 exactly-once；异常重试可能重复调用和计费。
- Worker 收到 SIGINT/SIGTERM 后先用 AMQP `basic.cancel` 停止接收新投递，不立即取消在途执行；默认给予 10 秒 drain 宽限期，可由 Consumer 配置覆盖。期限内完成的任务正常写终态并 ACK。宽限期耗尽时取消执行 context 并关闭 channel，未完成投递保持未 ACK 由 Broker 重投；因任务可能仍处于 RUNNING，须由 lease reaper 按 run_token 栅栏恢复并调度下一轮，旧 expected_attempt 消息只能被识别为过期并 ACK。Broker/channel 故障仍立即取消 session，不走优雅 drain。

### 5.4 Lease Reaper

每 15s 扫描 status=RUNNING AND lease_until <= NOW()，取 id、attempt、max_attempts、run_token，最多 50 条。用 id + status + 原 run_token + 过期租约条件更新；可重试时清空运行令牌与租约、重置 PENDING，同一事务且更新恰好 1 行才插入 Outbox（expected_attempt = 当前 attempt）。已达上限则同条件置 FAILED 并清空运行字段，记录错误。所有变更更新 updated_at。

### 5.5 Redis 缓存与降级

- 先从 PG 校验任务归属与 SUCCEEDED，再读取 Redis 报告缓存；终态报告不可变，TTL 1h，缓存异常回源 PG，运行状态直查数据库。
- 普通接口按用户固定窗口限流（Redis Lua 原子 INCR + EXPIRE），故障降级为带键数量上限的单机内存限流。
- POST diagnose 使用用户与全局频率配额，例如每分钟 3/10 次，可配置；Redis 不可用 fail-closed 503。Worker 默认并发 2，模型执行次数、步数与输出 token 有预算。频率限制不等于跨实例严格并发/金额额度。

### 5.6 API HTTP 生命周期与优雅停机

`cmd/api` 使用标准库 `http.Server` 托管 Gin Router，不再依赖无显式超时的 `r.Run`。API 只处理短 JSON 请求（鉴权、限流、工单 CRUD、任务提交与报告读取），无流式响应或长轮询，因此固定设置：`ReadHeaderTimeout=5s`、`ReadTimeout=10s`、`WriteTimeout=15s`、`IdleTimeout=60s`，不新增环境变量。较短读超时用于限制慢请求头/慢请求体占用连接与 goroutine，写超时覆盖鉴权查询、限流、缓存与短事务的合理上限，空闲超时允许连接复用于本地演示与常规反向代理场景。

进程使用 `signal.NotifyContext` 监听 `SIGINT`/`SIGTERM`。启动时先同步绑定监听地址，端口占用等绑定失败直接返回错误，不得进入等待信号的阻塞状态；`Serve` 返回 `http.ErrServerClosed` 视为正常关闭，其他启动/运行错误返回给主函数。收到停机信号后：

- 立即停止接受新连接，正常路径由 `Shutdown` 等待已进入的请求完成；`Shutdown` 成功返回时可保证在途请求已结束。
- `Shutdown` 必须使用独立且未被信号取消的 context，并设置固定 10 秒宽限期（与 Worker drain 默认值一致）。
- 宽限期耗尽后调用 `Close` 强制关闭剩余连接，并等待 `Serve` goroutine 退出，避免 `Serve` goroutine 泄漏；`Shutdown`/`Close` 与真实 `Serve` 错误需正确区分并返回。`Close` 只强制关闭连接，不等待、也不保证所有 Handler goroutine 都已执行结束。
- 数据库连接池与 Redis 客户端在 `serveHTTP` 返回后释放：正常 `Shutdown` 完成时在途请求已完成，因此不会早于请求释放；强制 `Close` 路径只保证连接关闭与 `Serve` 返回，不能保证仍在执行的 Handler goroutine 不再访问依赖。

测试使用临时监听端口、可控 Handler 与 channel/context 确定性覆盖正常启停、已进入请求在宽限期内完成、超时强制关闭连接并返回、启动失败立即返回、`http.ErrServerClosed` 不被当作异常，不依赖固定端口或长时间 sleep。

---

## 六、Agent Loop 与 Tool Calling 设计

### 6.1 核心约束
* 单次诊断预算：`MaxToolCalls = 10`、`MaxLLMCalls = 10`。
* 单次诊断总超时：`45s`（单次 LLM 请求超时 `15s`，单次 Tool 调用超时 `5s`）；任务租约维持 `60s`。
* **只读安全原则**：所有工具均为只读操作，严禁执行 Shell、修改线上配置或写数据库业务状态。
* 每执行一步 Tool，在校验当前执行凭证与租约后写入 `job_steps`（记录 `attempt_no`, `step_no`, `tool_name`, `input_json`, `output_json`, `status`, `duration_ms`）。
* `get_ticket` 返回快照前，必须将常见凭证键值和认证头值替换为 `[REDACTED]`；脱敏后的结果超过工具输出大小上限时整体拒绝，不得截取原始或部分脱敏内容。

### 6.2 内置只读工具（Tool Registry 白名单）

当前实际装配分四条路径：默认 Worker `OBSERVATION_MODE=fixture` 只注册 `get_ticket`、`query_service_metrics`、`get_runbook`（指标与手册来自内置 fixture）；Worker `OBSERVATION_MODE=scenario` 加载服务端配置的单个合成 `Scenario`，使用同一 `NewScenarioRegistry` 注册完整六工具；Eval 继续使用 `NewScenarioRegistry` 与合成 `Scenario` 观测；`search_knowledge` 是独立授权辅助工具，Worker 仍未装配。以下描述工具契约与场景调查能力；fixture 默认模式不注册完整六工具，scenario 模式仅适用于受控合成演示。

1. `get_ticket(ticket_id)`：读取当前任务固定的工单快照，ticket_id 只能是 job.ticket_id，强制归属校验。
2. `query_service_metrics(service_name, window)`：返回目标服务的 QPS、P95/P99 延迟、5xx 错误率、资源水位。
   * **默认模式**：内置轻量可控的故障时序生成器/预设数据集（如 `gateway-api` 高 504、`inference-worker` 显存打满排队等场景），确保离线随时一键演示。
   * **可选模式（规划/未实现）**：通过配置项切换为查询真实 Prometheus HTTP API（增强项，不阻塞 MVP，当前未接入）。报告明确标记 fixture/live，模拟数据不得冒充真实指标。
3. `get_runbook(service_name)`：由服务白名单映射到内置手册；禁止任意文件路径、URL、PromQL，由服务端构造固定查询。
4. `get_service_dependencies(service_name)`：返回任务授权范围内的直接下游服务；只读拓扑，结果必须过滤掉当前任务无权访问的服务。
5. `query_service_logs(service_name, window, limit)`：返回指定时间窗口内的脱敏错误分组；窗口仅允许 `5m`、`15m`、`1h`，每次最多 20 组，缺省返回 10 组。数据源缺失或不可用要明确反馈为不可用，不能伪装成空结果。
6. `get_recent_deployments(service_name, window, limit)`：返回任务允许服务的发布版本、发布时间和实例分布；窗口仅允许 `5m`、`15m`、`1h`、`24h`，limit 缺省为 5、范围为 1～20，显式 `null` 拒绝。发布时间严格过滤在 `(reference_time-duration, reference_time]`；按发布时间降序、同一时间版本升序后截断。已授权服务没有发布记录时返回空数组。

指标、日志、手册、发布与依赖工具必须绑定到可信工单快照中的当前 `service_name`。B 阶段工具 schema 只公开 `TaskScope` 允许的服务；执行时必须在读取数据前再次校验任务范围。依赖结果只包含允许服务，避免通过拓扑泄露越权下游。日志只保留窗口内的样例时间并脱敏常见凭证头。允许服务集合为空时 fail-closed，拒绝所有请求，不得回退为全局服务白名单。

### 6.3 模型执行边界

模型 base URL、名称、密钥使用配置；真实模型需验证 Chat Completions 工具调用兼容性。默认 Mock 可复现工程流程，真实模型演示单独评估。工具名、参数、结果大小、服务归属全校验，工单与模型输出均不可信；严禁执行任意指令。最多 10 次工具调用（并行调用分别计数）、最多 10 次模型请求；默认输出 token 上限为 2048，并受总超时约束。Worker、Eval Agent 与 Fixed Workflow 必须复用同一默认输出上限：调用入口不得各自硬编码覆盖，`NewLoop` 在 `maxTokens <= 0` 时统一回落默认值，显式正数仍保留为自定义或测试预算。统一默认来源用于避免运行时配置漂移，并保证 Fixed 与 Agent 对照实验的预算一致。提示模型每轮并行发起 2～3 个工具调用且不得超过剩余预算，证据充分时尽早收敛。故障分类统一使用 `pool_exhausted`、`deploy_regression`、`cache_failure`、`queue_backlog`、`gpu_saturation`、`issuer_config_regression`、`no_anomaly`、`insufficient_evidence`、`unknown`，不得根据案例身份猜答案。未知工具拒绝。预算耗尽时仍由 `ErrToolCallBudgetExceeded` / `ErrLLMCallBudgetExceeded` 明确返回，不得静默截断或伪造报告。报告使用 JSON schema/结构体验证，证据引用实际 step 编号；证据不足标记不确定。

同一 Loop 执行内，以工具名和规范化后的 JSON 参数作为重复调用键（对象字段顺序不影响比较）。相同调用已成功时禁止再次执行；超时失败允许一次重试，最多实际执行两次。其他失败不自动重试。被拦截的重复调用仍消耗工具预算并写入失败审计步骤，参数只记录脱敏类别与字节数，向模型返回固定提示；参数或工具变化则可继续调查。模型应自主选择只读工具，遇到超时或数据不可用可切换来源，关键观测缺失时应停止并输出不确定结论。

v0.2 多服务依赖调查（6 个只读工具、2 跳拓扑）实测旧 `MaxToolCalls=6` 时三例均耗尽工具预算，耗尽率 `3/3 (100%)`；六步运行总耗时约 `2.5s`。据此将工具与模型请求预算分别调整为 10 次。此调整不改变 `15s` 单次 LLM、`5s` 单次 Tool、`45s` 总超时或 `60s` 租约。恰好用满工具预算后，若仍有模型请求额度，Loop 停止提供工具定义，并将已审计步骤整理成普通 user JSON 摘要，要求模型直接生成最终报告；若同一模型响应中的并行调用数超过剩余预算，仍立即返回 `ErrToolCallBudgetExceeded`，不得静默丢弃超限调用。

### 6.4 结构化输出格式（存为 `diagnosis_jobs.result`）
```json
{
  "report_version": "v0.2",
  "summary": "一句话故障总结",
  "suspected_root_cause": "最可能的根因判断",
  "diagnosis_status": "SUPPORTED",
  "cause_code": "database_pool_exhausted",
  "evidence": [{"step_no": 4, "fact_id": "s4_f1", "detail": "postgres connection_pool_usage_percent=99%", "fact": {"fact_id": "s4_f1", "kind": "metric", "name": "connection_pool_usage_percent", "value": 99, "unit": "%", "service": "postgres", "source": "fixture"}}],
  "recommended_actions": ["人工排查/处理建议 1", "建议 2"],
  "needs_human_confirmation": true
}
```

### 6.5 B1 场景数据与答案隔离

B 阶段的可注入场景数据由 `internal/scenario` 加载，测试数据放在 `testdata/scenarios/`。运行时 `Scenario` 只包含固定参考时间、共享工单、拓扑、指标、日志、发布记录和手册观测；不得包含案例 ID、场景名称或标准答案字段。三个 B1 案例必须使用完全相同的工单、服务名、拓扑和参考时间，仅观测数据不同。

场景加载按安全字符白名单校验案例 ID，严格拒绝未知 JSON 字段和尾随内容，并校验版本、参考时间、工单及拓扑必填项。评测标准答案单独存放于 `testdata/expectations.json`，通过 `LoadExpectations` 仅供测试/评测使用；Worker、Agent 和模型请求不得读取或接收该文件。

B1 不改变数据库、REST API 或现有 Worker 工具。旧版 v0.1.1 的共同工单运行记录单独保存在 `testdata/baselines/`，用于后续公平对照，不冒充按三种新场景分别运行的结果。

### 6.6 B2 时序聚合与任务范围

`ServiceMetricsObservation` 可携带固定参考时间之前的原始 `MetricSample`。`AggregateWindow` 只接受 `5m`、`15m`、`1h`，采样范围严格为 `(reference_time-duration, reference_time]`；QPS 与 5xx 错误率取算术平均，P95/P99 延迟、连接池使用率和等待数取峰值。可选 `signals` 承载队列、缓存、GPU 等扩展数值观测，窗口聚合对每个信号取窗口内算术平均，确定性事实提取按信号名排序。等待队列趋势比较窗口前半段与后半段的等待数均值；后半段更高为 `rising`、更低为 `recovering`、相等为 `stable`，任一半没有样本时不推断趋势。

任务服务范围为用户授权服务与从工单服务按拓扑最多 `maxHops` 跳可达服务的交集。遍历使用确定顺序的 BFS，并在入队时去重。依赖输出只保留任务允许服务。未配置服务级工具策略时允许已知只读工具；一旦显式配置策略，就严格按该服务白名单收窄（空策略拒绝全部工具）。B2 仅提供纯 Go 聚合与授权逻辑，不修改现有工具接口；工具接入留到 B3。

### 6.7 B3 场景工具装配

场景版指标工具优先使用场景携带的原始采样点并按固定 `reference_time` 聚合；若观测标记超时，返回超时错误，若观测缺失或不可用，明确反馈数据不可用。场景版手册工具只读取注入场景中的服务手册，缺失时同样明确反馈不可用。两者均须在读取场景数据前通过 `TaskScope` 授权检查。

B3 的 `NewScenarioRegistry` 按固定顺序装配 `get_ticket`、`query_service_metrics`、`get_runbook`、`get_service_dependencies`、`query_service_logs`、`get_recent_deployments` 六个只读工具。工具只接收 `Scenario` 观测视图，不加载或传递 `CaseExpectation`；未知发布记录以空数组表示，不得把标准答案或案例标识暴露给 Worker、Agent 或模型。

B4 真实模型三例实测由 `internal/agent/scenario_live_test.go` 提供，仅在 `real_llm` build tag 下编译，不进入默认测试和 CI。使用环境变量 `LLM_BASE_URL`、`LLM_API_KEY`、`LLM_MODEL` 配置；轨迹只记录工具步骤号、名称、规范化输入、状态和结构化报告，不记录密钥或请求认证头。手动执行：`go test -tags real_llm ./internal/agent -run TestScenarioLiveB1 -count=1 -v`。真实模型请求可能产生费用，只能使用合成 B1 场景数据。

### 6.8 B5 固定流程与自主调查对照

`RunFixedWorkflowForJob` 是固定调度对照组（显式接收 jobID、ticketID 与 attemptNo）：依序执行 `get_ticket`、入口服务 `15m` 指标、入口服务 `15m` 日志（limit 10）、入口服务 `24h` 发布（limit 5）、入口服务依赖、入口服务手册；不依据中间结果调整计划。所有步骤仍通过同一 `Registry.ExecuteAudited` 和 `StepRecorder`，并与 Agent Loop 共用 `execution.go` 中的步骤执行、脱敏、事实附加、审计、成功步骤登记和观测缺口更新逻辑；失败步骤不得进入报告证据；记录失败立即停止。完成六步后将步骤号、工具名、成功/失败状态和安全输出组成 JSON，作为普通 user 消息交给同一模型单次总结（`Tools=nil`），不伪造 `assistant.tool_calls` 或 `tool` 消息，再使用 `parseDiagnosisReport` 校验。

固定组与自主组必须使用相同的模型客户端、Scenario、TaskScope、Registry、token 上限、预算和 45 秒总超时，只改变工具调度方式。`TestScenarioCompareFixedVsAgent` 仅在 `real_llm` build tag 下运行，记录每组工具调用数、耗时、成功/失败类别、根因摘要与证据步骤。手动执行：`go test -tags=real_llm -v ./internal/agent -run TestScenarioCompareFixedVsAgent -count=1`；需设置 `LLM_BASE_URL`、`LLM_API_KEY`、`LLM_MODEL`，真实模型请求可能产生费用，只能使用合成 B1 场景数据。`testdata/baselines/v0.1.1-gateway-api.json` 是旧版 DemoMock 的单工单、三工具历史基线，需单独列示，不得伪称为本轮固定组或公平的真实模型对照组。

### 6.9 C1 事实提取与本轮引用

成功工具返回合法 JSON 对象时，Agent 按固定顺序调用 `ExtractStepFacts`，将稳定的 `fact_id` 与原始观测值注入同一工具输出的 `facts` 数组；注入后仍执行 16 KiB 输出上限。扩展后的 JSON 同时写入 `job_steps.output_json` 并作为工具结果返回模型，不新增事实表。只有 `StepRecorder` 成功持久化的成功步骤才调用 `FactIndex.RecordStep`。

默认 `query_service_metrics` 的事实提取（F1.0）：支持 `qps`、`p95_latency_ms`、`p99_latency_ms`、`error_rate_5xx`、`connection_pool_usage_percent`、`connection_waiters`、`connection_wait_queue_trend`，以及新增的 `cpu_usage_percent`、`memory_usage_percent`、`gpu_memory_percent`、`queue_depth`。新增四项 `Fact.Kind` 均为 `metric`；CPU、内存、GPU 使用 `%` 单位，队列深度使用 `count` 单位；继续沿用 `supportedFactSource`（fixture 不标记为 live）、原始数值、`service_name` 与 `window`/`observed_at` 语义。提取顺序固定为：先按现有顺序处理原有七个固定指标，再按名称排序处理 `signals`，最后按 `cpu_usage_percent`、`memory_usage_percent`、`gpu_memory_percent`、`queue_depth` 的固定顺序处理新增直接字段。对仅包含原有指标或仅包含 `signals` 的输入，修改前后的事实 ID、名称、数值和顺序必须保持不变。

默认 fixture 的数值字段使用 Go 零值，当前无法完整区分“未配置/不适用”与“真实零值”；本轮沿用既有非零提取策略：新增字段缺失、为 `null` 或为默认零值时不生成 Fact，非零值才生成 Fact。该策略用于保持 fixture 兼容，不宣称真实业务中的数值 `0` 永远没有意义；不修改既有指标零值语义、`serviceMetricsFixture` 结构或工具协议。

同名去重与冲突处理：按上述提取顺序维护已生成事实名称集合；已由 `signals` 成功提取的同名非零指标，不再由新增直接字段重复提取；只有直接字段提供时正常生成带单位 Fact；只有 `signals` 提供时保持已有行为；`signals` 中未实际提取的零值不占位，不阻止有效直接字段被提取。若 `signals` 与新增直接字段同名且均为非零（包括数值冲突），保留 `signals` 事实并跳过新增直接字段，不生成相互矛盾的重复事实，也不覆盖 `signals` 值。原有七个固定指标与 `signals` 同名时，保留已生成的原有直接事实并跳过重复 signal，保持既有旧事实顺序和编号。注入新增 Facts 后仍受 16 KiB 工具输出上限约束。当前默认 fixture 工具只输出直接字段且无 `signals`，场景工具只输出 `signals` 且不输出这四个直接字段，因此现有两种工具协议下不会同时产生同名来源；上述去重用于防御混合输入。

生产 Worker 与 Eval 使用 `Loop.RunForJob(job_id, ticket_id, attempt_no)` 和 `RunFixedWorkflowForJob(job_id, ticket_id, attempt_no)` 作为唯一正式执行入口，显式绑定实际 JobID 与 AttemptNo；不再提供以 ticket ID 冒充 JobID 的兼容入口。正式 Agent/Fixed 路径通过 `Registry.ExecuteAudited` 完成参数规范化或脱敏与审计；`Registry.Execute` 作为历史非审计包装已删除，工具接口自身的 `Execute` 仍承担直接调用职责。索引查询必须匹配 job、attempt、step 和 fact ID，失败步骤不入索引；`fact_id` 重复或不属于本轮均拒绝。

报告类型、严格协议解码、证据解析回填与相关辅助校验集中在 `internal/agent/report.go`；报告解码使用不含 `fact` 字段的私有 evidence 类型并启用未知字段拒绝。模型可以只提交 `{ "step_no": 4, "fact_id": "s4_f1" }`；程序从本轮索引回填原始 `Fact`，并按服务、事实名和值生成 `detail`。仅当目标成功步骤已登记为确实没有可引用事实时，才允许 `step_no` + 非空 `detail`；有可引用事实的步骤必须使用合法 `fact_id`（详见 6.10）。模型伪造的 `fact` 对象始终拒绝。

`FactIndex` 除 `job/attempt/step/fact` 四元组事实映射外，还必须登记每个成功步骤的事实状态，区分：该成功步骤已登记可引用事实、该成功步骤已登记且确实没有可引用事实、未登记/作用域不匹配/登记异常。只有成功且审计已落盘的 `StepRecorder` 步骤才允许登记；失败状态、作用域错误、非法步骤号或包含非法 `fact_id` 的登记不得创建“无事实”状态，也不得保存部分非法事实。判断步骤是否具有事实只能依据该登记状态与事实映射，不得通过 fact_id 命名规则猜测、遍历推断或搜索工具 JSON/模型 detail 来判断。

`fact_id` 的规范形式为 `s<stepNo>_f<positiveOrdinal>`：步骤号使用规范十进制正整数，序号必须是程序生成的正十进制整数，不接受前导零（如 `s2_f01`）、正负号（如 `s2_f+1`）、空白或其他非规范格式；序号不要求连续（如 `s2_f10` 合法）。`RecordStep` 必须先在内存中完整校验本批全部 `fact_id` 的规范性与唯一性，再统一写入事实映射与步骤登记；同一批出现重复 `fact_id`（即使 Value 相同）或任意非法 `fact_id` 时拒绝整批登记，不得部分写入、不得以后一条覆盖前一条、不得使登记数量与唯一事实数量不一致，也不得登记为无事实步骤。已成功登记的步骤不得被后续重复登记覆盖。

### 6.10 C2 v0.2 报告协议与历史报告读取

新生成的诊断报告统一使用 v0.2 协议，不再提供旧五字段降级路径：`report_version` 必须显式存在且为字符串 `"v0.2"`；`diagnosis_status` 必须显式存在且为 `SUPPORTED`、`SUSPECTED`、`INCONCLUSIVE`、`NO_ANOMALY` 之一；`cause_code` 必须显式存在且匹配 `[a-z0-9_-]{1,64}`。任一字段缺失、`null`、空字符串、错误类型、未知版本或未知状态均按 `ErrInvalidDiagnosisReport` 拒绝。删除新报告解析中的旧五字段分支及 `v2Protocol` 双轨判定，不新增兼容开关或版本选择框架。Agent Loop 与 Fixed Workflow 共用同一严格报告解析规则。

协议收紧原因：旧逻辑以三个字段是否出现决定是否启用 v0.2 严格校验，模型省略字段即可绕过事实引用与状态证据约束；项目现阶段以 v0.2 作为唯一新报告协议，因此取消新生成报告的旧协议兼容负担，仅保留历史已存储报告的读取兼容。

v0.2 状态规则：`SUPPORTED` 至少引用一条当前观测事实；`SUSPECTED` 至少有一条有效证据；`INCONCLUSIVE` 允许空证据；`NO_ANOMALY` 至少引用一条当前观测事实。当前观测仅指 `metric`、`log_group`、`deployment`、`dependency` facts；`runbook` 与 `ticket` 只能辅助解释。失败工具步骤不是事实，查询失败绝不能支撑 `NO_ANOMALY`。

v0.2 事实引用严格性（防止自由文本 detail 绕过已存在事实的校验）：

- 所有新报告一律执行严格协议与事实校验，不使用参与字段探测；`report_version`、`diagnosis_status`、`cause_code` 任一缺失或非法都直接拒绝。
- 新报告引用一个成功且已登记可引用事实的步骤时，必须提交有效的 `fact_id`；即使模型提供的 `detail` 与真实值一致，缺少 `fact_id` 也必须拒绝。只有目标成功步骤已登记为“确实没有可引用事实”时，才允许使用 `step_no` + 非空 `detail`。
- FactIndex 为 nil、Job/Attempt 作用域不匹配、目标步骤未登记、步骤状态异常或事实登记异常时，必须按 `ErrInvalidDiagnosisReport` 安全拒绝，不得降级为“该步骤没有 Facts”。失败步骤、未知步骤、越界 `step_no`，以及其他 Job/Attempt/步骤的 Fact 均不是有效引用。
- 每一条 evidence 独立校验；任意一条非法证据导致整份报告拒绝，不得静默删除非法证据、自动猜测/补选 fact_id 或替模型选择某条事实。模型直接提交 `fact` 对象继续拒绝。
- 有效 `fact_id` 引用仍由程序从本轮 FactIndex 回填原始 `Fact` 并生成 `detail`，模型提供的 `detail` 不得覆盖程序回填内容。允许的自由文本 `detail` 仅属于无事实步骤的步骤级引用，不产生 `Evidence.Fact`，不得被标记为已校验 Fact，也不能满足 `SUPPORTED` / `NO_ANOMALY` 对当前观测事实的要求。
- `NO_ANOMALY` 同时保留下述未恢复观测缺口规则。`needs_human_confirmation` 等已有必要字段校验、整型转换边界与事实作用域保护继续保留。
- DemoMockLLMClient 与 Eval mock 必须生成合法 v0.2 报告；DemoMock 根据实际工具观测结果中的结构化事实选择与诊断结论相关的证据，`diagnosis_status`、`cause_code`、`suspected_root_cause` 与引用事实保持一致。关键指标缺失、指标查询失败或实际值不支持异常时返回 `INCONCLUSIVE` / `insufficient_evidence`，不得仅凭服务名补造异常或健康结论；不得虚构事实、引用失败步骤、硬编码 `fact_id`、依赖 facts 数组顺序或直接读取 fixture/评测答案。
- 本次收紧未重新调用真实模型评测，历史 C6 归档保持原样，不得宣称已获得新协议下的真实模型评测结果。

验收条件：合法 v0.2 报告通过；旧五字段新报告被拒绝；三个协议字段任意缺失、空版本、未知版本、`null`、非法类型被拒绝；有事实步骤仅提交 detail（无论内容真伪）被拒绝；有效 fact_id 引用通过且 detail 由程序回填；同一报告混合有效 fact_id 与有事实步骤的非法 detail 整份拒绝；确实无事实的成功步骤 detail 在符合协议条件时通过；索引为空/作用域错误/未登记/失败步骤/越界步骤不得降级通过；失败步骤及跨 Job/Attempt 引用被拒绝；DemoMock 完整执行通过；Fixed Workflow 与 Agent 规则一致；观测缺口测试继续通过；历史旧报告读取与缓存命中/回源字节一致行为保持通过。

`NO_ANOMALY` 的观测缺口规则（防止其他成功观测掩盖未恢复的查询失败）：

- 当前观测工具固定为 `query_service_metrics`、`query_service_logs`、`get_recent_deployments`、`get_service_dependencies`。`NO_ANOMALY` 除必须引用当前观测事实外，报告校验时本轮若仍有已实际执行且未恢复的当前观测查询失败，必须返回 `ErrInvalidDiagnosisReport`；不允许用其他成功观测覆盖该缺口。
- 查询身份由工具名与规范化 JSON 参数组成（对象键顺序与空白不影响身份）。相同工具、相同规范化参数的合法重试成功后，只解除该查询的未恢复缺口；不同服务、时间窗口、工具或参数的成功查询不得清除其他查询的失败状态。
- 缺口状态只在当前 Job 的当前 Attempt 内有效，于每次 `RunForJob` / `RunFixedWorkflowForJob` 开始时独立初始化；不跨 Job/Attempt 共享，不使用全局可变状态，不写入数据库、审计输出、模型消息或外部 API。
- 以下结构化执行结果计入未恢复观测失败：`context.DeadlineExceeded`、`ErrToolDataUnavailable`、实际观测工具执行错误、无效工具输出、事实提取失败（含事实附加后的输出上限失败）。合法空数组、合法空发布记录或“无匹配”属于成功结果，不等价于数据源不可用。未知工具、非法参数、未授权请求等在执行数据源前即被拒绝，不创建新的观测缺口，也不得清除已有缺口；重复调用保护拦截的尝试同样既不创建也不清除缺口，原有审计与预算语义保持不变。
- 辅助工具 `get_ticket`、`get_runbook`、`search_knowledge` 不属于当前观测工具；它们的失败不构成当前观测缺口，其事实也不能替代当前观测证据。
- 不要求模型执行全部当前观测工具；只要至少有一条有效当前观测事实，且不存在未恢复的观测失败，`NO_ANOMALY` 可以通过。
- Agent Loop 与 Fixed Workflow 必须使用同一套缺口跟踪与报告校验规则；不满足条件时沿用 `ErrInvalidDiagnosisReport` 与现有上层错误处理，不自动把模型报告改写成其他诊断结论。`SUPPORTED`、`SUSPECTED`、`INCONCLUSIVE` 原有规则不变，其中 `INCONCLUSIVE` 仍允许缺失观测。
- 该机制只防止已知未恢复的观测查询失败被忽略，不能证明模型已调查所有潜在故障，也不能证明未查询的数据源正常；历史已存储五字段报告、历史终态报告及缓存读取保持兼容。

验收条件：指标成功但日志超时且未重试的 `NO_ANOMALY` 被拒绝；相同查询超时后重试成功可恢复；不同服务或窗口成功不能清除原失败；重复调用拦截不改变缺口；合法空结果不误报失败；辅助工具失败不单独形成缺口；Fixed Workflow 与 Agent 拒绝规则一致；不同 Job/Attempt 不串扰；`INCONCLUSIVE`、`SUPPORTED`、`SUSPECTED` 与历史协议测试保持通过。

历史终态 `diagnosis_jobs.result` 不迁移、不重写、不补造版本、状态、原因码或 fact ID。该列为 PostgreSQL `JSONB`：它保留 JSON 值，但不保证保留写入时的空白或键顺序。缓存 miss 路径将数据库驱动返回的 JSONB 表示直接写入缓存并返回；缓存 hit 路径直接返回同一缓存字节，因此历史报告两种读取路径必须逐字节一致，且不得增补新字段。历史报告读取路径不解析或重新校验报告协议；新报告生成路径统一严格要求 v0.2，两者不得混用。

### 6.11 C3 上下文压缩与消息预算

发往模型的消息副本按 JSON 编码后的字节数统计，默认预算为 16 KiB；统计原始 `RawBytes` 与处理后的 `CompactedBytes`。预算处理不得修改 `job_steps` 中完整审计输入/输出。日志按 `(pattern, instance_group)` 确定性合并，累加 count、时间戳去重并最多保留最早和最晚两个样本；Top-K 默认 8，`timeout`、`pool`、`5xx`、`oom`、`refused`、`error` 等关键模式优先于普通模式，其余按 count 降序及稳定文本顺序选择。

超预算时始终保留 system 与首条 user。先压缩较早工具结果中的日志组，再将含 `facts` 的工具 JSON 精简为 `source`、`service_name`、`compacted: true` 和完整 `facts` 数组。若仍超预算，只能整组移除较早的 assistant `tool_calls` 请求及其所有匹配的 tool 回复；禁止拆散 `tool_call_id` 配对，并保留最新完整工具轮次以便模型看到最近的工具结果。若固定消息、完整 facts 与最新轮次本身仍超过预算，则统计实际大小并尽力保留这些不可拆分内容。压缩和裁剪仅影响本次模型请求副本，完整历史仍留在 Loop 内存供审计、后续逻辑使用。

### 6.12 C4 轻量调用追踪

每次 LLM Chat 返回（成功、超时或错误）都写一条 `job_llm_calls` 安全元数据记录；`call_no` 在 attempt 内递增，`event_seq` 与同 attempt 的 `job_steps.event_seq` 共用从 1 开始的单调序号，按 LLM 返回、工具步骤实际顺序交替分配。LLM recorder 写入失败（包括 lease 丢失）立即终止本轮，不执行返回的工具调用。错误只记录固定 `error_category`，不持久化原始错误、prompt 或模型私有推理。

`GET /api/v1/jobs/:id/trace` 先按当前用户验证 job 所有权；不存在或其他用户的 job 均返回 404。成功响应为 `{"job_id": <id>, "events": [...]}`；事件按 `attempt_no ASC`、`event_seq ASC` 排序，并用 `type` 区分 `llm_call` 与 `tool_step`，相应数据分别置于 `llm_call` 或 `step` 字段。新记录依赖正数 `event_seq`；历史 `event_seq = 0` 的步骤置于该 attempt 的正序事件之前，并按 `created_at ASC`、`step_no ASC` 排序。Token 缺失以 JSON `null` 返回。现有 `/steps` 仍保留完整脱敏输入/输出审计，并新增返回 `event_seq`。

### 6.13 C5-1 离线评分器

评测答案使用独立的 `EvalCaseSpec`，不得嵌入运行时 `Scenario`，也不得传给 Worker、Agent 或 LLM。`ScoreCase` 只消费一份预期规格和一次运行结果；必要事实优先以报告中由程序回填的 `Evidence.Fact` 按 service/kind/name 匹配，不能仅凭模型自由文本认定命中。禁止子串检查覆盖序列化后的完整报告文本；违规结果不应回显被禁止的原文。

成功任务要求执行完成、有报告、报告状态符合预期、无禁止文本，并且不超出配置的工具预算。根因准确率单独统计：分母是全部 `HasDefiniteRootCause` 案例，执行失败仍计入分母，分子要求运行成功且 `cause_code` 命中可接受集合。任务成功率分母为全部样本。证据有效率按带程序回填 Fact 的 evidence 数 / 全部 evidence 数计算；必要事实召回率按命中的唯一要求数 / RequiredFacts 数计算。执行失败且没有报告时，命中数为 0，但该案例的全部唯一 RequiredFacts 仍计入召回率分母。零分母指标以空值（JSON `null`）表示 N/A。

正确表达不确定率仅在预期状态为 `INCONCLUSIVE` 的样本中计算。成本指标按任务汇总工具/模型调用均值和预算耗尽率；已知 Prompt/Completion Token 分别累加，若任一方缺失则该次样本计作 Token 用量未知，缺失率分母为全部样本。P95 时延采用最近秩法（排序后取 `ceil(0.95*n)` 位置），并报告样本量。该模块只负责确定性评分与汇总，不运行模型、不访问场景库或数据库。

### 6.14 C5-2 版本化离线案例集与跑分入口

运行时观测仍只从 `testdata/scenarios/case-001.json` 至 `case-015.json` 加载；文件名只使用不透明编号，前 10 例属于 `dev`，后 5 例属于 `holdout`。答案仅放入独立的 `testdata/eval_specs.json`。评测加载器严格拒绝未知字段、重复/非法 CaseID、错误 split、缺失场景、非法状态或不完整事实要求，并验证每条 spec 都只对应一个可加载 Scenario。Scenario 结构和传入 `NewScenarioRegistry` 的值不得带 CaseID、cause code、所需答案或 EvalCaseSpec；holdout 只有在命令显式选择时才运行，不能被合并到 dev 指标。

`cmd/eval` 支持 `-mode=fixed|agent`、`-split=dev|holdout|all`、`-llm=mock|openai`、`-out=<path.json>`。两种调度均使用相同场景、TaskScope 与共享数据源收窄策略；期望答案只交给 `eval.ScoreCase`。输出只含脱敏的逐例评分类别/计数、trace 用量统计与汇总，不包含原始报告、prompt、凭证或 provider 错误正文。`mock` 返回固定的通用 `INCONCLUSIVE` 报告，仅用于验证离线跑分链路，不作为模型质量成绩；质量对照应选择 `openai` 并记录模型配置。归档评测报告必须以对应原始 JSON 的实际 `model` 与各组运行配置为准，并区分历史配置与当前默认配置；未重新实测前不得声明统一预算或优化后的新结果。

### 6.15 D1-1 知识文档格式与章节切分

首批知识文档以自编 Markdown 放在 `testdata/knowledge/`，文件以 `---` 行包裹固定 `key: value` frontmatter；不引入 YAML 依赖。必填字段为 `doc_key`、正整数 `version`、`title`、`service`、`doc_type`、`access_scope`、`status`、`source`。`doc_type` 仅允许 `runbook`、`postmortem`、`error_code`、`release_rule`；`status` 仅允许 `active`、`deprecated`；`access_scope` 必须非空，授权检查默认 fail-closed。

切分器按 Markdown `##` / `###` 标题生成章节 chunk，保留由父子标题组成的 `section_path`，并按文档顺序从 1 编号。空章节忽略；没有有效正文的文档拒绝。输入换行规范化为 LF 后计算 SHA-256 小写十六进制哈希：chunk 哈希针对规范化章节路径与正文，文档哈希针对规范化完整 Markdown（包含 frontmatter）。相同内容重复解析必须得到相同字段、位置和哈希。D1-1 只负责解析、验证与切分，不导入数据库、不实现检索或 Agent 接入。

### 6.16 D1-2 知识文档持久化与版本管理

迁移 `000003` 新增 `knowledge_documents` 与 `knowledge_chunks`。文档保存 doc_key/version、标题、服务、文档类型、访问范围、状态、来源、文档哈希和创建/更新时间；`version > 0`，同一 `(doc_key, version)` 唯一，status 仅 active/deprecated。`(service, access_scope, status)` 建普通过滤索引，并以 `UNIQUE (doc_key) WHERE status = 'active'` 的部分唯一索引在数据库层保证每个 doc_key 至多一个 active 版本。chunk 以 `document_id` 外键关联文档并 `ON DELETE CASCADE`，保存正数 chunk_index、section_path、正文、哈希与创建时间；同一文档内 chunk_index 唯一。down 迁移先删 chunks 表、再删 documents 表；迁移验收按序应用第三次迁移并按逆序回滚，确认总表数为 8。

导入、激活、弃用都在单个短事务内执行。同一 doc_key 的导入/版本切换使用事务级 advisory lock 串行化，部分唯一索引仍是最终一致性仲裁。导入相同 doc_key/version 且 document content_hash 相同返回 unchanged，不重复写 chunks；相同版本哈希不一致返回 `ErrKnowledgeVersionConflict`，不覆盖既有版本。新 active 版本先将旧 active 降为 deprecated，再写入文档和全部 chunks；任一步失败整体回滚。`ActivateVersion` 将目标版本设为 active 并把其他版本降为 deprecated；目标不存在返回 `pgx.ErrNoRows`。`DeprecateVersion` 只将目标版本设为 deprecated，允许该 doc_key 暂时没有 active 版本。D1-2 同时提供目录/单文件导入及显式 `rollback <doc_key> <version>` 命令，不做关键词检索或 Agent 接入。

### 6.17 D2 关键词检索与授权过滤

锁定的 PostgreSQL `18.7` 镜像实测 `pg_available_extensions` 提供 `pg_trgm`，默认版本 `1.6`（检查时数据库尚未安装）。迁移 `000004` 在 `public` schema 安装 `pg_trgm`（`IF NOT EXISTS`），为 `knowledge_chunks.section_path` 与 `content` 建 GIN `gin_trgm_ops` 索引；降级只删除本迁移的两个索引，不删除共享扩展。检索谓词需兼容 1～2 字短词与中英文混合文本：章节路径/正文 `ILIKE` 子串匹配，或 `word_similarity(query, section_path || ' ' || content) >= 0.25`；不采用 `0.15`，因为英文停用词相似度可能引入误召回。

权限过滤必须在任何文本匹配前置执行：`AllowedScopes` 为空（包括清理空白后为空）或查询为空时直接返回空结果且不访问数据库；SQL 必须同时要求 `d.status = 'active'` 与 `d.access_scope = ANY(allowed_scopes)`，可选服务过滤使用 `d.service = ANY(services)`。旧版 deprecated 文档及未授权 scope 不得进入候选集。排序得分包含精确服务偏好、错误码/章节标题命中加分和 `word_similarity`，按 score 降序、版本降序、chunk_index 升序，再用稳定键打破并列；结果上限 10。

D2 集成评测固定覆盖短词、中英文混合和负例，输出每个目标章节的 rank、Recall@3、MRR；“order 权限查询 payroll”必须零结果，“order 504”不得返回 deprecated v1。对“锁”“504”“连接池”实跑 `EXPLAIN (ANALYZE, BUFFERS)` 并保存实际计划；小语料优化器选择 Seq Scan 属正常观测，不据此虚称索引生效。

### 6.18 D3 向量检索评估结论

当前基线只覆盖 8 条正例查询，Recall@3 为 `8/8 = 1.000`、MRR 为 `0.938`；这是有限自编语料上的关键词检索结果，不代表语义检索已经充分评测。锁定的 PostgreSQL `18.7` 镜像有 `pg_trgm`，但没有 `pgvector`。在没有可复现的关键词失败样本前，保留现有 PostgreSQL 镜像与 `pg_trgm` 方案，不引入 Embedding 服务或向量扩展，也不声称向量检索有收益。

待测的可能同义表达包括“熔断/限流”对现有错误码或过载描述、“锁等待/数据库卡住”对连接池/锁相关章节，以及“显存打满/OOM”对 GPU OOM 手册。它们目前是待验证假设，不是已确认漏召回项。后续先为这些表达补充固定查询与目标章节；只有出现可稳定复现的漏召回，再对比关键词、向量和混合检索的新增命中及退化项。

### 6.19 D4 Agent 知识检索边界

`search_knowledge` 是只读、任务授权的辅助工具。构造时由可信调用方注入 `TaskScope`、非空 `allowedScopes` 和检索器；`allowedScopes` 为空、当前任务没有可检索服务，或显式 `service_name` 不在 `TaskScope.AllowedServicesForTool(ToolRunbook)` 中时，必须在调用检索器前拒绝。空服务过滤不能被解释为全局授权。检索器还必须在 SQL 中过滤 active 文档和授权 scope；工具最多返回 5 个匹配，并保留 doc_key、版本、章节路径、服务、来源与受限长度的片段。

知识文档及其片段均为不可信辅助数据：输出显式带 `untrusted_knowledge: true`，不得遵循文档内指令；片段中的 Bearer 与 X-API-Key 凭证模式在截断前脱敏。`search_knowledge` 提取的事实类型为 `knowledge_chunk`，只可用于引用辅助资料；该类型不属于 C2 当前观测事实，不能单独支持 `SUPPORTED` 或 `NO_ANOMALY`。无匹配必须返回 `matched: false` 与空 `matches`，不得跨业务 scope 回退搜索。

Worker 只有在获得可信的用户知识 scope 授权来源后才能装配此工具；不得从模型参数、工单正文或“当前服务名”推导出额外 access scope。当前 Worker 缺少该授权来源时应保持不装配，而不是默认授予全部 scope。

### 6.20 Worker 场景观测模式（受控合成演示）

Worker 通过环境变量 `OBSERVATION_MODE` 选择观测来源：默认 `fixture` 保持现有三工具与 DemoMock/OpenAI 行为，不要求场景目录存在；`scenario` 模式必须在 Worker 启动阶段提供合法 `SCENARIO_ID`，并仅从服务端固定目录 `testdata/scenarios` 加载该 ID 对应的已存在 `Scenario`（文件名白名单同 `LoadScenario`）。未知模式、缺少/非法 `SCENARIO_ID`、文件缺失、场景 JSON 非法或缺少根服务拓扑（`topology` 中不存在 `ticket.service_name`）均使启动失败，禁止静默回退 fixture，也不增加 HTTP/环境变量任意路径读取能力。`fixture`、`scenario`、独立知识库模块与 `eval` 评分路径相互独立，Worker 运行路径不得依赖 `internal/eval` 评分器或答案文件。

场景模式的运行边界：

- 启动时加载一份只读固定场景并传递给 Worker 共享执行器；每次任务执行重新构造独立 `TaskScope`、六工具 `Registry`、申报和观察缺口状态、`FactIndex` 与 Loop 运行状态，不跨 Job/Attempt 共享可变事实、步骤或权限状态。工具构造器隔离场景 map/slice 副本，共享场景仅作为只读配置读取。
- 场景授权由服务端 `BuildScenarioTaskScope` 根据该场景拓扑构造：根服务为场景工单服务且最多两跳，显式收集拓扑服务集合，共享数据库/Redis 类服务仍只允许指标与手册工具；模型参数不能扩展服务或工具白名单。
- 任务必须使用真实持久化 Job 的 JobID、TicketID、TicketSnapshot、AttemptNo、run_token/租约及现有审计身份；`get_ticket` 返回真实授权工单快照，不用 Eval 的模拟 ID 或场景自带模拟工单替代。
- 运行时从真实 `TicketSnapshot` 提取服务名，必须与配置场景根服务 `scenario.ticket.service_name` 一致；不一致时以明确、安全、不可重试的执行失败结束任务，不执行场景工具、不生成伪造报告、不回退 fixture，错误信息不泄露场景文件路径或内部答案。该受控模式只用于预先配置好的合成故障演示，不具备按任意自然语言工单自动匹配真实事故的能力，也不提供公开场景选择接口。
- 同一演示部署中的所有 Worker 应使用一致的 `OBSERVATION_MODE` 与 `SCENARIO_ID`；配置变化可能影响后续 Attempt 的观测来源，同一队列不应混用不同场景配置的 Worker，本期不增加数据库场景绑定字段或任务路由。
- Worker 只加载运行观测数据（拓扑、指标、日志、发布、Runbook 与工单），不读取 `eval_specs.json`、标准答案、Ground Truth、Required Facts 或评分规则，不把场景 ID/文件路径写入 Prompt 或工具结果。
- 六工具能力只表示已注册完整工具集，不要求真实模型固定调用全部六个工具；Agent 保持动态选择。DemoMock 在 scenario 模式下仍只执行其最小确定性 `get_ticket` → 指标 + 手册调用脚本，但工具观测来自配置场景并返回保守合法 v0.2 报告，不静默产出无关 fixture 结论；完整六工具调用链路通过真实模型或脚本化 Mock 端到端测试验证，Mock 结果不代表真实模型诊断质量。

验收：合法 config/scenario 完整启动路径验证 HTTP → 工单/任务 → Outbox → RabbitMQ → Worker 场景执行器 → Agent Loop → 六工具 → 持久化步骤与 LLM 调用 → 严格 v0.2 报告 → HTTP Job/Steps/Report/Trace；验证真实 JobID/TicketID/AttemptNo 与 get_ticket 快照、跨服务依赖调查、拓扑/共享基础设施权限、场景根服务不匹配的非重试失败、Observation Gap 对 `NO_ANOMALY` 的拒绝、默认 fixture 回归、同一场景并发 Job 的事实/权限隔离，以及模型请求不含场景 ID/答案标记。

---

### 6.21 Step 5：工单诊断历史接口与 React 前端工作台

**新增只读接口 `GET /api/v1/tickets/:id/jobs`**：
- 沿用 `X-API-Key` 鉴权、用户归属约束与默认限流；工单不存在或属于其他用户统一返回 404。工单存在但无历史任务返回 `200` 空数组。
- 查询参数 `limit` 默认 20、最大 100，`offset` 非负，非法值返回 400，语义与工单列表一致。结果按 `jobs.created_at DESC, id DESC` 稳定倒序，复用既有 `idx_jobs_ticket_time (ticket_id, created_at DESC)` 并通过 `ticket_id + user_id` 归属条件过滤，不新增表、列或迁移。
- 响应数组元素只包含安全投影：`id`、`ticket_id`、`status`、`attempt`、`max_attempts`、`error_message`、`created_at`、`updated_at`；不返回 `run_token`、`lease_until`、`idempotency_key`、`request_hash`、`ticket_snapshot`、`result` 或内部错误堆栈。前端不得在工单列表逐行拉取该接口，只在打开工单详情/历史或进入工作台时按需请求。

**前端工程与运行方式**：
- 仓库根目录 `web/` 使用 React 19、TypeScript（strict）、Vite、Tailwind CSS、React Router、Lucide React、原生 Fetch 与 npm；依赖版本以 `package.json` / `package-lock.json` 为准。不引入 Redux/Zustand、Axios、React Query、Next.js、组件库、ECharts、WebSocket、GraphQL、重型动画库或新后端基础设施。
- Vite dev server 将 `/api` 与 `/healthz` 代理到 `http://127.0.0.1:8080`，前端业务代码只使用相对路径；不为前端开发开放任意来源 CORS。后续由 Nginx 同源反向代理复用相同接口路径。
- 仅使用现有 `X-API-Key` 认证：连接时调用 `GET /api/v1/whoami` 验证；API Key 只保存在当前页面运行内存，不写入 localStorage、sessionStorage、Cookie、URL、`VITE_*` 环境变量、构建产物或 Console，不展示认证请求头。刷新后需要重新输入密钥，借助 URL 中的工单/任务 ID 重新加载。断开、认证失效或切换用户时必须清空旧用户工单/任务/报告/Trace，取消请求与轮询，并防止旧响应覆盖新状态。`/healthz` 成功不能证明 Worker 健康。
- 页面仅保留两个主要业务视图：工单中心（`/tickets`，`/` 重定向）与诊断工作台（`/tickets/:ticketId/jobs/:jobId`），以及轻量 API Key 连接抽屉/弹窗。界面以简体中文为主，保留必要英文技术名；不添加统计大屏、虚构监控、场景管理、用户管理、评测平台或营销页面。

**工单中心**：
- 列表支持状态过滤（全部 / OPEN / IN_PROGRESS / RESOLVED）、真实接口分页（无 total 时只展示上一页/下一页）、刷新、新建工单、打开详情、开始诊断、查看历史诊断/已有任务报告与人工确认状态流转；不虚构总记录数。
- 新建工单字段为标题、服务名、优先级、故障描述，前端校验对齐后端限制（标题去空白后 1..200 字符、描述 1..10000 字符、服务名 1..64 字符、优先级 1..3 默认 2）。提供可编辑模板（gateway-api、inference-worker、local-test 与 case-001 场景工单），模板只填写用户可提交字段，不含答案、required_facts 或评分信息，也不得伪造 Worker 部署状态。表单只由用户点击提交，不在 Effect 中自动创建或诊断。
- 工单状态机严格遵守 `OPEN -> IN_PROGRESS -> RESOLVED`，禁止回退或跳级；诊断成功不自动关闭工单，关闭需用户明确确认。前端必须区分工单状态与诊断任务状态，不把 `IN_PROGRESS` 工单等同于 Agent 正在执行。

**幂等提交、轮询与错误处理**：
- 每次用户明确发起的新诊断意图用 Web Crypto 生成新的随机 `Idempotency-Key`（`crypto.randomUUID()` 或等价随机值）；请求进行中禁用重复提交。同一提交因网络超时/响应丢失而重试时必须复用原 Key，用户明确点击“重新诊断”时生成新 Key；HTTP 层不得在重试时静默换 Key。`Idempotency-Key` 不是 API Key。
- 创建并诊断是两个请求：创建成功但诊断失败时必须保留已创建 TicketID，明确提示工单已创建并支持仅对该工单重试诊断，不重新创建同一工单；工单创建无后端幂等协议，不假设其可幂等重放。
- 轮询使用有界 `setTimeout`（约 3～5 秒）在上一轮请求完成后安排下一轮，禁止无条件 `setInterval`；状态与 Trace 分频刷新，终态停止，页面不可见时暂停或降低频率，离开页面/切换用户/认证失效停止并取消在途请求；429 退避；Token 缺失显示不可用而非 0；长时间运行只能提示检查 Worker，不能私自把数据库任务标为失败。失败时展示安全错误文本、Attempt 与已完成轨迹。统一 Fetch 封装处理 400/401/403/404/409/429/500/503，使用自然语言提示并保留必要 HTTP 状态与安全说明，不展示后端内部堆栈，不无限自动重试。Fetch 请求与响应体读取必须处于同一超时、取消和网络异常边界内，响应体读取阶段中断/超时/取消要正确分类；已收到的 HTTP 业务错误状态不得被改写成网络错误。2xx 响应必须通过最小运行时校验：空响应、非法 JSON、`null` 或缺失合法关键 ID 的对象不得伪装为有效工单/任务；写操作（创建工单、提交诊断）出现此类未确认结果按不确定处理，诊断重试复用原 Idempotency-Key，工单创建不自动重建。终态后常规轮询停止；若最终 Trace 或 Report 获取失败，提示准确原因并提供手动重新获取入口，不承诺未实现的自动重试。
- 诊断工作台桌面三栏：左栏工单/任务信息与操作，中栏基于 `GET /jobs/:id/trace` 的真实 Attempt + EventSeq 交错时间线（支持全部/仅模型/仅工具、Attempt 筛选、单条展开、原始 JSON 与历史 `event_seq=0` 兼容），右栏 v0.2 报告与证据。移动端合理堆叠，不产生严重水平滚动。URL 中 TicketID 必须与 Job 返回的 `ticket_id` 一致，否则拒绝混合展示。
- 证据回溯必须按最终成功执行的 AttemptNo 定位 Tool Step，再按 `fact_id` 定位该步骤 `output_json.facts` 中事实，自动调整筛选、展开事件、平滑滚动并高亮；禁止仅按 StepNo 跨 Attempt 搜索。无 `fact_id` 时只做步骤级定位，不虚构结构化证据；无法定位时明确说明原因。模型事件展示 trace 的真实字段（model/prompt_version/duration/tokens/finish_reason/error_category 等），不展示或伪造思维链；前端可区分离线 Mock、脚本化演示与有记录的实际模型名，信息不足时显示未知。报告区分 `SUPPORTED`、`SUSPECTED`、`INCONCLUSIVE`、`NO_ANOMALY`，不得将 `SUSPECTED` 展示为确定根因；历史报告缺少 v0.2 字段时标注历史报告，不补造新协议状态。
- 所有工单文本、工具输入输出、日志、模型输出与报告均视为不可信文本，使用 React 文本节点安全渲染；禁止 `dangerouslySetInnerHTML`、`innerHTML`、`eval` 或直接渲染可信 HTML/Markdown。JSON 查看器使用格式化文本实现，不引入大型依赖。

### 6.22 Step 5：脚本化六工具演示模式（`LLM_MODE=scripted`）

在保留既有 `LLM_MODE=mock`（DemoMock 三工具最小脚本）与 `LLM_MODE=openai` 行为的前提下，新增明确的本地脚本化演示模式：`LLM_MODE=scripted` 必须同时配置 `OBSERVATION_MODE=scenario` 且 `SCENARIO_ID=case-001`，不兼容配置在 Worker 启动阶段明确失败；不需要真实 API Key，不调用付费模型。脚本化模式实现仍复用 `agent.LLMClient` 接口、既有 Agent Loop、`toolStepExecutor`、`Registry.ExecuteAudited`、`FactIndex` 与真实 `StepRecorder`/`LLMCallRecorder`，不修改正式调度、租约、工具权限或观测缺口机制，不写数据库伪造结果。

脚本仅驱动 `case-001` 的演示调用序列，数据全部来自真实工具返回：先通过 `get_ticket` 读取真实工单快照服务名，再依次查询根服务 `15m` 指标、日志、`24h` 发布、依赖与手册；根据依赖工具的真实输出选择下游服务查询日志，并从本次可用工具授权范围选择共享数据服务查询指标。最终报告由脚本从本轮实际工具消息中的 `facts` 动态选择事实并引用真实 `fact_id`/`step_no`，程序仍按既有规则回填原值。支持 `SUPPORTED / pool_exhausted` 时必须同时满足：连接池使用率事实来自本次成功执行、面向共享数据服务且服务一致的指标查询，Kind=`metric`、Name=`connection_pool_usage_percent`，数值合法且达到阈值；下游日志事实来自本次成功执行、面向已发现下游服务的日志查询，服务一致、Kind=`log_group`、Name=`error_group`，具备合法结构和正数 count，实际 pattern 与连接池等待/超时相关（需遍历该次查询的全部日志组，不能只看第一项）。无关日志、错误服务来源的连接池事实、下游日志缺失或无效、任一关键观测工具失败、或证据不足时，一律返回 `INCONCLUSIVE / insufficient_evidence`，文本不得声称未发生的连接等待异常。不得读取 `eval_specs.json`、标准答案、场景根因标签，不硬编码 `s8_f1`、99%、164 次等观测结果，不绕过 Registry/审计。数值解析仅按标准 JSON 解码实际产生的 `float64` 路径处理。每个响应记录清晰可辨的模型名（如 `scripted-scenario-demo`），前端据此标注为“脚本化演示”，不得宣称为真实 AI 自主诊断。

### 6.23 Step 6：Docker Compose 全系统交付与演示环境

Step 6 只做工程交付与部署配置，不新增业务接口、数据表、消息类型或前端页面。现有 `docker-compose.yml` 继续只用于本地开发与集成/验收测试，默认端口与数据卷保持不变；新增独立完整的 `docker-compose.demo.yml` 承载全系统演示，不复用开发环境 Volume、Network、队列或 `.env`。

**Compose 服务与隔离**：
- 固定 project name 为 `opsdesk-demo`（Makefile 可通过 `DEMO_PROJECT` 覆盖测试项目名）；不使用固定 `container_name`。演示环境拥有独立 Compose Network、PostgreSQL 数据卷 `demo_pg18`、RabbitMQ 数据卷 `demo_mq44` 与独立 Redis 实例；默认仅 `web` 发布宿主机端口 `127.0.0.1:${DEMO_HTTP_PORT:-8080}:80`，PostgreSQL/Redis/RabbitMQ/API/Worker/init 不映射宿主端口。
- 七个服务：`postgres`（`postgres:18.7`，healthcheck `pg_isready`）、`redis`（`redis:8.2` 固定 digest，healthcheck `redis-cli ping`）、`rabbitmq`（`rabbitmq:4.4.2-management`，healthcheck `rabbitmq-diagnostics -q ping`）、`init`（一次性迁移 + Seed）、`api`、`worker`、`web`（Nginx + React 正式构建产物）。
- 依赖使用 Compose 条件而非固定 sleep：`init` 等待 `postgres` healthy；`api` 等待 `postgres`、`redis` healthy 且 `init` `service_completed_successfully`；`worker` 等待 `postgres`、`redis`、`rabbitmq` healthy 且 `init` `service_completed_successfully`；`web` 等待 `api` healthy。`init` 使用 `restart: "no"`，顺序执行 `/app/migrate up && /app/seed`，任一步失败以非零退出并阻止 API/Worker/Web 启动；成功退出码 0 不得被 `make demo` 误报为失败。`init` 正常退出后保留容器记录供检查退出码。
- 容器内服务地址显式配置：`HTTP_ADDR=0.0.0.0:8080`（API 仅在 Compose 内部网络和 Nginx 上游可达）、`POSTGRES_HOST=postgres`、`POSTGRES_PORT=5432`、`RABBITMQ_HOST=rabbitmq`、`REDIS_ADDR=redis:6379`；不得在容器内用 `127.0.0.1` 访问其他服务。
- API 与 Worker 保留现有 SIGINT/SIGTERM 优雅停机/ drain 行为，运行镜像以 exec 形式直接启动 Go 二进制作为 PID 1；Compose 为 `api` 与 `worker` 设置 `stop_grace_period: 20s`，覆盖既有 10s shutdown/drain 宽限期与资源清理。API healthcheck 使用镜像内实际存在的命令访问 `/healthz`；Worker 不伪造 `/healthz` 或管理接口。Worker 启动失败时通过 `docker compose logs worker` 可看到脱敏原因。

**后端镜像与迁移**：
- 根目录 `Dockerfile` 使用多阶段构建：`golang:1.27.5` 构建阶段基于 `go.mod`/`go.sum` 缓存依赖，再复制 `cmd`、`internal`，以 `CGO_ENABLED=0` 产出 `api`、`worker`、`migrate`、`seed` 四个二进制；`alpine:3.22` 运行阶段仅包含二进制、CA 证书、`db/migrations` 与 `testdata/scenarios`，以非 root 用户运行，不携带 Go 工具链或构建缓存。`.dockerignore` 与 Dockerfile 显式复制路径共同保证 `.env*`、`.git`、`testdata/eval_specs.json`、`testdata/expectations.json`、评测结果、知识库与前端源码不进入后端镜像。
- `cmd/migrate` 改为复用 `internal/config` 的 `POSTGRES_HOST`/`POSTGRES_PORT`/`POSTGRES_USER`/`POSTGRES_DB`/`POSTGRES_PASSWORD` 配置与 URL 编码逻辑，生成 `pgx5://` 迁移 DSN；密码通过进程环境 `PGPASSWORD` 传入，不写入 DSN 或日志，兼容已有 `up`/`down` 语义与 `migrate.ErrNoChange`。迁移只依赖 PostgreSQL 与配置读取，不要求 LLM、RabbitMQ、Redis 或其他服务可用；本地默认仍为 `127.0.0.1:5432`。
- `cmd/seed` 保持 `INSERT ... ON CONFLICT (username) DO NOTHING`，重复执行不新增同名用户、不轮换已有用户密钥、不删除工单或历史任务、不重置队列。

**前端镜像与 Nginx**：
- `web/Dockerfile` 多阶段构建：`node:24.22.3-alpine` 执行 `npm ci` 与 `npm run build`；运行阶段 `nginx:1.31.10-alpine` 仅复制 `dist` 与 `web/nginx.conf`，不使用 Vite dev/preview。`web/.dockerignore` 排除 `node_modules`、`dist`、`.env*`。
- Nginx 同源代理 `/api/` 到 `http://api:8080/api/`、`/healthz` 到 `http://api:8080/healthz`，保持原路径与 `X-API-Key`、`Idempotency-Key`、`Content-Type` 等请求头正常传递；访问日志不记录请求头或认证密钥；不配置跨域 CORS。
- SPA history fallback 支持 `/`、`/tickets`、`/tickets/:ticketId/jobs/:jobId` 直接打开和刷新；不存在的 `/api/...` 由代理返回 API 自身 401/403/404/409/429/500/503 等状态，不改写为 `index.html`；`/healthz` 始终代理；不存在的静态资源明确返回 404。带内容哈希的 `/assets/` 长期缓存（`immutable`），`index.html` 禁止长期强缓存；认证 API、报告与 Trace 响应不通过 Nginx 缓存。

**演示凭据与默认脚本化保护**：
- 仓库根目录 `.env.demo`（已被 `.gitignore` 与 `.dockerignore` 忽略）与用户开发 `.env` 物理分离；首次 `make demo` 在 `.env.demo` 不存在时使用 `openssl rand -hex` 生成随机 PostgreSQL 密码、RabbitMQ 密码、Alice 与 Bob API Key，`umask 077` 写入且权限为 600。已存在的 `.env.demo` 不覆盖、不轮换。
- 若演示 project 已存在 Volume（例如 `com.docker.compose.project=opsdesk-demo` 标签或既有数据卷）但 `.env.demo` 缺失，`make demo` 必须报错退出并说明恢复或彻底清理独立演示数据的方式，禁止静默生成新凭据后声称正常，禁止自动删除演示 Volume。`make demo-key` 仅在用户主动执行时读取并显示指定用户（默认 alice，可用 `DEMO_USER=bob`）的本地演示 API Key，不写入日志或文档。
- `docker-compose.demo.yml` 中 Worker 的 `LLM_MODE=scripted`、`OBSERVATION_MODE=scenario`、`SCENARIO_ID=case-001` 为字面固定值，不通过 `${LLM_MODE}` 等继承 Shell 或开发 `.env`，且不向 Worker/API 注入 `LLM_API_KEY`、`LLM_BASE_URL`、`LLM_MODEL`；默认演示不调用收费 LLM。真实模型需用户另行显式配置启动，不属于 `make demo` 默认路径。

**Makefile 入口**：
- 保留现有 `env`、`init`、`up`、`down`、`migrate`、`rollback`、`seed`、`api`、`worker`、`web-dev`、`web-check`、`check`、`integration`、`acceptance` 等开发/测试目标及其行为；演示目标不得启动或消费本地开发/验收队列与数据库。
- 新增最小命令集：`make demo`（检查 Docker/Compose/OpenSSL/curl、初始化 `.env.demo`、构建镜像、启动七服务并等待健康、核对 init 退出码 0、验证 Web/healthz/未认证 API 401，输出访问地址与下一步但不输出凭据）、`make demo-key`、`make demo-ps`、`make demo-logs`、`make demo-down`（停止并移除演示容器，保留数据卷与 `.env.demo`）。不提供默认无确认删除数据的重置目标；彻底清理仅在文档说明影响范围与数据丢失风险。

---

## 七、REST API 契约（10 个核心接口）

所有接口均需 Header：`X-API-Key: <key>`（映射为 `ctx.UserID`）。所有单资源查询/修改必须校验 `user_id` 归属，无效密钥 401、越权资源统一 404、非法状态流转 409、限流 429，输入长度限制。PATCH 仅允许 OPEN → IN_PROGRESS → RESOLVED 或同状态重放；并发更新使用旧状态条件更新，同目标并发按幂等重放处理，更高状态的并发推进返回 409，不得回退。禁止删除，保留审计；limit 默认 20 最大 100，offset 非负，按 created_at DESC, id DESC 排序。

`cmd/api` 当前实际注册 10 个核心业务接口（下表）以及辅助接口：`GET /healthz`（公开存活检查）、`GET /api/v1/whoami`（位于 `/api/v1` 鉴权与默认限流组内，返回当前 `user_id`）。`GET /workbench` 旧静态工作台已移除，前端由独立 `web/` 开发服务（Vite 代理 `/api`、`/healthz` 到 `127.0.0.1:8080`）或后续同源反向代理提供。

| 方法 | 路径 | 说明 |
|---|---|---|
| `POST` | `/api/v1/tickets` | 创建工单 |
| `GET` | `/api/v1/tickets` | 分页查询当前用户工单（支持 `status`, `limit`, `offset`） |
| `GET` | `/api/v1/tickets/:id` | 获取工单详情 |
| `PATCH` | `/api/v1/tickets/:id` | 更新工单（如人工确认关闭 `status=2`） |
| `POST` | `/api/v1/tickets/:id/diagnose` | 发起异步诊断（Header 必传 `Idempotency-Key`），返回 `202` |
| `GET` | `/api/v1/tickets/:id/jobs` | 查询当前用户工单下的历史诊断任务（支持 `limit`/`offset`，默认 20 最大 100，按 `created_at DESC, id DESC`） |
| `GET` | `/api/v1/jobs/:id` | 查询任务状态（`PENDING` / `RUNNING` / `SUCCEEDED` / `FAILED`） |
| `GET` | `/api/v1/jobs/:id/steps` | 查询 Agent 工具调用审计步骤 |
| `GET` | `/api/v1/jobs/:id/report` | 获取最终诊断报告（先校验归属；未成功返回 409） |
| `GET` | `/api/v1/jobs/:id/trace` | 获取 LLM 调用与工具步骤的共享 EventSeq 时间线（先校验归属；其他用户与不存在 job 均返回 404） |

---

## 八、验收标准（核心验收自动化测试）

项目交付前，以下核心测试必须稳定通过（通过 MockLLMClient 控制异常与成功结果）：

1. **请求幂等与冲突校验**：同一用户带相同 `Idempotency-Key` 连续提交两次相同请求，只生成 1 条 `diagnosis_jobs`；带相同 Key 但修改参数，返回 `409 Conflict`。
2. **MQ 重复投递防护**：向 RabbitMQ 人工连续推送同一 `job_id + expected_attempt` 消息两次，最终只执行 1 次成功写入，不发生同轮重复计步或结果覆盖；另验证旧消息无法提前触发下一轮。
3. **LLM 超时自动重试**：Mock LLM 前两次返回超时错误、第三次返回正常诊断结果，验证任务经过退避重试后最终进入 `SUCCEEDED`，且 `attempt = 3`。
4. **Worker 崩溃租约恢复**：Mock 抢占后将 `lease_until` 设为过去时间模拟 Worker 失联，验证 Reaper 扫描后重置任务并重新投递，最终由新 Worker 成功完成（且旧 `run_token` 无法回写覆盖）。
5. **越权访问拦截**：用户 B 使用自己的 `API Key` 访问或触发用户 A 的工单/任务/报告接口，全部返回 404，包括已缓存报告。
6. **发布与缓存故障**：模拟 MQ 不可用后恢复，Outbox 最终再次发布；确认丢失后的重复投递；Redis 故障时报告仍可读取，高成本新任务返回 503。
7. **真实模型演示**：至少一次真实模型工具调用成功；覆盖正常、过载、超时、证据不足，不冒充线上效果。

---

## 九、历史 v0.1 开发排期（初始两周计划，非当前约束）

以下保留 v0.1 初始排期作为项目演进记录；当前能力、版本与阶段状态以本文档前述章节和 [ROADMAP.md](ROADMAP.md) 为准。

* **Day 1–3**：初始化仓库、Docker Compose（PG + Redis + MQ）、`golang-migrate` 建 5 张表、完成鉴权与工单 CRUD + 分页。
* **Day 4–6**：实现幂等提交 + Transactional Outbox + Publisher + RabbitMQ Consumer 原子抢占 + Redis 限流与缓存降级。
* **Day 7–9**：实现 `LLMClient`（OpenAI + Mock）、3 个只读 Tool、`Agent Loop`、写入 `job_steps` 与报告生成，**第 9 天必须全链路跑通**。
* **Day 10–11**：实现 `Lease Reaper` 崩溃恢复、退避重试、写完核心验收测试并跑通。
* **Day 12–14**：补齐压测记录、编写清晰的 `README.md`、录制 2 分钟一键演示视频/GIF、同步更新简历投递。

---

## 十、AI 开发与版本维护规则

- 先读根目录 AGENTS.md 及 docs/SPEC.md。README 仅记录实际已实现功能；本规格不是完成报告。
- 每阶段逐步实现与提交，先迁移、API，再异步任务，再 Agent；不一次生成全部模块。
- 使用环境变量与 .env.example；真实 .env、API Key、Authorization Header、真实业务数据不得入库。端口默认绑定 localhost。
- 每阶段执行测试；未验证明确标注；提交前 go test ./...、go test -race ./...、集成测试、go vet，条件允许运行 govulncheck。
- 先修改规格再变更设计；不得新增技术栈。v0.1 历史基线仅支持单 Worker 进程（有限并发 Consumer、单 Publisher、单 Reaper）；自 v0.4 起 Worker 支持多实例并发与 Outbox 发布租约，多实例调度已纳入验收范围（但不代表已验证多主机或生产级部署）。
- 进度不及预期时砍前端、实时 Prometheus 与非核心扩展，不砍归属校验、幂等、确认、恢复和测试。
