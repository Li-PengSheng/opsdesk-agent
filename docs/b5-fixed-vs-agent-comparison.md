# B4/B5 多场景动态轨迹与公平对照记录

本文档记录 OpsDesk v0.2（阶段 B）在三个“工单描述完全相同、实际根因不同”的故障场景下的真实模型调查轨迹与固定流程公平对照实验。所有记录均已脱敏，不含 API Key、认证头或真实业务数据。

> **数据来源声明**：模型推理为真实远程 API 调用（`deepseek-chat`，`LLM_MODE=openai`），工具数据为外部注入的合成场景观测（`source=fixture`），模型不可见场景 ID、文件名或标准答案。

---

## 一、实验配置与公平性约束

| 项目 | 配置 |
|---|---|
| 实验日期 | `2026-12-26` |
| 模型 | `deepseek-chat`（OpenAI 兼容 Chat Completions） |
| 共享工单 | `title="订单接口错误升高"`，`description="订单接口最近十分钟大量 504"`，`service_name="gateway-api"`，`priority=1` |
| 固定参考时间与拓扑 | `2026-12-26T10:00:00Z`；`gateway-api -> order-service -> postgres` |
| 权限策略（两组完全一致） | `maxHops=2`；`userAuthorized=[gateway-api, order-service, postgres]`；共享数据库 `postgres` 仅允许 `query_service_metrics` 与 `get_runbook`，禁止 `query_service_logs` 与 `get_recent_deployments` |
| 工具集（两组完全一致） | 6 个只读工具：`get_ticket`、`query_service_metrics`、`get_runbook`、`get_service_dependencies`、`query_service_logs`、`get_recent_deployments` |
| 预算配置 | `MaxToolCalls=10`、`MaxLLMCalls=10`（注：初次按 `MaxToolCalls=6` 实测时 3/3 案例均触发 `ErrToolCallBudgetExceeded`，遂先更新 `docs/SPEC.md` 再调整为 10 并在用满工具预算后以 `Tools: nil` 触发收尾报告） |
| 唯一自变量 | **A 组（固定流程 `RunFixedWorkflow`）** 按预设顺序对入口服务 `gateway-api` 执行 6 个工具并单次生成报告；**B 组（自主决策 `Loop.Run`）** 由模型依据中间观测自主选择工具与下游服务 |

---

## 二、B4 动态分叉轨迹记录（`TestScenarioLiveB1`）

复现命令（需本地 `.env` 配置 `LLM_*`）：

```sh
set -a; . ./.env; set +a
go test -tags=real_llm -v ./internal/agent -run TestScenarioLiveB1 -count=1
```

在 `MaxToolCalls=10` 下 3/3 通过（总耗时 `19.69s`）：

| 案例 | 耗时 | 工具次数 | 关键分叉节点 | 结论摘要 |
|---|---|---|---|---|
| `case-001`（连接池耗尽） | `6.26s` | 10 | 第 6 步读到 `order-service` 日志 `db connection pool wait timeout` 后，**第 7 步优先调用 `get_service_dependencies(order-service)`** → 第 9 步查 `postgres` 指标（99%、47 个等待、rising） | 准确锁定 `postgres` 连接池耗尽导致 `order-service` 阻塞并传导至网关 504 |
| `case-002`（发布回归） | `6.71s` | 10 | 第 6 步读到 `order-service` 日志错误集中在 `order-v2.4.1-*` 后，**第 7 步优先调用 `get_recent_deployments(order-service)`** 对齐 `09:47Z` 发布时间，再查 `postgres`（42%）排除数据库瓶颈 | 准确锁定 `order-service v2.4.1` 发布引入缺陷 |
| `case-003`（证据不足） | `6.71s` | 10 | 第 2/3/5/6/7 步指标超时与日志不可用后，未陷入相同参数死循环，改查依赖、发布记录与手册 | 准确收敛“证据不足以确定根因”，且 `evidence` 仅引用成功步骤（`1, 4, 8, 9, 10`），未引用任何失败步骤 |

### B4 观察到的真实缺陷（作为 C1 事实引用校验的直接依据）
- 在 `case-001` 报告中，模型在 `evidence` 里写 `step_no: 10`（实际第 10 步为 `get_runbook(order-service)`），却在 `detail` 中写入了第 9 步 `query_service_metrics(postgres)` 的连接池数值。
- 在 `case-002` 报告中，模型将第 4 步日志计数混写进了 `step_no: 3`（`get_service_dependencies`）的 `detail`。
- 当前 A1 仅校验了 `step_no` 是否执行成功，尚未校验具体事实是否真正来源于该步骤；这一实测问题将在 **C1（结构化 `fact_id` 回溯校验）** 中彻底解决。

---

## 三、B5 公平对照结果（`TestScenarioCompareFixedVsAgent`）

复现命令：

```sh
set -a; . ./.env; set +a
go test -tags=real_llm -v ./internal/agent -run TestScenarioCompareFixedVsAgent -count=1
```

### 3.1 同工具同模型对照表（A 组 vs B 组）

| 案例 | 组别 | 工具次数 | 总耗时 | 是否成功 | 失败原因 | 结论与必要证据观察 |
|---|---|---:|---:|---|---|---|
| `case-001` | A 组（固定流程） | 6 | `3.262s` | 是 | — | 仅能判断“上游 `order-service` 超时，缺少下游指标与日志”，**未能定位 `postgres` 连接池耗尽** |
| `case-001` | B 组（自主决策） | 10 | `6.246s` | 是 | — | 自主查到 `order-service` 日志与 `postgres` 指标，**准确定位 `postgres` 连接池耗尽/等待积压** |
| `case-002` | A 组（固定流程） | 6 | `2.933s` | 是 | — | 仅能判断“上游 `order-service` 异常返回 5xx，缺少下游指标与日志”，**与 `case-001` 结论高度雷同，未能定位 `v2.4.1` 发布回归** |
| `case-002` | B 组（自主决策） | 10 | `7.671s` | **否** | `ErrInvalidDiagnosisReport` | 10 步已完整查到 `order-service` 日志、`postgres` 指标与 `v2.4.1` 发布记录，但最终自由文本 JSON 偶发未通过严格报告校验（注：同一配置在上一轮实测中以 9 步 / `7.547s` 成功并准确锁定 `v2.4.1`） |
| `case-003` | A 组（固定流程） | 6 | `3.651s` | 是 | — | 正确收敛“目前无法确定根因”，仅引用成功步骤 `[1,4,5,6]`，**且耗时更短、工具调用更少** |
| `case-003` | B 组（自主决策） | 10 | `5.229s` | 是 | — | 正确收敛“现有观测不足以区分具体根因”，仅引用成功步骤 `[1,3,7,9,10]`，但多消耗了 4 次下游探测调用 |

### 3.2 旧版 v0.1.1 基线（单列，不计入自主决策收益）
- 样本文件：[testdata/baselines/v0.1.1-gateway-api.json](../testdata/baselines/v0.1.1-gateway-api.json)
- 表现：仅有 3 个单服务静态工具（`get_ticket`、`query_service_metrics`、`get_runbook`），面对三个不同根因场景均返回相同静态 `gateway-api` 指标，无法区分任何下游根因。

---

## 四、对照结论与后续改进方向

1. **为什么需要 Agent**：在同模型、同 6 工具、同权限的公平对照下，固定流程受限于预设单服务路径，在 `case-001` 和 `case-002` 中只能停在网关 504 现象，得出几乎相同的泛化结论；自主决策 Agent 能够依据中间观测顺着依赖拓扑动态下钻，区分“数据库连接池耗尽”与“新版本发布回归”。
2. **诚实的成本与失败复盘**：
   - **成本上升**：Agent 平均耗时约 `5.2s ~ 7.7s`（固定流程 `2.9s ~ 3.7s`），工具调用达 `9 ~ 10` 次（固定流程 `6` 次）；在 `case-003` 证据不足场景下，固定流程反而更快更省。
   - **稳定性暴露**：Agent 在 `case-002` 中出现了 1 次 `ErrInvalidDiagnosisReport` 偶发失败，说明仅靠自然语言 JSON 约束仍存在格式/引用漂移，需要在 **阶段 C** 通过结构化 `fact_id` 引用（C1）、显式 `diagnosis_status` 协议（C2）和批量评测（C5/C6）做量化治理。
