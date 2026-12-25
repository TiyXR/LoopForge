package domain

import (
	"encoding/hex"
	"strings"
)

// One receipt is private to a single task's trace. Only the owner can
// reproduce local paths. The server can independently check both public
// segments, their lengths, and the requested material's exact content.
type windowsInputReceipt struct {
	InstructionsSHA256, PromptSHA256, LocalContextSHA256, TestInputSHA256, StdinSHA256 string
	InstructionsBytes, PromptBytes, LocalContextBytes, TestInputBytes, StdinBytes      int
}

type windowsCommandReceipt struct {
	CommandSHA256, CallSHA256, OutputSHA256 string
	ExitCode                                *int
	OutputBytes                             int
	ReadPathSHA256, ReadSHA256              string
	ReadStartLine, ReadEndLine, ReadBytes   int
}

func windowsSHA256(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (v windowsInputReceipt) valid(t RunnerTask) bool {
	inv := t.Invocation
	instructions := inv.WindowsRole.Instructions(t)
	var result *WindowsTestExecution
	if inv.WindowsRole.Key == "test" {
		if t.Outputs == nil || t.Outputs.WindowsTest == nil {
			return false
		}
		result = t.Outputs.WindowsTest
	}
	last, err := WindowsTestInput(result)
	return err == nil && v.InstructionsBytes == len(instructions) && v.InstructionsSHA256 == windowsDigest(instructions) &&
		v.PromptBytes == len(t.Prompt) && v.PromptSHA256 == windowsDigest(t.Prompt) &&
		v.LocalContextBytes > 0 && windowsSHA256(v.LocalContextSHA256) && v.LocalContextSHA256 != windowsDigest("") &&
		v.TestInputBytes == len(last) && v.TestInputSHA256 == windowsDigest(last) &&
		v.StdinBytes > 0 && v.StdinBytes == len(t.Prompt)+v.LocalContextBytes+len(last) &&
		windowsSHA256(v.StdinSHA256) && v.StdinSHA256 != windowsDigest("") && v.StdinSHA256 != v.PromptSHA256
}

type windowsReadTrace struct {
	expected *WindowsFocusRead
	seen     map[string]bool
	matched  bool
}

func (t *windowsReadTrace) observe(c windowsCommandReceipt) bool {
	if !windowsSHA256(c.CallSHA256) || t.seen[c.CallSHA256] || !windowsSHA256(c.CommandSHA256) || !windowsSHA256(c.OutputSHA256) || c.ExitCode == nil || c.OutputBytes < 0 ||
		(c.OutputBytes == 0) != (c.OutputSHA256 == windowsDigest("")) {
		return false
	}
	if t.seen == nil {
		t.seen = make(map[string]bool)
	}
	t.seen[c.CallSHA256] = true
	if c.ReadPathSHA256 == "" && c.ReadSHA256 == "" && c.ReadStartLine == 0 && c.ReadEndLine == 0 && c.ReadBytes == 0 {
		return true
	}
	r := t.expected
	if r == nil || *c.ExitCode != 0 || c.ReadPathSHA256 != windowsDigest(r.Path) || c.ReadSHA256 != r.SHA256 || c.ReadSHA256 == windowsDigest("") ||
		c.ReadStartLine != r.StartLine || c.ReadEndLine != r.EndLine || c.ReadBytes <= 0 || c.OutputBytes < c.ReadBytes {
		return false
	}
	t.matched = true
	return true
}
