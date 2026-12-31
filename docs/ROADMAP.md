# OpsDesk 后续开发计划与交付状态

> **当前状态（2026-12-31）**：主体功能冻结，准备最终求职展示与独立 Review。MVP 与历史阶段（v0.1.1 加固、v0.2 场景与评测、v0.3 知识库、v0.4 多实例/故障验证）以及 **Step 1～4 工程收口**（CAS/严格协议/API 停机、Outbox 批次释放/核心精简、Worker 六工具场景模式、文档精简与交付验证）均已完成并留有验收记录。**Step 5** 已完成 React 工作台、工单诊断历史接口与 `LLM_MODE=scripted` 本地演示模式；**Step 6** 已完成独立 Docker Compose 全系统演示、Go/Web 多阶段镜像、Nginx 同源代理、容器化迁移配置与 `make demo` 入口，待最终独立 Review。`README.md` 仅记录当前已验证能力；本文件保留历史实验与验收流水，旧名称/历史结果不得当作当前实现或重新实测结论。

## 当前状态

| 范围 | 状态 | 说明 |
|---|---|---|
| 主体功能与工程收口 | 已完成，功能冻结 | Step 1～4 已通过独立 Review；Step 5 及 Review 修正已归档；`make check`、`make integration`、`make acceptance` 通过 |
| Step 5 React 工作台与脚本化演示 | 已完成 | React + TypeScript + Vite + Tailwind CSS 前端；只读工单诊断历史接口；`LLM_MODE=scripted`（仅 case-001）；真实隔离环境 E2E、多尺寸截图与独立 Review 修正已验收 |
| Step 6 Docker Compose 全系统交付 | 已完成待最终 Review | 独立 `docker-compose.demo.yml`、多阶段 Go/Web 镜像、Nginx 同源代理、容器化迁移配置、随机 `.env.demo` 与 `make demo*` 入口；隔离 project 容器端到端、浏览器、重启/故障恢复与既有回归验证完成 |
| 默认 Worker | 已交付 | `fixture` 三工具 + DemoMock/OpenAI 路径；`scenario` 单配置场景六工具，真实 Job 身份与服务匹配校验 |
| 离线评测 | 已完成 | Mock 链路可复现 15 例；历史真实模型 C6 结果与限制见 [c6-eval-report.md](c6-eval-report.md)，当前版本未重新调用真实模型 |
| 压测与故障验收 | 历史验收完成 | 真实 PG/RabbitMQ 的 E1～E4 `-race` 验收与 E5 单进程 1/2/4 逻辑 Worker 压测，见 [e5-benchmark-report.md](e5-benchmark-report.md) |
| 知识库 | 独立模块完成 | 入库/版本/授权检索与工具单测/集成验收完成；未接入 Worker，缺少可信用户知识 scope 来源 |
| F1.1 真实任务工作台（Step 5） | 已完成待独立 Review | `web/` React + TypeScript + Vite + Tailwind CSS 工作台替代旧静态页；含 API Key 连接、工单中心、诊断工作台、Trace 时间线与证据回溯；新增 `GET /api/v1/tickets/:id/jobs` 与 `LLM_MODE=scripted`；[Playground](playground.html) 保留教学模拟 |
| F2 两分钟演示录像 | 暂缓 | 尚未录制；禁止展示真实密钥或私人数据（Step 5 已留存真实运行截图于 `docs/screenshots/`） |
| F3 发布材料与最终检查 | 暂缓/部分待办 | README/规格已收口；`govulncheck` 当前环境未安装，未声明已执行；真实模型后续复测按需进行 |

仍明确的边界：观测为合成数据，未接入真实 Prometheus/日志/K8s；工具只读，操作与关闭工单由人工确认；单场景部署不支持按工单自动匹配真实事故；外部模型调用不保证 Exactly Once，也不宣称当前历史真实模型指标可外推到线上。

<details>
<summary>历史里程碑、逐项验收与实验流水（归档；含旧版本名称与历史结果）</summary>

## 里程碑与取舍

按五周估算，给每周留出调试时间，另留最后一到两周投递、刷题和模拟面试。每一行都可以独立收尾。时间不足时优先交付前三周，后两周可按岗位方向互换。

| 时间 | 阶段 | 可交付成果 |
| --- | --- | --- |
| 第 1 周 | A · v0.1.1 | 兼容现有报告的加固、真实模型记录、可投递的 MVP 演示 |
| 第 2 周 | B · v0.2 场景 | 三个同现象案例、六个只读工具、授权与调查路径对照 |
| 第 3 周 | C · v0.2 评测 | 事实引用、上下文预算、执行时间线数据、15～20 个案例及实验报告 |
| 第 4 周 | D · v0.3 | 运维文档检索、引用和检索前后对照 |
| 第 5 周 | E · v0.4 | 多实例故障验证、压测报告、真实运行演示 |

**贯穿约束**：保留 Go 原生 Loop、单仓 API 与 Worker、PostgreSQL 事实来源、RabbitMQ 至少一次投递、Redis 分级降级。工具只读，诊断成功不自动关闭工单。初始预算为每轮最多 6 次工具调用、7 次模型请求；v0.2 多服务依赖调查中 6 工具、2 跳拓扑三例均耗尽预算（3/3，100%），六步实测约 2.5 秒后，当前预算调整为最多 10 次工具调用、10 次模型请求。单次工具 5 秒、模型 15 秒、总执行 45 秒、租约 60 秒不变。并行工具逐个计数。

## A · v0.1.1 收尾

### A1 · 第一项只处理失败步骤引用

**复现**：让 Mock 第一步查询监控超时，第二步成功取得手册。让模型引用第一步并声称“CPU 99%”。旧逻辑只知道执行过两步，可能接受这个引用。改完后，工具失败仍可继续调查，但解析器必须拒绝这份报告。

| 同一次模拟执行，只改报告引用 | 期望观察到的结果 |
| --- | --- |
| 引用步骤 1 | 返回 `ErrInvalidDiagnosisReport`，不生成有效报告 |
| 引用步骤 2，说明手册建议检查连接池 | 报告通过，第 1 步失败记录仍在，第 2 步编号不变 |
| 不提供 evidence | 返回空数组，保持旧协议 |
| 记录第 1 步时审计写入失败 | 立即停止，不能再调用模型或工具 |

这一步只验证步骤成功与否。若模型引用成功的手册却编造 CPU 数值，留到 C1 和 C6 分别验证数值来源和文字结论。

涉及 [规格第六章](SPEC.md)、[Loop](../internal/agent/loop.go) 和 [Loop 测试](../internal/agent/loop_test.go)。当前解析器只知道执行总数，无法区分同一轮里哪些步骤成功。

- [x] 先约定语义。失败步骤保留在审计和工具反馈中，可说明调查受阻，但不能写入事实证据。同步调整系统提示。暂不添加诊断状态，不通过摘要关键词猜测是否证据不足。
- [x] 先写回归测试。拆清 `TestLoopRunSanitizesToolErrorAndContinues` 的原有意图，保留错误脱敏、失败记录及继续调用模型的断言。该测试当前引用失败步骤，应改为不引用。另测失败步骤被引用时返回 `ErrInvalidDiagnosisReport`。
- [x] 保留步骤总数用于预算，另按当前 attempt 的实际步骤号记录成功状态。只接受已成功记录的步骤。审计写入失败或丢失租约立刻停止。
- [x] 验收混合序列。第 1 步失败、第 2 步成功时，引用 1 被拒，引用 2 通过，引用 0 或 3 被拒。无证据仍输出空数组。运行 `go test ./internal/agent -run TestLoopRun -count=1`。

### A2～A6 · 按序推进

| 步骤 | 怎么验收 | 什么情况还不能勾选 |
| --- | --- | --- |
| A2 | 同一份报告分别传缺失、null、false、true，前两份拒绝，后两份保留原值 | false 被当成缺失，或模型能决定关闭工单 |
| A3 | 在非法参数开头与末尾放合成标记，搜审计表、日志与步骤接口，均无原文。仍能找到失败原因 | 只隐藏页面文字，数据库仍有原文 |
| A4 | 用网关工单分别请求网关和无关服务的指标与手册，统计底层读取次数 | 被拒请求已经读取了无权数据 |
| A5 | 保存一条真实模型发起请求、Go 执行工具、模型收到结果并返回报告的脱敏记录，再核对异常场景 | 只有 Mock 记录，或真实模型直接回答而未调用工具 |
| A6 | 从 README 在隔离环境复现创建工单、发起诊断、查看步骤和报告、人工关闭 | 只有界面截图，缺少可复现步骤或验收结果 |

**现有验证入口**（在仓库根目录执行）：`make check` 包含普通测试、竞态测试和 vet。`make acceptance` 会启动依赖并执行数据库迁移，使用隔离测试配置运行带 `-race` 的验收测试。`make integration` 在已启动的 PostgreSQL 中于独立事务 schema 回放 `000001`～`000005` 五份迁移及对应降级脚本，检查 8 张表、关键列与完整回滚。

- [x] **A2 解析字段**。仅在模型输入解码层用 `*bool` 区分缺失、null、false、true。前两者拒绝，后两者保留显式值，对外仍为 bool。维持五字段报告及缺失 evidence 归一为 [] 的行为。工单关闭始终由人工发起。
- [x] **A3 审计脱敏**。检查 [工具实现](../internal/agent/tools.go)、Loop 和 [审计写入](../internal/repo/job_step.go)。合法输入只留规范化白名单字段，非法输入只留错误类别和大小，不截取原文。对未知工具名、快照、输出、日志和外部错误检查长度及敏感字段。用合成标记验证数据库、日志和 API 不泄露原文，保留原有错误反馈和预算语义。
- [x] **A4 任务范围**。指标和手册工具从可信任务快照绑定当前服务，拒绝查询另一个全局白名单服务。分别测允许、拒绝、未知服务，确认拒绝发生在读取数据之前。B 阶段再扩展依赖范围。
- [x] **A5 真实模型**。先跑一次真实工具调用，再覆盖正常、过载、超时、证据不足及不可信工单。分别记录模型模式与工具来源，真实模型加模拟指标仍标 fixture。记录日期、模型、配置、脱敏步骤和失败原因。未运行或受阻的场景单列。
- [ ] **A6 交付**（测试与文档已部分验收；`govulncheck` 与两分钟演示录像尚未完成，剩余事项合并至 F3/F2 执行；在真实完成前不勾选 A6）。在隔离测试环境运行 `make check`、`make acceptance`，按规格补充集成测试，条件允许时跑 govulncheck。核对幂等冲突、重复及旧消息、超时重试、租约恢复、跨用户访问、MQ/Redis 故障六类验收。保存当前版本号、Prompt 和工具定义作为基线。更新 README，录制两分钟演示，开始投递。

## B · v0.2 多场景调查

**完成演示**：连续三次提交相同文字、同一服务的工单，用不同任务和不同测试数据。每次并排保存工具输入、输出、报告。测试人员能只看调查记录解释结论差异。若更换场景后工具仍然返回相同数据，先修场景加载，不调 Prompt。

| 步骤 | 最小可验证结果 |
| --- | --- |
| B1 | 同一场景重复加载结果一致，换场景观测变化。模型请求中找不到标准答案或场景名。保留旧版失败样本 |
| B2 | 同一故障时刻分别查 5m 和 1h，手算一项指标与返回值对上。A→B→A 不死循环，无权下游不出现在结果中 |
| B3 | 查依赖得到允许访问的下游。查日志看到脱敏的错误分组和次数。查发布看到版本及发生时间。逐个工具测非法参数和超时 |
| B4 | 保存两条根据中间结果做出不同下一步选择的真实轨迹。数据缺失时能停止，不能无限重复。只换最后一句回答不算路径变化 |
| B5 | 同一案例列出两组的结论、必要证据、工具次数、耗时和失败原因。若工具集或模型不同，不能归因于自主决策 |

- [x] **B1 先做三例**。使用相同工单“订单接口最近十分钟大量 504”，固定参考时间、拓扑、数据版本与服务名。`internal/scenario` 提供安全加载器，三例观测和评测答案分离；运行时结构不含案例 ID 或根因标签。已保存一次现有 v0.1.1 DemoMock 的共同工单运行记录，再增加工具前作为旧版基线；此记录不是三案例对照。

| 案例 | 工具可观察到的事实 | 验收重点 |
| --- | --- | --- |
| 连接池耗尽 | 订单日志出现连接等待，数据库连接池接近上限，等待数上升 | 引用当前日志及指标，不能仅凭 504 判断 |
| 发布回归 | 新版本发布后错误集中于新实例，旧实例和数据库正常 | 对齐发布和异常时间，说明相关性及待验证项 |
| 证据不足 | 指标超时，日志缺失，无法判断下游状态 | 说明缺口并建议补查，不得声称正常或确认根因 |

- [x] **B2 时序与授权**。基于原始采样点实现 5m、15m、1h 纯 Go 聚合，覆盖恶化、恢复、稳定和固定窗口边界；按用户授权与最多 2 跳依赖可达范围求交集，并以工具策略收窄访问。验证环路、跳数边界、无关服务、未授权下游与共享数据库策略；未接入现有工具接口，留待 B3。
- [x] **B3 一次加一个工具**。保留 get_ticket、query_service_metrics、get_runbook；新增项依次为 get_service_dependencies、query_service_logs、get_recent_deployments。三个新工具均按任务范围授权并验证 schema、输入边界、输出上限和超时；新增场景版指标/手册工具及固定顺序六工具 Registry，三例协同测试确认指标超时、日志不可用、发布和连接池证据均与场景观测一致。禁止任意路径、URL、SQL、PromQL 和命令。
- [x] **B4 动态决策**。允许提前结束、失败后改查其他来源、合理切换窗口。Loop 相同工具与规范化参数重复保护、超时最多一次重试及对应单测已完成；实测旧 6 次工具预算在三例中 3/3 耗尽，预算据此调整为 10 次工具与 10 次模型请求并支持满预算收敛，超时/租约保持不变。已使用 `deepseek-chat` 运行 `TestScenarioLiveB1`（3/3 PASS），保存两条依据中间日志发生第 7 步分叉的真实轨迹及 `case-003` 数据缺失收敛轨迹，详见 [b5-fixed-vs-agent-comparison.md](b5-fixed-vs-agent-comparison.md)。
- [x] **B5 公平对照**。`RunFixedWorkflow` 与自主 Loop 共用六工具、模型客户端、数据、权限、预算和 token 上限，只改变工具调度；已使用 `deepseek-chat` 完成 `TestScenarioCompareFixedVsAgent` 三例六组对照并完整记录结论、耗时、工具次数与失败原因（含 `case-002` 偶发 `ErrInvalidDiagnosisReport` 与 `case-003` 固定流程胜出）。v0.1.1 单工单 DemoMock 基线单列，不计入公平归因。

## B5 实测记录（`deepseek-chat`，2026-12-26）

运行命令：`set -a; . ./.env; set +a && go test -tags=real_llm -v ./internal/agent -run TestScenarioCompareFixedVsAgent -count=1`。完整脱敏轨迹与 B4 分叉分析见 [b5-fixed-vs-agent-comparison.md](b5-fixed-vs-agent-comparison.md)；旧版记录只作独立历史参照。

| 组别 | 案例 | 工具调用数 | 总耗时 | 状态 / 失败原因 | suspected_root_cause | evidence 步号 |
| --- | --- | ---: | --- | --- | --- | --- |
| v0.1.1 历史基线（DemoMock，非公平对照） | 共同 gateway-api 工单（单次历史样本） | 3 | 未记录 | 有报告（历史离线样本） | fixture 推测上游响应变慢，需人工验证 | 1, 2, 3 |
| 固定流程 | case-001 | 6 | 3.262s | 成功 | 上游 order-service 请求超时或响应退化，未验证下游指标与日志 | 1, 2, 3, 4, 5, 6 |
| 自主 Loop | case-001 | 10 | 6.246s | 成功 | postgres 连接池耗尽/连接等待积压，导致 order-service 超时与网关 504 | 1, 2, 3, 4, 5, 6, 7, 10 |
| 固定流程 | case-002 | 6 | 2.933s | 成功 | 上游 order-service 异常返回 5xx 或超时，缺少下游指标与日志 | 1, 2, 3, 4, 5, 6 |
| 自主 Loop | case-002 | 10 | 7.671s | 失败（`ErrInvalidDiagnosisReport`） | 10 步已查全日志/postgres/v2.4.1 发布，最终自由 JSON 偶发未过校验（上轮 9 步 `7.547s` 成功锁定 v2.4.1） | — |
| 固定流程 | case-003 | 6 | 3.651s | 成功 | 目前无法确定根因，指标与日志缺失（更快、工具调用更少） | 1, 4, 5, 6 |
| 自主 Loop | case-003 | 10 | 5.229s | 成功 | 现有观测不足以区分具体根因，需人工进一步确认 | 1, 3, 7, 9, 10 |

历史基线来源：[v0.1.1-gateway-api.json](../testdata/baselines/v0.1.1-gateway-api.json)。它使用旧版三工具与 DemoMock，时长未采集，且不是三个 B1 场景各自的结果；不可和 B5 的固定流程/自主 Loop A/B 样本混算。

## C · v0.2 可信报告、追踪与评测

**完成演示**：从一份报告反查原始观测，再从一次失败评测反查是工具没查到、模型选错证据，还是结论推错。以下均为验收样例，不代表实测成绩。

| 步骤 | 输入与应看到的结果 |
| --- | --- |
| C1 | 第 4 步返回事实 s4_f1，值为 99，单位为 %。模型只提交引用，程序显示 99%。换成不存在或上一轮独有的 ID 时拒绝 |
| C2 | 新报告通过下表四种状态测试。取同一份旧报告时，缓存命中与直接查库的结果一致，不要求旧记录补造事实 |
| C3 | 用大量重复日志夹一条关键异常。比较压缩前后输入量，保留异常及可回查 ID，检查请求和工具结果成对 |
| C4 | 触发一次超时后重试，按轮次重建模型与工具顺序。缺失 Token 显示未知，其他用户查询返回 404 |
| C5 | 用已知对错的合成报告验证评分器。例如两例可判定根因，一例正确、一例超时，准确率应为 1/2 |
| C6 | 给出复跑命令、版本、逐例明细和汇总。抽一项手算能与汇总对上，至少复盘一条失败或退化样本。若没有，说明覆盖范围 |

- [x] **C1 事实引用**。成功工具由 Go 确定性提取 facts，并附加到 `job_steps.output_json` 与模型可见工具结果；`RunForJob` 使用真实 job ID，FactIndex 按 job/attempt/step/fact ID 校验成功步骤和归属。模型只提交事实引用，报告由程序回填原值和展示 detail；无 fact 的旧/mock 输出仍使用非空 detail 的 A1 兼容规则。测试覆盖伪造 ID、跨步骤、旧 attempt、失败步骤、重复引用、伪造 fact 对象及注入后输出上限。
- [x] **C2 报告协议**。引入报告版本、diagnosis_status 与 cause_code，明确新旧报告读取及缓存兼容；历史终态报告不迁移、不补造字段，JSONB 的数据库返回表示在缓存 miss/hit 间逐字节一致。事实引用通过不等于因果判断正确，自由文本和根因另行评测。手册和历史事故只能辅助解释，不能替代当前观测。

| 诊断状态 | 证据规则 |
| --- | --- |
| SUPPORTED | 满足该根因的必要观测条件 |
| SUSPECTED | 有相关观测，说明待验证项 |
| INCONCLUSIVE | 可无事实证据，说明缺失信息及下一步 |
| NO_ANOMALY | 有成功观测并说明检查范围，查询失败不能视为正常 |

- [x] **C3 上下文**。确定性合并重复日志组、保留低频关键异常并限制 Top-K；按 16 KiB JSON 消息字节预算压缩请求副本，保留完整 facts 与最新工具结果，旧工具轮次只整组裁剪以维护 `tool_call_id` 配对。完整工具输出仍写审计记录。测试覆盖压缩量、关键事实回查、配对完整性和 under-budget 原样保留。
- [x] **C4 轻量追踪**。新增 `job_llm_calls` 并通过 live lease/run-token 栅栏写入，按共享 `event_seq` 与工具步骤重建 attempt 时间线；Token 缺失保持未知，`GET /api/v1/jobs/:id/trace` 先验证用户归属。不保存私有推理、认证信息和完整敏感上下文。
- [x] **C5 评测程序**。C5-1 完成独立评分器与合成统计测试；C5-2 建立 15 例（10 dev / 5 holdout）不透明场景集、独立 `eval_specs.json` 和 `cmd/eval` 的 fixed/agent、mock/openai 入口。加载器校验场景与答案配对、split、事实可达性及运行时答案隔离；默认 mock 只验证跑分链路，不作为质量成绩。已验证 `go test ./...`、`go test -race ./...`、`go vet ./...`、`git diff --check`，并分别运行 fixed/agent 的 dev mock 冒烟。
- [x] **C6 实验交付**。使用归档 JSON 记录的 `deepseek-flash` 在 15 例（10 `dev` + 5 `holdout`）上完成 Fixed vs Agent 两轮对照：Round 1 观察到 `finish_reason=length` 截断（Fixed `4/15`、Agent `3/15`）、Agent 工具预算耗尽（`5/15`）与缺 `cause_code` 词表；Round 2 同时调整 `systemPrompt` 并将 Fixed 使用的 `defaultMaxTokens` 由 `1024` 提至 `2048`，但当时 Agent 入口仍显式传入 `1024`，两组预算并不一致。Agent R2 严格根因准确率由 `0/9` 升至 `6/9 (66.7%)`（Fixed `2/9`），必要事实召回率升至 `23/27 (85.2%)`（Fixed `4/27`），证据有效率 `84/84 (100%)`，预算耗尽率与 `length` 截断均降至 `0%`；因 Prompt 与预算同时变化，不能把改善单独归因于 Token 上限。完整逐例明细、dev/holdout 分组统计与局限性见 [c6-eval-report.md](c6-eval-report.md)。当前仓库已让 Worker 与 Eval Agent 复用共享默认预算 `2048`，但尚未用真实模型复测统一预算结果。

| 指标 | 统计口径 |
| --- | --- |
| 任务成功率、根因准确率 | 全部任务按案例规则判定成功。根因只统计有明确答案的案例，执行失败不从分母静默剔除 |
| 证据有效率、必要证据召回率 | 合法引用占全部引用比例。命中必要事实占预期必要事实比例。零分母记 N/A |
| 正确表达不确定、越权执行 | 证据不足案例中正确收敛比例。分别统计拒绝请求和实际越权执行次数 |
| 成本与延迟 | 每任务模型与工具调用、预算耗尽率、已知 Token 和缺失率、排队及执行耗时、P95 和样本量 |

小样本只说明本组案例的表现。保留退化、超时和固定流程胜出的案例，报告真实分子、分母与人工复核分歧。

## D · v0.3 运维知识检索

**完成演示**：准备同一错误码的旧版手册、当前版手册和另一业务线的受限手册。提问“订单服务升级后报 504 怎么查”，能打开适用章节并看到版本。若无适用文档，说明未命中，不能拿其他业务的内容补答案。

| 步骤 | 验收动作与结果 |
| --- | --- |
| D1 | 同一文档导入两次不重复，修改一节再导入能区分版本。回滚后能读到原版本 |
| D2 | 准备查询与目标章节对照表，记录每个目标的实际名次、未命中项和短查询执行计划 |
| D3 | 先列出关键词检索漏掉的同义表达。若没有足够失败样本，记录暂缓原因。若做向量实验，报告新增命中和退化项 |
| D4 | 分别检查“文档是否找对”和“报告是否用对”。能找到目标章节但模型仍答错时，检索命中、诊断失败，分开计分 |

- [x] **D1 文档导入**。D1-1 建立 6 篇自编知识文档及固定 frontmatter/章节哈希切分器；D1-2 新增 `knowledge_documents` / `knowledge_chunks`、同版本不可覆盖冲突、active 部分唯一索引、事务幂等导入和显式版本激活/弃用。`cmd/ingest` 支持排序导入目录/单文件及 `rollback <doc_key> <version>`。迁移回滚校验、数据库集成验收均通过：重复导入不增行、哈希冲突拒绝、v2 激活将 v1 弃用、激活 v1 可读回原章节。
- [x] **D2 关键词基线**。PG 18.7 镜像提供 `pg_trgm` 1.6；迁移安装扩展并为章节路径/正文建立 GIN trigram 索引。检索在 SQL 中先限制 `active` 与授权 `access_scope`，支持短词、中英文混合、服务约束和稳定评分排序；order scope 查询 payroll 返回 0 条，order 504 不召回 deprecated v1。

D2 集成检索实测（9 条查询；正例 8 条）：

| 查询 | 目标章节 | Rank | Recall@3 | MRR |
| --- | --- | ---: | ---: | ---: |
| `锁` | postgres-pool-postmortem / Contributing conditions | 1 | 1 | 1.000 |
| `超时` | order-504-runbook v2 / 升级后 504 排查 | 1 | 1 | 1.000 |
| `连接池` | order-504-runbook v2 / 数据库连接池检查 | 1 | 1 | 1.000 |
| `504` | order-504-runbook v2 / 升级后 504 排查 | 1 | 1 | 1.000 |
| `订单服务升级后报 504 怎么查` | order-504-runbook v2 / 升级后 504 排查 | 1 | 1 | 1.000 |
| `gateway 504 upstream timeout` | gateway-error-codes / HTTP 504 | 1 | 1 | 1.000 |
| `inference-worker GPU OOM` | inference-gpu-runbook / GPU pressure triage | 1 | 1 | 1.000 |
| order 权限查询 `payroll 504` | 必须拒绝 | 0（无结果） | 0 | 0.000 |
| `order 504`（目标为 v2，v1 不得出现） | order-504-runbook v2 / 升级后 504 排查 | 2 | 1 | 0.500 |

正例汇总：Recall@3 `8/8 = 1.000`，MRR `7/8 + 0.5/8 = 0.938`。短查询 `锁`、`504`、`连接池` 的 `EXPLAIN (ANALYZE, BUFFERS)` 均实测为 `Nested Loop`：文档侧使用 `uk_knowledge_doc_one_active`，chunk 侧使用 `uk_knowledge_chunks_document_index`；文本谓词作为过滤条件，优化器未选择 trigram GIN（小语料下可接受）。最终 race 验收轮次三者 shared buffer hit 均为 8，实际执行时间分别为 0.321ms、0.369ms、0.310ms。执行命令：`go test -tags=integration -race -v -run '^TestKnowledgeSearchAuthorizationAndRetrievalBaseline$' -count=1 ./internal/acceptance`。
- [x] **D3 按结果扩展（暂缓向量）**。PG 18.7 镜像不含 `pgvector`；有限自编语料关键词基线在相似度阈值调至 `0.25` 后重跑验收仍保持 Recall@3 `8/8 = 1.000`、MRR `0.938`（执行时间 `0.284ms ~ 0.310ms`），且无匹配查询不再误召回。尚无可复现的语义漏召回样本，故保留 `pg_trgm`，不更换镜像或引入 Embedding 依赖。`熔断/限流`、`锁等待/数据库卡住`、`显存打满/OOM` 记录为待测表达，不宣称已验证漏召回；遇到稳定失败样本后再比较关键词、向量和混合检索。
- [x] **D4 接入 Agent**。`search_knowledge` 工具已实现授权前过滤、受限 Top-K、版本来源追溯、无匹配显式结果与不可信内容脱敏，并通过 PostgreSQL 端到端集成验收（`TestSearchKnowledgeToolUsesRepositoryAuthorizationAndVersionFilters`）；知识事实标记为 `knowledge_chunk`，不得满足 C2 当前观测证据规则。注：Worker 进程尚未注册该工具（当前 Worker 尚无独立的用户知识 scope 授权表，严格遵循 fail-closed 原则不从工单服务名推导 `access_scope`），后续补齐用户授权模型即可直接接线。

## E · v0.4 多实例与故障验证

**完成演示**：在隔离环境启动两个进程，用同一任务 ID 串起事件、抢占、恢复与最终报告。故障注入前记下事件 ID、轮次与状态，恢复后查库核对，不能只看日志里出现过“成功”。

| 步骤 | 怎么制造条件 | 通过时能观察到什么 |
| --- | --- | --- |
| E1 | 同轮重复投递，再让两个回收器处理同一条过期租约 | 同轮仅一次有效抢占，下一轮仅一个有效调度，旧执行者更新零行 |
| E2 | 两个发布者同时扫描，暂停第一个进程至事务已提交、消息尚未发送 | 租约内第二个进程无法拿走同一事件，数据库事务未跨网络等待 |
| E3 | 分别在发送前、确认后写库前退出发布进程 | 前者可重新发布，后者即使重复投递也不会覆盖任务结果。恢复后无遗留卡死事件 |
| E4 | 处理任务时请求退出，分别覆盖正常结束和超出退出时限 | 停止接新任务，已完成的正确确认，未完成的能由其他实例接手 |
| E5 | 同一负载分别跑 1、2、4 个 Worker | 报告含成功数、失败数、仍在途数及延迟。能解释瓶颈，不能只列最佳吞吐 |

- [x] **E1 先测现有机制**。隔离单 Publisher，验证多 Consumer 与多 Reaper 并发竞争：`TestAcceptance_MultiConsumerSingleClaimPerAttempt` 与 `TestAcceptance_MultiReaperSingleRecoveryAndStaleTokenFence` 在真实 PostgreSQL + RabbitMQ 下通过（`-race`），同轮仅一次有效抢占，并发回收仅产生一条重试事件，旧令牌写入全部拦截。
- [x] **E2 发布抢占**。新增 `000005_outbox_claiming` 迁移（`status=2 PUBLISHING`、`publish_token`、`lease_until` 与部分索引）；短事务 `FOR UPDATE SKIP LOCKED` 抢占后释放锁再发 MQ，按令牌条件 `MarkSentFenced` / `ScheduleRetryFenced`，迁移回滚与 `TestAcceptance_OutboxPublishLeaseAndTokenFence` 全部通过。
- [x] **E3 故障注入**。`TestAcceptance_OutboxCrashRecoveryAndDuplicateDelivery` 覆盖抢占后发 MQ 前退出接管、确认后 `SENT` 写库丢失导致的重复投递幂等、迟到旧发布者栅栏，以及既有 Broker/Redis 故障降级回归，全部通过。
- [x] **E4 退出与容量**。实现 `JobConsumer` 限时优雅 drain（先停止 intake，宽限期内完成正常 `Ack`，超时强停保持未 `Ack` 交由重投/租约恢复），正常完成与超时接手两条路径均通过集成验收。
- [x] **E5 压测**。新增 `cmd/bench`，在 14 核本机（PG 18.7 + RabbitMQ 4.4.2，`60` 任务、`200ms` 延迟、`concurrency=2`）实测 `1 / 2 / 4` Worker：吞吐 `9.36 → 17.81 → 31.42 jobs/s`（`3.36×`），P95 延迟 `5.98s → 3.11s → 1.69s`，三组 `failed=0`、`still_in_flight=0`、`duplicate_effective_executions=0`，完整分析见 [e5-benchmark-report.md](e5-benchmark-report.md)。

## F · 演示与交付

**最终自测**：请一位未读源码的人按 README 跑一个样例。他能说出系统查了什么、依据在哪一步、哪些仍待人工确认。若必须打开数据库才能解释报告，先完善证据定位。

- [ ] **F1 真实任务工作台**。保留 [Playground](playground.html) 教学模式并标明模拟数据。可先接入一条真实任务，最终只做一个三栏视图：左栏提交工单及显示状态，中栏按 attempt 展示模型与工具时间线，右栏展示报告；点击证据定位对应步骤和事实。先用 HTTP 轮询，评测对比表读取脱敏静态 JSON。
  - **F1.0 默认指标事实提取补齐（实现与测试完成，待 Code Review）**：问题来自真实诊断主流程 Job 246（inference-worker 的 `gpu_memory_percent=99` 与 `queue_depth=340` 未进入 facts，导致报告无法按 `fact_id` 引用）；本轮只补齐默认 `query_service_metrics` 的 CPU/内存/GPU/队列事实提取、零值与同名去重规则及回归测试，不开发页面，不提前声明真实模型已验证新增事实引用。回归测试经真实 `NewQueryServiceMetricsTool("inference-worker")` 验证可提取 `s2_f1`～`s2_f8` 八条事实，脚本化 Mock LLM 经真实 Loop 以 `s2_f7`/`s2_f8` 引用 GPU 与队列事实且原值由程序回填；未修改历史 Job 246 数据。
- [ ] **F2 演示录像**。承接 A6 未完成的两分钟演示录像：依次展示同一工单的两条调查路径、点击回溯证据、证据不足时如何收敛及一次恢复记录。展示模型模式和数据来源，禁止展示真实密钥或私人信息。
- [ ] **F3 发布材料与最终交付**。交付时运行最终测试与 `govulncheck`（承接 A6 未完成项），同步架构图、启动说明、测试命令、实验报告、失败案例、文档和简历；只引用可复现结果。时间紧先砍 SSE、真实 Prometheus 接入、向量融合与额外页面，保留权限、评测和可靠性验证。

**暂缓**：当前短时只读任务优先保留任务级恢复。只有长任务、昂贵重跑或人工暂停需求明确后再评估 Checkpoint。MCP 等出现跨系统复用需求再考虑。本轮不做多 Agent、自动修复、微服务拆分和 Kubernetes。

## 按问题查阅

| 问题 | 参考仓库 |
| --- | --- |
| 工具循环、调查失败与上下文 | [HolmesGPT](https://github.com/HolmesGPT/holmesgpt)、[Learn Claude Code](https://github.com/shareAI-lab/learn-claude-code)、[12-Factor Agents](https://github.com/humanlayer/12-factor-agents) |
| Go 执行、追踪与测试 | [tRPC-Agent-Go](https://github.com/trpc-group/trpc-agent-go)、[Eino Examples](https://github.com/cloudwego/eino-examples) |
| 故障案例与评分 | [SREGym](https://github.com/SREGym/SREGym)、[τ²-Bench](https://github.com/sierra-research/tau2-bench) |
| 文档检索 | [WeKnora](https://github.com/Tencent/WeKnora)、[RAGFlow](https://github.com/infiniflow/ragflow)、[PostgreSQL pg_trgm](https://www.postgresql.org/docs/18/pgtrgm.html) |

## 进度记录

每次完成一项后勾选对应任务，在下表追加一行。未运行的测试明确标注原因，复现记录不得包含密钥、认证头或真实业务数据。

| 日期 | 步骤 | 变更和原因 | 验证命令与结果 | 未验证项与下一步 |
| --- | --- | --- | --- | --- |
| — | 计划 | 整理路线，未改实现 | 尚未开始开发验收 | A1 先对齐失败步骤引用语义 |
| 2026-12-25 | A1～A4 | 失败步骤禁止作证据、解码层 `*bool` 校验 `needs_human_confirmation`、工具输入/未知工具名/工单快照/执行错误审计脱敏、指标与手册工具绑定任务快照服务范围（fail-closed） | `go test -v ./internal/agent ./internal/service -count=1`、`go test -race ./...`、`go vet ./...` 全通过 | 进入 A5 真实模型验证 |
| 2026-12-25 | A5 | 完善 `systemPrompt` JSON 字段约束并接入 `deepseek-chat`（`LLM_MODE=openai` + `source=fixture`）实测典型故障、过载、证据不足、不可信工单 4 类场景，落盘脱敏记录 [real-model-verification.md](real-model-verification.md) | Job 48～51 全部 `SUCCEEDED`，A1～A4 防线真实触发 | 真实模型外部超时未单独注入（由 Mock 验收覆盖）；Gemini 3.x `extra_content` 兼容性已单列记录 |
| 2026-12-25 | A6（部分） | 运行全量测试与 6 项端到端验收，同步更新 README 与 ROADMAP | `make check`、`make integration`、`make acceptance`（6/6 PASS，`-race`）全通过 | `govulncheck` 与两分钟演示录像待补；可进入 B1 |
| 2026-12-26 | B1 | 新增三例隔离场景数据与严格加载器，固定共同工单/拓扑/参考时间并保存一次 v0.1.1 DemoMock 基线 | `go test ./internal/scenario -count=1`、`make check`、`git diff --check` 通过 | B1 场景数据尚未接入 Worker 工具 |
| 2026-12-26 | B2 | 增加窗口聚合与任务级依赖授权纯逻辑，补齐两例原始采样点和授权/聚合边界测试 | `make check`（含全量测试、`-race`、`go vet`）与 `git diff --check` 通过 | B3 再逐个接入现有工具 |
| 2026-12-26 | B3-1 | 新增 `get_service_dependencies`，按任务范围枚举服务、执行前授权并过滤拓扑下游，保持 A3 审计脱敏与结果上限 | `go test ./internal/agent -run TestGetServiceDependencies -count=1`、`make check`、`git diff --check` 通过 | B3-2 添加日志查询工具 |
| 2026-12-26 | B3-2 | 新增 `query_service_logs`，实现任务权限、窗口/limit校验、样例时间过滤、凭证脱敏、缺失数据错误反馈与输出上限 | `go test ./internal/agent -run TestQueryServiceLogs -count=1`、`make check`、`git diff --check` 通过 | B3-3 添加发布查询工具 |
| 2026-12-26 | B3-3 | 新增发布查询工具、场景版 metrics/runbook 和固定顺序六工具 Registry；覆盖三例观测、窗口过滤排序、权限前置、审计脱敏与输出上限 | `go test ./internal/agent -count=1`、`make check`（全量测试、`-race`、`go vet`）、`git diff --check` 通过 | 进入 B4 动态决策 |
| 2026-12-26 | B4（第一步） | Loop 按工具名与 canonical JSON 参数拦截已成功/非超时失败的重复调用；超时仅允许一次重试。重复拦截仍消耗预算并产生脱敏失败审计，Prompt 引导自主切换来源与停止条件；新增仅 `real_llm` tag 编译的三例手动实测 | 定向重复/窗口切换/超时重试/预算分类测试、`make check`（全量测试、`-race`、`go vet`）、`git diff --check` 通过；tagged 实测在无配置时按设计 skip | 未运行 B1 真实模型三例：当前环境没有 `LLM_BASE_URL`、`LLM_API_KEY`、`LLM_MODEL`；本地配置后执行 `go test -tags real_llm ./internal/agent -run TestScenarioLiveB1 -count=1 -v` 并记录分叉轨迹 |
| 2026-12-26 | B4 预算调整 | 根据 v0.2 六工具、2 跳拓扑三例全部耗尽 `MaxToolCalls=6`（3/3，100%）且六步约 2.5 秒的实测，将工具和模型预算改为 10/10；保留硬预算错误语义 | 定向 `internal/agent` 测试与 `make check`（全量测试、`-race`、`go vet`）通过；live tag 测试在缺少 LLM 配置时按设计 skip | 真实模型三例尚待配置 `LLM_*` 后运行并记录 |
| 2026-12-26 | B5（实现待实测） | 新增 `RunFixedWorkflow` 固定六步基线和 `TestScenarioCompareFixedVsAgent`；同步记录执行契约与独立的 v0.1.1 DemoMock 历史样本 | `go test ./internal/agent -run 'TestRunFixedWorkflow' -count=1`、`go test -race ./...` 通过；`go test -tags=real_llm -v ./internal/agent -run TestScenarioCompareFixedVsAgent -count=1` 因缺少 `LLM_*` 按设计 skip；`git diff --check` 通过 | 固定流程/自主 Loop 的真实模型三例对照尚未运行；配置本地环境变量后按 B5 表格记录六组结果，完成前不勾选 B5、不进入阶段 C |
| 2026-12-26 | B4～B5 实测收官 | 修复固定流程无 `tools` 传 `tool` 角色导致的 HTTP 400 与 Loop 满工具预算收敛（`Tools: nil`）；使用 `deepseek-chat` 完成 B4 动态分叉与 B5 六组公平对照并归档 [b5-fixed-vs-agent-comparison.md](b5-fixed-vs-agent-comparison.md) | `go test -race ./...` 通过；`TestScenarioLiveB1` 3/3 PASS（19.69s）；`TestScenarioCompareFixedVsAgent` 完整记录 6 组结果（保留 `case-002` 偶发 `ErrInvalidDiagnosisReport` 与 `case-003` 固定流程胜出） | 阶段 B 收官；进入 C1 结构化 `fact_id` 事实引用校验 |
| 2026-12-26 | C1 | 新增确定性事实提取、facts 输出注入、job/attempt/step/fact 四元组索引与报告原值回填；兼容旧 detail 报告，拒绝伪造事实、跨步/跨轮和重复引用 | `go test -race ./...`、`go vet ./...`、`git diff --check` 通过 | C1 已闭环；进入 C2 报告协议
| 2026-12-26 | C2 | 增加 v0.2 报告字段和四种状态的证据规则，保留旧五字段报告；旧 JSONB 报告 cache miss/hit 响应字节一致且不增补字段 | `TestAcceptance_LegacyReportCacheMissHitBytesMatch` 与完整 `make acceptance` 通过 | C2 完成；进入 C4-2 追踪存储与 API
| 2026-12-26 | C3 | 新增日志分组去重/合并、代表时间戳与异常信号优先 Top-K；Loop 每次发模型请求前仅裁剪消息副本，压缩保留 facts，旧轮次成组移除并保留最新轮次，完整审计不受影响 | `go test ./internal/agent -count=1`、`go test ./...`、`go test -race ./...`、`go vet ./...` 通过 | C3 完成；C2 的 PostgreSQL/Redis 集成验收已在 C4-2 acceptance 中通过
| 2026-12-26 | C4-1 | ChatResponse/OpenAI 解析 model、finish_reason 与可空 usage；Loop 增加 `PromptVersion`、LLMCallRecord/Recorder 和与工具步骤共享的 EventSeq，LLM recorder 报错立即终止 | OpenAI usage/finish_reason 与 Loop 事件序列、retryable 错误、recorder 失败定向测试通过；`go test ./...`、`go test -race ./...`、`go vet ./...`、`git diff --check` 通过 | 不改数据库和 REST API；C4-1 完成
| 2026-12-26 | C4-2 | 新增 `job_llm_calls` 迁移与 `job_steps.event_seq`，实现 lease/run-token fenced call 写入、owner-scoped `/trace` 时间线；隔离 acceptance schema 同步应用两份 up migration | 迁移→回滚→再迁移通过；`make check`、`make acceptance`（含旧报告缓存字节一致、trace 403/404 归属边界、过期/错误 token 拒写与重试顺序）和 `git diff --check` 通过 | C4 完成；进入 C5 评测程序
| 2026-12-26 | C5-1 | 新建 `internal/eval` 离线评分器；按 Fact 回填校验必要事实，独立统计任务成功、根因准确、不确定收敛、预算、Token 缺失与最近秩 P95，违规仅保留安全类别 | `go test ./internal/eval -count=1`、`go test ./...`、`go test -race ./...`、`go vet ./...`、`git diff --check` 通过 | C5-1 完成；C5-2 扩充 dev/holdout 场景并实现 `cmd/eval`
| 2026-12-26 | C6 | 使用 `deepseek-chat` 在 15 例（10 `dev` + 5 `holdout`）完成 Fixed vs Agent 两轮对照实验；Round 2 调高 `defaultMaxTokens=2048` 并在 `systemPrompt` 补齐统一 `cause_code` 词表与并行节制提示，归档 [c6-eval-report.md](c6-eval-report.md) 与四份脱敏结果 JSON（2026-12-31 勘误：归档模型实际为 `deepseek-flash`；R2 仅 Fixed 使用 2048，Agent 仍显式传入 1024，预算并不一致） | `go test -race ./...`、`go vet ./...` 通过；Agent R2 根因准确率 `6/9 (66.7%)` vs Fixed `2/9 (22.2%)`，必要事实召回率 `23/27 (85.2%)` vs `4/27 (14.8%)`，证据有效率 `84/84 (100%)`，预算耗尽率 `0%`，保留 5 例失败/状态分歧复盘 | 阶段 C（v0.2）正式收官；下一步按岗位方向选择 D1（运维知识检索）或 E1（多实例与故障注入） |
| 2026-12-27 | D3 / D4（进行中） | 记录有限关键词基线下暂缓 pgvector 的证据与待测同义表达；新增 `search_knowledge` 审计工具、授权前置、检索结果脱敏/限长、`knowledge_chunk` 事实和系统提示安全边界 | `go test ./internal/agent ./internal/repo ./internal/knowledge`、`make check`（全量测试、`-race`、`go vet`）、`git diff --check` 通过；PostgreSQL tagged 验收因缺少 `POSTGRES_PASSWORD` 未启动 | Worker 未装配工具：尚无可信用户知识 scope 来源；配置集成环境后重跑 `TestSearchKnowledgeToolUsesRepositoryAuthorizationAndVersionFilters`，并先确定 scope 授权来源再接入 Worker/跑真实模型对照 |
| 2026-12-27 | D2 检索阈值收紧 | 将 `word_similarity` 候选阈值由 `0.15` 提至 `0.25`，避免较低阈值因英文停用词相似度造成误召回；同步规格和 EXPLAIN 验收 SQL | `make check`、integration-tag 包编译、`git diff --check` 通过 | 历史 Recall@3/MRR 为 `0.15` 下数据；新阈值下需在 PostgreSQL 集成环境复测检索排名 |
| 2026-12-27 | E1（集成测试已编写） | 新增双独立 Consumer 四条重复投递单次抢占测试，以及四 Reaper stale snapshot 并发恢复、唯一重试事件、旧令牌步骤/LLM call/完成/失败栅栏和 attempt 2 恢复测试 | `go test -tags=integration -run '^$' ./internal/acceptance`、`make check`、`git diff --check` 通过；两条真实测试因缺少 `POSTGRES_PASSWORD` 在连接服务前中止 | 未完成真实 PostgreSQL + RabbitMQ 并发验收；配置 `.env` 后重跑两条 E1 测试，确认通过再勾选 E1 |
| 2026-12-27 | E2（实现完成，集成实测待环境） | 新增 Outbox `PUBLISHING` 状态、短事务 `SKIP LOCKED` 批量租约抢占、UUID v4 令牌栅栏和 fenced 成功/退避更新；Publisher 在事务外发送，降级迁移会将遗留租约复位为 `PENDING` | `make check`、`go test -tags=integration -run '^$' ./internal/acceptance`、`git diff --check` 通过 | `TestAcceptance_OutboxPublishLeaseAndTokenFence` 尚未连 PostgreSQL/RabbitMQ 实测：环境缺少 `POSTGRES_PASSWORD`；补齐本地集成环境后运行 E1/E2 race acceptance 与 `make integration`，通过前不勾选 E2 |
| 2026-12-27 | E3 / E4（实现与验收用例已编写，集成实测待环境） | 新增发送前退出租约接管、确认后 DB 未标 SENT 的重复投递幂等测试；JobConsumer 停机先 `basic.cancel` 停止 intake，默认 10 秒 drain，超时才取消 session 并让未 ACK 消息进入重投/租约恢复 | `make check`、`go test -tags=integration -run '^$' ./internal/acceptance`、`git diff --check` 通过；定向 race acceptance 在读取配置时因缺少 `POSTGRES_PASSWORD` 终止，未连接 PostgreSQL/RabbitMQ | E3/E4 两条真实故障恢复与两条停机路径仍待集成环境验证；补齐 `.env` 后运行相关 tagged race tests 和 `TestAcceptance_MQAndRedisFaultTolerance`，通过前不勾选 E3/E4 |
| 2026-12-27 | E5（压测入口已实现，实测待环境） | 新增 `cmd/bench`，每次运行在隔离 PG schema 与独立队列中创建 synthetic jobs，复用多实例 Publisher/Consumer 和固定延迟执行器；JSON 报告包括机器/并发参数、终态计数、执行去重、吞吐和成功任务 P50/P95 | `go test ./cmd/bench`、`make check` 与 integration-tag acceptance 编译通过；实际 bench 因环境缺少 `POSTGRES_PASSWORD` 尚未运行 | 分别执行 `-workers=1/2/4` 的真实 PG + RabbitMQ 压测，把原始脱敏 JSON 和解释写入 E5 报告；E1～E5 未全部真实验收前不宣称阶段 E 收官 |
| 2026-12-27 | D4 & E1～E5 真实验收收官 | 在本地 Docker Compose（PG 18.7 / Redis 8.2 / RabbitMQ 4.4.2）完成迁移 000001～000005 回放、`search_knowledge` 仓库集成验收、E1～E4 多实例/故障注入/优雅停机 `-race` 验收，以及 E5 1/2/4 逻辑 Worker（60 任务、200ms 延迟）真实压测并归档 [e5-benchmark-report.md](e5-benchmark-report.md)；同步更新 `README.md` 与 `docs/ARCHITECTURE.md` 至 v0.4.0 | `make integration`、`make check`、`make acceptance`（全量 `-race`）全通过；E5 吞吐 `9.36 -> 17.81 -> 31.42 jobs/s`，`0` 失败、`0` 重复有效执行（仅限本次测试观察范围） | 阶段 D 与阶段 E（v0.4.0）收官；阶段 F（F1 真实任务工作台、F2 两分钟演示录像、F3 发布材料/最终测试与 `govulncheck`）暂缓，按需推进 |
| 2026-12-31 | C6 报告勘误 / BUG-01 输出预算统一 | 独立复核四份 C6 归档 JSON 与提交 `09296f7`：归档模型为 `deepseek-flash`；历史 R2 Fixed 使用默认 2048 而 Agent 仍显式 1024，预算不一致，删除无充分证据的因果结论并补充 dev/holdout 分组统计与局限性。Worker 与 Eval Agent 改为复用 `NewLoop` 共享默认预算 2048，Fixed Workflow 使用同一默认来源；保留显式正数自定义预算。未修改任何历史评测 JSON，未调用真实模型。 | `go test ./internal/agent ./internal/eval ./cmd/eval ./cmd/worker -count=1`、`make check`（`go test ./...`、`go test -race ./...`、`go vet ./...`）、`git diff --check` 通过；`make integration` 因本地 `postgres` 服务未运行失败，`make acceptance` 未运行；`govulncheck` 未安装 | 统一输出预算后的真实模型评测尚未运行；本地 Docker Compose 服务启动后需复跑集成/验收测试 |
| 2026-12-31 | BUG-01～04 收尾修复（已提交） | 提交 `364f1a9` 统一默认输出预算 2048（Worker/Eval Agent/Fixed 共用 `NewLoop` 默认来源）；`42ac9b8` 修正 C6 归档模型、历史预算、统计与证据边界；`5de3bbc` 增加 `observationGapTracker`，阻止未恢复观测失败被 `NO_ANOMALY` 忽略；`ad444bf` 收紧 `FactIndex` 三态与 v0.2 `fact_id` 校验，拒绝非法/重复/部分登记。 | 各修复轮次已通过对应的 `go test`、`go test -race`、`make check` 与 `git diff --check`（详见上方各轮记录与修复测试）；本轮文档整理未重新运行集成/acceptance，也未使用新预算、新 Prompt 或新证据协议重新运行真实模型评测 | 历史评测 JSON 未修改；后续阶段 F 与按需真实模型复测，不将历史 C6 结果视为新协议复测结果 |
| 2026-12-31 | BUG-05 文档一致性校正（审查通过，已提交 `5342a28`、`73da749`） | 校正 SPEC 版本元数据/版本基线、8 张业务表与 000002～000005 增量迁移说明、API 辅助接口与运行路径；同步 README/ARCHITECTURE 的默认 Worker 3 工具、Scenario/Eval 6 工具、知识工具独立 fail-closed 与 Bench 单进程边界；ARCHITECTURE 补充 BUG-01～04 设计说明；ROADMAP 更新现状表、A6 尾项合并 F2/F3 与 F 阶段职责；E5 修正进程模型、隔离说明、派生加速/扩展效率、范围声明与候选瓶颈解释；C6 修正泄露措辞与第五节标题。 | `git status --short`、`git diff --stat`、`git diff --check` 通过；已检查允许修改文档中的相对链接（全部存在）与关键词上下文；文档任务未重新运行 Go 测试、集成/acceptance 或真实模型实验 | 已通过 Code Review；历史实验 JSON、Go 代码与阶段 F 功能未修改 |
| 2026-12-31 | BUG-06 README 快速启动与端到端闭环（局部 Code Review 修正，待最终 Code Review） | 重写 README 主流程为可复制的 Bash + curl + jq 示例：环境检查、`make init`/`make seed`、终端 A/B/C 启动、强制预检、自动创建工单、随机幂等键、幂等重放、有上限轮询、Trace/Steps/Report、独立人工关闭工单与停止服务；为全部演示 HTTP 请求增加连接/总超时并按轮询剩余预算限时；使用固定 `OPSDESK_BASE_URL` 且不继承通用 `BASE_URL`；增加独立 `opsdesk_close_ticket` 前置校验与显式人工确认；能力矩阵前移，长函数与进阶示例使用 details 折叠；未修改 Go 代码、Makefile、Compose、`.env`、迁移、testdata、SPEC/ARCHITECTURE/实验报告。 | 静态：`git diff --check` 通过；README 相对链接检查通过；提取 15 个 Shell 代码块执行 `bash -n` 全部通过；details 标签配对正确。模拟 HTTP：使用临时 Bash mock 验证 13 项行为通过（缺少 jq / whoami 失败不创建工单、全部请求含超时参数、通用 `BASE_URL` 不改变本机目标、工单 GET 失败 / Job FAILED / ID 不匹配 / 非 yes / EOF 均不发送 PATCH、yes 确认仅 1 次 PATCH、已关闭不重复 PATCH）。Mock Eval：`go run ./cmd/eval -mode=fixed -split=all -llm=mock` 与 `... -mode=agent ...` 均成功并可由 `jq` 读取 `.summary`。真实 API/Worker/DB 端到端未运行：`docker compose ps` 无运行中的依赖容器，未启动或重建环境、未覆盖 `.env`、未调用真实模型。 | README 已更新，待最终 Code Review；完整端到端动态复现需在可用隔离环境执行；A6 的 `govulncheck` 与演示录像仍未完成，阶段 F 未开始 |
| 2026-12-31 | F1.0 默认指标事实提取补齐 | 先以真实默认工具新增失败回归测试，确认修改前仅提取 `s2_f1`～`s2_f4`；随后在 `query_service_metrics` 解码补充 `cpu_usage_percent`、`memory_usage_percent`、`gpu_memory_percent`、`queue_depth`，按原有固定指标→稳定排序 signals→新增四项的顺序提取，复用 `appendFact`/`supportedFactSource`，缺失/null/默认零值不生成事实，同名由 signals 优先去重；同步 SPEC 与 ROADMAP。新增 `facts_metrics_test.go` 覆盖默认三服务、零值/缺失、signals 去重、FactIndex 定位、真实 Loop + 脚本化 Mock 引用与 16 KiB 输出上限。未修改 Job 246 数据、HTTP API、迁移、Worker 装配、Prompt、Bug 语义、历史评测 JSON 或前端。 | `go test ./internal/agent -count=1`、`go test ./internal/eval ./cmd/eval ./cmd/worker -count=1`、`go test -race ./internal/agent -count=1`、`make check`、`git diff --check` 通过；本地 Compose 健康，`make integration` 与 `make acceptance`（全量 `-race`）通过；两条独立 Mock 评测（`-mode=fixed` / `-mode=agent`，`-split=all -llm=mock`）均输出 15 例并可由 `jq` 校验 summary/cases。 | 待 Code Review；尚未使用真实模型验证新增事实引用，未开发 F1.1 页面；A6 的 `govulncheck` 与演示录像仍未完成，阶段 F 其余工作未开始 |
| 2026-12-31 | 工程收口 Step 1：正确性修复 | 工单状态改为旧状态条件更新（CAS），提交诊断事务同步加旧状态谓词并补齐真实 PostgreSQL 并发回归测试；取消新报告旧五字段降级，三个 v0.2 协议字段缺失/null/空/错类型/未知值均拒绝，DemoMock 按实际工具结构化 facts 选择与诊断结论一致的相关证据，关键观测缺失、失败或不支持异常时返回 INCONCLUSIVE，历史存储旧报告与缓存读取保持兼容；API 改用标准库 `http.Server` 固定超时、SIGINT/SIGTERM 独立宽限期 Shutdown 与超时强制 Close（文档明确 Close 不保证 Handler goroutine 全部结束），同步监听启动失败立即返回。同步更新 SPEC、README、ARCHITECTURE。 | 修改前基线 `make check` 通过；先复现工单状态覆盖失败后修复。最终 `gofmt`/`git diff --check`、`go test ./... -count=1`、`go test -race ./...`、`go vet ./...`、`make check`、`make integration`、`make acceptance`（全量 `-race`）均通过；未调用真实模型。 | 待独立 Code Review；真实模型新协议复测不在本步范围，Step 2～4 未开始 |
| 2026-12-31 | 工程收口 Step 2：可靠性优化与核心精简 | 新增 Outbox 连接故障批次释放：`ensurePublisher` 失败后仅对当前事件递增 attempts，其余未尝试事件通过 token+lease+id 栅栏批量释放回 PENDING 且 attempts 不变、设置退避 `available_at`；删除 `ListPending`/`MarkSent`/`ScheduleRetry` 旧接口；run/publish 令牌合并为 `newLeaseToken`；删除 `Loop.Run`、`RunFixedWorkflow` 与 `Registry.Execute` 兼容入口；新增 `execution.go` 统一 Agent/Fixed 工具步骤执行、脱敏、事实附加、审计与观测缺口更新；拆出 `report.go` 集中报告解析与类型；DemoMock 清理数值分支与重复存在性判断，补充 local-test 低负载但 5xx 升高不得 NO_ANOMALY 回归；更新 SPEC/ARCHITECTURE/playground 过时接口名与 Outbox 行为说明。 | `make check`（含 `go test ./...`、`go test -race ./...`、`go vet ./...`）、`make integration`、`make acceptance`（全量 `-race`，含新 Outbox 批次故障测试）、`git diff --check` 与 `gofmt -l` 通过；`cmd/eval` Mock fixed/agent 15 例均执行成功并可读取 summary（仅验证链路，未调用真实模型）。 | 待独立 Code Review；Step 3 Worker 场景接入未开始，未重新运行真实模型评测 |
| 2026-12-31 | 工程收口 Step 3：Worker 六工具场景调查 | 提取共享 `scenario.BuildScenarioTaskScope` 并让 Eval 复用；Worker 新增 `OBSERVATION_MODE=fixture|scenario` 与 `SCENARIO_ID`，scenario 模式启动时从固定 `testdata/scenarios` 加载单个场景并校验根拓扑，非法配置/缺失文件/非法数据/根服务不匹配均明确失败且不回退 fixture；新增最小 `internal/worker` 共享执行器（真实 JobID/TicketID/TicketSnapshot/AttemptNo/run_token、三工具 fixture 与六工具 scenario 装配、每 Job 独立 TaskScope/FactIndex/审计状态）；新增 HTTP→Outbox→RabbitMQ→Worker 执行器→Agent Loop→六工具→Steps/Trace/Report 真实异步端到端验收，覆盖服务不匹配、Observation Gap、同一场景并发 Job 隔离、fixture 回归与 scenario DemoMock 边界；同步 SPEC/ARCHITECTURE/README/.env.example。 | `go test ./... -count=1`、`go vet ./...`、`make check`、`make integration`、`make acceptance`、`git diff --check`、`gofmt -l` 均通过；新增 `-race -count=1` 场景验收 `TestAcceptance_WorkerScenarioHTTPEndToEnd` 与 `TestAcceptance_WorkerScenarioJobIsolationAndFixtureMode` 通过；`cmd/eval` Mock fixed/agent 15 例均执行成功（仅验证链路，未调用真实模型）。 | 待独立 Code Review；未使用真实模型收费请求，未做真实多主机/生产部署验证；知识库未接入 Worker，Step 4 文档重写未开始 |
| 2026-12-31 | 工程收口 Step 4：文档精简、交付验证与功能冻结 | README 重写为面向首次访问者的精简首页，覆盖架构图、核心设计、可复现启动、六工具场景演示、证据化实验表与能力边界；明确 `make worker` 会重新 source `.env` 的优先级陷阱，给出先 source 再显式覆盖 `LLM_MODE=mock`/模式的安全命令；DemoMock 摘要改为“本次工具返回的合成观测数据”以同时适配 fixture 与 scenario；SPEC/ROADMAP/ARCHITECTURE 同步功能冻结、当前状态与历史归档，保留核心规格、实验数据与旧记录；核验 C6 原始 JSON 与 E5/知识库历史数据，隔离复核 1/2/4 逻辑 Worker 压测，并在临时数据库/队列完成 API 与 scenario Worker 真实启动冒烟。 | `git diff --check`、`gofmt -l`、`go test ./... -count=1`、`go vet ./...`、`make check`、`make integration`、`make acceptance`、Step 3 场景 `-race` 端到端验收、Fixed/Agent 15 例 Mock Eval 均通过；README 相对链接与全部 Shell 代码块校验通过；`govulncheck` 未安装，未执行；未调用真实收费模型。 | 等待最终独立 Review；F1.1 前端工作台、F2 演示录像与 F3 发布材料/`govulncheck` 仍暂缓；历史真实模型结果不代表当前版本复测 |
| 2026-12-31 | Step 5：React 前端与端到端诊断工作台 | 新增 `GET /api/v1/tickets/:id/jobs` 只读历史接口（归属、分页、稳定倒序、安全投影）；新增 `LLM_MODE=scripted`（仅 `case-001` + scenario，复用真实 Loop/Registry/FactIndex/审计，动态引用真实 facts，缺失观测保守 INCONCLUSIVE）并保留 mock/openai；新建 `web/` React 19 + TS strict + Vite + Tailwind CSS 工作台，实现内存 API Key 连接、工单中心/模板/状态机、幂等提交与部分成功重试、有界分页/轮询、三栏 Trace 时间线与按最终 Attempt+step+fact 证据回溯；移除旧 `docs/workbench.html` 与 `/workbench` 路由；同步 SPEC/ARCHITECTURE/README/.env.example。 | 后端：`gofmt`、`git diff --check`、`go test ./... -count=1`、`go vet ./...`、`make check`、`make integration`、`make acceptance`（含新增 `TestAcceptance_TicketJobHistoryOwnershipPagination` 与 `-race`）全通过；新增 scripted 配置/真实 Loop/缺失观测单测通过。前端：`npm ci`、`npm run lint`、`npm run build` 通过。真实隔离 E2E（临时 PostgreSQL 数据库、独立 Redis 容器、独立 RabbitMQ 队列、`LLM_MODE=scripted` Worker）：Ticket #1 / Job #1 / Attempt 1，8 个工具步骤、9 次脚本化调用、17 个 Trace 事件，模型 `scripted-scenario-demo`，报告 v0.2 `SUPPORTED / pool_exhausted`，引用 `s8_f1` postgres 99% 与 `s7_f1` order-service count 164；证据点击高亮、刷新重连恢复、历史任务查询、人工关闭 RESOLVED 与禁止再诊断、用户切换隔离、错误 Key 401 与跨用户 404 均验证；1440/1280/390 无横向溢出，截图见 `docs/screenshots/`。另以模拟网络中断验证“工单已创建、诊断失败”部分成功提示、同一 Idempotency-Key 重试复用与双击只发一次请求。 | 待独立 Code Review；未调用真实收费模型；`govulncheck` 当前环境未安装；Docker Compose 整合留待 Step 6。 |

| 2026-12-31 | Step 5 独立 Review 修正 | 修复 Fetch 响应体读取超时/取消/网络异常与请求未统一（保留 HTTP 业务错误分类、统一清理时机）；2xx 响应增加最小运行时校验，空响应/非法 JSON/null/非法关键 ID 不再伪装为有效对象；创建工单传入取消信号；诊断写操作无效成功响应按不确定处理并复用原 Idempotency-Key；修正 scripted 报告证据语义（连接池事实须来自共享数据服务的一致指标查询，下游日志须来自下游服务且遍历所有 error_group 检查真实 pattern 与正数 count，无关日志/错误服务/缺失失败均收敛为 INCONCLUSIVE）；终态 Trace/Report 失败提示改为准确原因并仅提供手动重新获取，不承诺自动重试。 | `go test ./internal/agent -count=1`、`go test -race ./internal/agent -count=1`、`go test ./... -count=1`、`make check`、`make acceptance`、`git diff --check`、`gofmt` 通过；前端 `npm ci`、`npm run lint`、`npm run build` 通过。隔离联调（临时 DB、独立 Redis 容器、独立队列）验证：响应体中断发生在后端提交之后，重试复用同一 Key，工单 1 与工单 2 各自数据库 Job 数均为 1；无效/空/非法 JSON 响应不会误跳转；终态 Trace/Report 429 后 5 秒内无自动请求，手动刷新后恢复 17 条事件与报告。 | 待二次独立 Review；未调用真实收费模型；Docker Compose 整合留待 Step 6。 |
| 2026-12-31 | Step 6：Docker Compose 全系统交付与最终冻结 | 新增独立 `docker-compose.demo.yml`（7 服务、独立 project/network/volume、无固定 container_name、仅 web 绑定 `127.0.0.1:${DEMO_HTTP_PORT:-8080}`）；新增多阶段 Go `Dockerfile`（四二进制、alpine 非 root、CA 证书、仅迁移+场景目录、exec CMD）与 `.dockerignore`；新增 `web/Dockerfile` + `web/nginx.conf`（Vite 正式构建、Nginx `/api`/`/healthz` 同源代理、SPA fallback、静态 404 与缓存策略、不记录认证头）；`cmd/migrate` 改用 `config.Load` + 无密码 `pgx5://` DSN + `PGPASSWORD` 并新增 DSN 回归测试；Makefile 新增 `demo-env`/`demo`/`demo-key`/`demo-ps`/`demo-logs`/`demo-down`，保留既有开发验收目标；`.env.demo` 随机生成且权限 600，卷存在但凭据缺失时报错不重建；Worker 固定 `LLM_MODE=scripted`/`OBSERVATION_MODE=scenario`/`SCENARIO_ID=case-001` 且不注入 `LLM_*`；同步 SPEC 6.23、ARCHITECTURE、README、DEVELOPMENT 与 `.env.example`。 | 隔离 project `opsdesk-demo-accept` 完整验证：`make demo` 构建并启动 7 服务、迁移/Seed 成功且 init 退出 0；真实浏览器经 Nginx 完成 API Key 登录、模板创建 gateway-api 工单、创建并诊断（Ticket #2 / Job #3 / Attempt 1，8 工具步骤/6 工具/9 次脚本化调用/17 Trace，报告 `SUPPORTED / pool_exhausted`，`s8_f1` 99% 与 `s7_f1` count 164），证据定位、刷新重连、人工关闭 RESOLVED、关闭后禁止再诊断、Bob 看不到 Alice 数据均通过；重复 `make demo` 用户仍 2、历史工单/报告保留；`make demo-down` 后卷/凭据保留、重启旧报告可读且新 Job #4 完成；API 与 Worker SIGTERM 退出码 0；API 停止代理返回 504/非伪造页面，Redis 停止读 200 + diagnose 503 后恢复，RabbitMQ 停止任务保持 PENDING 后恢复完成，init 失败阻止 API/Worker 启动；`make check`、`make integration`、`make acceptance`、`npm ci && npm run lint && npm run build`、`gofmt`、`git diff --check` 通过。 | 待最终独立 Review；未调用真实收费模型；`govulncheck` 未安装，F2 演示录像仍暂缓；本地 Docker 演示不代表生产集群部署。 |
