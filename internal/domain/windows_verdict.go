package domain

import (
	"encoding/json"
	"slices"
)

type windowsVerdict struct {
	windowsStatement
	CandidateSHA        string
	ConfigurationDigest json.RawMessage
}

func (v windowsVerdict) matchesCandidate(b WindowsDesignBrief, t RunnerTask) bool {
	if !v.downstream(b, t) || v.CandidateSHA != t.Invocation.WindowsCandidateSHA || !windowsGitSHA(v.CandidateSHA) {
		return false
	}
	if b.Configuration == "" {
		return string(v.ConfigurationDigest) == "null"
	}
	var hash string
	return json.Unmarshal(v.ConfigurationDigest, &hash) == nil && hash == windowsDigest(b.Configuration)
}

func checkWindowsReview(b WindowsDesignBrief, t RunnerTask, raw string) error {
	var result struct {
		windowsVerdict
		Verdict             string
		Evidence, Unrelated []string
		Blockers            []json.RawMessage
	}
	if !decodeWindowsReport(raw, &result) || !result.matchesCandidate(b, t) || result.Role != "review" || result.Verdict != "PASS" ||
		!uniqueList(result.Evidence) || len(result.Evidence) == 0 || !uniqueList(result.Unrelated) || result.Blockers == nil || len(result.Blockers) != 0 {
		return errWindowsReview
	}
	return nil
}

// The independent command is authoritative. A passing model report cannot
// turn an absent, non-zero, incomplete or different test into success.
func checkWindowsTest(b WindowsDesignBrief, t RunnerTask, raw string) error {
	var result struct {
		windowsVerdict
		Cases []struct {
			windowsTestCase
			CommandOrJob   string
			ExitCode       *int
			Counterexample json.RawMessage
		}
	}
	if t.Outputs == nil || t.Outputs.WindowsTest == nil || !decodeWindowsReport(raw, &result) ||
		!result.matchesCandidate(b, t) || result.Role != "test" {
		return errWindowsTest
	}
	ran := t.Outputs.WindowsTest
	config := ""
	if b.Configuration != "" {
		config = windowsDigest(b.Configuration)
	}
	if ran.TaskID != t.ID || ran.CandidateSHA != t.Invocation.WindowsCandidateSHA || ran.ConfigurationDigest != config {
		return errWindowsTest
	}
	cases, err := ran.passedCases(b.AcceptanceIDs)
	if err != nil || len(cases) != len(result.Cases) {
		return errWindowsTest
	}
	var seen []string
	for _, c := range result.Cases {
		if c.ExitCode == nil || *c.ExitCode != *ran.ExitCode || c.CommandOrJob != ran.Command ||
			string(c.Counterexample) != "null" || !slices.Contains(cases, c.windowsTestCase) {
			return errWindowsTest
		}
		seen = append(seen, c.AcceptanceID)
	}
	if !sameWindowsSet(seen, b.AcceptanceIDs) {
		return errWindowsTest
	}
	return nil
}
