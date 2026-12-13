package verify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mbeacom/groundstate/internal/engine"
)

// RunResult is the outcome of running the gate against one workspace.
type RunResult struct {
	Result  Result
	Outcome Outcome
	// Reason is safe to persist: it never contains engine output.
	Reason string
	// EngineErr is the failed engine step, if any. Its Detail may contain
	// engine stderr and must not be persisted (ADR-0004 invariant 4).
	EngineErr *engine.Error
}

// Run executes init → plan → show -json → Classify for one workspace.
//
// The plan file is written to a private temporary directory outside the
// workspace and removed afterwards: plan files can contain secrets
// (`.gitignore`, SECURITY.md).
func Run(ctx context.Context, r engine.Runner) (RunResult, error) {
	tmp, err := os.MkdirTemp("", "groundstate-verify-*")
	if err != nil {
		return RunResult{}, err
	}
	defer os.RemoveAll(tmp)
	if err := os.Chmod(tmp, 0o700); err != nil {
		return RunResult{}, err
	}
	planFile := filepath.Join(tmp, "verify.tfplan")

	if err := r.Init(ctx); err != nil {
		return engineFailure(err)
	}
	if err := r.Plan(ctx, planFile); err != nil {
		return engineFailure(err)
	}
	p, err := r.ShowPlan(ctx, planFile)
	if err != nil {
		return engineFailure(err)
	}
	res, err := Classify(p)
	if err != nil {
		// Malformed plan JSON fails the workspace; it never passes.
		return RunResult{Outcome: OutcomeFailed, Reason: "plan JSON could not be classified"}, nil
	}
	o, reason := OutcomeFor(res)
	return RunResult{Result: res, Outcome: o, Reason: reason}, nil
}

func engineFailure(err error) (RunResult, error) {
	var ee *engine.Error
	if errors.As(err, &ee) {
		return RunResult{Outcome: OutcomeFailed, Reason: ee.Error(), EngineErr: ee}, nil
	}
	return RunResult{}, fmt.Errorf("verify: %w", err)
}
