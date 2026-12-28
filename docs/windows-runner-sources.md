# Windows runner build · Windows 执行机构建

## Sources · 来源

| Component · 组件 | Source · 来源 |
| --- | --- |
| Platform baseline · 平台基线 | [Tencent/LoopForge v0.4.6](https://github.com/Tencent/LoopForge/tree/86bcbcd7cc033f259ff92d69694b8f1561e48445) |
| LockFileEx, Job Objects, file metadata and replacement, Gate helper, terminal API · 文件锁、进程生命周期、文件元数据及替换、Gate 辅助程序和终端接口 | [Jian-debug/LoopForge b18ce22e](https://github.com/Jian-debug/LoopForge/commit/b18ce22e06fb9378ab7750258f3da02d23e97f58), [community integration · 社区整合](https://github.com/Jian-debug/LoopForge/commit/ccdcfcc1081c57666f465ba3115ebf7bfa7010fb) |
| Original Windows contributions · Windows 原始贡献 | AaronWangCong, [#881](https://github.com/Tencent/LoopForge/pull/881), [#882](https://github.com/Tencent/LoopForge/pull/882), [#875](https://github.com/Tencent/LoopForge/pull/875) |
| Process tree regression tests · 进程树回归测试 | [Jian-debug/LoopForge process_windows_test.go](https://github.com/Jian-debug/LoopForge/blob/b18ce22e06fb9378ab7750258f3da02d23e97f58/internal/processgroup/process_windows_test.go) |
| License · 许可 | [LoopForge MIT and third-party notices · MIT 与第三方声明](../LICENSE), [community license · 社区许可](https://github.com/Jian-debug/LoopForge/blob/b18ce22e06fb9378ab7750258f3da02d23e97f58/LICENSE) |

Selected from LukeTSW’s Windows adaptation · 选自 LukeTSW 的 Windows 适配提交 `bc54a5cfaaf83b88b84504f87de2a5cb8235195c`.

## Scope

The fork adapts selected changes for the Windows x64 runner and keeps the existing Go dependencies, event protocol and Unix behavior. Build `./cmd/agentflow-runner` and `./cmd/agentflow-gate-mcp` from the same revision. Place `agentflow-gate-mcp.exe` beside `agentflow-runner.exe`. Run the Windows runner with `-auto-update=false`.

This build does not adapt Codex configuration materialization for users without symbolic link privileges. Service registration and desktop integration are pending. Additional role assets, interactive terminals, the browser, Git review snapshots, Git helpers and host caches are outside this build's scope. Job Objects manage process lifetimes only. Building the binaries does not authorize dispatch or model use.

## 范围

本 Fork 选取社区适配中的 Windows x64 执行机改动，沿用现有 Go 依赖、事件协议与 Unix 行为。从同一提交构建 `./cmd/agentflow-runner` 和 `./cmd/agentflow-gate-mcp`，将 `agentflow-gate-mcp.exe` 与 `agentflow-runner.exe` 放在同一目录。运行时使用 `-auto-update=false`。

本次尚未适配无符号链接权限时的 Codex 配置生成，也未接入 Windows 服务和桌面会话。本次范围不含额外角色资产、交互终端、浏览器、Git 评审快照、Git 辅助程序与宿主缓存。Job Objects 仅管理进程生命周期。构建成功不代表允许派发或调用模型。

## Windows setup · Windows 安装包

[Build](../deploy/windows/build.ps1) with PowerShell 7 and [NSIS 3.13](https://nsis.sourceforge.io/Download) Unicode, zlib, no plugins. A native service pair needs a machine-wide installer. [Upstream #875](https://github.com/Tencent/LoopForge/pull/875) is a lifecycle reference only. Use a trusted build directory with both x64 executables and manifest.txt (first line full revision, one line per executable with filename, byte count and SHA-256 separated by spaces). The four-part version labels the package. Build from the same clean installer revision as the trusted receipt. Both binaries are checked by filename, architecture, length and digest.

在 Fork 根目录调用以下脚本。传入同次构建的可信清单和双件，单独指定四段包版本、完整 Fork 源提交、编译器及已有空输出目录。输出为单个 TiyLoop-Runner-Setup.exe，标准输出含摘要。离线自测改用 [test.ps1](../deploy/windows/test.ps1)，省略 -Version，使用合成版本 0.1.0.0，并在输出目录保留小型反例。安装包附带 Fork、[NSIS 与 zlib](https://nsis.sourceforge.io/License)、go-winio v0.6.2 MIT 和 x/sys v0.50.0 BSD 声明。直接复用[服务侧许可](../cmd/agentflow-runner/service_go_winio_LICENSE.txt)。

```powershell
./deploy/windows/build.ps1 -Payload $directory -Revision $commit -Version $version -MakeNSIS $compiler -OutputDirectory $out
```

**Installation blocked pending site provisioning.** [NSIS](../deploy/windows/setup.nsi) stops before extraction. The [PowerShell entry](../deploy/windows/entry.ps1) also stops before local account lookup. Both report 13 until the original site can deliver the first binding locally. The service accepts the designated SID and required readiness check. The package receipt records `installable=false`.

**安装前置条件。** 原站需确认目标机器、站点 HTTPS 根地址、已授权的本机投放进程和指定普通用户。当前缺少原站向受保护目录交接首次登记材料的已验证入口，安装包在解包前退出 13。此包只用于离线编译验证。

1. [Windows 请求管理员授权](https://nsis.sourceforge.io/Reference/RequestExecutionLevel)。外层记录拒绝或等待超时。进入安装代码后，[核对管理员令牌](https://learn.microsoft.com/en-us/dotnet/api/system.security.principal.windowsprincipal.isinrole?view=netframework-4.8.1)，权限不足返回 15。Windows PowerShell 5.1 使用明确选择的本机普通用户，仅输入大写 YES 才传 `-system-operations`。授权安装与系统任务开关分别生效。
2. [安装脚本](../deploy/windows/install.ps1)只接收全新目录、服务和计划任务。用 [Directory.CreateDirectory](https://learn.microsoft.com/en-us/dotnet/api/system.io.directory.createdirectory?view=netframework-4.8.1) 先限管理员和 SYSTEM。双服务登记后以 [服务 SID](https://learn.microsoft.com/en-us/windows/win32/api/winsvc/ns-winsvc-service_sid_info) 和目标 SID 通过 [icacls](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/icacls) 授权。三者对程序目录只读执行，业务身份中仅控制端可修改 Control。Work 只读执行，三者可在 runs 下建目录，修改权限仅继承到其后代。Worker 和桌面进程在各自身份下创建任务工作区，控制端负责声明产物回传、清理及明确获准的系统任务。这是共享的运行目录，跨账户有效权限及 SCM 相互查询需在实机核验。
3. 原站在权限就绪后 90 秒内由获准本机进程向 `ProgramData\TiyLoop\Runner\Control` 投放本站单机一次性材料。在该目录内写完并关闭后原子改名为 `bind.once`，仅新建，沿用目录保护。安装器只检查元数据，控制服务独占消费。已有 state.json 时停止新装，重启由服务复用同站有效状态。出现 bind.pending 或登记结果未知时先回查原站。安装包、参数和日志均排除登记内容。
4. 依次调用 `service start` 和一次 `service status -timeout 90s -require-ready`。0 表示已确认在线、Worker 和指定桌面就绪。9 表示后台就绪，等待用户登录或解锁。保留服务错误 2–12，安装步骤结果不明返回 14，保留已完成阶段供回查。
