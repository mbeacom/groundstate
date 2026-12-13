package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mbeacom/groundstate/internal/engine"
)

// Pusher is what Move needs from an engine bound to the target backend.
type Pusher interface {
	Init(ctx context.Context) error
	Backend() (engine.Backend, error)
	StatePull(ctx context.Context) ([]byte, error)
	StatePush(ctx context.Context, path string) error
}

// Outcome is the result of one move.
type Outcome string

const (
	OutcomeMoved   Outcome = "moved"
	OutcomeFailed  Outcome = "failed"
	OutcomeBlocked Outcome = "blocked"
)

// MoveResult is value-free: snapshots, never state content (invariant 4).
type MoveResult struct {
	Outcome Outcome `json:"outcome"`
	// Reason is safe to persist: it never contains engine output or state.
	Reason       string          `json:"reason,omitempty"`
	Decision     *Decision       `json:"decision,omitempty"`
	Source       *Snapshot       `json:"source,omitempty"`
	TargetBefore *Snapshot       `json:"targetBefore,omitempty"`
	TargetAfter  *Snapshot       `json:"targetAfter,omitempty"`
	Backend      *engine.Backend `json:"backend,omitempty"`
	Pushed       bool            `json:"pushed"`
	// EngineErr is the failed engine step. Its Detail must not be persisted.
	EngineErr *engine.Error `json:"-"`
}

// MoveInput is everything Move needs.
type MoveInput struct {
	Source []byte
	// Want is the manifest's target backend; init must bind exactly to it.
	Want          engine.Backend
	EngineVersion string
}

// Move pushes Source to the target backend if, and only if, Decide says
// push (spec §4.2, ADR-0004 invariant 5). --force is not supported yet: the
// spec requires recording the target blob's version ID first, so every
// forceable refusal ends blocked.
//
// Order: inspect source → init → backend check → pull target → Decide →
// push (from a private temp file) → re-pull and check lineage, serial ≥
// source, and payload hash.
func Move(ctx context.Context, p Pusher, in MoveInput) (MoveResult, error) {
	src, err := Inspect(in.Source)
	if errors.Is(err, ErrEncrypted) {
		return MoveResult{Outcome: OutcomeBlocked, Reason: "source " + ErrEncrypted.Error()}, nil
	}
	if err != nil {
		return MoveResult{Outcome: OutcomeBlocked, Reason: "source is not a usable state file"}, nil
	}
	res := MoveResult{Source: &src}

	if err := p.Init(ctx); err != nil {
		return engineFailure(res, err)
	}
	got, err := p.Backend()
	if err != nil {
		res.Outcome, res.Reason = OutcomeFailed, "backend binding could not be read after init"
		return res, nil
	}
	res.Backend = &got
	if got != in.Want {
		res.Outcome, res.Reason = OutcomeFailed, fmt.Sprintf("bound to backend %s, manifest target is %s", got, in.Want)
		return res, nil
	}

	before, err := pullSnapshot(ctx, p)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) {
			return engineFailure(res, err)
		}
		res.Outcome, res.Reason = OutcomeBlocked, "target key holds something that is not usable state"
		return res, nil
	}
	res.TargetBefore = before

	d := Decide(Input{Source: src, Target: before, EngineVersion: in.EngineVersion})
	res.Decision = &d
	switch d.Action {
	case ActionNoop:
		res.Outcome, res.Reason = OutcomeMoved, d.Reason
		return res, nil
	case ActionRefuse:
		res.Outcome, res.Reason = OutcomeBlocked, d.Reason
		return res, nil
	case ActionPush:
		if d.Forced {
			// Unreachable while Force is never set; kept so a future caller
			// that sets it cannot push without the restore-point step.
			res.Outcome, res.Reason = OutcomeBlocked, "forced push requires a recorded blob version; not supported yet"
			return res, nil
		}
	default:
		res.Outcome, res.Reason = OutcomeFailed, "unknown decision"
		return res, nil
	}

	if err := push(ctx, p, in.Source); err != nil {
		return engineFailure(res, err)
	}
	res.Pushed = true

	after, err := pullSnapshot(ctx, p)
	if err != nil || after == nil {
		res.Outcome, res.Reason = OutcomeFailed, "pushed, but the target could not be read back"
		return res, nil
	}
	res.TargetAfter = after
	switch {
	case after.Lineage != src.Lineage:
		res.Outcome, res.Reason = OutcomeFailed, "post-push check: lineage differs from source"
	case after.Serial < src.Serial:
		res.Outcome, res.Reason = OutcomeFailed, "post-push check: serial is lower than source"
	case after.PayloadHash != src.PayloadHash:
		res.Outcome, res.Reason = OutcomeFailed, "post-push check: content differs from source"
	default:
		res.Outcome, res.Reason = OutcomeMoved, d.Reason
	}
	return res, nil
}

// pullSnapshot returns nil for an empty key.
func pullSnapshot(ctx context.Context, p Pusher) (*Snapshot, error) {
	raw, err := p.StatePull(ctx)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	s, err := Inspect(raw)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// push writes the source to a private temp file, pushes it, and removes it.
func push(ctx context.Context, p Pusher, raw []byte) error {
	dir, err := os.MkdirTemp("", "groundstate-move-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	f := filepath.Join(dir, "source.tfstate")
	if err := os.WriteFile(f, raw, 0o600); err != nil {
		return err
	}
	return p.StatePush(ctx, f)
}

func engineFailure(res MoveResult, err error) (MoveResult, error) {
	var ee *engine.Error
	if errors.As(err, &ee) {
		res.Outcome, res.Reason, res.EngineErr = OutcomeFailed, ee.Error(), ee
		return res, nil
	}
	return res, fmt.Errorf("move: %w", err)
}
