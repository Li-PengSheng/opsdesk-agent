# 本地开发与详细验证指南

本文档保留本地工具链开发、前端开发服务器和 `curl`/`jq` 端到端脚本。只想通过 Docker 演示完整系统时，请优先使用首页的 `make demo`；两者使用完全隔离的数据卷、凭据与 Compose project。

## 环境基线

- Go `1.27.5`
- PostgreSQL `18.7`、Redis `8.2`、RabbitMQ `4.4.2`（由根目录 `docker-compose.yml` 提供）
- React `19` / TypeScript strict / Vite / Tailwind CSS（`web/`，Node 24 + npm）
- GNU Make、Bash、OpenSSL、`curl`、`jq`

`docker-compose.yml` 默认只启动开发依赖，端口均绑定 `127.0.0.1`：PostgreSQL `5432`、Redis `6379`、RabbitMQ `5672` / 管理页 `15672`。它不包含 API、Worker、Nginx 或演示服务，也不会被 `make demo` 的演示 Compose project 使用。

## 启动后端开发环境

```sh
# 生成仅用于本地开发的 .env（随机凭据，权限 600）并启动依赖、执行迁移
make init
make seed
docker compose ps
```

终端 A 启动 API：

```sh
make api
```

终端 B 启动默认 fixture Mock Worker。`make worker` 会重新加载 `.env`，可能覆盖调用前设置的环境变量；需要显式选择观测/模型模式时，先加载 `.env` 再覆盖：

```sh
set -a; . ./.env; set +a
OBSERVATION_MODE=fixture LLM_MODE=mock go run ./cmd/worker
```

终端 C 启动 React 开发服务器（Vite 将 `/api` 与 `/healthz` 代理到 `http://127.0.0.1:8080`，不开放任意来源 CORS）：

```sh
cd web
npm ci
npm run dev
```

浏览器打开 http://127.0.0.1:5173，点击「连接 API Key」并输入 `.env` 中的 `SEED_API_KEY_ALICE` 或 `SEED_API_KEY_BOB`。密钥只保存在页面内存，刷新后重新输入；URL 中的工单/任务 ID 会在重新连接后通过真实 API 恢复。

## 完整六工具脚本化演示（开发环境）

`testdata/scenarios/case-001.json` 的根服务为 `gateway-api`。先确认没有旧 Worker 占用同一队列，再以受控场景模式启动 Worker：

```sh
set -a; . ./.env; set +a
OBSERVATION_MODE=scenario SCENARIO_ID=case-001 LLM_MODE=scripted go run ./cmd/worker
```

`LLM_MODE=scripted` 是明确的本地脚本化演示模式（模型名记为 `scripted-scenario-demo`），只支持 `case-001`，要求同时配置 `OBSERVATION_MODE=scenario` 与 `SCENARIO_ID=case-001`，不调用真实付费模型。它复用真实 Agent Loop、六工具 Registry、FactIndex、StepRecorder/LLMCallRecorder 与租约栅栏，不代表真实 AI 自主诊断效果。默认 fixture Mock 与 `LLM_MODE=openai` 保持兼容。

## curl / jq 最小流程

以下命令适合不打开浏览器时验证 API；不会自动关闭工单。

```sh
set -a; . ./.env; set +a
BASE="http://127.0.0.1:8080"
TICKET_ID=$(curl -sS -X POST "$BASE/api/v1/tickets" \
  -H "X-API-Key: $SEED_API_KEY_ALICE" -H 'Content-Type: application/json' \
  -d '{"title":"订单接口错误升高","description":"订单接口最近十分钟大量 504","service_name":"gateway-api","priority":1}' \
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

可用接口：

- `GET /healthz`：公开存活检查。
- `GET /api/v1/whoami`：验证 API Key，返回当前 `user_id`。
- `GET /api/v1/jobs/$JOB_ID/steps`：完整脱敏工具审计。
- `GET /api/v1/jobs/$JOB_ID/trace`：LLM 调用与工具步骤的共享 `event_seq` 时间线。
- `GET /api/v1/tickets/$TICKET_ID/jobs`：只读工单诊断历史（支持 `limit` / `offset`）。
- 人工确认后才通过 `PATCH /api/v1/tickets/$TICKET_ID` 发送 `{"status":2}` 关闭工单；关闭后不能提交新诊断。

## 测试与前端检查

```sh
make check
make integration
make acceptance
cd web && npm ci && npm run lint && npm run build
```

- `make check`：`go test`、`-race` 与 `go vet`。
- `make integration`：在开发 PostgreSQL 的临时 schema 回放 000001～000005 迁移及回滚。
- `make acceptance`：真实 PostgreSQL + Redis + RabbitMQ 的 `-race` 集成/验收测试（Mock/脚本化模型，不调用真实模型）。
- `git diff --check`、`gofmt -l cmd internal` 与上述前端检查用于最终交付前回归。

## 演示环境与开发环境隔离

| 项目 | 本地开发/验收 | 全系统演示 |
|---|---|---|
| Compose 文件 | `docker-compose.yml` | `docker-compose.demo.yml` |
| Project / 网络 | `opsdesk-agent` | `opsdesk-demo`（可覆盖 `DEMO_PROJECT`） |
| 凭据文件 | `.env`（开发工具链使用） | `.env.demo`（`make demo` 自动生成，权限 600） |
| 数据库/消息卷 | `opsdesk-agent_*` | `opsdesk-demo_demo_pg18` / `opsdesk-demo_demo_mq44` |
| 前端 | Vite dev server `127.0.0.1:5173` | Nginx 同源代理 `127.0.0.1:8080` |
| Worker 配置 | `make worker` / 手动显式配置 | 固定 `LLM_MODE=scripted`、`OBSERVATION_MODE=scenario`、`SCENARIO_ID=case-001` |

演示环境不会启动或消费开发/验收队列，也不会读取开发 `.env`。`make init`、`make up`、`make acceptance` 只操作开发 Compose，不会启动演示 Worker。

## 彻底清理演示环境（会删除演示数据）

`make demo-down` 只停止并移除演示容器，保留 `.env.demo` 与演示数据卷。只有确实要丢弃全部演示工单、用户与队列数据时才手动执行：

```sh
make demo-down
docker volume rm opsdesk-demo_demo_pg18 opsdesk-demo_demo_mq44
rm -f .env.demo
```

如果设置了 `DEMO_PROJECT`，卷名前缀相应变为 `<DEMO_PROJECT>_`。该操作只影响独立演示项目，不影响开发环境 `opsdesk-agent_*` 卷；数据丢失不可恢复。
