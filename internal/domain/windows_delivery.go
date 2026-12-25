package domain

import "strings"

// The platform resolves references from the current attempts. The runner never
// receives a transcript, previous output directory, or a repository credential.
type WindowsRoleInput struct {
	Prompt, CandidateSHA, Feedback string
	Artifacts                      []Artifact
	decision                       WindowsDesignDecision
}

func (f WindowsDesignFacts) RoleInput(nodeID string) (WindowsRoleInput, error) {
	flow, err := f.currentFlow()
	if err != nil {
		return WindowsRoleInput{}, err
	}
	return f.roleInput(flow, nodeID)
}

func (f WindowsDesignFacts) roleInput(flow WindowsDesignFlow, id string) (WindowsRoleInput, error) {
	var none WindowsRoleInput
	n := f.Run.Nodes[id]
	if n == nil || n.Attempt < 1 {
		return none, errDesignGraph
	}
	in := WindowsRoleInput{CandidateSHA: flow.Brief.BaselineSHA}
	for _, node := range f.Workflow.Nodes {
		if node.ID == flow.Requirements {
			in.Prompt = node.NodePrompt
		}
	}
	if !f.checkedFeedback(id, flow.Brief) {
		return none, errDesignScope
	}
	if n.Attempt > 1 {
		in.Feedback = strings.TrimSpace(n.Feedback)
		if len(in.Feedback) > 4000 || strings.ContainsRune(in.Feedback, 0) {
			return none, errDesignScope
		}
	}
	if id == flow.Requirements {
		return in, nil
	}
	req, err := f.requirements(flow)
	if err != nil {
		return none, err
	}
	in.Artifacts = []Artifact{req}
	if id == flow.Design {
		return in, nil
	}
	d, err := f.CheckDesign()
	if err != nil {
		return none, err
	}
	design, err := f.artifact(flow.Design, "design")
	if err != nil {
		return none, err
	}
	in.Artifacts = append(in.Artifacts, design)
	if f.PreviousCandidateSHA != "" && !flow.Brief.matchesWindowsInputs("development", f.PreviousCandidateInputs, req, design) {
		return none, errWindowsCandidate
	}
	if id == flow.Development {
		if d.Decision != "implement" {
			return none, errDesignScope
		}
		in.decision = d
		if f.PreviousCandidateSHA != "" {
			in.CandidateSHA = f.PreviousCandidateSHA
		}
		return in, nil
	}
	if id != flow.Review && id != flow.Test {
		return none, errDesignGraph
	}
	if d.Decision == "implement" {
		change, err := f.artifact(flow.Development, "change")
		if err != nil {
			return none, err
		}
		candidate, err := f.candidate(flow, change, "succeeded", req, design)
		if err != nil {
			return none, err
		}
		in.CandidateSHA = candidate
		in.Artifacts = append(in.Artifacts, change)
	} else {
		dev := f.Run.Nodes[flow.Development]
		if dev == nil || dev.Status != "skipped" || f.PreviousCandidateSHA != "" || f.Development.Task.ID != "" && !f.retiredDevelopment(flow.Brief, design) {
			return none, errWindowsCandidate
		}
	}
	if id == flow.Test {
		art, err := f.artifact(flow.Review, "review")
		if err != nil {
			return none, err
		}
		if _, err = f.verifyResult(flow, f.Review, art, "succeeded"); err != nil {
			return none, err
		}
		t := f.Review.Task
		if t.Invocation.WindowsCandidateSHA != in.CandidateSHA || !flow.Brief.matchesWindowsInputs("review", t.Invocation.Inputs, in.Artifacts...) ||
			checkWindowsReview(flow.Brief, t, art.Content) != nil {
			return none, errWindowsReview
		}
		// Test reads the same checkout independently, without the developer's
		// local test claims or the review verdict in its prompt.
		in.Artifacts = in.Artifacts[:2]
	}
	return in, nil
}

func (f WindowsDesignFacts) candidate(flow WindowsDesignFlow, a Artifact, status string, req, design Artifact) (string, error) {
	if _, err := f.verifyResult(flow, f.Development, a, status); err != nil {
		return "", err
	}
	task := f.Development.Task
	files, err := CheckWindowsChange(task, a.Content, design.Content)
	parent := flow.Brief.BaselineSHA
	if f.PreviousCandidateSHA != "" {
		parent = f.PreviousCandidateSHA
	}
	c := task.Outputs.WindowsCandidate
	if err != nil || task.Invocation.WindowsCandidateSHA != parent || !flow.Brief.matchesWindowsInputs("development", task.Invocation.Inputs, req, design) ||
		!c.matches(task, flow.Brief, a, files) {
		return "", errWindowsCandidate
	}
	return c.SHA, nil
}

func (b WindowsDesignBrief) matchesWindowsHandoff(task RunnerTask, in WindowsRoleInput) bool {
	inv := task.Invocation
	return inv != nil && task.Prompt == in.Prompt && inv.WindowsCandidateSHA == in.CandidateSHA &&
		inv.WindowsFeedback == in.Feedback && b.matchesWindowsInputs(inv.WindowsRole.Key, inv.Inputs, in.Artifacts...)
}

// CheckRoleResult runs while the node is still running and before any result
// can select a default edge. The same checks are repeated at downstream lease.
func (f WindowsDesignFacts) CheckRoleResult(id string, attempt int, artifacts []Artifact) error {
	flow, err := f.currentFlow()
	if err != nil {
		return err
	}
	if n := f.Run.Nodes[id]; n == nil || n.Attempt != attempt || n.Status != "running" || f.Run.Status != "running" ||
		f.Run.CancelRequested || f.Run.PauseRequested || len(artifacts) != 1 || artifacts[0].NodeID != id {
		return errDesignEvidence
	}
	a := artifacts[0]
	if id == flow.Requirements {
		return f.checkRequirementResult(flow, a, "running")
	}
	if id == flow.Design {
		_, err = f.CheckDesignResult(a)
		return err
	}
	in, err := f.roleInput(flow, id)
	if err != nil {
		return err
	}
	if id == flow.Development {
		_, err = f.candidate(flow, a, "running", in.Artifacts[0], in.Artifacts[1])
		return err
	}
	ev := f.Review
	if id == flow.Test {
		ev = f.Test
	}
	if _, err = f.verifyResult(flow, ev, a, "running"); err != nil {
		return err
	}
	if !flow.Brief.matchesWindowsHandoff(ev.Task, in) {
		return errWindowsCandidate
	}
	if id == flow.Review {
		return checkWindowsReview(flow.Brief, ev.Task, a.Content)
	}
	return checkWindowsTest(flow.Brief, ev.Task, a.Content)
}
