package manifest

import "fmt"

type Strategy string

const (
	StrategyMove        Strategy = "move"
	StrategyReconstruct Strategy = "reconstruct"
	StrategyDefer       Strategy = "defer"
)

type Phase string

const (
	PhaseDiscovered    Phase = "discovered"
	PhasePlanned       Phase = "planned"
	PhaseTargeted      Phase = "targeted"
	PhaseMoved         Phase = "moved"
	PhaseReconstructed Phase = "reconstructed"
	PhaseRewritten     Phase = "rewritten"
	PhaseVerified      Phase = "verified"
	PhaseFailed        Phase = "failed"
	PhaseBlocked       Phase = "blocked"
)

// Sequence returns the forward phase sequence for a strategy (spec §3.1).
func Sequence(s Strategy) ([]Phase, bool) {
	switch s {
	case StrategyMove:
		return []Phase{PhaseDiscovered, PhasePlanned, PhaseTargeted, PhaseMoved, PhaseRewritten, PhaseVerified}, true
	case StrategyReconstruct:
		return []Phase{PhaseDiscovered, PhasePlanned, PhaseTargeted, PhaseReconstructed, PhaseRewritten, PhaseVerified}, true
	case StrategyDefer:
		return []Phase{PhaseDiscovered, PhasePlanned}, true
	}
	return nil, false
}

func indexOf(seq []Phase, p Phase) int {
	for i, x := range seq {
		if x == p {
			return i
		}
	}
	return -1
}

// IsTerminalError reports whether p is failed or blocked.
func (p Phase) IsTerminalError() bool { return p == PhaseFailed || p == PhaseBlocked }

// CheckTransition reports whether a workspace may move from st to the phase
// `to`. The rules (spec §3.1):
//
//   - forward one step along the strategy's sequence, or stay put (an
//     idempotent re-run, ADR-0003);
//   - any sequence phase may go to failed or blocked;
//   - from failed/blocked, a retry may re-enter LastGoodPhase or the phase
//     after it — never skip ahead;
//   - verified may regress to failed (a later verify found drift).
//
// Strategy changes are not transitions: `plan --strategy` resets the status
// to discovered and plans again (internal/cli/plan.go, spec §4.7).
func CheckTransition(s Strategy, st Status, to Phase) error {
	seq, ok := Sequence(s)
	if !ok {
		return fmt.Errorf("unknown strategy %q", s)
	}
	from := st.Phase

	if to.IsTerminalError() {
		if indexOf(seq, from) < 0 && !from.IsTerminalError() {
			return fmt.Errorf("phase %q is not valid for strategy %q", from, s)
		}
		return nil
	}

	ti := indexOf(seq, to)
	if ti < 0 {
		return fmt.Errorf("phase %q is not valid for strategy %q", to, s)
	}

	if from.IsTerminalError() {
		gi := indexOf(seq, st.LastGoodPhase)
		if gi < 0 {
			return fmt.Errorf("status is %q without a valid lastGoodPhase", from)
		}
		if ti == gi || ti == gi+1 {
			return nil
		}
		return fmt.Errorf("retry from %q may resume at %q or the next phase, not %q", from, st.LastGoodPhase, to)
	}

	fi := indexOf(seq, from)
	if fi < 0 {
		return fmt.Errorf("phase %q is not valid for strategy %q", from, s)
	}
	if ti == fi || ti == fi+1 {
		return nil
	}
	return fmt.Errorf("cannot move from %q to %q under strategy %q", from, to, s)
}
