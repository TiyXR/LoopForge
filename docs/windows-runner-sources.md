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

**Interactive first installation.** [Setup](../deploy/windows/setup.nsi) requires an administrator and an explicit site owner decision. The original site issues a single code. The controller owns registration. The build receipt distinguishes an enabled installer (`installable=true`) from actual installation evidence (`installationVerified=false`).

**安装前置条件。** 先核对安装进程和控制服务均能到达同一站点，原站可登录并签发一次性登记材料，已指定启用的本机用户，桌面进程须以普通权限运行。切换前由原负责人核对在途任务并停止旧前台，保留历史登记。新服务首次登记会取得新 ID。

同一个包可直接启动，也可在启动时追加一次 `-desktop-codex-exe "C:\Tools With Spaces\codex.exe"`。调用方提供已展开的本机盘符绝对路径。仅在配套 Desktop 已支持该参数时使用。安装器沿用 [NSIS 的 $CMDLINE](https://nsis.sourceforge.io/Docs/Chapter4.html#varother) 和 [Windows PowerShell -File](https://learn.microsoft.com/en-us/powershell/module/microsoft.powershell.core/about/about_powershell_exe?view=powershell-5.1) 传参，转发命令达到 NSIS 字符串上限时拒绝。路径作为单个参数随指定用户 SID 交给 `service install`，安装器不查找或运行该程序。省略时保持原命令。服务和桌面仍须按实际状态确认就绪。

站点根地址使用受信 HTTPS。配套服务支持回环时也可使用精确的 `http://127.0.0.1:端口`，十进制 1–65535，必须显式写端口，禁止前导零、尾斜线及路径。安装进程直连这一回环地址，跨机段仍由既有 HTTPS 入口验证。原站看到的 Host 与 Origin 必须匹配，会话 Cookie 必须能在本机地址正常往返。若转发拒绝登录或 Secure Cookie 无法随 HTTP 回环请求发送，安装在创建目录前停止。可用 [回环合成测试](../deploy/windows/test-loopback.ps1) 的 `-OutputDirectory` 指向空测试目录，验证登录、身份确认、单次签发与拒绝分支。

1. [Windows 请求管理员授权](https://nsis.sourceforge.io/Reference/RequestExecutionLevel)。外层记录拒绝或等待超时。进入安装代码后，[核对管理员令牌](https://learn.microsoft.com/en-us/dotnet/api/system.security.principal.windowsprincipal.isinrole?view=netframework-4.8.1)，权限不足返回 15。[安装入口](../deploy/windows/entry.ps1)按准确用户名选取已启用的本机账户，仅输入大写 YES 才传 `-system-operations`。[UAC 下的管理员](https://learn.microsoft.com/en-us/windows/security/application-security/application-control/user-account-control/how-it-works)也可持普通令牌。[桌面任务](../internal/desktop/desktop_task_windows.go)保持 [RunLevel 0](https://learn.microsoft.com/en-us/windows/win32/api/taskschd/ne-taskschd-task_runlevel_type)。[CheckCurrent](../internal/desktop/desktop_windows.go)核对进程 SID、[令牌提升状态](https://learn.microsoft.com/en-us/windows/win32/api/winnt/ns-winnt-token_elevation)与会话，拒绝已提升进程。
2. [安装脚本](../deploy/windows/install.ps1)只接收全新目录、服务和计划任务。用 [Directory.CreateDirectory](https://learn.microsoft.com/en-us/dotnet/api/system.io.directory.createdirectory?view=netframework-4.8.1) 先限管理员和 SYSTEM。双服务登记后以 [服务 SID](https://learn.microsoft.com/en-us/windows/win32/api/winsvc/ns-winsvc-service_sid_info) 和目标 SID 通过 [icacls](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/icacls) 授权。三者对程序目录只读执行，业务身份中仅控制端可修改 Control。Work 只读执行，三者可在 runs 下建目录，修改权限仅继承到其后代。Worker 和桌面进程在各自身份下创建任务工作区，控制端负责声明产物回传、清理及明确获准的系统任务。这是共享的运行目录，跨账户有效权限及 SCM 相互查询需在实机核验。
3. [本站交接脚本](../deploy/windows/provision.ps1)复用原生 [current](../../internal/httpapi/auth.go)、[密码登录](../../internal/httpapi/auth_password.go)和[绑定码签发](../../internal/httpapi/runners.go)。写入机器前，先在同一内存会话确认当前用户。访客用本站账号登录一次，安装确认人再核对所属人。若已安排原站通过本机进程投放，访客可留空登录名并输入 LOCAL，交由该进程确认所属人。浏览器会话由原站管理，安装进程仅使用自己的 [CookieContainer](https://learn.microsoft.com/en-us/dotnet/api/system.net.http.httpclienthandler.cookiecontainer?view=netframework-4.8.1)。
4. 只有明确选择 LOCAL 才接受新 Control 目录中的既有投放，尚未到达时最多等待 90 秒。直接登录或沿用当前会话时，签发前遇到已有 `bind.once` 将保留文件并返回冲突 2，不签发、不启动。复核同一用户后只签发一次，独占写入同目录临时文件，关闭后[原子交接](https://learn.microsoft.com/en-us/dotnet/api/system.io.file.move?view=netframework-4.8.1)为 `bind.once`。仅控制服务消费。遇已有状态停止新装。响应丢失、bind.pending 或结果未知时返回 6，先核原站记录。13 表示站点或所有者确认失败。安装后重启复用同站有效状态。
5. 依次调用 `service start` 和一次 `service status -timeout 90s -require-ready`。0 表示已确认在线、Worker 和指定桌面就绪。9 表示后台就绪，等待用户登录或解锁。保留服务错误 2–12，安装步骤结果不明返回 14，保留已完成阶段供回查。
