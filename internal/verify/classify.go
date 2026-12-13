// Package verify implements the zero-diff acceptance gate (spec §4.1).
//
// Classification is decided from plan JSON (`terraform show -json <planfile>`),
// never from `terraform plan -detailed-exitcode`: an import-only plan exits 2,
// exactly like a plan with real changes.
//
// The gate is an allowlist (ADR-0004 invariant 3, spec §4.1): a resource change
// passes only if it is a no-op (with or without an import) or a data-source
// read. Every other action — create, update, delete, replace, forget, and any
// action a future Terraform or OpenTofu release adds — blocks.
package verify

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	tfjson "github.com/hashicorp/terraform-json"
)

// Classification is the workspace-level result of classifying one plan.
type Classification string

const (
	// Clean means no blocking changes and no imports.
	Clean Classification = "clean"
	// ImportOnly means imports are pending and nothing else changes.
	ImportOnly Classification = "import-only"
	// Dirty means at least one blocking change.
	Dirty Classification = "dirty"
)

// Blocking describes one resource change that fails the gate. It deliberately
// carries no attribute values, so it is safe to log and to write to evidence
// (ADR-0004 invariant 4).
type Blocking struct {
	Address string   `json:"address"`
	Actions []string `json:"actions"`
	Reason  string   `json:"reason"`
}

// Result is the outcome of classifying one plan. It holds addresses and action
// names only — never before/after values.
type Result struct {
	Classification Classification `json:"classification"`
	Imports        []string       `json:"imports"`
	Blocking       []Blocking     `json:"blocking"`
	// OutputChanges lists root output names whose value changes. Recorded in
	// evidence; they do not block (spec §4.1).
	OutputChanges []string `json:"outputChanges"`
	// DriftCount is len(resource_drift). Recorded; does not block on its own,
	// because drift that leads to a change appears in resource_changes.
	DriftCount int `json:"driftCount"`
}

// ErrMalformedPlan is returned when plan JSON is structurally unusable. The
// caller must treat it as a gate failure, never as a pass.
var ErrMalformedPlan = errors.New("malformed plan JSON")

// ParsePlan decodes plan JSON. tfjson validates format_version against the
// range it supports and rejects anything outside it.
func ParsePlan(data []byte) (*tfjson.Plan, error) {
	var p tfjson.Plan
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedPlan, err)
	}
	return &p, nil
}

// Classify applies the allowlist to a parsed plan. It fails closed: anything
// it cannot positively recognise as allowed is reported as blocking.
func Classify(p *tfjson.Plan) (Result, error) {
	if p == nil {
		return Result{}, fmt.Errorf("%w: nil plan", ErrMalformedPlan)
	}
	if p.FormatVersion == "" {
		return Result{}, fmt.Errorf("%w: missing format_version", ErrMalformedPlan)
	}

	r := Result{
		Imports:       []string{},
		Blocking:      []Blocking{},
		OutputChanges: []string{},
		DriftCount:    len(p.ResourceDrift),
	}

	// A plan that Terraform itself marks incomplete (-target, or deferred
	// changes) cannot prove a zero diff for the whole workspace.
	if p.Complete != nil && !*p.Complete {
		r.Blocking = append(r.Blocking, Blocking{Address: "(plan)", Reason: "plan is incomplete (-target or deferred changes)"})
	}
	for _, d := range p.DeferredChanges {
		addr := "(deferred)"
		if d != nil && d.ResourceChange != nil {
			addr = d.ResourceChange.Address
		}
		r.Blocking = append(r.Blocking, Blocking{Address: addr, Reason: "change deferred"})
	}

	for i, rc := range p.ResourceChanges {
		if rc == nil || rc.Change == nil {
			return Result{}, fmt.Errorf("%w: resource_changes[%d] has no change", ErrMalformedPlan, i)
		}
		acts := rc.Change.Actions
		names := actionNames(acts)
		importing := rc.Change.Importing != nil

		switch {
		case acts.NoOp() && importing:
			r.Imports = append(r.Imports, rc.Address)
		case acts.NoOp():
			// unchanged
		case acts.Read() && rc.Mode == tfjson.DataResourceMode && !importing:
			// data-source read: allowed
		case importing:
			r.Blocking = append(r.Blocking, Blocking{Address: rc.Address, Actions: names, Reason: "import with changes"})
		default:
			r.Blocking = append(r.Blocking, Blocking{Address: rc.Address, Actions: names, Reason: "not in allowlist"})
		}
	}

	for name, c := range p.OutputChanges {
		if c != nil && !c.Actions.NoOp() {
			r.OutputChanges = append(r.OutputChanges, name)
		}
	}
	sort.Strings(r.OutputChanges)

	switch {
	case len(r.Blocking) > 0:
		r.Classification = Dirty
	case len(r.Imports) > 0:
		r.Classification = ImportOnly
	default:
		r.Classification = Clean
	}
	return r, nil
}

func actionNames(a tfjson.Actions) []string {
	out := make([]string, len(a))
	for i, x := range a {
		out[i] = string(x)
	}
	return out
}
