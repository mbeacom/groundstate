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
	// Backend is what the directory was bound to after init, if init ran.
	Backend *engine.Backend
}

// Run executes init → backend check → plan → show -json → Classify for one
// workspace. want is the manifest's target backend: if init bound the
// directory to anything else (an unrewritten cloud {} block, the implicit
// local backend, another account, container or key) the workspace fails
// without planning, because a clean plan against the wrong state proves
// nothing (ADR-0004 invariant 3).
//
// The plan file is written to a private temporary directory outside the
// workspace and removed afterwards: plan files can contain secrets
// (`.gitignore`, SECURITY.md).
func Run(ctx context.Context, r engine.Runner, want engine.Backend) (RunResult, error) {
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
	got, err := r.Backend()
	if err != nil {
		return RunResult{Outcome: OutcomeFailed, Reason: "backend binding could not be read after init"}, nil
	}
	if got != want {
		return RunResult{Outcome: OutcomeFailed, Backend: &got,
			Reason: fmt.Sprintf("bound to backend %s, manifest target is %s", got, want)}, nil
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
	return RunResult{Result: res, Outcome: o, Reason: reason, Backend: &got}, nil
}

func engineFailure(err error) (RunResult, error) {
	var ee *engine.Error
	if errors.As(err, &ee) {
		return RunResult{Outcome: OutcomeFailed, Reason: ee.Error(), EngineErr: ee}, nil
	}
	return RunResult{}, fmt.Errorf("verify: %w", err)
}
