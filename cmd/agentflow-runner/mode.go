package main

import (
	"flag"

	"agentflow/internal/runner"
)

type modeFlags struct{ direct, terminalOnly bool }

func registerModeFlags(fs *flag.FlagSet) *modeFlags {
	m := new(modeFlags)
	fs.BoolVar(&m.direct, "direct", false, "Allow explicitly bound Windows runs without sandbox isolation")
	fs.BoolVar(&m.terminalOnly, "terminal-only", false, "Only accept Windows direct script tasks; disable AI CLI discovery (requires -direct)")
	return m
}

func (m *modeFlags) apply(cfg *runner.Config) error {
	cfg.Direct, cfg.TerminalOnly = m.direct, m.terminalOnly
	return cfg.ValidateMode()
}
