# Windows runner build · Windows 执行机构建

## Sources · 来源

| Component · 组件 | Source · 来源 |
| --- | --- |
| Platform baseline · 平台基线 | [Tencent/LoopForge v0.4.6](https://github.com/Tencent/LoopForge/tree/86bcbcd7cc033f259ff92d69694b8f1561e48445) |
| LockFileEx, Job Objects, file metadata and replacement, Gate helper, terminal API · 文件锁、进程生命周期、文件元数据及替换、Gate 辅助程序和终端接口 | [Jian-debug/LoopForge b18ce22e](https://github.com/Jian-debug/LoopForge/commit/b18ce22e06fb9378ab7750258f3da02d23e97f58), [community integration · 社区整合](https://github.com/Jian-debug/LoopForge/commit/ccdcfcc1081c57666f465ba3115ebf7bfa7010fb) |
| Original Windows contributions · Windows 原始贡献 | AaronWangCong, [#881](https://github.com/Tencent/LoopForge/pull/881), [#882](https://github.com/Tencent/LoopForge/pull/882), [#875](https://github.com/Tencent/LoopForge/pull/875) |
| Process tree regression tests · 进程树回归测试 | [Jian-debug/LoopForge process_windows_test.go](https://github.com/Jian-debug/LoopForge/blob/b18ce22e06fb9378ab7750258f3da02d23e97f58/internal/processgroup/process_windows_test.go) |
| License · 许可 | [LoopForge MIT and third-party notices · MIT 与第三方声明](../LICENSE), [community license · 社区许可](https://github.com/Jian-debug/LoopForge/blob/b18ce22e06fb9378ab7750258f3da02d23e97f58/LICENSE) |
| Role selection and built-in Gate · 角色选择和内置 Gate | [LoopForge role UI](https://github.com/Tencent/LoopForge/blob/v0.4.6/web/app/agents.js), [Gate](https://github.com/Tencent/LoopForge/blob/v0.4.6/internal/engine/gate_submit.go) |
| Codex CLI | [0.179.0](https://github.com/openai/codex/releases/tag/rust-v0.179.0), [Apache-2.0](https://github.com/openai/codex/blob/rust-v0.179.0/LICENSE), [model/list](https://developers.openai.com/codex/app-server/), [JSONL events · 事件](https://github.com/openai/codex/blob/rust-v0.179.0/codex-rs/exec/src/event_processor_with_jsonl_output.rs#L573-L664) |

## Scope

The fork adapts selected changes for the Windows x64 runner and keeps the existing Go dependencies, event protocol and Unix behavior. Build `./cmd/agentflow-runner` and `./cmd/agentflow-gate-mcp` from the same revision. Place `agentflow-gate-mcp.exe` beside `agentflow-runner.exe`. Run the Windows runner with `-auto-update=false`.

Windows Codex reads the fixed role prompt and the built-in Gate configuration directly, without creating symbolic links. Additional role assets, interactive terminals, the browser, Git review snapshots, Git helpers and host caches are outside this build's scope. Job Objects manage process lifetimes only. Building the binaries does not authorize dispatch or model use.

### One manual read-only run

Runner `0.13.10` on Windows x64 reuses personal binding, sessions and heartbeats. Discovery alone leaves execution disabled. The owner explicitly checks the local login and Codex model list on the runner page. A successful check enables `windows_codex_loop_v1`. Reconnect, a changed login or a failed check requires a fresh owner check. Earlier builds cannot opt in.

1. Share the machine with the project. Choose the same machine in a private project role and its only agent step. Choose Codex, a model and reasoning effort from the verified list. Use a dedicated native project sandbox without extra settings, a single attempt, no rework and stop on failure.
2. Put the fixed instructions in the versioned role prompt. Name `材料 A/库存.txt` and require one read, one built-in `submit_gate_result` and the same single-line result in a passing Gate's `reason` and the final reply. Do not attach a repository, free-form input, knowledge, skills or extra tools. The role prompt goes to stdin without interpolation or additional role instructions.
3. Place the nonempty UTF-8 file at `<runner workspace root>/材料 A/库存.txt`. In the run dialog choose the task workspace and enter the SHA-256 of the original bytes. `POST /api/runs/preflight` takes `projectId`, `workflowId`, empty `repositoryId` and `materialSHA256`. After reviewing the complete selection, the owner sends the returned `windowsCodex` object and the same project, workflow and repository IDs to `POST /api/runs`. Editing the digest resets consent.
4. The runner verifies the digest and stages only that file in a fresh task workspace. The run requires a matching read, Gate, reply and separate proof of the actual model and reasoning effort. A failure or interruption stops the run. No retry, session restore, manual pass or workspace export is allowed. Check the run and its trace before starting a separate run.

## 范围

本 Fork 选取社区适配中的 Windows x64 执行机改动，沿用现有 Go 依赖、事件协议与 Unix 行为。从同一提交构建 `./cmd/agentflow-runner` 和 `./cmd/agentflow-gate-mcp`，将 `agentflow-gate-mcp.exe` 与 `agentflow-runner.exe` 放在同一目录。运行时使用 `-auto-update=false`。

Windows Codex 直接使用固定角色说明和内置 Gate 配置，无需创建符号链接。本次范围不含额外角色资产、交互终端、浏览器、Git 评审快照、Git 辅助程序与宿主缓存。Job Objects 仅管理进程生命周期。构建成功不代表允许派发或调用模型。

### 手动发起一次只读运行

Windows x64 执行机 `0.13.10` 沿用个人绑定、会话和心跳。仅发现 CLI 时不能执行。机主在执行机器页主动探测本机登录和 Codex 模型目录。验证成功后才启用 `windows_codex_loop_v1`。断线重连、账号变化或探测失败后须由机主重新探测。旧版执行机无法启用此能力。

1. 将机器共享给项目。在项目内的非共享角色和唯一 Agent 步骤中手选同一台机器，从实测目录选择 Codex、模型和推理档位。使用无附加配置的项目专属原生沙箱，尝试一次、零返工，失败即停。
2. 固定说明写入版本化的角色提示词，注明 `材料 A/库存.txt`，要求只读取一次、仅调用一次内置 `submit_gate_result`，通过时 `reason` 与最终回复使用同一行结果。不要关联仓库、自由输入、知识库、技能或额外工具。通过标准输入原样传入角色说明，不展开变量或追加角色提示。
3. 将非空 UTF-8 文件放在 `<执行机任务工作区根目录>/材料 A/库存.txt`。启动框中选择任务工作区，填写原文件字节的 SHA-256。向 `POST /api/runs/preflight` 提交 `projectId`、`workflowId`、空 `repositoryId` 和 `materialSHA256`。机主核对全部选择后，向 `POST /api/runs` 提交返回的完整 `windowsCodex` 对象及相同的项目、流程和仓库标识。修改摘要会取消确认。
4. 执行机核对摘要后只将该文件放入新任务工作区。成功须有相符的文件读取、Gate、最终答复，以及独立的实际模型与推理档位证据。失败或中断即停止，不支持重试、恢复会话、人工通过或导出工作区。需要再次执行时，先核对原运行及轨迹，再单独发起新运行。

## Five Windows roles · Windows 五角色

Build the platform, Runner and Gate from the same revision. Runner `0.13.13` advertises `windows_codex_loop_v3` and supports five-role workflows. Runner `0.13.12` with `windows_codex_loop_v2` still supports five roles. Stop dispatch and confirm process exit before replacing the Runner and Gate. Recheck the local catalog, role bindings and preflight. A version change invalidates saved selections.

- The original five-role template stays at version 1. Template 2 requires a `focus.version=1` brief, current rule and exact role bindings. Each attempt receives the current brief, selected handoffs, scoped feedback and its own test or read evidence.
- Lifecycle events report segment sizes and SHA-256 for delivered input. A cancelled test can report `windows.test_stopped` with its paired process exit. Confirm every dispatched attempt and release the lease before reopening. A controller refusal before enqueue is recorded separately.
- Read `windowsFocus` on the run detail. Confirm retry or cancellation against the observed revision. A correction cites the original attempt. After two consecutive failures of the same cause, supply the previous approach, new evidence and a different plan. Keep linked runs for history. The workbench uses one shared observer per target where supported. On unsupported browsers a lost stream requires a manual check. On a single platform instance, an automatic fallback first uses HEAD on the existing run wait path with a 5–300 second interval in X-LoopForge-Wait-Ms. The response coordinates observers without returning run data. Only the elected observer reads the run. Keep HEAD available through the local proxy.

平台、Runner 与 Gate 必须来自同一提交。Windows Runner `0.13.13` 声明 `windows_codex_loop_v3`，支持五角色流程。`0.13.12` 与 `windows_codex_loop_v2` 仍支持五角色。替换 Runner 与 Gate 前须停派并确认进程退出。版本变化后原选择失效，须重新探测本机目录、核对角色绑定并预检。

- 保留第一版五角色模板。第二版要求 `focus.version=1` 简报、当前规则和准确的角色绑定。每次尝试仅接收当前简报、选定的上游结论、限定的反馈及本次测试或读取凭据。
- 生命周期事件记录实发输入各段的长度与 SHA-256。测试取消时可用成对的进程退出记录和 `windows.test_stopped` 确认未启动模型。主控单独记录入队前拒派。重开前须逐次核实退出并释放租约。
- 运行详情的 `windowsFocus` 提供纠正与退出状态。重做或取消须确认目标修订。纠正记录关联原尝试。连续两次同因失败时须补充已试方法、新证据和不同方案。保留关联运行以便追溯。浏览器支持时同一目标共用观察者，不支持时断流后须手动核对。单平台实例中，自动回退先对运行的 wait 路径发 HEAD 请求，X-LoopForge-Wait-Ms 以毫秒传入 5 至 300 秒的间隔。服务端仅协调观察者，不返回运行数据。仅选中的观察者读取运行。本地代理须允许 HEAD。

## Concurrency and upgrades · 并发与升级

- Windows Runner `0.13.10` (`windows_codex_loop_v1`) and `0.13.12` (`windows_codex_loop_v2`) run one at a time. A new `0.13.13` binding defaults to 5. The first upgrade to `0.13.13` changes the old enforced limit of 1 to 5. Existing preferences are preserved, including 1 or unlimited chosen after upgrading. Use a new binding to connect an older version after the original binding has been upgraded.
- In **Execution machines**, the machine owner can edit **Max concurrent runs** even before checking the local login or while the runner is offline. Press Enter or leave the field to save. Enter 0 or leave it blank for no limit. All projects sharing the machine share its limit. Platform admins set the separate platform limit, also 5 by default.
- Only running top-level LOOPs use slots. Retained workspaces use none. Continuing or retrying puts a run back in the queue. The Runner applies the same limit separately to local tasks with active leases. Lowering the limit lets active work finish and delays new starts until capacity is available.

- Windows Runner `0.13.10`（`windows_codex_loop_v1`）和 `0.13.12`（`windows_codex_loop_v2`）只支持串行执行。`0.13.13` 新绑定默认允许 5 条并行。首次升级到 `0.13.13` 时，旧版强制的 1 条调整为 5 条。保留已有偏好，包括升级后手动设置的 1 条或不限。原绑定升级后，如需单独接入旧版，请使用新绑定。
- 机主可在「执行机器」修改「最多同时运行」，离线或尚未探测登录时也可设置。按回车或移开焦点即保存，输入 0 或留空表示不限。共享这台机器的项目共用上限。平台上限由平台管理员另行设置，默认也是 5 条。
- 只计算运行中的顶层 LOOP。保留工作区不占名额，继续或重试时重新排队。Runner 对持有有效租约的本机任务单独计数，采用相同上限。调低上限不会中断已启动的任务，待有空余名额后再启动新任务。
