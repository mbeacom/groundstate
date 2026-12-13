package verify

// Outcome is the per-workspace result a command reports (spec §4.1).
type Outcome string

const (
	OutcomeVerified Outcome = "verified"
	OutcomeFailed   Outcome = "failed"
	OutcomeBlocked  Outcome = "blocked"
)

// CLI exit codes, aggregated over every workspace a command selected (spec §4.1).
const (
	ExitOK        = 0 // every selected workspace verified
	ExitToolError = 1 // groundstate itself failed (usage, unreadable manifest, missing binary)
	ExitFailed    = 2 // at least one workspace failed
	ExitBlocked   = 3 // none failed, at least one blocked
)

// OutcomeFor maps a classification to a workspace outcome and reason.
// import-only is a failure for verify: imports are pending, so the workspace
// has not reached a zero diff yet.
func OutcomeFor(r Result) (Outcome, string) {
	switch r.Classification {
	case Clean:
		return OutcomeVerified, ""
	case ImportOnly:
		return OutcomeFailed, "imports pending; run reconstruct --apply-imports"
	default:
		return OutcomeFailed, "plan has blocking changes"
	}
}

// ExitCode aggregates outcomes. Failed outranks blocked. An empty selection is
// a tool error: a gate that checked nothing must not report success.
func ExitCode(outcomes []Outcome) int {
	if len(outcomes) == 0 {
		return ExitToolError
	}
	failed, blocked := false, false
	for _, o := range outcomes {
		switch o {
		case OutcomeVerified:
		case OutcomeFailed:
			failed = true
		case OutcomeBlocked:
			blocked = true
		default:
			failed = true // unknown outcome fails closed
		}
	}
	switch {
	case failed:
		return ExitFailed
	case blocked:
		return ExitBlocked
	default:
		return ExitOK
	}
}
