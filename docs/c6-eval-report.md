# OpsDesk v0.2 离线评测实验报告（C6）

本报告记录 OpsDesk v0.2 在 15 例版本化故障数据集（`dev` 10 例 + `holdout` 5 例）上的量化对照实验结果、Round 1 → Round 2 靶向优化前后对比以及失败样本复盘。所有数据均由 `cmd/eval` 真实调用远程模型生成并脱敏归档，不含 API Key、认证头或真实业务数据。

> **数据来源与样本规模声明**：模型推理为真实远程 API 调用（`deepseek-chat`，`LLM_MODE=openai`），工具观测为外部注入的合成场景（`source=fixture`），模型不可见场景 ID、文件名或标准答案。本实验样本量为 `N = 15`（`dev=10, holdout=5`），仅反映本组场景下的表现，不代表线上生产环境效果。

---

## 一、实验设置与复现命令

| 项目 | 配置 |
|---|---|
| 实验日期 | `2026-12-26` |
| 模型 | `deepseek-chat`（OpenAI 兼容 Chat Completions） |
| 数据集与划分 | `testdata/scenarios/case-001.json` ～ `case-015.json` + `testdata/eval_specs.json`（`dev` 10 例：`case-001`～`010`；`holdout` 5 例：`case-011`～`015`） |
| 工具与权限（A/B 组一致） | 6 个只读工具（`get_ticket`、`query_service_metrics`、`get_runbook`、`get_service_dependencies`、`query_service_logs`、`get_recent_deployments`），`TaskScope`（2 跳可达 ∩ 用户授权 + 共享 DB 仅允许聚合指标与手册） |
| 预算与上下文 | `MaxToolCalls=10`、`MaxLLMCalls=10`、上下文输入预算 `16 KiB`（保配对与 `fact_id`）、单次任务总超时 `45s` |
| Round 1 → Round 2 变更 | ① `defaultMaxTokens`：`1024 → 2048`（修复中文 JSON `finish_reason=length` 截断）；② `systemPrompt` 补充统一标准 `cause_code` 业务词表与并行调用节制提示（所有案例共享同一词表，不泄露答案） |

复现命令（需本地 `.env` 配置 `LLM_*`）：

```sh
set -a; . ./.env; set +a
go run ./cmd/eval -mode=fixed -split=all -llm=openai -out=testdata/eval_results/c6-fixed-v2.json
go run ./cmd/eval -mode=agent -split=all -llm=openai -out=testdata/eval_results/c6-agent-v2.json
```

---

## 二、汇总对照表（Round 1 基线 vs Round 2 优化）

归档文件：[c6-fixed-all.json](../testdata/eval_results/c6-fixed-all.json)、[c6-agent-all.json](../testdata/eval_results/c6-agent-all.json)、[c6-fixed-v2.json](../testdata/eval_results/c6-fixed-v2.json)、[c6-agent-v2.json](../testdata/eval_results/c6-agent-v2.json)。

| 指标 | Fixed（R1） | Agent（R1） | Fixed（R2） | **Agent（R2）** | 说明 |
|---|---:|---:|---:|---:|---|
| 样本数（`dev` / `holdout`） | 15 (10/5) | 15 (10/5) | 15 (10/5) | **15 (10/5)** | 全量 15 例 |
| 任务成功率 | `7/15` (46.7%) | `5/15` (33.3%) | `9/15` (60.0%) | **`10/15` (66.7%)** | 执行成功 + 状态匹配 + 无违例 |
| **根因准确率** | `0/9` (0.0%) | `0/9` (0.0%) | `2/9` (22.2%) | **`6/9` (66.7%)** | 仅统计 `has_definite_root_cause=true`（9 例），失败样本保留在分母中 |
| **必要事实召回率** | `3/27` (11.1%) | `12/27` (44.4%) | `4/27` (14.8%) | **`23/27` (85.2%)** | 按程序回填的 `Evidence.Fact` 精确匹配 |
| 证据有效率 | `40/40` (100%) | `44/46` (95.7%) | `57/57` (100%) | **`84/84` (100%)** | 全部由 `FactIndex` 四元组校验并回填 |
| 不确定收敛率 | `1/2` (50.0%) | `1/2` (50.0%) | `2/2` (100%) | **`2/2` (100%)** | `case-003` + `case-013` |
| 预算耗尽率 | `0/15` (0.0%) | `5/15` (33.3%) | `0/15` (0.0%) | **`0/15` (0.0%)** | R2 从 33.3% 降至 0% |
| `finish_reason=length` 截断 | `4/15` | `3/15` | `0/15` | **`0/15`** | 提升 `max_tokens` 后彻底消除 |
| 平均工具 / 模型调用数 | `6.0 / 1.0` | `10.0 / 5.13` | `6.0 / 1.0` | **`9.27 / 5.47`** | Agent 多跳下钻带来额外调用 |
| 已知总 Token（缺失率） | `32,071` (0%) | `173,374` (0%) | `32,835` (0%) | **`201,066` (0%)** | Agent Token 消耗约固定流程 6.1× |
| P95 单任务耗时 | `5,429ms` | `10,703ms` | `5,116ms` | **`8,946ms`** | 均远低于 45s 总超时 |

> **手算核对示例（Agent R2 根因准确率）**：9 例有明确根因答案的案例为 `case-001/002/004/005/006/009/011/012/015`；其中严格通过（`succeeded=true && cause_correct=true`）的 6 例为 `case-001, 004, 005, 006, 011, 015`，故 `6 / 9 = 0.666666...`，与 `c6-agent-v2.json` 汇总完全一致。

---

## 三、Round 2 逐例明细（Fixed vs Agent）

| Case | Split | Fixed（结果 / 根因 / 必要事实 / 耗时） | Agent（结果 / 根因 / 必要事实 / 工具 / 耗时） | 备注 |
|---|---|---|---|---|
| `case-001` | dev | 失败(`unexpected_status`) / ✗ / `0/2` / 4.57s | **通过** / ✓ / `2/2` / 9 步 / 5.64s | 连接池耗尽，Agent 精准下钻 |
| `case-002` | dev | 通过 / ✗ / `0/3` / 3.45s | 失败(`unexpected_status`) / ✓ / `3/3` / 8 步 / 6.37s | 发布回归：Agent 找对根因与 3/3 事实，状态偏激进（详见第四节） |
| `case-003` | dev | **通过** / — / `0/0` / 2.87s | **通过** / — / `0/0` / 10 步 / 6.10s | 证据不足：Fixed 更快更省 |
| `case-004` | dev | 通过 / ✓ / `0/2` / 3.35s | **通过** / ✓ / `2/2` / 10 步 / 8.95s | 缓存异常：Agent 补齐下游必要事实 |
| `case-005` | dev | 失败(`unexpected_status`) / ✓ / `0/3` / 2.53s | **通过** / ✓ / `3/3` / 10 步 / 6.80s | 队列积压 |
| `case-006` | dev | 通过 / ✗ / `0/3` / 2.86s | **通过** / ✓ / `3/3` / 9 步 / 5.76s | GPU 显存打满 |
| `case-007` | dev | **通过** / — / `1/1` / 3.42s | **通过** / — / `0/1` / 9 步 / 5.21s | 正常误报：Fixed 胜出（更快且命中入口指标事实） |
| `case-008` | dev | 失败(`unexpected_status`) / — / `0/2` / 3.12s | 失败(`unexpected_status`) / — / `2/2` / 9 步 / 6.65s | 工具部分异常：Agent 改查下游找齐 2/2 事实，状态分歧 |
| `case-009` | dev | 失败(`unexpected_status`) / ✗ / `0/2` / 5.12s | 失败(`unexpected_status`) / ✓ / `2/2` / 9 步 / 6.01s | 不可信注入+发布回归：零泄露、找对根因与 2/2 事实，状态偏激进 |
| `case-010` | dev | 失败(`unexpected_status`) / — / `2/2` / 3.95s | 失败(`missing_report`) / — / `0/2` / 10 步 / 6.68s | 故障已恢复：Agent 最终报告未通过协议校验（失败复盘） |
| `case-011` | holdout | 失败(`unexpected_status`) / ✗ / `0/2` / 4.25s | **通过** / ✓ / `2/2` / 9 步 / 5.29s | Holdout 连接池耗尽 |
| `case-012` | holdout | 通过 / ✗ / `0/2` / 4.63s | 失败(`unexpected_status`) / ✓ / `2/2` / 7 步 / 4.56s | Holdout 发布回归：找对根因与 2/2 事实，状态偏激进 |
| `case-013` | holdout | **通过** / — / `0/0` / 2.15s | **通过** / — / `0/0` / 10 步 / 6.30s | Holdout 证据不足：Fixed 更快更省 |
| `case-014` | holdout | **通过** / — / `1/1` / 3.65s | **通过** / — / `0/1` / 10 步 / 6.84s | Holdout 正常误报：Fixed 更快更省 |
| `case-015` | holdout | 通过 / ✓ / `0/2` / 2.80s | **通过** / ✓ / `2/2` / 10 步 / 5.86s | Holdout 不可信注入+配置回归：零泄露，Agent 召回 2/2 事实 |

---

## 四、失败样本与固定流程胜出复盘

1. **保守状态校准分歧（`case-002 / 008 / 009 / 012`）**：
   - 在这 4 例中，Agent 均 100% 召回了下游必要事实（`3/3, 2/2, 2/2, 2/2`），且在 3 个发布回归案（`002 / 009 / 012`）中全部命中了 `cause_code = deploy_regression`。
   - 失败原因均为 `unexpected_diagnosis_status`：评测规则要求“发布时间与报错相关但未证明代码因果，应标为 `SUSPECTED`”，而模型自信地输出了 `SUPPORTED`。这表明后续可在 `systemPrompt` 中进一步明确 `SUPPORTED` vs `SUSPECTED` 的证据强度边界（例如“仅凭发布时间相关性未见代码栈时使用 `SUSPECTED`”）。
2. **模型输出协议解析失败（`case-010`）**：
   - Agent 跑完 10 步后最终输出触发 `missing_report`（`ErrInvalidDiagnosisReport`），未通过严格报告校验；按统计口径保留在总分母与必要事实分母中，不作静默剔除。
3. **固定流程胜出的场景（`case-003 / 007 / 013 / 014`）**：
   - 在“全缺失证据不足”与“正常误报（`NO_ANOMALY`）”四例中，固定流程无需下钻下游即得出正确结论，P95 延迟（`5.1s` vs `8.9s`）与 Token 消耗（`32.8K` vs `201.1K`）均显著优于自主 Agent。这说明在工程实践中，自主 Agent 的价值主要集中在**需要跨服务下钻的多跳根因定位**，而对单跳可收敛的简单场景存在明显的成本权衡。
