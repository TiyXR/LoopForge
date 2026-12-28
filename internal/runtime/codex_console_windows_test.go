package runtime

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestLocalCodexConsoleFlags(t *testing.T) {
	sb := &localSandbox{workspace: t.TempDir()}
	for _, tc := range []struct {
		provider   string
		owned      bool
		newConsole bool
		want       uint32
	}{
		{"codex", true, false, windows.CREATE_NO_WINDOW},
		{"codex", false, false, 0},
		{"codex", true, true, windows.CREATE_NEW_CONSOLE},
		{"script", true, true, windows.CREATE_NEW_CONSOLE},
		{"script", true, false, 0},
	} {
		cmd, err := sb.command(t.Context(), CommandSpec{
			Provider: tc.provider, Argv: []string{"fixture.exe"}, OwnProcessGroup: tc.owned, WindowsNewConsole: tc.newConsole,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var flags uint32
		if cmd.SysProcAttr != nil {
			flags = cmd.SysProcAttr.CreationFlags
		}
		if flags != tc.want {
			t.Errorf("%s owned=%t newConsole=%t flags=%#x, want %#x", tc.provider, tc.owned, tc.newConsole, flags, tc.want)
		}
	}
}
