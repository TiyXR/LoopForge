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

[Build](../deploy/windows/build.ps1) with PowerShell 7 and [NSIS 3.13](https://nsis.sourceforge.io/Download) Unicode, zlib, no plugins. A native service pair needs a machine-wide installer. [Upstream #875](https://github.com/Tencent/LoopForge/pull/875) is a lifecycle reference only. Use a trusted build directory with both x64 executables and manifest.txt (first line full revision, one line per executable with filename, byte count and SHA-256 separated by spaces). The four-part version labels the package. The receipt pairs the files and cannot establish their provenance independently.

在 Fork 根目录调用以下脚本。传入同次构建的可信清单和双件，单独指定四段包版本、完整 Fork 源提交、编译器及已有空输出目录。输出为单个 TiyLoop-Runner-Setup.exe，标准输出含摘要。离线自测改用 [test.ps1](../deploy/windows/test.ps1)，省略 -Version，使用合成版本 0.1.0.0，并在输出目录保留小型反例。安装包附带 Fork、[NSIS 与 zlib](https://nsis.sourceforge.io/License)、go-winio v0.6.2 MIT 和 x/sys v0.50.0 BSD 声明。直接复用[服务侧许可](../cmd/agentflow-runner/service_go_winio_LICENSE.txt)。

```powershell
./deploy/windows/build.ps1 -Payload $directory -Revision $commit -Version $version -MakeNSIS $compiler -OutputDirectory $out
```

**Installation disabled.** [NSIS](../deploy/windows/setup.nsi) stops before extraction. The [Windows PowerShell entry](../deploy/windows/entry.ps1) independently refuses this build. Enable only after the paired service implements desktop installation via `-desktop-user-sid` and bounded readiness via `-require-ready`. Exit codes 2–12 belong to the Runner. Setup reports 13 for a missing contract and 14 for an unknown outcome. Only explicit completion after required readiness can succeed.

**当前禁止安装。** 未获授权由外层记录。授权后仍在解包前停止。以下是[安装流程](../deploy/windows/install.ps1)的接线边界，尚未实装验证。

1. x64 Windows PowerShell 5.1 询问 HTTPS 站点和已启用的本地普通用户，排除直接管理员成员。仅输入大写 YES 开启系统操作。用户会话和实际普通令牌由 Desktop 核验。
2. 全新安装要求 Program Files 和 ProgramData 下均无 TiyLoop 目录，双服务和桌面任务无重名。使用 [Directory.CreateDirectory](https://learn.microsoft.com/en-us/dotnet/api/system.io.directory.createdirectory?view=netframework-4.8.1) 创建管理员和 SYSTEM 专用目录，登记服务后用 [icacls](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/icacls) 按 SID 分配程序读取执行、控制端 Control 修改和 Worker 的 Work 修改权限。/verify 只检查 ACL 结构，跨账户访问和 SCM 相互查询需另验。
3. 原站需在 90 秒内把 bind.once 安全投放到 Control，安装器只检查文件元数据。服务启动后只调用一次 `service status -timeout 90s -require-ready`。9 表示等待登录或解锁。失败显示阶段，不自动重试、重绑或重装。开放前核查临时解包保护、脚本执行策略、现场投放时序和真实会话。
