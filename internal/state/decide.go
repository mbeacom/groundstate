package state

import (
	"fmt"

	version "github.com/hashicorp/go-version"
)

// Action is what `move` will do.
type Action string

const (
	// ActionPush means push the source over the target.
	ActionPush Action = "push"
	// ActionNoop means the target already holds this state (idempotent re-run).
	ActionNoop Action = "noop"
	// ActionRefuse means stop; the workspace becomes blocked.
	ActionRefuse Action = "refuse"
)

// Decision is the outcome of Decide.
type Decision struct {
	Action Action `json:"action"`
	// Forced is true when the push only happens because of --force. The
	// caller must record the target's current blob version ID first and
	// write the override to evidence (spec §4.2).
	Forced bool   `json:"forced"`
	Reason string `json:"reason"`
	// ForceWouldAllow is true for refusals that --force could override. It
	// lets the CLI explain the escape hatch without the caller re-deriving it.
	ForceWouldAllow bool `json:"forceWouldAllow"`
}

// Input is everything Decide needs.
type Input struct {
	Source Snapshot
	// Target is nil when the target key holds no state.
	Target *Snapshot
	// EngineVersion is the pinned engine version that will run the push
	// (manifest engine.version, ADR-0006).
	EngineVersion string
	Force         bool
}

// Decide applies the spec §4.2 decision table. Order matters: pre-checks,
// then idempotency (payload equality, ignoring serial), then serial/lineage.
func Decide(in Input) Decision {
	src := in.Source

	// Pre-checks. --force never overrides these.
	if src.FormatVersion != SupportedFormatVersion {
		return refuse(false, fmt.Sprintf("source state format version %d is not supported (want %d)", src.FormatVersion, SupportedFormatVersion))
	}
	if err := checkEngineVersion(src.TerraformVersion, in.EngineVersion); err != nil {
		return refuse(false, err.Error())
	}

	tgt := in.Target
	if tgt == nil {
		return Decision{Action: ActionPush, Reason: "target is empty"}
	}
	if tgt.FormatVersion != SupportedFormatVersion {
		return refuse(false, fmt.Sprintf("target state format version %d is not supported", tgt.FormatVersion))
	}
	// An empty target (no resources, no outputs) with a foreign lineage is
	// what azurerm creates on first init; it holds nothing to lose, so push.
	// A same-lineage empty target is part of this workspace's own history
	// and goes through the normal serial rows (invariant 5 unchanged).
	if tgt.Empty && tgt.Lineage != src.Lineage {
		return Decision{Action: ActionPush, Reason: "target holds an empty state with a fresh lineage"}
	}

	if tgt.Lineage != src.Lineage {
		return forceable(in.Force, fmt.Sprintf("target lineage %s differs from source lineage %s", tgt.Lineage, src.Lineage))
	}

	// Same lineage. Idempotency first: an identical payload means the move
	// already happened, even if the backend bumped the serial.
	if tgt.PayloadHash == src.PayloadHash {
		return Decision{Action: ActionNoop, Reason: "target already holds this state"}
	}

	switch {
	case src.Serial > tgt.Serial:
		return Decision{Action: ActionPush, Reason: fmt.Sprintf("source serial %d is newer than target serial %d", src.Serial, tgt.Serial)}
	case src.Serial == tgt.Serial:
		// Two different states claim the same serial: someone wrote the
		// target independently. --force must not paper over this.
		return refuse(false, fmt.Sprintf("target has the same serial %d but different content", tgt.Serial))
	default:
		return forceable(in.Force, fmt.Sprintf("target serial %d is newer than source serial %d", tgt.Serial, src.Serial))
	}
}

func refuse(forceWouldAllow bool, reason string) Decision {
	return Decision{Action: ActionRefuse, Reason: reason, ForceWouldAllow: forceWouldAllow}
}

func forceable(force bool, reason string) Decision {
	if force {
		return Decision{Action: ActionPush, Forced: true, Reason: reason + " (overridden by --force)"}
	}
	return refuse(true, reason)
}

// CheckEngineVersion reports whether a state written by stateVersion can be
// read by engineVersion (spec §4.2 precheck).
func CheckEngineVersion(stateVersion, engineVersion string) error {
	return checkEngineVersion(stateVersion, engineVersion)
}

// checkEngineVersion requires the state's writer version to be <= the engine
// that will read it. An empty state version is accepted (very old or
// hand-built states); a non-empty one must parse.
func checkEngineVersion(stateVersion, engineVersion string) error {
	ev, err := version.NewVersion(engineVersion)
	if err != nil {
		return fmt.Errorf("engine version %q is not a valid version", engineVersion)
	}
	if stateVersion == "" {
		return nil
	}
	sv, err := version.NewVersion(stateVersion)
	if err != nil {
		return fmt.Errorf("source terraform_version %q is not a valid version", stateVersion)
	}
	if sv.GreaterThan(ev) {
		return fmt.Errorf("source state was written by %s, newer than the pinned engine %s", sv, ev)
	}
	return nil
}
