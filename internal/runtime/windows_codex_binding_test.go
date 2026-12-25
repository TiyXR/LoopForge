package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestWindowsCodexRolePermissions(t *testing.T) {
	for _, tc := range []struct{ role, artifact, head string }{
		{"requirements", "requirement", checkoutBase}, {"design", "design", checkoutBase},
		{"development", "change", checkoutBase}, {"review", "review", checkoutNext},
		{"test", "test-report", checkoutBase},
	} {
		t.Run(tc.role, func(t *testing.T) {
			f := newCheckoutFixture(t, tc.role, tc.artifact, tc.head)
			if err := f.open(); err != nil {
				t.Fatal(err)
			}
			task, binding := f.task, *f.task.Invocation.WindowsRole
			s := roleSandbox(t, task)
			if _, err := s.PrepareRole(NewExecutorRunner(), task, binding); !errors.Is(err, errWindowsCheckout) {
				t.Fatal("accepted unbound checkout")
			}
			s.checkout = &f.c
			cmd, err := s.PrepareRole(NewExecutorRunner(), task, binding)
			if err != nil {
				t.Fatal(err)
			}
			read := func(p string) string { return strconv.Quote(filepath.ToSlash(p)) + `="read"` }
			want := `permissions.loopforge-` + tc.role + `.filesystem={":minimal"="read",` + read(s.workspace) + "," + read(f.c.ServicePath)
			if tc.role == "development" {
				want += "," + strconv.Quote(filepath.ToSlash(filepath.Join(f.root, checkoutFile))) + `="write"`
			}
			want += "}"
			if !slices.Contains(cmd.Argv, want) || !slices.Contains(s.sandboxArgs("probe"), want) ||
				!slices.Contains(cmd.Argv, "permissions.loopforge-"+tc.role+".network.enabled=false") ||
				strings.Contains(strings.Join(cmd.Argv, " "), task.Prompt) {
				t.Fatal("wrong effective permissions or command arguments")
			}
			prompt, err := io.ReadAll(cmd.Stdin)
			if err != nil || !strings.HasPrefix(string(prompt), task.Prompt) ||
				strings.Contains(string(prompt), `"writableFiles":`) != (tc.role == "development") ||
				strings.Contains(string(prompt), "goal 逐字沿用简报") != (tc.role == "requirements" || tc.role == "design") ||
				strings.Contains(string(prompt), "本轮实际打开或页内查找") != (tc.role == "design") ||
				tc.role == "test" && !strings.Contains(string(prompt), WorkspaceContentSHA(f.owner.Configuration)) ||
				tc.role == "review" && !strings.Contains(string(prompt), checkoutNext) {
				t.Fatal("wrong local references")
			}
			diff, err := os.ReadFile(filepath.Join(s.workspace, "candidate.diff"))
			if tc.role == "review" && (err != nil || string(diff) != f.c.Diff) || tc.role != "review" && !os.IsNotExist(err) {
				t.Fatal("unexpected diff handoff")
			}
		})
	}
}

func TestWindowsCodexRoleFinish(t *testing.T) {
	for _, mode := range []string{"pass", "fail", "rework", "cancel", "bad-summary"} {
		t.Run(mode, func(t *testing.T) {
			f := newCheckoutFixture(t, "development", "change", checkoutBase)
			if err := f.open(); err != nil {
				t.Fatal(err)
			}
			s := roleSandbox(t, f.task)
			s.checkout = &f.c
			home := s.home.Path()
			f.c.runGit = func(ctx context.Context, root string, args ...string) ([]byte, error) {
				if _, err := os.Stat(home); !os.IsNotExist(err) || s.lock == nil {
					t.Fatal("host operation before cleanup or outside lease")
				}
				return f.run(ctx, root, args...)
			}
			f.status = " M " + checkoutFile + "\x00"
			decision := mode
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "cancel":
				decision = "pass"
				cancel()
			case "bad-summary":
				decision, f.task.Result = "pass", "other"
			}
			s.outputs = &domain.RunnerTaskOutputs{Files: map[string]string{
				"change.json":                    checkoutChange,
				f.task.Invocation.GateResultPath: fmt.Sprintf(`{"decision":%q,"reason":"done"}`, decision),
			}}
			err := s.FinishRole(ctx, f.task)
			if (mode == "cancel" || mode == "bad-summary") != (err != nil) {
				t.Fatalf("unexpected outcome %v", err)
			}
			if (s.outputs.WindowsCandidate != nil) != (mode == "pass") ||
				(len(f.writes) > 0) != (mode == "pass") || s.outputs.Files["change.json"] != checkoutChange {
				t.Fatal("unauthorized change or lost original answer")
			}
		})
	}
}

func TestWindowsCodexRoleToolEvidence(t *testing.T) {
	task, binding := windowsRoleFixture(t, "development", "change", "brief")
	s := roleSandbox(t, task)
	if _, err := s.PrepareRole(NewExecutorRunner(), task, binding); err != nil {
		t.Fatal(err)
	}
	s.role.writable = []string{`D:\private\a.txt`}
	const start = `{"type":"item.started","item":{"type":"command_execution","id":"read","command":"private read","status":"in_progress"}}` + "\n"
	const finish = `{"type":"item.completed","item":{"type":"command_execution","id":"read","command":"private read","aggregated_output":"private text","status":"completed","exit_code":0}}` + "\n"
	const patch = `{"type":"item.completed","item":{"type":"file_change","id":"patch","status":"completed","changes":[{"path":"D:/private/a.txt","kind":"update"}]}}` + "\n"
	patchStart := strings.NewReplacer("item.completed", "item.started", `"completed"`, `"in_progress"`).Replace(patch)
	verify := func(events string, want bool) {
		t.Helper()
		turn := simulateRoleTurn(t, *s.role, events, roleAnswer(s.role.Key, ""), 0)
		if _, err := turn.result(); (err == nil) != want {
			t.Fatalf("unexpected tool outcome: %v", err)
		}
	}
	verify(start+finish+patch+roleGateEvents, true)
	verify(patchStart+patch+roleGateEvents, true)
	const todo = `{"type":"item.started","item":{"type":"todo_list","id":"list","items":[]}}` + "\n"
	const plan = `{"type":"item.started","item":{"type":"tool_call","id":"plan","tool":"update_plan"}}` + "\n"
	end := strings.Replace(plan, "started", "completed", 1)
	progress := plan + todo + strings.Replace(todo, "started", "updated", 1) + end
	verify(progress+roleGateEvents+strings.Replace(todo, "started", "completed", 1), true)
	verify(progress, false)
	verify(todo+end+roleGateEvents+strings.Replace(todo, "started", "completed", 1), true)
	verify(end+end+roleGateEvents, false)
	verify(strings.Replace(end, "update_plan", "exec", 1)+roleGateEvents, false)
	verify(roleGateEvents+end, false)
	verify(plan+strings.Replace(end, "update_plan", "exec", 1)+roleGateEvents, false)
	verify(roleGateEvents+plan+end, false)
	verify(roleGateEvents+start+finish, false)
	for _, events := range []string{
		start, finish, start + start + finish, start + finish + finish, start + strings.Replace(finish, "private read", "other", 1),
		start + strings.Replace(finish, `,"exit_code":0`, "", 1), start + strings.Replace(finish, `"exit_code":0`, `"exit_code":3`, 1),
		patchStart, patch + patch, strings.Replace(patch, "a.txt", "b.txt", 1), strings.Replace(patch, "update", "add", 1),
	} {
		verify(events+roleGateEvents, false)
	}
	s.role.Key = "review"
	verify(patch+roleGateEvents, false)
	verify(start+finish+roleGateEvents, true)
}
