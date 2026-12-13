package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/engine"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/verify"
)

// runnerFactory builds the engine runner; tests replace it.
var runnerFactory = func(dir, execPath string, out io.Writer) (engine.Runner, error) {
	return engine.New(dir, execPath, out)
}

// resolveEngine finds the pinned engine binary; tests replace it.
var resolveEngine = engine.Resolve

// now is the clock; tests replace it.
var now = time.Now

type verifyOpts struct {
	workspaces       []string
	checkout         string
	enginePath       string
	showEngineOutput bool
}

// wsResult is one line of `verify --output json` (spec §4.1).
type wsResult struct {
	Name           string         `json:"name"`
	Phase          manifest.Phase `json:"phase"`
	Classification string         `json:"classification,omitempty"`
	Blocking       []string       `json:"blocking"`
	Evidence       string         `json:"evidence,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	Warnings       []string       `json:"warnings,omitempty"`
}

func newVerifyRunCmd(g *globals) *cobra.Command {
	o := &verifyOpts{}
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the zero-diff gate against the target backend and record the result",
		Long: "Runs init -reconfigure, plan and show -json with the workspace's pinned engine in\n" +
			"<checkout>/<workspace path>, classifies the plan (spec §4.1), writes value-free evidence\n" +
			"under evidence/, and records the phase in the manifest. It never applies.\n\n" +
			"Exit codes: 0 all verified, 1 tool error, 2 a workspace failed, 3 a workspace blocked.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runVerify(cmd.Context(), cmd, g, o)
		},
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.workspaces, "workspace", nil, "workspace to verify (repeatable; required)")
	f.StringVar(&o.checkout, "checkout", "", "local clone of the workspaces' repo (required)")
	f.StringVar(&o.enginePath, "engine-path", "", "engine binary to use instead of searching PATH")
	f.BoolVar(&o.showEngineOutput, "show-engine-output", false, "stream engine output to stderr (may include sensitive values; never use in shared CI logs)")
	return cmd
}

func toolErr(format string, a ...any) error {
	return &exitError{code: verify.ExitToolError, err: fmt.Errorf(format, a...)}
}

func runVerify(ctx context.Context, cmd *cobra.Command, g *globals, o *verifyOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(o.workspaces) == 0 {
		// Spec §4.1: a gate that checked nothing must not report success.
		return toolErr("no workspace selected: pass --workspace")
	}
	if o.checkout == "" {
		return toolErr("--checkout is required")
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

	// Resolve every selection before running anything, so a typo or a
	// workspace in the wrong phase stops the run before any engine call.
	type job struct {
		ws   *manifest.Workspace
		dir  string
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
		if err := manifest.CheckTransition(ws.Strategy, ws.Status, manifest.PhaseVerified); err != nil {
			return toolErr("workspace %q cannot be verified yet: %w", name, err)
		}
		if ws.Path != "" && !filepath.IsLocal(ws.Path) {
			return toolErr("workspace %q path %q must be relative and stay inside the checkout", name, ws.Path)
		}
		dir := filepath.Join(o.checkout, filepath.FromSlash(ws.Path))
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return toolErr("workspace %q: %s is not a directory", name, dir)
		}
		eng := m.EngineFor(ws)
		path, err := resolveEngine(ctx, eng, o.enginePath)
		if err != nil {
			return toolErr("workspace %q: %w", name, err)
		}
		jobs = append(jobs, job{ws, dir, eng, path})
	}

	var engineOut io.Writer = io.Discard
	if o.showEngineOutput {
		engineOut = cmd.ErrOrStderr()
	}

	var results []wsResult
	var outcomes []verify.Outcome
	for _, j := range jobs {
		r, err := runnerFactory(j.dir, j.path, engineOut)
		if err != nil {
			return toolErr("workspace %q: %w", j.ws.Name, err)
		}
		want := engine.Backend{Type: "azurerm", StorageAccount: m.Target.Backend.StorageAccount, Container: j.ws.Container, Key: j.ws.Key}
		rr, err := verify.Run(ctx, r, want)
		if ctxErr := ctx.Err(); ctxErr != nil {
			// Interrupted: the engine was killed, so its failure says nothing
			// about the workspace. Record nothing.
			return toolErr("workspace %q: interrupted: %w", j.ws.Name, ctxErr)
		}
		if err != nil {
			return toolErr("workspace %q: %w", j.ws.Name, err)
		}
		t := now()
		ev := verify.NewEvidence(j.ws.Name, j.dir, Version, string(j.eng.Name), j.eng.Version, rr, t)
		rel, err := ev.Write(root)
		if err != nil {
			return toolErr("workspace %q: write evidence: %w", j.ws.Name, err)
		}

		phase := phaseFor(rr.Outcome)
		if err := j.ws.Record(phase, rr.Reason, t); err != nil {
			return toolErr("workspace %q: %w", j.ws.Name, err)
		}
		j.ws.Status.Evidence = rel
		j.ws.Status.Plan = nil
		if rr.EngineErr == nil && rr.Result.Classification != "" {
			j.ws.Status.Plan = &manifest.PlanSummary{
				Classification: string(rr.Result.Classification),
				Imports:        len(rr.Result.Imports),
				Blocking:       len(rr.Result.Blocking),
			}
		}
		// Save after every workspace so a crash loses at most one result.
		if err := m.Save(g.manifest); err != nil {
			return toolErr("save manifest: %w", err)
		}

		res := wsResult{Name: j.ws.Name, Phase: phase, Evidence: rel, Reason: rr.Reason, Blocking: []string{}}
		if j.ws.Status.Plan != nil {
			res.Classification = j.ws.Status.Plan.Classification
		}
		for _, b := range rr.Result.Blocking {
			res.Blocking = append(res.Blocking, b.Address)
		}
		results = append(results, res)
		outcomes = append(outcomes, rr.Outcome)
	}

	if g.output == "json" {
		if err := writeJSON(cmd.OutOrStdout(), results); err != nil {
			return err
		}
	} else {
		for _, r := range results {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s", r.Name, r.Phase)
			if r.Classification != "" {
				fmt.Fprintf(cmd.OutOrStdout(), " (%s)", r.Classification)
			}
			if r.Reason != "" {
				fmt.Fprintf(cmd.OutOrStdout(), " - %s", r.Reason)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "\n  evidence: %s\n", r.Evidence)
			for _, a := range r.Blocking {
				fmt.Fprintf(cmd.OutOrStdout(), "  blocking: %s\n", a)
			}
		}
	}
	if code := verify.ExitCode(outcomes); code != verify.ExitOK {
		return &exitError{code: code}
	}
	return nil
}

func phaseFor(o verify.Outcome) manifest.Phase {
	switch o {
	case verify.OutcomeVerified:
		return manifest.PhaseVerified
	case verify.OutcomeBlocked:
		return manifest.PhaseBlocked
	default:
		return manifest.PhaseFailed
	}
}

func findWorkspace(m *manifest.Manifest, name string) *manifest.Workspace {
	for i := range m.Workspaces {
		if m.Workspaces[i].Name == name {
			return &m.Workspaces[i]
		}
	}
	return nil
}
