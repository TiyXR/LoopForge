package main

import (
	"flag"
	"runtime"
	"testing"

	"agentflow/internal/runner"
)

func TestWindowsDirectFlags(t *testing.T) {
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	m := registerModeFlags(fs)
	cfg := runner.Config{}
	if m.apply(&cfg) != nil || cfg.Direct || cfg.TerminalOnly {
		t.Fatal("changed defaults")
	}
	if err := fs.Parse([]string{"-terminal-only"}); err != nil || m.apply(&cfg) == nil {
		t.Fatal("terminal-only without direct")
	}
	if err := fs.Parse([]string{"-direct", "-terminal-only"}); err != nil {
		t.Fatal(err)
	}
	if err := m.apply(&cfg); (err == nil) != (runtime.GOOS == "windows") || !cfg.Direct || !cfg.TerminalOnly {
		t.Fatal(err)
	}
}
