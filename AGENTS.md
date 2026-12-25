# LoopForge platform

Preserve the platform architecture; keep deployment-specific adapters isolated. Detailed source synchronization records are maintained locally and are not required for community changes. The original local workflow runtime lives in `local/`; follow `local/AGENTS.md` there. Never copy private deployment files, credentials, staff data, or internal infrastructure into this repository.

## TiyLoop Fork 共同规则

规则来源为 `TiyXR/TiyLoop` 提交 `b241670721d1fba6b93ef5eabba56883e27e344f` 的 `AGENTS.md`、`docs/zh-CN/agents/service-scope.md`、`docs/zh-CN/agents/git-workspaces.md` 和 `docs/zh-CN/development/loopforge/fork.md`。独立会话直接按下列条款执行。首次接入、规则变更和合入上游后，在两仓分别用干净会话核对实际加载的指令与角色模板版本。缺失、过期或冲突时先暂停受影响的开发，修订并复验。

- **任务。** 每项只交付一个业务结果，限定一个服务。核对当前需求修订、仓库、基线、改动范围和验收条件。只加载相关材料，交接结论和证据位置。用户纠正后更新修订，反复失败时停下重析，偏题时用最新简报重开会话。无关问题另记，达标即停。质量优先于节省用量。
- **等待。** 主控、Agent 及脚本优先用受信任的完成事件、可取消的阻塞等待或一次性定时器，设置截止时间。复用现有连接与权限，先订阅再查状态，核对来源、任务、尝试编号与权威结果，忽略重复或错配通知。仅无可靠事件时由一个观察者回退轮询，同一目标合计默认本机每 5 秒、远端每 30 秒、长构建每 60 秒至多一次，取最慢。无变化或报错则间隔加倍至 5 分钟，服从更严格的限流和 `Retry-After`。完成、取消或超时即停止并释放订阅，状态不明时保留任务号，禁止重派。服务心跳和租约不变。
- **设计先行。** 设计 Agent 先查现有功能、配置和 API，再联网比较成熟开源产品、框架和库。不限搜索时机和次数，查询排除私有代码、任务数据和凭据。核实官方文档、版本、许可和适用性，记录来源、选择、缺口、清理项和验证办法。当前修订缺少有依据的设计时不得派发开发。新增依赖、选型或范围变化退回设计。
- **实现与验收。** 优先配置或调用。自研限缺失的业务功能、必要适配和 TiyLoop 界面。保持模块单一职责，移除被替换的实现、入口、依赖、配置及失效测试，保留行为验证。遵守[贡献与测试要求](CONTRIBUTING.md)，核对中英文文档、链接和暂存差异。按同一候选提交独立评审并实测，缺证或必需检查失败不得验收，手动推进不改变 CI 结果。
- **安全。** 两仓、Runner、脚本与测试均默认复用基础设施安全能力，去掉非必要要求。只有现成能力无法解决的严重问题可申请例外。逐项独立审核并由管理员明确批准范围后才能开发。合入或启用前须复测、独立评审，再由管理员按问题编号和精确提交逐项批准。禁止自批、默认或批量批准，范围或提交变化重新核准。
- **工作区与 Git。** 原地串行修改，保留已有编辑。额外工程、检出、工作树、整套备份或批量复制须先说明理由、来源、目标、用量与保留方式并获准。以 `codex/tiyloop` 为长期分支，任务用 `codex/lf-<任务>`，`main` 保留作上游参考。核对差异后仅暂存任务文件，以 GitHub 登录名及隐私邮箱本地提交。每次推送须用户确认仓库、分支和范围，PR、合并与发布分别授权。
- **交付。** GitHub 仅用于 TiyLoop 自身研发与构建，交付止于版本化离线包。安装、运行、升级、回退和受管产品留在本地，外部模型另行配置。客户仓库、任务、日志及数据留在本地。本地连接、凭据和运行产物不得进入 Git、构建上下文或模型输入。

# AGENTS.md

本文件面向所有在仓库内工作的 AI agent 与人类贡献者，约定 repo 层与 handler 层的结构规则。
新增代码必须遵守；发现历史偏差时先归位再继续。

## repo 层（internal/repo）

每个领域一个 Repo，文件与方法一一归属：

| 领域 Repo | 拥有 |
|---|---|
| `CatalogRepo` | agents/rules/skills/MCP servers/executors/sandboxes（docker 内嵌 Dockerfile，native 只有环境变量）/workflows/repositories/sync config/schedule jobs/definition revisions/generic templates |
| `ProjectsRepo` | projects、project members |
| `IssuesRepo` | issues、issue comments |
| `TasksRepo` | tasks（跨实例幂等记录） |
| `UsersRepo` | users、credentials（含平台共享 CodeBuddy Key）、platform admins |
| `TokensRepo` | API tokens |
| `AssistantRepo` | Studio 助手会话、定时 prompts |
| `RunsRepo` | runs 及其子资源、run leases、workflow metrics、run evals |
| `RunnersRepo` | CLI runner 注册表、runner tasks/events |
| `DeliveryRepo` | MR delivery 状态与锁 |
| `AnalyticsRepo` | 只读运营分析视图 |
| `PreviewsRepo` | run previews |
| `EngineInstancesRepo` | engine instances |
| `EvolutionRepo` | 资产进化：evo policies/findings/proposals/replays/signals/samples、asset versions、run asset pins |

规则：

1. **禁止在 `Store` 上新增领域方法。** `Store`（repo.go）只做两件事：
   - 组合各领域 Repo（匿名嵌入）与连接生命周期（`Open`/`Close`）；
   - 必须跨领域合并的视图（现已全部降级进领域 Repo，如
     `CatalogRepo.Workflow`/`Workflows` 合并 generic_templates）。
   - 合并视图的行为契约：`CatalogRepo.Workflows` 先按 `UpdatedAt` 排序
     workflows 表行，generic 模板恒追加在尾部（不得混入排序）；
     `Workflow(id)` generic 模板优先于同 ID 物理行；写路径
     （`PutWorkflow`/`DeleteWorkflow`）经 `storedWorkflow` 只看物理表。
2. 新实体先找所属领域 Repo；确实没有就新建一个 `XxxRepo`，并在 `newStore`
   中装配。领域间协作用 `newStore` 里的显式指针注入（如 `RunsRepo` 持有
   `issues`/`catalog`），不允许循环依赖。
3. 领域 Repo 的共享依赖只有 gorm 句柄（`deps`），不要往 `deps` 加别的。
4. 写一个文件挂多个领域 receiver 是坏味道；同一领域的方法可分布在多个文件
   （如 `runs.go`/`run_evals.go` 都属 `RunsRepo`），但文件不得为其他领域定义方法。

## 迁移与 seed（migrations/）

1. **代码不做迁移、不做 seed。** `repo.Open()` 只负责连接和 gorm
   AutoMigrate 的增量 DDL（补缺失的表/列/索引）。基线 schema、数据迁移
   （改数据、删行、删列）和 seed 数据一律写成 `migrations/` 下的 SQL
   脚本。官方 Compose 安装与升级按部署文档执行指定的 SQL。迁移 041 由
   `./start.sh pull` 在确认目标镜像兼容且数据库仍有旧资产表后、启动新版前执行。
   其余需要运维处理的迁移按发布说明手动执行。
2. 每个分支自带自己的迁移脚本，不做任何自动化生成（没有 seedgen 之类的
   工具）。脚本命名 `NNN_描述.sql`，按序号递增。
3. 禁止新增 `ensureXxx`/`migrateXxx`/`seedXxx` 之类的启动自愈逻辑写入
   生产路径。测试专用的默认数据只存在于 `internal/repo/opentest.go`
   （`OpenTest`，仅测试调用，生产代码不得引用）。

## handler 层（internal/httpapi）

1. 每个领域一个 handler struct（`authHandlers`、`usersHandlers`、
   `catalogHandlers`、`issuesHandlers`、`tasksHandlers`、`runsHandlers`、
   `previewsHandlers`、`streamHandlers`、`runnersHandlers`、
   `scheduleHandlers`、`tokenHandlers`、`syncHandlers`、
   `assistantHandlers`、`mcpHandlers`、
   `marketHandlers`、`evolutionHandlers`…），在 `server.go` 的 `Server` 中以指针装配。
2. **新领域必须新建自己的 handler struct**，不要把方法挂到现有领域 handler
   或 `Server` 上。
3. 同一领域的多个文件允许（`run_eval.go`/`run_workspace.go` 属
   `runsHandlers`），但一个文件不得为别的领域 handler 定义方法。
   纯共享的包级 helper（无 receiver）可以放独立 helper 文件。
4. `Server` 只保留服务级端点与入口装配（`health`、`capabilities`、
   `openAPI`、`bootstrap`、`observabilitySpec`、`otel` 等）。
5. 跨领域协作走显式注入（如 `issuesHandlers` 持有 `tasks`/`stream`），
   与 repo 层同构。

## 前端设计参考（chatbot/、web/）

1. 前端改动先读根目录 [design.md](design.md)。P01 原样使用上游界面。自 P10 首次定制起，品牌、布局和组件以 TiyLoop 已确认的设计为准。只覆盖冲突的视觉条款，保留工程、交互、测试和交付约定。
2. 上游视觉结构与布局参考 Grasp（MIT，许可见 `chatbot/src/assets/provider-logos/LICENSE.grasp`）。
3. 上游图标、动效与组件设计语言参考 Harness UI（MIT，许可见 `web/app/harness-ui-LICENSE.txt`）。
4. 引入上游素材或代码时保留 MIT 许可与来源说明，许可文件位置见
   `design.md`「设计参考」。

## 历史整改记录

- 2026-09：`platform_admin.go` 全部并入 `UsersRepo`；`generic_store.go`
  模板 CRUD 并入 `CatalogRepo`；`run_preview.go` 拆出 `previewsHandlers`
  （runner 侧上传端点归还 `runners.go`）；`agent_tool_native.go` 的领域
  方法归还 `assistant.go`/`clarify_mcp.go`，只留包级 helper；
  `Workflow`/`Workflows` 合并视图降级进 `CatalogRepo`（写路径经
  `storedWorkflow` 只看物理表）；删除全部代码内 seed/数据迁移
  （`seed`/`ensureGenericDockerDefaults`/`ensurePlatformAdmins`/
  `migrateLegacyProjectTapd`），`Open` 只留连接 + gorm AutoMigrate，
  `migrations/` 清空为手动 SQL 脚本目录，测试默认数据移入
  `internal/repo/opentest.go`。
