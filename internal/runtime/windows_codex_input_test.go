package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"agentflow/internal/domain"
)

func preparedWindowsRole(t *testing.T, f *checkoutFixture) *WindowsCodex {
	t.Helper()
	if err := f.open(); err != nil {
		t.Fatal(err)
	}
	s := roleSandbox(t, f.task)
	s.checkout = &f.c
	if _, err := s.PrepareRole(NewExecutorRunner(), f.task, f.c.role); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWindowsCodexInputDelivery(t *testing.T) {
	// Run only the test binary as a receiver. The real os/exec copy and
	// Wait must finish before a receipt can be attached to agent.completed.
	if os.Getenv("LOOPFORGE_TEST_INPUT_RECEIVER") == "1" {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		var instructions string
		for i, arg := range os.Args {
			if i > 0 && os.Args[i-1] == "-c" && strings.HasPrefix(arg, "developer_instructions=") {
				instructions += arg
			}
		}
		fmt.Println(WorkspaceContentSHA(string(raw)), WorkspaceContentSHA(instructions))
		return
	}
	for _, tc := range []struct{ key, name, head string }{
		{"requirements", "requirement", checkoutBase}, {"design", "design", checkoutBase},
		{"development", "change", checkoutBase}, {"review", "review", checkoutNext}, {"test", "test-report", checkoutBase},
	} {
		t.Run(tc.key, func(t *testing.T) {
			f := newCheckoutFixture(t, tc.key, tc.name, tc.head)
			s := preparedWindowsRole(t, f)
			if tc.key == "test" {
				const output = "{\"cases\":[\"private 实测\"]}\r\n"
				report := &domain.WindowsTestExecution{TaskID: s.id, CandidateSHA: tc.head, ExitCode: new(int),
					Command: "python -I -S -B test-entry", Stdout: output, SHA256: WorkspaceContentSHA(output)}
				if err := s.appendRoleTest(report); err != nil {
					t.Fatal(err)
				}
			}
			test, err := domain.WindowsTestInput(s.role.test)
			if err != nil || (tc.key == "test") != strings.Contains(test, "private 实测") {
				t.Fatal("wrong host test segment")
			}
			want := f.task.Prompt + s.role.localContext + test
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			args := append([]string{"-test.run=^TestWindowsCodexInputDelivery$", "--"}, s.command.Argv[1:]...)
			cmd := exec.CommandContext(ctx, os.Args[0], args...)
			cmd.Env = []string{"LOOPFORGE_TEST_INPUT_RECEIVER=1"}
			cmd.Stdin = s.command.Stdin
			var attrs map[string]any
			turn := newWindowsTurn("", "", func(e domain.TelemetryEvent) {
				if e.Name == "agent.completed" {
					attrs = e.Attributes
				}
			})
			turn.role = s.role
			if err := turn.bindInput(cmd); err != nil || turn.input.sent {
				t.Fatal("input rejected or marked sent before start", err)
			}
			output, err := runCommand(cmd, nil)
			instructions := "developer_instructions=" + strconv.Quote(f.c.role.Instructions(f.task))
			received := WorkspaceContentSHA(want) + " " + WorkspaceContentSHA(instructions) + "\n"
			if err != nil || !turn.input.sent || !strings.HasPrefix(output, received) {
				t.Fatal("receiver did not get the checked stdin and argv", err)
			}
			turn.completed()
			for key, text := range map[string]string{
				"instructions": f.c.role.Instructions(f.task), "prompt": f.task.Prompt, "localContext": s.role.localContext,
				"testInput": test, "stdin": want,
			} {
				if attrs[key+"Bytes"] != len(text) || attrs[key+"SHA256"] != WorkspaceContentSHA(text) {
					t.Fatalf("wrong %s receipt", key)
				}
			}
			raw, err := json.Marshal(attrs)
			if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "servicePath") ||
				strings.Contains(string(raw), "goal") || strings.Contains(string(raw), "本次宿主") {
				t.Fatal("exposed raw input")
			}
		})
	}
}

type windowsShortPipe struct{}

func (windowsShortPipe) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestWindowsCodexInputRejections(t *testing.T) {
	s := preparedWindowsRole(t, newCheckoutFixture(t, "test", "test-report", checkoutBase))
	base := s.role.prompt + s.role.localContext
	args := s.command.Argv
	if err := (&windowsTurn{role: s.role}).bindInput(&exec.Cmd{Args: args, Stdin: strings.NewReader(base)}); !errors.Is(err, errWindowsTest) {
		t.Fatal("missing host result accepted")
	}
	if err := s.appendRoleTest(&domain.WindowsTestExecution{Stdout: "private result"}); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(s.command.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	instruction := "developer_instructions=" + strconv.Quote(s.role.instructions)
	i := slices.Index(args, instruction)
	if i < 1 {
		t.Fatal("missing developer instructions")
	}
	for name, altered := range map[string][]string{
		"changed":    slices.Replace(slices.Clone(args), i, i+1, instruction+"x"),
		"missing":    slices.Delete(slices.Clone(args), i-1, i+1),
		"detached":   slices.Delete(slices.Clone(args), i-1, i),
		"duplicate":  slices.Insert(slices.Clone(args), i-1, "-c", instruction),
		"override":   slices.Insert(slices.Clone(args), len(args)-1, "--config="+instruction),
		"positional": args[:len(args)-1],
	} {
		if err := (&windowsTurn{role: s.role}).bindInput(&exec.Cmd{Args: altered, Stdin: strings.NewReader(body)}); !errors.Is(err, errWindowsMaterial) {
			t.Fatalf("%s instructions accepted", name)
		}
	}
	for name, input := range map[string]io.Reader{
		"nil": nil, "consumed": s.command.Stdin, "no-report": strings.NewReader(base),
		"prompt": strings.NewReader("!" + body[1:]), "context": strings.NewReader(strings.Replace(body, "servicePath", "unknownPath", 1)),
		"report": strings.NewReader(strings.Replace(body, "private result", "changed result", 1)),
		"short":  strings.NewReader(body[:len(body)-1]), "extra": strings.NewReader(body + "!"),
		"failed": io.MultiReader(strings.NewReader(body), iotest.ErrReader(io.ErrUnexpectedEOF)),
	} {
		if err := (&windowsTurn{role: s.role}).bindInput(&exec.Cmd{Args: args, Stdin: input}); !errors.Is(err, errWindowsMaterial) {
			t.Fatalf("%s stdin accepted", name)
		}
	}
	cmd := &exec.Cmd{Args: args, Stdin: strings.NewReader(body)}
	turn := &windowsTurn{role: s.role}
	if err := turn.bindInput(cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(windowsShortPipe{}, cmd.Stdin); !errors.Is(err, io.ErrShortWrite) || turn.input.sent {
		t.Fatal("short write certified")
	}
	p02 := &exec.Cmd{Stdin: strings.NewReader("single")}
	if err := (&windowsTurn{}).bindInput(p02); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(p02.Stdin); err != nil || string(got) != "single" {
		t.Fatal("changed P02 input")
	}
}

func TestWindowsCodexInputFailureReceipt(t *testing.T) {
	for _, sent := range []bool{false, true} {
		for _, err := range []error{errWindowsRead, context.Canceled, errWindowsUsage} {
			var got domain.TelemetryEvent
			turn := newWindowsTurn("", "", func(e domain.TelemetryEvent) { got = e })
			turn.role = &windowsRoleTurn{tools: map[string]string{}}
			if e := turn.roleCommand("item.started", "read", "read command", "in_progress", nil, nil); e != nil {
				t.Fatal(e)
			}
			turn.input = &windowsRoleInput{receipt: map[string]any{"stdinBytes": 20}, sent: sent}
			turn.emitFailure(err)
			if got.Name != "model.error" || got.Attributes["commandStarted"] != true || (got.Attributes["stdinBytes"] == 20) != sent {
				t.Fatal("wrong input receipt on failure", err, sent)
			}
		}
	}
}
