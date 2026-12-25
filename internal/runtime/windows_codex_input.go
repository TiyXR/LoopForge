package runtime

import (
	"bytes"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"agentflow/internal/domain"
)

// os/exec copies stdin with io.Copy and can ignore a broken pipe on
// Windows. Count the actual write, not a successful read from our source.
// A complete write proves submission to the CLI pipe, not model attention.
type windowsRoleInput struct {
	*bytes.Reader
	receipt map[string]any
	sent    bool
}

func (in *windowsRoleInput) WriteTo(w io.Writer) (int64, error) {
	n, err := in.Reader.WriteTo(w)
	in.sent = err == nil && n == in.Size()
	return n, err
}

// Check the last assembly point, after the optional host test. Consume
// the original reader once, bound it by the expected length and pass the
// checked bytes unchanged to os/exec. Keep all text out of telemetry.
func (t *windowsTurn) bindInput(cmd *exec.Cmd) error {
	r := t.role
	if r == nil {
		return nil
	}
	if cmd.Stdin == nil || t.input != nil || r.prompt == "" || len(cmd.Args) == 0 || cmd.Args[len(cmd.Args)-1] != "-" ||
		!r.matchesInstructions(cmd.Args) {
		return errWindowsMaterial
	}
	test, err := domain.WindowsTestInput(r.test)
	if err != nil || (r.Key == "test" && r.localContext != "") != (test != "") {
		return errWindowsTest
	}
	start, end := len(r.prompt), len(r.prompt)+len(r.localContext)
	size := end + len(test)
	raw, err := io.ReadAll(io.LimitReader(cmd.Stdin, int64(size)+1))
	if err != nil || len(raw) != size || string(raw[:start]) != r.prompt ||
		string(raw[start:end]) != r.localContext || string(raw[end:]) != test {
		return errWindowsMaterial
	}
	receipt := make(map[string]any)
	for key, text := range map[string]string{
		"instructions": r.instructions, "prompt": r.prompt, "localContext": r.localContext,
		"testInput": test, "stdin": string(raw),
	} {
		receipt[key+"SHA256"] = WorkspaceContentSHA(text)
		receipt[key+"Bytes"] = len(text)
	}
	t.input = &windowsRoleInput{Reader: bytes.NewReader(raw), receipt: receipt}
	cmd.Stdin = t.input
	return nil
}

func (r *windowsRoleTurn) matchesInstructions(args []string) bool {
	found := false
	for i, arg := range args {
		config := strings.TrimPrefix(strings.TrimPrefix(arg, "--config="), "-c")
		key, _, ok := strings.Cut(config, "=")
		if !ok || strings.TrimSpace(key) != "developer_instructions" {
			continue
		}
		if found || i == 0 || args[i-1] != "-c" || arg != "developer_instructions="+strconv.Quote(r.instructions) {
			return false
		}
		found = true
	}
	return found
}
