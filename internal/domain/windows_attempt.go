package domain

import "encoding/json"

// Only expose identifiers and verified summaries. The source input, local
// paths, raw shell results and account data stay out of the workbench.
type WindowsInputRef struct {
	ArtifactID string `json:"artifactId"`
	SHA256     string `json:"sha256"`
}

type WindowsAttemptView struct {
	TaskID             string            `json:"taskId"`
	NodeID             string            `json:"nodeId"`
	Attempt            int               `json:"attempt"`
	Status             string            `json:"status"`
	ExitConfirmed      bool              `json:"exitConfirmed"`
	CandidateSHA       string            `json:"candidateSha,omitempty"`
	Inputs             []WindowsInputRef `json:"inputs"`
	InstructionsSHA256 string            `json:"instructionsSHA256,omitempty"`
	PromptSHA256       string            `json:"promptSHA256,omitempty"`
	StdinSHA256        string            `json:"stdinSHA256,omitempty"`
	StdinBytes         int               `json:"stdinBytes,omitempty"`
	ReadVerified       bool              `json:"readVerified"`
	ReadSHA256         string            `json:"readSHA256,omitempty"`
	ReadStartLine      int               `json:"readStartLine,omitempty"`
	ReadEndLine        int               `json:"readEndLine,omitempty"`
	TestExitCode       *int              `json:"testExitCode,omitempty"`
	ChangedFiles       []string          `json:"changedFiles,omitempty"`
}

func (e WindowsRoleEvidence) AttemptView(b WindowsDesignBrief) WindowsAttemptView {
	t := e.Task
	v := WindowsAttemptView{TaskID: t.ID, NodeID: t.NodeID, Status: t.Status, Inputs: []WindowsInputRef{}}
	inv := t.Invocation
	if inv == nil || inv.WindowsRole == nil {
		return v
	}
	v.Attempt = inv.NodeAttempt
	v.CandidateSHA = inv.WindowsCandidateSHA
	for _, input := range inv.Inputs {
		v.Inputs = append(v.Inputs, WindowsInputRef{input.ArtifactID, input.SHA256})
	}
	if t.Outputs != nil {
		if c := t.Outputs.WindowsCandidate; c != nil {
			v.CandidateSHA = c.SHA
			v.ChangedFiles = c.Files
		}
		if r := t.Outputs.WindowsTest; r != nil {
			v.TestExitCode = r.ExitCode
		}
	}
	v.ExitConfirmed = e.ConfirmedExit()
	if !v.ExitConfirmed || b.Focus == nil || inv.WindowsRole.Check(t) != nil {
		return v
	}
	var reads windowsReadTrace
	if r := b.Focus.Read; r != nil && r.Role == inv.WindowsRole.Key {
		reads.expected = r
	}
	for _, record := range e.Events {
		if record.Type != "observation" {
			continue
		}
		var event struct {
			Name, RunID, NodeID, Category, Phase string
			Attributes                           struct {
				windowsInputReceipt
				windowsCommandReceipt
				RoleSHA256 string
			}
		}
		if json.Unmarshal([]byte(record.Data), &event) != nil || event.RunID != "" && event.RunID != t.RunID || event.NodeID != "" && event.NodeID != t.NodeID {
			return v
		}
		if event.Phase != "finish" {
			continue
		}
		a := event.Attributes
		if event.Name == "codex.command" && (event.Category != "tool" || !reads.observe(a.windowsCommandReceipt)) {
			return v
		}
		if (event.Name == "agent.completed" && event.Category == "lifecycle" || event.Name == "model.error" && event.Category == "error") && a.RoleSHA256 == inv.WindowsRole.SHA256 && a.windowsInputReceipt.valid(t) {
			v.InstructionsSHA256, v.PromptSHA256, v.StdinSHA256, v.StdinBytes = a.InstructionsSHA256, a.PromptSHA256, a.StdinSHA256, a.StdinBytes
			if reads.matched {
				v.ReadVerified = true
				v.ReadSHA256 = reads.expected.SHA256
				v.ReadStartLine = reads.expected.StartLine
				v.ReadEndLine = reads.expected.EndLine
			}
			return v
		}
	}
	return v
}
