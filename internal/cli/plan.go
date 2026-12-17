package cli

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/discover"
	"github.com/mbeacom/groundstate/internal/evidence"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/source/offline"
	"github.com/mbeacom/groundstate/internal/state"
	"github.com/mbeacom/groundstate/internal/verify"
)

// PlanEvidenceSchema versions the plan evidence format.
const PlanEvidenceSchema = "groundstate.dev/evidence/plan/v1alpha1"

// PlanEvidence is value-free: the source is reduced to snapshot metadata.
type PlanEvidence struct {
	Schema           string            `json:"schema"`
	Workspace        string            `json:"workspace"`
	GeneratedAt      time.Time         `json:"generatedAt"`
	Groundstate      string            `json:"groundstateVersion"`
	Strategy         manifest.Strategy `json:"strategy"`
	PreviousStrategy manifest.Strategy `json:"previousStrategy,omitempty"`
	Container        string            `json:"container,omitempty"`
	Key              string            `json:"key,omitempty"`
	StateSource      string            `json:"stateSource,omitempty"`
	SourceKind       state.Kind        `json:"sourceKind,omitempty"`
	Source           *state.Snapshot   `json:"source,omitempty"`
	Phase            manifest.Phase    `json:"phase"`
	Reason           string            `json:"reason,omitempty"`
	Notes            []string          `json:"notes"`
}

type planOpts struct {
	workspaces []string
	strategy   string
	dryRun     bool
}

func newPlanCmd(g *globals) *cobra.Command {
	o := &planOpts{}
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Check each workspace's strategy and record it as planned (spec §4.7)",
		Long: "For each discovered workspace, checks what its strategy needs before anything is\n" +
			"targeted: for move, that the stateSource is readable raw state no newer than the\n" +
			"pinned engine; for reconstruct, that scope.resourceGroups is set. It then records\n" +
			"planned, or blocked with the reason. It reads only local files and contacts nothing.\n\n" +
			"--strategy changes one workspace's strategy and resets it to discovered and plans it again; it is the\n" +
			"only way a workspace moves backwards (spec §3.1).\n\n" +
			"Exit codes: 0 all planned, 1 tool error, 3 a workspace blocked.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runPlan(cmd, g, o) },
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.workspaces, "workspace", nil, "workspace to plan (repeatable; default all)")
	f.StringVar(&o.strategy, "strategy", "", "change the strategy of the one selected workspace: move, reconstruct or defer")
	f.BoolVar(&o.dryRun, "dry-run", false, "print what would be recorded and change nothing")
	return cmd
}

type planResult struct {
	Name     string            `json:"name"`
	Strategy manifest.Strategy `json:"strategy"`
	Phase    manifest.Phase    `json:"phase"`
	Skipped  bool              `json:"skipped,omitempty"`
	Reason   string            `json:"reason,omitempty"`
	Notes    []string          `json:"notes"`
	Evidence string            `json:"evidence,omitempty"`
}

func runPlan(cmd *cobra.Command, g *globals, o *planOpts) error {
	if o.strategy != "" && len(o.workspaces) != 1 {
		return toolErr("--strategy changes one workspace: pass exactly one --workspace")
	}
	unlock, err := manifest.Lock(g.manifest)
	if err != nil {
		return toolErr("%w", err)
	}
	defer unlock()
	m, err := manifest.Load(g.manifest)
	if err != nil {
		return toolErr("%w", err)
	}
	root := filepath.Dir(g.manifest)

	sel, err := selectWorkspaces(m, o.workspaces)
	if err != nil {
		return err
	}

	t := now()
	changed := map[string]manifest.Strategy{}
	if o.strategy != "" {
		ws := sel[0]
		to := manifest.Strategy(o.strategy)
		if _, ok := manifest.Sequence(to); !ok {
			return toolErr("--strategy %q: want move, reconstruct or defer", o.strategy)
		}
		if to != ws.Strategy {
			if ws.Status.Phase == manifest.PhaseVerified {
				return toolErr("workspace %q is verified; its strategy can no longer change", ws.Name)
			}
			changed[ws.Name] = ws.Strategy
			ws.Strategy = to
			if to != manifest.StrategyDefer {
				// Fill only what is empty; an operator's container/key stays.
				if ws.Container == "" {
					ws.Container = discover.ContainerName(ws.Name)
				}
				if ws.Key == "" {
					ws.Key = discover.DefaultKey
				}
			}
			ws.Status = manifest.Status{Phase: manifest.PhaseDiscovered, UpdatedAt: t.UTC().Format(time.RFC3339)}
			if err := m.Validate(); err != nil {
				return toolErr("workspace %q: strategy %s: %w", ws.Name, to, err)
			}
		}
	}

	var results []planResult
	var outcomes []verify.Outcome
	for _, ws := range sel {
		r := planResult{Name: ws.Name, Strategy: ws.Strategy, Notes: []string{}}
		if !plannable(ws.Status) {
			r.Phase, r.Skipped = ws.Status.Phase, true
			note := fmt.Sprintf("already %s; plan has nothing to do (use --strategy to start over)", ws.Status.Phase)
			if ws.Status.Phase.IsTerminalError() {
				note = fmt.Sprintf("%s after %s by a later step: re-run that step (or use --strategy to start over)", ws.Status.Phase, ws.Status.LastGoodPhase)
			}
			r.Notes = append(r.Notes, note)
			results = append(results, r)
			continue
		}
		ev := planOne(root, m, ws)
		ev.Schema, ev.Workspace, ev.GeneratedAt, ev.Groundstate = PlanEvidenceSchema, ws.Name, t.UTC(), Version
		if prev, ok := changed[ws.Name]; ok {
			ev.PreviousStrategy = prev
			ev.Notes = append(ev.Notes, fmt.Sprintf("strategy changed from %s; status reset", prev))
		}
		r.Phase, r.Reason, r.Notes = ev.Phase, ev.Reason, ev.Notes
		outcome := verify.OutcomeVerified
		if ev.Phase == manifest.PhaseBlocked {
			outcome = verify.OutcomeBlocked
		}
		outcomes = append(outcomes, outcome)
		if o.dryRun {
			results = append(results, r)
			continue
		}
		rel, err := evidence.Write(root, ws.Name, "plan", t, ev)
		if err != nil {
			return toolErr("workspace %q: write evidence: %w", ws.Name, err)
		}
		if err := ws.Record(ev.Phase, ev.Reason, t); err != nil {
			return toolErr("workspace %q: %w", ws.Name, err)
		}
		if ev.Phase == manifest.PhaseBlocked {
			// A failed re-check revokes planned: the last good phase is
			// discovered, so target cannot step past the block.
			ws.Status.LastGoodPhase = manifest.PhaseDiscovered
		}
		ws.Status.Evidence, ws.Status.Plan = rel, nil
		r.Evidence = rel
		if err := m.Save(g.manifest); err != nil {
			return toolErr("save manifest: %w", err)
		}
		results = append(results, r)
	}
	if o.dryRun && len(changed) > 0 {
		// Nothing was saved, so the strategy change is reported, not made.
		for i := range results {
			if _, ok := changed[results[i].Name]; ok {
				results[i].Notes = append(results[i].Notes, "dry run: strategy not changed")
			}
		}
	}

	if g.output == "json" {
		if err := writeJSON(cmd.OutOrStdout(), results); err != nil {
			return err
		}
	} else {
		out := cmd.OutOrStdout()
		for _, r := range results {
			line := fmt.Sprintf("%s: %s (%s)", r.Name, r.Phase, r.Strategy)
			if r.Reason != "" {
				line += " - " + r.Reason
			}
			fmt.Fprintln(out, line)
			for _, n := range r.Notes {
				fmt.Fprintln(out, "  note:", n)
			}
			if r.Evidence != "" {
				fmt.Fprintln(out, "  evidence:", r.Evidence)
			}
		}
	}
	// Nothing to do (every workspace skipped) is success, not a tool error.
	if code := verify.ExitCode(outcomes); len(outcomes) > 0 && code != verify.ExitOK {
		return &exitError{code: code}
	}
	return nil
}

// selectWorkspaces resolves --workspace names (all workspaces when none).
func selectWorkspaces(m *manifest.Manifest, names []string) ([]*manifest.Workspace, error) {
	if len(names) == 0 {
		out := make([]*manifest.Workspace, 0, len(m.Workspaces))
		for i := range m.Workspaces {
			out = append(out, &m.Workspaces[i])
		}
		return out, nil
	}
	seen := map[string]bool{}
	var out []*manifest.Workspace
	for _, n := range names {
		if seen[n] {
			return nil, toolErr("workspace %q selected twice", n)
		}
		seen[n] = true
		ws := findWorkspace(m, n)
		if ws == nil {
			return nil, toolErr("workspace %q is not in the manifest", n)
		}
		out = append(out, ws)
	}
	return out, nil
}

// plannable reports whether plan may (re)record the workspace: it is
// discovered or planned, or blocked by plan itself (last good phase
// discovered). A block recorded by a later step (target, last good phase
// planned) is that step's to clear, so plan leaves it and its reason alone.
func plannable(st manifest.Status) bool {
	if st.Phase.IsTerminalError() {
		return st.LastGoodPhase == manifest.PhaseDiscovered
	}
	return st.Phase == manifest.PhaseDiscovered || st.Phase == manifest.PhasePlanned
}

// planOne checks what the strategy needs. It reads the state source only
// to classify it; no value leaves this function.
func planOne(root string, m *manifest.Manifest, ws *manifest.Workspace) PlanEvidence {
	ev := PlanEvidence{Strategy: ws.Strategy, Container: ws.Container, Key: ws.Key, StateSource: ws.StateSource, Phase: manifest.PhasePlanned, Notes: []string{}}
	block := func(format string, a ...any) PlanEvidence {
		ev.Phase, ev.Reason = manifest.PhaseBlocked, fmt.Sprintf(format, a...)
		return ev
	}
	switch ws.Strategy {
	case manifest.StrategyDefer:
		ev.Container, ev.Key = "", ""
		ev.Notes = append(ev.Notes, "defer stops at planned until the strategy changes")
	case manifest.StrategyMove:
		ss, err := manifest.ParseStateSource(ws.StateSource)
		if err != nil {
			return block("%v", err)
		}
		raw, err := offline.Read(root, ss)
		if err != nil {
			// The OS error names the path, never the content.
			return block("read stateSource: %v", err)
		}
		kind, snap := state.Classify(raw)
		ev.SourceKind = kind
		if kind != state.KindState {
			return block("stateSource is not pushable: %s", kind.Explain())
		}
		ev.Source = &snap
		if err := state.CheckEngineVersion(snap.TerraformVersion, m.EngineFor(ws).Version); err != nil {
			return block("%v", err)
		}
		if snap.Empty {
			ev.Notes = append(ev.Notes, "the state source holds no resources")
		}
	case manifest.StrategyReconstruct:
		if ws.Scope == nil || len(ws.Scope.ResourceGroups) == 0 {
			return block("reconstruct needs scope.resourceGroups: list the resource groups this workspace manages")
		}
		if ws.Scope.Subscription == "" {
			ev.Notes = append(ev.Notes, "scope.subscription is not set; pass --subscription to reconstruct")
		}
	}
	return ev
}
