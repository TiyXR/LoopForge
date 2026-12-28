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

在 Fork 根目录调用以下脚本。传入同次构建的可信清单和双件，单独指定四段包版本、完整 Fork 源提交、编译器及已有空输出目录。输出为单个 TiyLoop-Runner-Setup.exe，标准输出含摘要。离线自测改用 [test.ps1](../deploy/windows/test.ps1)，省略 -Version，使用合成版本 0.1.0.0，并在输出目录保留小型反例。安装包附带 Fork、[NSIS 与 zlib](https://nsis.sourceforge.io/License)、go-winio v0.6.2 MIT 和 x/sys v0.50.0 BSD 声明。合入服务后将本地 go-winio 声明改为复用服务源文件。

```powershell
./deploy/windows/build.ps1 -Payload $directory -Revision $commit -Version $version -MakeNSIS $compiler -OutputDirectory $out
```

**Compile check only.** [Setup](../deploy/windows/setup.nsi) requests admin once and aborts before extraction, including silent mode. [Service sequencing](../deploy/windows/install.ps1) is exercised through simulated steps only. Codes 2–7 retain service meanings. Code 8 means integration incomplete, 9 means indeterminate step failure. No successful installation path is enabled.

**仅供编译验证。** 未获系统授权时由外层记录。获授权后仍在解包前拒绝安装。接线时先核目录、服务和任务冲突及执行契约，再以管理员和 SYSTEM 专用新目录投放，登记双服务后核查服务 SID 对 Control、Work 的分离权限和相互查询权限。原站在首启前受保护投放 bind.once，安装器不读取。还需接入指定普通用户、桌面任务和有界就绪判断。系统操作默认关闭。心跳成功仍需验证 Worker、执行能力、系统开关和桌面会话。部分失败保留阶段，登记未知先回查，不自动重投。
