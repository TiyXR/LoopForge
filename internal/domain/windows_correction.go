package domain

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// The owner classifies the cause, never the failed model. Use stable codes
// for comparisons. Do not infer equivalence by matching words in a log.
type WindowsDiagnosis struct {
	Criterion string `json:"criterion"`
	Category  string `json:"category"`
	Diagnosis string `json:"diagnosis"`
	Example   string `json:"example"`
	Expected  string `json:"expected"`
	Actual    string `json:"actual"`
	Evidence  string `json:"evidence"`
	Change    string `json:"change"`
	Verify    string `json:"verify"`
	Tried     string `json:"tried,omitempty"`
}

const WindowsCorrectionEvent = "windows.correction"

type WindowsCorrection struct {
	WindowsDiagnosis
	RunID         string    `json:"runId"`
	Revision      int       `json:"revision"`
	NodeID        string    `json:"nodeId"`
	Attempt       int       `json:"attempt"`
	TaskID        string    `json:"taskId"`
	CandidateSHA  string    `json:"candidateSha"`
	TargetID      string    `json:"targetId"`
	TargetAttempt int       `json:"targetAttempt"`
	Streak        int       `json:"streak"`
	ActorUserID   int64     `json:"actorUserId"`
	At            time.Time `json:"at"`
}

var errCorrection = errors.New("请机主先确认当前验收编号、故障分类、诊断编号、最小反例、证据编号、新方案及复验方法")

func (d WindowsDiagnosis) valid(b WindowsDesignBrief) bool {
	return slices.Contains(b.AcceptanceIDs, d.Criterion) && slices.Contains([]string{"execution", "behavior", "dependency", "scope", "drift"}, d.Category) &&
		focusRef.MatchString(d.Diagnosis) && !strings.EqualFold(d.Diagnosis, "unknown") && focusRef.MatchString(d.Evidence) &&
		nonblank(d.Example, d.Expected, d.Actual, d.Change, d.Verify)
}

// Never carry the original reason, a pasted transcript, or the retired
// method into an invocation. No decision here extends the published scope.
func (c WindowsCorrection) Feedback() string {
	d := c.WindowsDiagnosis
	d.Tried = ""
	raw, _ := json.Marshal(d)
	return string(raw)
}

func WindowsCorrections(r Run) ([]WindowsCorrection, error) {
	var result []WindowsCorrection
	seen := map[string]bool{}
	for _, ev := range r.Events {
		if ev.Type != WindowsCorrectionEvent {
			continue
		}
		var c WindowsCorrection
		if ev.RunID != r.ID || !decodeWindowsDocument(ev.Message, &c) || c.RunID != r.ID || c.TaskID == "" || c.Attempt < 1 || c.TargetID != ev.NodeID || c.Streak < 1 {
			return nil, errCorrection
		}
		if seen[c.TaskID] {
			continue
		}
		seen[c.TaskID] = true
		result = append(result, c)
	}
	return result, nil
}

func (c WindowsCorrection) check(b WindowsDesignBrief, history []WindowsCorrection) (WindowsCorrection, error) {
	if c.Category == "technology" {
		return c, errors.New("技术路线变化须由用户决定并重新发布预检")
	}
	if !c.valid(b) {
		return c, errCorrection
	}
	c.Streak = 1
	for i := len(history) - 1; i >= 0; i-- {
		p := history[i]
		if p.TaskID == c.TaskID {
			return c, errCorrection
		}
		if p.Revision != c.Revision || p.Criterion != c.Criterion || p.Category != c.Category || !strings.EqualFold(p.Diagnosis, c.Diagnosis) {
			break
		}
		c.Streak++
		if !nonblank(c.Tried) || strings.EqualFold(c.Evidence, p.Evidence) || strings.EqualFold(strings.TrimSpace(p.Change), strings.TrimSpace(c.Change)) {
			return c, errors.New("连续同因失败，停止原方案。请补充已试方法、新证据编号、不同方案和复验方法")
		}
	}
	return c, nil
}

func (f WindowsDesignFacts) Correct(id, reason string, prior []WindowsRunHistory) (*WindowsCorrection, error) {
	flow, err := f.currentFlow()
	if err != nil || flow.Brief.Focus == nil {
		return nil, err
	}
	var d WindowsDiagnosis
	if len(reason) > 4000 || !decodeWindowsDocument(reason, &d) || strings.Contains(reason, "{{") {
		return nil, errCorrection
	}
	if (d.Category == "dependency" || d.Category == "scope") && id != flow.Design {
		return nil, errors.New("依赖或范围变化须退回设计。已有提交请重新选定基线并预检")
	}
	chain, err := WindowsCorrectionHistory(prior, f.Run)
	if err != nil {
		return nil, err
	}
	for _, ev := range []WindowsRoleEvidence{f.Requirements, f.Design, f.Development, f.Review, f.Test} {
		t := ev.Task
		if n := f.Run.Nodes[t.NodeID]; t.ID != "" && n != nil && n.Status == "failed" && t.Invocation != nil && f.Run.Nodes[id] != nil {
			c := WindowsCorrection{WindowsDiagnosis: d, RunID: f.Run.ID, Revision: flow.Brief.Revision, NodeID: t.NodeID, Attempt: n.Attempt, TaskID: t.ID,
				CandidateSHA: t.Invocation.WindowsCandidateSHA, TargetID: id, TargetAttempt: f.Run.Nodes[id].Attempt + 1,
				ActorUserID: f.Run.ExecutionContext.ResponsibleUserID, At: time.Now().UTC()}
			result, err := c.check(flow.Brief, chain)
			if len(result.Feedback()) > 4000 {
				return nil, errCorrection
			}
			return &result, err
		}
	}
	return nil, errCorrection
}

func WindowsCorrectionHistory(prior []WindowsRunHistory, current Run) ([]WindowsCorrection, error) {
	var result []WindowsCorrection
	for _, h := range prior {
		corrections, err := WindowsCorrections(h.Run)
		if err != nil {
			return nil, err
		}
		result = append(result, corrections...)
	}
	last, err := WindowsCorrections(current)
	if err != nil {
		return nil, err
	}
	return append(result, last...), nil
}

func (f WindowsDesignFacts) checkedFeedback(id string, b WindowsDesignBrief) bool {
	n := f.Run.Nodes[id]
	if b.Focus == nil || n.Attempt < 2 {
		return true
	}
	records, err := WindowsCorrections(f.Run)
	if err != nil {
		return false
	}
	for _, c := range records {
		if c.TargetID == id && c.TargetAttempt == n.Attempt {
			return c.Revision == b.Revision && c.ActorUserID == f.Run.ExecutionContext.ResponsibleUserID && c.valid(b) && n.Feedback == c.Feedback()
		}
	}
	// A downstream step invalidated by upstream rework gets no direct feedback.
	return n.Feedback == ""
}
