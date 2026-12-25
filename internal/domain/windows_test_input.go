package domain

import "encoding/json"

// WindowsTestInput serializes the final stdin segment identically for
// the Runner and the platform's verification of the host test result.
func WindowsTestInput(result *WindowsTestExecution) (string, error) {
	if result == nil {
		return "", nil
	}
	report, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	const note = "\n\n本次宿主测试的实际结果。按验收编号核对 stdout 的 cases，逐字引用 expected 和 actual，commandOrJob 使用 command，exitCode 为整个进程的退出值。非零、失败、跳过、缺项或缺证不得通过。无需重复执行。\n"
	return note + string(report), nil
}
