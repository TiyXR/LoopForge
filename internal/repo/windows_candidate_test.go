package repo

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
)

const queueCandidate = "cccccccccccccccccccccccccccccccccccccccc"
const queueStdout = `{"cases":[{"acceptanceId":"A","expected":"2","actual":"2","status":"PASS"}]}`

func queueStatement(role string) string {
	return "{" + strings.Replace(queueGoal, `"goal":"read",`, "", 1) + `,"role":"` + role + `","roleVersion":1,"summary":"ready",`
}
func queueReview(sha string) string {
	return queueStatement("review") + `"candidateSha":"` + sha + `","configurationDigest":null,"verdict":"PASS","evidence":["reader.go:1"],"blockers":[],"unrelated":[]}`
}

func TestWindowsRoleCandidate(t *testing.T) {
	q := newWindowsQueue(t)
	q.complete("requirement", queueRequirements)
	q.complete("design", queueDesign)
	q.complete("change", queueStatement("development")+`"candidateSha":null,"files":["reader.go"],"dependencies":[],"removeDependencies":[],"removals":[],"localTests":[],"risks":[],"openIssues":[]}`)
	q.complete("review", queueReview(queueCandidate))
	q.complete("test-report", queueStatement("test")+`"candidateSha":"`+queueCandidate+`","configurationDigest":null,"cases":[{"acceptanceId":"A","commandOrJob":"python -I -S -B test-entry","exitCode":0,"expected":"2","actual":"2","status":"PASS","counterexample":null}]}`)
	for _, tc := range []struct {
		name  string
		alter func(*domain.WindowsDesignFacts)
	}{
		{"missing commit", func(f *domain.WindowsDesignFacts) { f.Development.Task.Outputs.WindowsCandidate = nil }},
		{"wrong parent", func(f *domain.WindowsDesignFacts) {
			f.Development.Task.Outputs.WindowsCandidate.ParentSHA = queueCandidate
		}},
		{"extra file", func(f *domain.WindowsDesignFacts) {
			c := f.Development.Task.Outputs.WindowsCandidate
			c.Files = append(c.Files, "other.go")
		}},
		{"different changes", func(f *domain.WindowsDesignFacts) {
			f.Development.Task.Outputs.WindowsCandidate.ArtifactSHA256 = queueDigest("other")
		}},
		{"different review", func(f *domain.WindowsDesignFacts) {
			f.Review.Task.Invocation.WindowsCandidateSHA = strings.Repeat("b", 40)
		}},
		{"missing command", func(f *domain.WindowsDesignFacts) { f.Test.Task.Outputs.WindowsTest = nil }},
		{"failing test", func(f *domain.WindowsDesignFacts) { *f.Test.Task.Outputs.WindowsTest.ExitCode = 19 }},
		{"absent exit", func(f *domain.WindowsDesignFacts) { f.Test.Task.Outputs.WindowsTest.ExitCode = nil }},
		{"previous task", func(f *domain.WindowsDesignFacts) { f.Test.Task.Outputs.WindowsTest.TaskID = "old" }},
		{"previous checkout", func(f *domain.WindowsDesignFacts) {
			f.Test.Task.Outputs.WindowsTest.CandidateSHA = strings.Repeat("2", 40)
		}},
		{"other configuration", func(f *domain.WindowsDesignFacts) {
			f.Test.Task.Outputs.WindowsTest.ConfigurationDigest = queueDigest("other")
		}},
		{"missing stdout link", func(f *domain.WindowsDesignFacts) {
			for i := range f.Test.Events {
				e := &f.Test.Events[i]
				e.Data = strings.ReplaceAll(e.Data, queueDigest(queueStdout), "other")
			}
		}},
		{"different output", func(f *domain.WindowsDesignFacts) {
			out := f.Test.Task.Outputs.WindowsTest
			out.Stdout = strings.ReplaceAll(out.Stdout, "2", "3")
			out.SHA256 = queueDigest(out.Stdout)
		}},
		{"old review", func(f *domain.WindowsDesignFacts) { f.Run.Nodes["review"].Attempt++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := q.WindowsDesignFacts(q.run.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.Run.Nodes["test-report"].Status = "running"
			report := []domain.Artifact{q.run.Artifacts[len(q.run.Artifacts)-1]}
			if err := f.CheckRoleResult("test-report", 1, report); err != nil {
				t.Fatal(err)
			}
			tc.alter(&f)
			if f.CheckRoleResult("test-report", 1, report) == nil {
				t.Fatal("accepted stale or incomplete evidence")
			}
		})
	}
}
