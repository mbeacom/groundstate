package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/engine"
	"github.com/mbeacom/groundstate/internal/evidence"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/source/offline"
	"github.com/mbeacom/groundstate/internal/state"
	"github.com/mbeacom/groundstate/internal/target/azure"
	"github.com/mbeacom/groundstate/internal/verify"
)

// pusherFactory builds the engine for a move scratch dir; tests replace it.
var pusherFactory = func(dir, execPath string, out io.Writer) (state.Pusher, error) {
	return engine.New(dir, execPath, out)
}

// MoveEvidenceSchema versions the move evidence format.
const MoveEvidenceSchema = "groundstate.dev/evidence/move/v1alpha1"

// MoveEvidence is value-free: snapshots (lineage, serial, hashes), never state.
type MoveEvidence struct {
	Schema      string    `json:"schema"`
	Workspace   string    `json:"workspace"`
	GeneratedAt time.Time `json:"generatedAt"`
	Groundstate string    `json:"groundstateVersion"`
	Engine      struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"engine"`
	StateSource string           `json:"stateSource"`
	ClientID    string           `json:"clientId,omitempty"`
	FailedStage string           `json:"failedStage,omitempty"`
	Result      state.MoveResult `json:"result"`
}

type moveOpts struct {
	workspaces       []string
	enginePath       string
	showEngineOutput bool
}

func newMoveCmd(g *globals) *cobra.Command {
	o := &moveOpts{}
	cmd := &cobra.Command{
		Use:   "move",
		Short: "Push source state to the target azurerm backend (spec §4.2)",
		Long: "For each workspace, reads its stateSource, then in a scratch directory holding only the\n" +
			"generated azurerm backend block runs init, pulls the target, applies the §4.2 decision\n" +
			"table, pushes only if it says push, and re-pulls to check the result. --force is not\n" +
			"supported yet: every forceable refusal ends blocked.\n\n" +
			"Exit codes: 0 all moved, 1 tool error, 2 a workspace failed, 3 a workspace blocked.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runMove(cmd.Context(), cmd, g, o) },
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.workspaces, "workspace", nil, "workspace to move (repeatable; required)")
	f.StringVar(&o.enginePath, "engine-path", "", "engine binary to use instead of searching PATH")
	f.BoolVar(&o.showEngineOutput, "show-engine-output", false, "stream engine output to stderr (may include sensitive values)")
	return cmd
}

func runMove(ctx context.Context, cmd *cobra.Command, g *globals, o *moveOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(o.workspaces) == 0 {
		return toolErr("no workspace selected: pass --workspace")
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

	type job struct {
		ws   *manifest.Workspace
		src  []byte
		eng  manifest.Engine
		path string
	}
	var jobs []job
	seen := map[string]bool{}
	for _, name := range o.workspaces {
		if seen[name] {
			return toolErr("workspace %q selected twice", name)
		}
		seen[name] = true
		ws := findWorkspace(m, name)
		if ws == nil {
			return toolErr("workspace %q is not in the manifest", name)
		}
		if ws.Strategy != manifest.StrategyMove {
			return toolErr("workspace %q has strategy %s, not move", name, ws.Strategy)
		}
		if err := manifest.CheckTransition(ws.Strategy, ws.Status, manifest.PhaseMoved); err != nil {
			return toolErr("workspace %q cannot be moved now: %w", name, err)
		}
		ss, err := manifest.ParseStateSource(ws.StateSource)
		if err != nil {
			return toolErr("workspace %q: %w", name, err)
		}
		src, err := offline.Read(root, ss)
		if err != nil {
			if errors.Is(err, offline.ErrUnsupported) {
				return toolErr("workspace %q: %w (hcp:// arrives with the HCP adapter)", name, err)
			}
			// The OS error names the path, never the content.
			return toolErr("workspace %q: read stateSource: %w", name, err)
		}
		eng := m.EngineFor(ws)
		path, err := resolveEngine(ctx, eng, o.enginePath)
		if err != nil {
			return toolErr("workspace %q: %w", name, err)
		}
		jobs = append(jobs, job{ws, src, eng, path})
	}

	var engineOut io.Writer = io.Discard
	if o.showEngineOutput {
		engineOut = cmd.ErrOrStderr()
	}

	var results []wsResult
	var outcomes []verify.Outcome
	for _, j := range jobs {
		rr, err := moveOne(ctx, root, m, j.ws, j.src, j.eng, j.path, engineOut)
		if ctxErr := ctx.Err(); ctxErr != nil {
			// Record nothing. A re-run is safe: an identical payload is a no-op.
			return toolErr("workspace %q: interrupted: %w", j.ws.Name, ctxErr)
		}
		if err != nil {
			return toolErr("workspace %q: %w", j.ws.Name, err)
		}

		t := now()
		ev := MoveEvidence{Schema: MoveEvidenceSchema, Workspace: j.ws.Name, GeneratedAt: t.UTC(), Groundstate: Version,
			StateSource: j.ws.StateSource, ClientID: os.Getenv("ARM_CLIENT_ID"), Result: rr}
		ev.Engine.Name, ev.Engine.Version = string(j.eng.Name), j.eng.Version
		if rr.EngineErr != nil {
			ev.FailedStage = string(rr.EngineErr.Stage)
		}
		rel, err := evidence.Write(root, j.ws.Name, "move", t, ev)
		if err != nil {
			return toolErr("workspace %q: write evidence: %w", j.ws.Name, err)
		}

		phase, outcome := manifest.PhaseFailed, verify.OutcomeFailed
		switch rr.Outcome {
		case state.OutcomeMoved:
			phase, outcome = manifest.PhaseMoved, verify.OutcomeVerified
		case state.OutcomeBlocked:
			phase, outcome = manifest.PhaseBlocked, verify.OutcomeBlocked
		}
		if err := j.ws.Record(phase, rr.Reason, t); err != nil {
			return toolErr("workspace %q: %w", j.ws.Name, err)
		}
		j.ws.Status.Evidence = rel
		j.ws.Status.Plan = nil
		if err := m.Save(g.manifest); err != nil {
			return toolErr("save manifest: %w", err)
		}
		results = append(results, wsResult{Name: j.ws.Name, Phase: phase, Evidence: rel, Reason: rr.Reason, Blocking: []string{}})
		outcomes = append(outcomes, outcome)
	}

	if g.output == "json" {
		if err := writeJSON(cmd.OutOrStdout(), results); err != nil {
			return err
		}
	} else {
		for _, r := range results {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s - %s\n  evidence: %s\n", r.Name, r.Phase, r.Reason, r.Evidence)
		}
	}
	if code := verify.ExitCode(outcomes); code != verify.ExitOK {
		return &exitError{code: code}
	}
	return nil
}

// moveOne runs one workspace in .groundstate/work/<ws>/, which holds only the
// generated backend block and is removed afterwards.
func moveOne(ctx context.Context, root string, m *manifest.Manifest, ws *manifest.Workspace, src []byte, eng manifest.Engine, path string, out io.Writer) (state.MoveResult, error) {
	// Validate() restricts names; check again here because this deletes.
	if !filepath.IsLocal(ws.Name) || filepath.Base(ws.Name) != ws.Name {
		return state.MoveResult{}, fmt.Errorf("workspace name %q cannot be a directory name", ws.Name)
	}
	dir := filepath.Join(root, ".groundstate", "work", ws.Name)
	if err := os.RemoveAll(dir); err != nil {
		return state.MoveResult{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return state.MoveResult{}, err
	}
	defer os.RemoveAll(dir)
	cfg := azure.BackendConfig{StorageAccount: m.Target.Backend.StorageAccount, Container: ws.Container, Key: ws.Key}
	if err := os.WriteFile(filepath.Join(dir, "backend.tf"), azure.BackendHCL(cfg), 0o600); err != nil {
		return state.MoveResult{}, err
	}
	p, err := pusherFactory(dir, path, out)
	if err != nil {
		return state.MoveResult{}, err
	}
	want := engine.Backend{Type: "azurerm", StorageAccount: cfg.StorageAccount, Container: cfg.Container, Key: cfg.Key}
	return state.Move(ctx, p, state.MoveInput{Source: src, Want: want, EngineVersion: eng.Version})
}
