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
	got, fail, err := Bind(ctx, r, want)
	if fail != nil || err != nil {
		return deref(fail), err
	}
	tmp, cleanup, err := privateTemp()
	if err != nil {
		return RunResult{}, err
	}
	defer cleanup()
	rr, err := planAndClassify(ctx, r, filepath.Join(tmp, "verify.tfplan"))
	rr.Backend = &got
	return rr, err
}

// Bind runs init and checks the directory is bound to want. A non-nil
// RunResult is the failure to record; nothing may plan or apply after it.
func Bind(ctx context.Context, r engine.Runner, want engine.Backend) (engine.Backend, *RunResult, error) {
	if err := r.Init(ctx); err != nil {
		rr, err := engineFailure(err)
		return engine.Backend{}, &rr, err
	}
	got, err := r.Backend()
	if err != nil {
		return engine.Backend{}, &RunResult{Outcome: OutcomeFailed, Reason: "backend binding could not be read after init"}, nil
	}
	if got != want {
		return got, &RunResult{Outcome: OutcomeFailed, Backend: &got,
			Reason: fmt.Sprintf("bound to backend %s, manifest target is %s", got, want)}, nil
	}
	return got, nil, nil
}

func planAndClassify(ctx context.Context, r engine.Runner, planFile string) (RunResult, error) {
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

// ApplyResult is the outcome of ApplyImports. Reason is safe to persist.
type ApplyResult struct {
	// Before classifies the plan that was (or would have been) applied.
	Before Result `json:"before"`
	// After classifies the re-plan after applying; nil if nothing was applied.
	After   *Result `json:"after,omitempty"`
	Applied bool    `json:"applied"`
	// Done: the workspace ends with a clean plan against the target.
	Done      bool          `json:"done"`
	Reason    string        `json:"reason"`
	EngineErr *engine.Error `json:"-"`
}

// ApplyImports is the only caller of Applier.Apply (ADR-0004 invariant 2).
// On a directory already bound to the target (Bind), it plans to a private
// file, classifies that file, and applies that same file only when it is
// import-only. Nothing re-plans between classify and apply, and the engine
// rejects the file if the state changed since. It then re-plans and
// requires clean: an import that applied but left a diff is not done.
// A clean first plan means the imports are already in state: done, nothing
// applied.
func ApplyImports(ctx context.Context, r engine.Applier) (ApplyResult, error) {
	tmp, cleanup, err := privateTemp()
	if err != nil {
		return ApplyResult{}, err
	}
	defer cleanup()
	planFile := filepath.Join(tmp, "imports.tfplan")

	before, err := planAndClassify(ctx, r, planFile)
	if err != nil {
		return ApplyResult{}, err
	}
	res := ApplyResult{Before: before.Result, EngineErr: before.EngineErr}
	switch {
	case before.EngineErr != nil || before.Result.Classification == "":
		res.Reason = before.Reason
		return res, nil
	case before.Result.Classification == Clean:
		res.Done, res.Reason = true, "no imports pending: plan is clean"
		return res, nil
	case before.Result.Classification != ImportOnly:
		res.Reason = fmt.Sprintf("plan is %s (%d blocking), so nothing was applied", before.Result.Classification, len(before.Result.Blocking))
		return res, nil
	}

	if err := r.Apply(ctx, planFile); err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) {
			res.EngineErr, res.Reason = ee, ee.Error()+"; state may hold some of the imports, re-run to see"
			return res, nil
		}
		return res, fmt.Errorf("apply: %w", err)
	}
	res.Applied = true

	after, err := planAndClassify(ctx, r, filepath.Join(tmp, "after.tfplan"))
	if err != nil {
		return res, err
	}
	res.After, res.EngineErr = &after.Result, after.EngineErr
	switch {
	case after.EngineErr != nil || after.Result.Classification == "":
		res.Reason = "imports applied; the re-plan failed: " + after.Reason
	case after.Result.Classification != Clean:
		res.Reason = fmt.Sprintf("imports applied, but the re-plan is %s", after.Result.Classification)
	default:
		res.Done, res.Reason = true, fmt.Sprintf("%d imports applied; re-plan is clean", len(before.Result.Imports))
	}
	return res, nil
}

func privateTemp() (string, func(), error) {
	tmp, err := os.MkdirTemp("", "groundstate-plan-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(tmp) }
	if err := os.Chmod(tmp, 0o700); err != nil {
		cleanup()
		return "", nil, err
	}
	return tmp, cleanup, nil
}

func deref(r *RunResult) RunResult {
	if r == nil {
		return RunResult{}
	}
	return *r
}

func engineFailure(err error) (RunResult, error) {
	var ee *engine.Error
	if errors.As(err, &ee) {
		return RunResult{Outcome: OutcomeFailed, Reason: ee.Error(), EngineErr: ee}, nil
	}
	return RunResult{}, fmt.Errorf("verify: %w", err)
}
