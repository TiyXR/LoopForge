package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"agentflow/internal/domain"
)

var (
	errWindowsCleanup = errors.New("Windows Codex 临时目录清理失败")
	errWindowsTest    = errors.New("Windows 测试未完整执行、未通过或与报告冲突")
)

// OpenCheckout follows the runner's download and verification of the input
// artifacts. Keep the owner's checkout separate from the disposable cwd.
func (s *WindowsCodex) OpenCheckout(ctx context.Context, base string, task domain.RunnerTask) error {
	if s.lock == nil || s.checkout != nil || task.ID != s.id || task.Invocation == nil ||
		task.Invocation.WindowsRole == nil || filepath.Join(base, filepath.FromSlash(task.Workspace)) != s.workspace {
		return errWindowsCheckout
	}
	c, err := openWindowsCheckout(ctx, base, task)
	if err != nil {
		return err
	}
	s.checkout = c
	return nil
}

// Only locally resolved paths enter the permission map. The model and test
// command use separate profiles, with their own explicit write grants.
func windowsPathProfile(name string, read, write []string) windowsMXC {
	grants := []string{`":minimal"="read"`}
	for _, path := range read {
		grants = append(grants, strconv.Quote(filepath.ToSlash(path))+`="read"`)
	}
	for _, path := range write {
		grants = append(grants, strconv.Quote(filepath.ToSlash(path))+`="write"`)
	}
	return windowsMXC{name, "{" + strings.Join(grants, ",") + "}"}
}

func (c *windowsCheckout) configurationDigest() string {
	if c.Configuration == "" {
		return ""
	}
	return WorkspaceContentSHA(c.Configuration)
}

// Keep the published brief and the developer instructions intact. Send the
// file references and this attempt's feedback to the model via stdin only.
func (s *WindowsCodex) bindRole(task domain.RunnerTask, r *windowsRoleTurn) error {
	c, inv := s.checkout, task.Invocation
	references := map[string]any{"servicePath": c.ServicePath}
	brief, err := domain.ParseWindowsDesignBrief(task.Prompt)
	if err != nil {
		return errWindowsMaterial
	}
	if f := brief.Focus; f != nil && f.Read != nil && f.Read.Role == r.Key {
		r.read = f.Read
		// Slashes survive CLI quoting. ASCII JSON preserves UTF-8 lines across
		// PowerShell's console code page, including a final empty line.
		path := filepath.ToSlash(filepath.Join(c.ServicePath, filepath.FromSlash(r.read.Path)))
		r.readCommand = fmt.Sprintf("Get-Content -LiteralPath '%s' -Encoding UTF8 | Select-Object -Skip %d -First %d"+
			" | ConvertTo-Json -AsArray -Compress -EscapeHandling EscapeNonAscii",
			strings.ReplaceAll(path, "'", "''"), r.read.StartLine-1, r.read.EndLine-r.read.StartLine+1)
		references["readCommand"] = r.readCommand
	}
	note := "\n\n本次宿主核对的输入。按 inputs 读取当前交接，servicePath 是只读业务源码目录。不要执行 Git、创建临时源码或另存报告，产物中只记录仓库相对路径。"
	if r.Key == "development" || r.Key == "review" || r.Key == "test" {
		note += "上游返工由机主确认。开发遇到依赖、选型或范围变化时先停止写入并用 rework 退设计，评审或测试发现业务缺陷用 rework 退开发（无编码时退设计）。执行条件不足用 fail，勿把未运行的检查写成已通过。"
	}
	if inv.WindowsFeedback != "" {
		references["feedback"] = inv.WindowsFeedback
	}
	if len(inv.Inputs) > 0 {
		var files []string
		for _, input := range inv.Inputs {
			files = append(files, input.Path)
		}
		references["inputs"] = files
	}
	switch r.Key {
	case "requirements", "design":
		note += "goal 逐字沿用简报，验收编号不可改写。"
		if r.Key == "design" {
			note += "复用或仅配置时 allowedFiles、dependencies、removeDependencies 均为空数组，非空 configuration 为需核对的配置。sources 只列本轮实际打开或页内查找过的官方页面，searchQueries 逐字使用检索命令的实际查询词。"
		}
	case "development":
		if len(c.WritablePaths) == 0 {
			return errWindowsCheckout
		}
		r.writable = c.WritablePaths
		references["writableFiles"] = r.writable
		note += "仅 writableFiles 中的现有文件例外，可原地修改。由宿主固定候选，candidateSha 填 null。"
	case "review", "test":
		references["candidateSha"] = c.HeadSHA
		references["configurationDigest"] = nil
		if digest := c.configurationDigest(); digest != "" {
			references["configurationDigest"] = digest
		}
		if r.Key == "review" && c.Diff != "" {
			const path = "candidate.diff"
			if _, err := WriteWorkspaceFile(s.workspace, path, c.Diff, "missing"); err != nil {
				return errWindowsMaterial
			}
			references["diffFile"] = path
		}
	}
	r.profile = windowsPathProfile("loopforge-"+r.Key, []string{s.workspace, c.ServicePath}, r.writable)
	body, err := json.Marshal(references)
	if err != nil {
		return errWindowsMaterial
	}
	r.localContext = note + "\n" + string(body)
	return nil
}

// FinishRole runs after verified event delivery and login cleanup, while
// the runner still owns the workspace lease. Preserve a non-pass Gate for
// rework but never let it authorize a host commit.
func (s *WindowsCodex) FinishRole(ctx context.Context, task domain.RunnerTask) error {
	c, out, inv := s.checkout, s.RoleOutputs(), task.Invocation
	if c == nil || out == nil || inv == nil || inv.WindowsRole == nil || task.ID != s.id || c.role != *inv.WindowsRole {
		return errWindowsCheckout
	}
	if err := s.removeHome(); err != nil {
		return errWindowsCleanup
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var gate domain.GateResult
	if json.Unmarshal([]byte(out.Files[inv.GateResultPath]), &gate) != nil || gate.Reason != task.Result {
		return errWindowsGate
	}
	if gate.Decision == "fail" || gate.Decision == "rework" {
		return nil
	}
	if !gate.MatchesWindowsCodexResult(task.Result) {
		return errWindowsGate
	}
	brief, err := domain.ParseWindowsDesignBrief(task.Prompt)
	if err != nil {
		return errWindowsMaterial
	}
	if f := brief.Focus; f != nil && f.Read != nil && f.Read.Role == c.role.Key &&
		(s.role == nil || s.role.read == nil || *s.role.read != *f.Read || !s.role.readVerified) {
		return errWindowsRead
	}
	if c.role.Key == "test" {
		ran := out.WindowsTest
		if ran == nil || ran.TaskID != task.ID || ran.CandidateSHA != c.HeadSHA ||
			ran.ConfigurationDigest != c.configurationDigest() || !ran.Passed(brief.AcceptanceIDs) {
			return errWindowsTest
		}
	}
	return c.Finish(ctx, task, out)
}
