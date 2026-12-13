package manifest

import "testing"

func TestCheckTransition(t *testing.T) {
	tests := []struct {
		name string
		s    Strategy
		st   Status
		to   Phase
		ok   bool
	}{
		{"move forward one", StrategyMove, Status{Phase: PhaseTargeted}, PhaseMoved, true},
		{"idempotent re-run", StrategyMove, Status{Phase: PhaseMoved}, PhaseMoved, true},
		{"cannot skip", StrategyMove, Status{Phase: PhaseTargeted}, PhaseVerified, false},
		{"cannot go back", StrategyMove, Status{Phase: PhaseRewritten}, PhaseMoved, false},
		{"move has no reconstructed", StrategyMove, Status{Phase: PhaseTargeted}, PhaseReconstructed, false},
		{"reconstruct has no moved", StrategyReconstruct, Status{Phase: PhaseTargeted}, PhaseMoved, false},
		{"reconstruct forward", StrategyReconstruct, Status{Phase: PhaseTargeted}, PhaseReconstructed, true},
		{"any phase can fail", StrategyMove, Status{Phase: PhasePlanned}, PhaseFailed, true},
		{"verified can regress to failed", StrategyMove, Status{Phase: PhaseVerified}, PhaseFailed, true},
		{"retry at last good", StrategyMove, Status{Phase: PhaseFailed, LastGoodPhase: PhaseTargeted}, PhaseTargeted, true},
		{"retry next after last good", StrategyMove, Status{Phase: PhaseBlocked, LastGoodPhase: PhaseTargeted}, PhaseMoved, true},
		{"retry cannot skip", StrategyMove, Status{Phase: PhaseFailed, LastGoodPhase: PhaseTargeted}, PhaseVerified, false},
		{"retry needs last good", StrategyMove, Status{Phase: PhaseFailed}, PhaseMoved, false},
		{"defer stops at planned", StrategyDefer, Status{Phase: PhasePlanned}, PhaseTargeted, false},
		{"unknown strategy", Strategy("yolo"), Status{Phase: PhasePlanned}, PhaseTargeted, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckTransition(tt.s, tt.st, tt.to)
			if (err == nil) != tt.ok {
				t.Fatalf("CheckTransition(%s, %+v, %s) err = %v, want ok=%v", tt.s, tt.st, tt.to, err, tt.ok)
			}
		})
	}
}
