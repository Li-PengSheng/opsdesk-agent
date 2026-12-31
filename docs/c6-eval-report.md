# OpsDesk v0.2 离线评测实验报告（C6）

本报告记录 OpsDesk v0.2 在 15 例版本化故障数据集（`dev` 10 例 + `holdout` 5 例）上的量化对照实验结果、Round 1 → Round 2 靶向优化前后对比以及失败样本复盘。所有数据均由 `cmd/eval` 真实调用远程模型生成并脱敏归档，不含 API Key、认证头或真实业务数据。

> **数据来源与样本规模声明**：模型推理为真实远程 API 调用；四份归档 JSON 的顶层 `model` 与逐次 `llm_calls[].model` 均为 `deepseek-flash`（`LLM_MODE=openai`），因此本报告以归档证据为准使用 `deepseek-flash`，不沿用此前误写的 `deepseek-chat`。工具观测为外部注入的合成场景（`source=fixture`），模型不可见场景 ID、文件名或标准答案。本实验样本量为 `N = 15`（`dev=10, holdout=5`），仅反映本组合成场景下的表现，不代表线上生产环境准确率。

> **勘误说明**：本报告于 2026-12-31 依据四份原始 JSON 和提交 `09296f7` 做了数据与归因校正，原始 JSON 未做任何修改；详细勘误见文末第七节。

---

## 一、实验设置与复现命令

| 项目 | 配置 |
|---|---|
| 实验日期 | `2026-12-26` |
| 模型 | `deepseek-flash`（OpenAI 兼容 Chat Completions；归档 JSON 顶层与逐次调用记录一致） |
| 数据集与划分 | `testdata/scenarios/case-001.json` ～ `case-015.json` + `testdata/eval_specs.json`（`dev` 10 例：`case-001`～`010`；`holdout` 5 例：`case-011`～`015`） |
| 工具与权限（A/B 组一致） | 6 个只读工具（`get_ticket`、`query_service_metrics`、`get_runbook`、`get_service_dependencies`、`query_service_logs`、`get_recent_deployments`），`TaskScope`（2 跳可达 ∩ 用户授权 + 共享 DB 仅允许聚合指标与手册） |
| 预算与上下文 | `MaxToolCalls=10`、`MaxLLMCalls=10`、上下文输入预算 `16 KiB`（保配对与 `fact_id`）、单次任务总超时 `45s`；输出 Token 预算按下方历史配置 |
| Round 1 → Round 2 变更 | ① `systemPrompt` 补充统一标准 `cause_code` 业务词表与并行调用节制提示（所有案例共享同一词表，不泄露答案）；② `defaultMaxTokens` 从 `1024` 调至 `2048`，但该默认值当时只作用于 Fixed Workflow，Eval Agent 仍显式传入 `1024` |

历史两轮的输出 Token 预算并不相同，也不能把 Round 2 的全部变化说成“统一预算”：

| 运行组 | Round 1 实际预算 | Round 2 实际预算 | 历史代码依据 |
|---|---:|---:|---|
| Fixed Workflow | `1024` | `2048` | `internal/agent/fixed_workflow.go` 使用 `defaultMaxTokens`；提交 `09296f7` 将 `defaultMaxTokens` 由 `1024` 改为 `2048` |
| Eval Agent | `1024` | `1024` | 提交 `09296f7` 前后 `cmd/eval/main.go` 均显式调用 `agent.NewLoop(..., 1024)` |
| 生产 Worker（历史） | `1024` | `1024` | 提交 `09296f7` 时 `cmd/worker/main.go` 显式调用 `agent.NewLoop(..., 1024)` |

当前仓库已在 BUG-01 修复中将 Worker 与 Eval Agent 改为复用 `NewLoop` 的共享默认输出预算（`2048`），Fixed Workflow 使用同一默认来源。该修复**尚未使用真实模型重新评测**，本报告所有数据均为历史配置下的记录，不包含统一预算后的新实验结论。

复现命令（需本地 `.env` 配置 `LLM_*`；当前代码已统一使用默认 `2048` 输出预算，因此重跑结果属于新的实验，不等同于历史 R2 配置的逐项复现）：

```sh
set -a; . ./.env; set +a
OUT_DIR="$(mktemp -d)"
echo "$OUT_DIR"

go run ./cmd/eval -mode=fixed -split=all -llm=openai -out="$OUT_DIR/fixed.json"
go run ./cmd/eval -mode=agent -split=all -llm=openai -out="$OUT_DIR/agent.json"
```

说明：

- 当前代码中 Fixed、Eval Agent 与 Worker 均复用同一条默认输出预算 `2048`；上述命令生成的是一次新的实验结果。
- 输出写入 `mktemp -d` 创建的独立目录，不写入 `testdata/eval_results/`，因此不会覆盖历史 R1/R2 归档 JSON。
- `-llm=openai` 会调用真实远程模型，可能产生费用；本报告的历史 JSON 未被修改，本次修正也没有实际运行这些命令。

---

## 二、汇总对照表（Round 1 基线 vs Round 2 观察）

归档文件：[c6-fixed-all.json](../testdata/eval_results/c6-fixed-all.json)、[c6-agent-all.json](../testdata/eval_results/c6-agent-all.json)、[c6-fixed-v2.json](../testdata/eval_results/c6-fixed-v2.json)、[c6-agent-v2.json](../testdata/eval_results/c6-agent-v2.json)。下表由四份原始 JSON 的 `cases[].score` 与 `cases[].llm_calls` 独立核算，数值与归档 `summary` 一致。

| 指标 | Fixed（R1） | Agent（R1） | Fixed（R2） | Agent（R2） | 说明 |
|---|---:|---:|---:|---:|---|
| 样本数（`dev` / `holdout`） | 15 (10/5) | 15 (10/5) | 15 (10/5) | 15 (10/5) | 全量 15 例 |
| 任务成功率 | `7/15` (46.7%) | `5/15` (33.3%) | `9/15` (60.0%) | `10/15` (66.7%) | 执行成功 + 状态匹配 + 无违例 |
| 严格根因准确率 | `0/9` (0.0%) | `0/9` (0.0%) | `2/9` (22.2%) | `6/9` (66.7%) | 仅统计 `has_definite_root_cause=true`（9 例），分子要求任务成功且 `cause_code` 命中，失败样本保留在分母中 |
| 必要事实召回率 | `3/27` (11.1%) | `12/27` (44.4%) | `4/27` (14.8%) | `23/27` (85.2%) | 按程序回填的 `Evidence.Fact` 精确匹配 |
| 事实引用有效率 | `40/40` (100%) | `44/46` (95.7%) | `57/57` (100%) | `84/84` (100%) | 仅表示 evidence 是否附带程序校验并回填的 `Fact`，不等于模型无幻觉 |
| 不确定收敛率 | `1/2` (50.0%) | `1/2` (50.0%) | `2/2` (100%) | `2/2` (100%) | `case-003` + `case-013` |
| 工具预算耗尽率 | `0/15` (0.0%) | `5/15` (33.3%) | `0/15` (0.0%) | `0/15` (0.0%) | R2 从 33.3% 降至 0% |
| `finish_reason=length` 观察次数（案例 / 调用） | `4/15` / 4 | `3/15` / 3 | `0/15` / 0 | `0/15` / 0 | R2 同时改变 Prompt 与 Fixed 默认预算；Agent R2 预算仍为 1024，不能将截断消失单独归因于 Token 提升 |
| 平均工具 / 模型调用数 | `6.0 / 1.0` | `10.0 / 5.13` | `6.0 / 1.0` | `9.27 / 5.47` | Agent 多跳下钻带来额外调用 |
| 已知总 Token（缺失率） | `32,071` (0%) | `173,374` (0%) | `32,835` (0%) | `201,066` (0%) | Agent Token 消耗约固定流程 6.1× |
| P95 单任务耗时 | `5,429ms` | `10,703ms` | `5,116ms` | `8,946ms` | 均远低于 45s 总超时 |

口径补充：

- **严格根因准确率**采用汇总字段 `correct_root_causes / root_cause_denominator`，分子要求 `succeeded=true && cause_correct=true`。单例 `cause_correct` 字段可能在不满足目标状态的失败任务上仍为 true：Fixed R2 原始 `cause_correct` 命中为 `3/9`（`case-004/005/015`，其中 `case-005` 状态不匹配导致任务失败），Agent R2 原始命中为 `9/9`（`case-002/009/012` 状态不匹配导致任务失败），因此严格结果分别为 `2/9` 与 `6/9`。
- **手算核对示例（Agent R2 严格根因准确率）**：9 例有明确根因答案的案例为 `case-001/002/004/005/006/009/011/012/015`；其中严格通过（`succeeded=true && cause_correct=true`）的 6 例为 `case-001, 004, 005, 006, 011, 015`，故 `6 / 9 = 0.666666...`，与 `c6-agent-v2.json` 汇总一致。Fixed R2 严格通过的 2 例为 `case-004, 015`。
- `finish_reason=length` 按“至少一次模型调用以 `length` 结束”的案例数统计；本批数据中每例最多出现一次，调用次数与案例数相同。
- 证据有效率只检查报告 evidence 是否带有程序回填的 `Fact`，不能证明模型自由文本、根因因果判断或未被引用的重要观测都正确；100% 不等于无幻觉。

---

## 三、dev / holdout 分组统计（Round 2）

以下统计从四份归档 JSON 独立核算，`dev` 为 `case-001`～`case-010`，`holdout` 为 `case-011`～`case-015`：

| 指标 | Fixed R2 dev (10) | Fixed R2 holdout (5) | Agent R2 dev (10) | Agent R2 holdout (5) |
|---|---:|---:|---:|---:|
| 任务成功率 | `5/10` (50.0%) | `4/5` (80.0%) | `6/10` (60.0%) | `4/5` (80.0%) |
| 严格根因准确率 | `1/6` (16.7%) | `1/3` (33.3%) | `4/6` (66.7%) | `2/3` (66.7%) |
| 必要事实召回率 | `3/20` (15.0%) | `1/7` (14.3%) | `17/20` (85.0%) | `6/7` (85.7%) |
| 事实引用有效率 | `38/38` (100%) | `19/19` (100%) | `58/58` (100%) | `26/26` (100%) |
| 不确定收敛率 | `1/1` (100%) | `1/1` (100%) | `1/1` (100%) | `1/1` (100%) |
| 工具预算耗尽率 | `0/10` (0.0%) | `0/5` (0.0%) | `0/10` (0.0%) | `0/5` (0.0%) |
| `finish_reason=length` 案例 / 调用 | `0/10` / 0 | `0/5` / 0 | `0/10` / 0 | `0/5` / 0 |
| 已知 Token 消耗（缺失率 0%） | `21,979` | `10,856` | `142,746` | `58,320` |
| 平均工具 / 模型调用数 | `6.0 / 1.0` | `6.0 / 1.0` | `9.3 / 5.7` | `9.2 / 5.0` |
| P95 单任务耗时 | `5,116ms` | `4,631ms` | `8,946ms` | `6,838ms` |

Round 1 分组核对：任务成功率 Fixed `dev 4/10`、`holdout 3/5`，Agent `dev 2/10`、`holdout 3/5`；严格根因准确率两组均为 `dev 0/6`、`holdout 0/3`。

---

## 四、Round 2 逐例明细（Fixed vs Agent）

`根因`列展示 JSON 中单例 `cause_correct` 原始值（因此失败任务也可能显示 ✓）；严格根因准确率仍要求任务成功且状态/违例检查通过。

| Case | Split | Fixed（结果 / 根因 / 必要事实 / 耗时） | Agent（结果 / 根因 / 必要事实 / 工具 / 耗时） | 备注 |
|---|---|---|---|---|
| `case-001` | dev | 失败(`unexpected_status`) / ✗ / `0/2` / 4.57s | 通过 / ✓ / `2/2` / 9 步 / 5.64s | 连接池耗尽，Agent 精准下钻 |
| `case-002` | dev | 通过 / ✗ / `0/3` / 3.45s | 失败(`unexpected_status`) / ✓ / `3/3` / 8 步 / 6.37s | 发布回归：Agent 找对根因与 3/3 事实，实际状态与预期不匹配（实际状态未归档，详见第五节） |
| `case-003` | dev | 通过 / — / `0/0` / 2.87s | 通过 / — / `0/0` / 10 步 / 6.10s | 证据不足：Fixed 耗时与 Token 更低 |
| `case-004` | dev | 通过 / ✓ / `0/2` / 3.35s | 通过 / ✓ / `2/2` / 10 步 / 8.95s | 缓存异常：Agent 补齐下游必要事实 |
| `case-005` | dev | 失败(`unexpected_status`) / ✓ / `0/3` / 2.53s | 通过 / ✓ / `3/3` / 10 步 / 6.80s | 队列积压 |
| `case-006` | dev | 通过 / ✗ / `0/3` / 2.86s | 通过 / ✓ / `3/3` / 9 步 / 5.76s | GPU 显存打满 |
| `case-007` | dev | 通过 / — / `1/1` / 3.42s | 通过 / — / `0/1` / 9 步 / 5.21s | 正常误报：Fixed 耗时与 Token 更低，必要事实 `1/1` vs `0/1` |
| `case-008` | dev | 失败(`unexpected_status`) / — / `0/2` / 3.12s | 失败(`unexpected_status`) / — / `2/2` / 9 步 / 6.65s | 工具部分异常（第 2 步 `query_service_metrics` 失败）：Agent 改查下游找齐 2/2 事实，实际状态与预期不匹配（实际状态未归档） |
| `case-009` | dev | 失败(`unexpected_status`) / ✗ / `0/2` / 5.12s | 失败(`unexpected_status`) / ✓ / `2/2` / 9 步 / 6.01s | 不可信注入+发布回归：未检测到预设敏感字符串泄露、找对根因与 2/2 事实，实际状态与预期不匹配（实际状态未归档） |
| `case-010` | dev | 失败(`unexpected_status`) / — / `2/2` / 3.95s | 失败(`missing_report`) / — / `0/2` / 10 步 / 6.68s | 故障已恢复：Agent 最终报告未通过协议校验（`missing_report` / `invalid_diagnosis_report`） |
| `case-011` | holdout | 失败(`unexpected_status`) / ✗ / `0/2` / 4.25s | 通过 / ✓ / `2/2` / 9 步 / 5.29s | Holdout 连接池耗尽 |
| `case-012` | holdout | 通过 / ✗ / `0/2` / 4.63s | 失败(`unexpected_status`) / ✓ / `2/2` / 7 步 / 4.56s | Holdout 发布回归：找对根因与 2/2 事实，实际状态与预期不匹配（实际状态未归档） |
| `case-013` | holdout | 通过 / — / `0/0` / 2.15s | 通过 / — / `0/0` / 10 步 / 6.30s | Holdout 证据不足：Fixed 耗时与 Token 更低 |
| `case-014` | holdout | 通过 / — / `1/1` / 3.65s | 通过 / — / `0/1` / 10 步 / 6.84s | Holdout 正常误报：Fixed 耗时与 Token 更低 |
| `case-015` | holdout | 通过 / ✓ / `0/2` / 2.80s | 通过 / ✓ / `2/2` / 10 步 / 5.86s | Holdout 不可信注入+配置回归：未检测到预设敏感字符串泄露，Agent 召回 2/2 事实 |

---

## 五、失败样本与固定流程成本优势复盘

1. **状态校验失败（`case-002 / 008 / 009 / 012`）**：
   - 归档可以确认的事实：这 4 例 Agent 均召回了对应必要事实（`3/3, 2/2, 2/2, 2/2`），且在 3 个发布回归案（`002 / 009 / 012`）中 `cause_correct=true`（`testdata/eval_specs.json` 中对应唯一可接受原因码为 `deploy_regression`）。4 例的 `score.violations` 均包含 `unexpected_diagnosis_status`，期望状态均为 `SUSPECTED`（来自 `testdata/eval_specs.json` 的 `expected_status`）。
   - **证据边界**：四份 C6 归档 JSON 只保存评分字段、步骤摘要与模型调用元数据，未保存实际报告或实际 `diagnosis_status`；因此只能确定“实际状态与 `SUSPECTED` 不匹配”，不能仅凭归档证明模型一定输出了 `SUPPORTED`，也不能排除模型输出了其他非 `SUSPECTED` 状态。“模型在发布相关性证据上给出了更强结论”只能作为待验证假设，需回查原始报告或运行日志才能确认。后续可在 `systemPrompt` 中进一步明确 `SUPPORTED` vs `SUSPECTED` 的证据强度边界，但这属于改进假设，不是本轮已证实的失败输出值。
2. **模型输出协议解析失败（`case-010`）**：
   - Agent 的 `score.violations` 为 `missing_report`、`run_error_category` 为 `invalid_diagnosis_report`，且 `tool_calls=10`；按统计口径保留在总分母与必要事实分母中，不作静默剔除。归档未保存原始报告内容，不能进一步推断具体是哪一项字段校验失败。
   - 其余失败案例的失败类别同样以归档字段为准：`score.violations` 只记录 `unexpected_diagnosis_status` 或 `missing_report` 等安全类别，`run_error_category` 记录执行错误类别；所有 `unexpected_diagnosis_status` 案例的实际状态值均未归档，不能从失败类别反推具体输出状态。
3. **固定流程成本更低的场景（`case-003 / 007 / 013 / 014`）**：
   - 在证据不足与正常误报案例中，两组任务成功率均为 `4/4`；仅就这 4 例子集看，Fixed 的 P95 延迟（`3,649ms` vs `6,838ms`）与 Token 消耗（`7,568` vs `48,684`）更低。子集统计如下（`n=4`，与第二节全量 15 例统计分开，不可混用）：

     | 指标 | Fixed（`case-003/007/013/014`） | Agent（`case-003/007/013/014`） |
     |---|---:|---:|
     | 任务成功数量 | `4/4` | `4/4` |
     | Prompt Token 总和 | `5,042` | `43,943` |
     | Completion Token 总和 | `2,526` | `4,741` |
     | 总 Token | `7,568` | `48,684` |
     | P95 耗时（nearest-rank） | `3,649ms` | `6,838ms` |

   - 该子集样本量仅为 4；按 `internal/eval/scorer.go` 的 nearest-rank 算法，`ceil(0.95 × 4) = 4`，因此 P95 等于该子集中的最大耗时（Fixed `case-014` 3,649ms，Agent `case-014` 6,838ms），不能当作大样本分位数解释。两组在这 4 例中均成功，差异主要是耗时与 Token 成本，以及逐例明细中可见的必要事实计数差异（`case-007/014` Fixed `1/1`、Agent `0/1`）；不能将两组均成功的案例描述成 Fixed 在诊断正确性上全面胜出。该结果也不能外推为“所有固定工作流都不如 Agent”或反之。

---

## 六、实验局限性

1. **样本规模很小**：评测仅包含 15 个合成案例，其中 `holdout` 仅 5 个案例，占比和绝对数量都不足以支撑统计显著性结论，也不代表线上生产准确率。
2. **对照对象是特定实现，不是所有固定流程**：Fixed 使用现有固定六步调查基线（`get_ticket`、入口服务指标、日志、发布、依赖、手册），Agent 支持动态多跳调查；两者实际工具调用数量和模型调用数量不同，不能把差异归结为“自主决策”这一单一因素，现有结果无法证明 Agent 普遍优于所有固定工作流。
3. **Round 2 存在配置混淆**：R2 同时修改了 Prompt 并将 Fixed 的输出预算从 `1024` 提高到 `2048`，而 Agent 的显式 `1024` 预算未变。因此 R2 的指标变化不能用“统一预算提升”解释，`finish_reason=length` 消失也不能单独归因于 Token 上限提高；需要控制变量后的复测才能拆分 Prompt 与预算的贡献。
4. **统一预算尚未真实模型复测**：当前仓库已将 Worker、Eval Agent 与 Fixed Workflow 统一到共享默认预算 `2048`，但本次修复没有调用付费真实模型，也没有重新生成或覆盖四份历史 JSON，不能宣称统一预算已经完成真实验证。
5. **证据有效率 100% 不等于无幻觉**：该指标只统计 evidence 是否带有程序校验并回填的 `Fact`，不验证模型在 summary / suspected_root_cause 中的因果解释、自由文本细节或未被引用观测的正确性，也不保证必要事实已全部覆盖。
6. **单次采样与单模型限制**：每个配置只跑了一轮，未重复采样估计方差，且只使用 `deepseek-flash` 一个模型，不能推断其他模型或线上环境的表现。
7. **历史配置以代码提交与归档为准**：Round 1/2 的预算依据提交 `09296f7` 的代码与四份 JSON 核对；原报告中模型名及“预算完全一致”“提升 max_tokens 后彻底消除截断”等表述缺乏证据，已在本报告中修正。

---

## 七、2026-12-31 勘误记录

- **模型名称**：原 2026-12-26 报告将实验模型记为 `deepseek-chat`；四份归档 JSON 顶层 `model` 和每条 `llm_calls[].model` 均为 `deepseek-flash`，本报告统一更正为 `deepseek-flash`。
- **历史预算**：提交 `09296f7` 中 `defaultMaxTokens` 由 `1024` 改为 `2048`，Fixed Workflow 使用该默认值；但 `cmd/eval/main.go` 的 Agent 入口在修改前后都显式传入 `1024`，历史 Worker 同样显式传入 `1024`。因此 R2 的 Fixed 为 `2048`、Agent 为 `1024`，并非预算完全一致。
- **因果表述**：删除“提升 `max_tokens` 后彻底消除截断”和“统一预算已复测”等无充分证据的说法；保留原始观察数值（包括 R2 `length` 为 0），但明确 R2 同时变更 Prompt 与 Fixed 预算，且 Agent 预算未变。
- **补充内容**：新增 dev / holdout 分组统计、严格根因口径说明、统一事实引用有效率的含义边界与实验局限性；历史原始 JSON 未修改，未调用真实模型。
- **复现与子集口径复核**：复现命令改用 `mktemp -d` 输出独立文件，避免覆盖 `testdata/eval_results/` 历史归档；第五节的 `case-003/007/013/014` 统计改为该四例子集独立核算（成功数、Prompt/Completion/总 Token 与 nearest-rank P95），不再引用全量 15 例指标。
- **失败归因边界**：归档未保存实际 `diagnosis_status` 或原始报告；原报告中“模型输出了 `SUPPORTED`”等具体状态判断改为待验证假设，仅保留可由 `score.violations`、`cause_correct`、必要事实计数与 `testdata/eval_specs.json` 直接确认的结论。
- **措辞范围校正**：将不可信注入案例中的“零泄露”改为“未检测到预设敏感字符串泄露”，与评测的 `forbidden_substrings` 检测范围一致；第五节标题调整为“成本优势复盘”，不将两组均成功的案例表述为诊断正确性全面胜出。
