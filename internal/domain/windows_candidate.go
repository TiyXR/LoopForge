package domain

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// WindowsCandidate is written by the host after the model and its Gate have
// finished. Leave change.json intact so its original digest stays verifiable.
type WindowsCandidate struct {
	TaskID         string   `json:"taskId"`
	Branch         string   `json:"branch"`
	BaselineSHA    string   `json:"baselineSha"`
	ParentSHA      string   `json:"parentSha"`
	SHA            string   `json:"sha"`
	TreeSHA        string   `json:"treeSha"`
	Files          []string `json:"files"`
	ArtifactSHA256 string   `json:"artifactSHA256"`
}

// WindowsTestExecution is the bounded result of the local, owner-selected
// entry point. It is independent of the test agent's interpretation.
type WindowsTestExecution struct {
	TaskID              string `json:"taskId"`
	CandidateSHA        string `json:"candidateSha"`
	ConfigurationDigest string `json:"configurationDigest,omitempty"`
	Command             string `json:"command"`
	Stdout              string `json:"stdout"`
	SHA256              string `json:"sha256"`
	ExitCode            *int   `json:"exitCode"`
}

type windowsTestCase struct{ AcceptanceID, Expected, Actual, Status string }

func (t WindowsTestExecution) passedCases(ids []string) ([]windowsTestCase, error) {
	var result struct{ Cases []windowsTestCase }
	if t.ExitCode == nil || *t.ExitCode != 0 || t.Command != "python -I -S -B test-entry" || len(t.Stdout) > MaxInlineRunnerArtifactBytes ||
		windowsDigest(t.Stdout) != t.SHA256 || len(ids) == 0 || !decodeWindowsDocument(t.Stdout, &result) || len(result.Cases) != len(ids) {
		return nil, errWindowsTest
	}
	var seen []string
	for _, c := range result.Cases {
		if c.Status != "PASS" || !nonblank(c.Expected, c.Actual) || c.Actual != c.Expected {
			return nil, errWindowsTest
		}
		seen = append(seen, c.AcceptanceID)
	}
	if !within(seen, ids) {
		return nil, errWindowsTest
	}
	return result.Cases, nil
}

func (t WindowsTestExecution) Passed(ids []string) bool {
	_, err := t.passedCases(ids)
	return err == nil
}

var (
	errWindowsCandidate = errors.New("任务分支、当前候选、授权差异或开发交接不一致")
	errWindowsReview    = errors.New("缺少对同一候选的独立通过评审")
	errWindowsTest      = errors.New("实际测试未全部通过，或报告与本次命令、结果和候选不一致")
)

type windowsChange struct {
	windowsStatement
	CandidateSHA                                                                     json.RawMessage
	Files, Dependencies, RemoveDependencies, Removals, LocalTests, Risks, OpenIssues []string
}

func sameWindowsSet(values, expected []string) bool {
	return len(values) == len(expected) && within(values, expected)
}

// Downstream schemas identify the goal through the revision, scope and
// acceptance IDs. Only requirement.json and design.json repeat the text.
func (s windowsStatement) downstream(b WindowsDesignBrief, task RunnerTask) bool {
	if s.Goal != "" || task.Invocation == nil || task.Invocation.WindowsRole == nil {
		return false
	}
	s.Goal = b.Goal
	return s.matches(b, task)
}

// CheckWindowsChange is shared by the host before staging and the platform
// before routing. A model cannot predict, nominate or sign a host commit.
func CheckWindowsChange(task RunnerTask, raw, designRaw string) ([]string, error) {
	b, err := ParseWindowsDesignBrief(task.Prompt)
	var d windowsDesign
	var c windowsChange
	if err != nil || !decodeWindowsDocument(designRaw, &d) || d.Decision != "implement" ||
		!decodeWindowsReport(raw, &c) || c.Role != "development" || !c.downstream(b, task) ||
		string(c.CandidateSHA) != "null" || len(c.Files) == 0 || !within(c.Files, d.AllowedFiles) || !within(c.Files, b.AllowedFiles) ||
		!sameWindowsSet(c.Dependencies, d.Dependencies) || !sameWindowsSet(c.RemoveDependencies, d.RemoveDependencies) ||
		!uniqueList(c.Removals) || !uniqueList(c.LocalTests) || !uniqueList(c.Risks) || c.OpenIssues == nil || len(c.OpenIssues) > 0 {
		return nil, errWindowsCandidate
	}
	return c.Files, nil
}

func windowsGitSHA(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 40 && err == nil && s != strings.Repeat("0", 40)
}

func (c *WindowsCandidate) matches(task RunnerTask, b WindowsDesignBrief, art Artifact, files []string) bool {
	return c != nil && c.TaskID == task.ID && c.Branch == b.TaskBranch && c.BaselineSHA == b.BaselineSHA &&
		windowsGitSHA(c.ParentSHA) && c.ParentSHA == task.Invocation.WindowsCandidateSHA && windowsGitSHA(c.SHA) &&
		c.SHA != c.ParentSHA && c.SHA != b.BaselineSHA && windowsGitSHA(c.TreeSHA) &&
		c.ArtifactSHA256 == art.SHA256 && sameWindowsSet(c.Files, files)
}
