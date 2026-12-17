// Package engine runs the pinned Terraform or OpenTofu binary (ADR-0006).
//
// It is the only package that executes an engine. It runs `state push` only
// through StatePush (ADR-0004 invariant 5) and `apply` only through Apply,
// which takes a saved plan file and nothing else: the caller must have
// classified that exact file import-only (invariant 2; see verify.ApplyImports).
//
// Engine stderr can quote configuration and attribute values, so errors from
// this package keep the engine's output out of Error(): callers persist the
// Stage and a generic message, and show Detail only on explicit request.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/hashicorp/terraform-exec/tfexec"
	tfjson "github.com/hashicorp/terraform-json"

	"github.com/mbeacom/groundstate/internal/manifest"
)

// Stage names the engine step that failed.
type Stage string

const (
	StageInit  Stage = "init"
	StagePlan  Stage = "plan"
	StageShow  Stage = "show"
	StagePull  Stage = "state pull"
	StagePush  Stage = "state push"
	StageApply Stage = "apply"
)

// Error is a failed engine step. Error() is safe to persist; Detail is not.
type Error struct {
	Stage Stage
	// Detail is the underlying error, which may include engine stderr.
	// Never write it to the manifest, evidence, or default logs.
	Detail error
}

func (e *Error) Error() string { return fmt.Sprintf("engine %s failed", e.Stage) }

// ErrUnavailable means the pinned engine binary could not be found or does
// not report the pinned version. It is a tool error (spec §4.1 exit 1).
var ErrUnavailable = errors.New("pinned engine unavailable")

// Runner is what verify needs from an engine. It exists so tests can fake it.
type Runner interface {
	Init(ctx context.Context) error
	Plan(ctx context.Context, planFile string) error
	ShowPlan(ctx context.Context, planFile string) (*tfjson.Plan, error)
	// Backend reports the backend the directory is bound to after Init.
	Backend() (Backend, error)
}

// Applier is what `reconstruct --apply-imports` needs: the verify steps,
// a state read, and applying a saved plan.
type Applier interface {
	Runner
	StatePull(ctx context.Context) ([]byte, error)
	// Apply applies the saved plan at planFile, and only that plan.
	Apply(ctx context.Context, planFile string) error
}

// Resolve finds the binary for e and checks it reports exactly e.Version.
// explicitPath, when set, is used instead of searching PATH for e.Name.
func Resolve(ctx context.Context, e manifest.Engine, explicitPath string) (string, error) {
	path := explicitPath
	if path == "" {
		p, err := exec.LookPath(string(e.Name))
		if err != nil {
			return "", fmt.Errorf("%w: %s not found on PATH", ErrUnavailable, e.Name)
		}
		path = p
	}
	// The two engines' version numbers overlap, so check the product too:
	// `--engine-path` pointing at the other engine must not pass.
	// path is the engine binary the operator chose: found on PATH by the
	// manifest's engine name, or given with --engine-path. Running it is
	// the point. The arguments are fixed and no shell is involved, and the
	// binary must still prove its product and exact version below.
	out, err := exec.CommandContext(ctx, path, "version").Output() // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	if err != nil {
		return "", fmt.Errorf("%w: cannot run %s version", ErrUnavailable, path)
	}
	if got, want := productOf(string(out)), productName[e.Name]; got != want {
		return "", fmt.Errorf("%w: %s is %q, manifest pins %s", ErrUnavailable, path, got, e.Name)
	}
	tf, err := tfexec.NewTerraform(".", path)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	got, _, err := tf.Version(ctx, true)
	if err != nil {
		return "", fmt.Errorf("%w: cannot read version of %s", ErrUnavailable, path)
	}
	if got.String() != e.Version {
		return "", fmt.Errorf("%w: %s reports %s, manifest pins %s", ErrUnavailable, path, got, e.Version)
	}
	return path, nil
}

var productName = map[manifest.EngineName]string{
	manifest.EngineTerraform: "Terraform",
	manifest.EngineTofu:      "OpenTofu",
}

// productOf returns the first word of `<engine> version` output.
func productOf(versionOutput string) string {
	f := strings.Fields(versionOutput)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// Exec is a Runner backed by terraform-exec.
type Exec struct {
	tf  *tfexec.Terraform
	dir string
}

// SetLogger routes terraform-exec's command log (the command line, never
// its output) to l. Used by tests to prove which flags were passed.
func (x *Exec) SetLogger(l interface{ Printf(string, ...any) }) { x.tf.SetLogger(l) }

// New builds a Runner for dir. engineOutput receives the engine's stdout and
// stderr; pass io.Discard unless the operator asked to see it.
func New(dir, execPath string, engineOutput io.Writer) (*Exec, error) {
	tf, err := tfexec.NewTerraform(dir, execPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if engineOutput == nil {
		engineOutput = io.Discard
	}
	tf.SetStdout(engineOutput)
	tf.SetStderr(engineOutput)
	return &Exec{tf: tf, dir: dir}, nil
}

// Init runs `init -reconfigure -input=false`. -reconfigure never migrates
// state from a previous backend (playbook §3A).
func (x *Exec) Init(ctx context.Context) error {
	if err := x.tf.Init(ctx, tfexec.Reconfigure(true)); err != nil {
		return &Error{Stage: StageInit, Detail: err}
	}
	return nil
}

// Plan writes a plan file. The detailed exit code terraform-exec reports is
// ignored on purpose: an import-only plan exits 2 like a dirty one (spec §4.1).
func (x *Exec) Plan(ctx context.Context, planFile string) error {
	if _, err := x.tf.Plan(ctx, tfexec.Out(planFile), tfexec.LockTimeout("5m")); err != nil {
		return &Error{Stage: StagePlan, Detail: err}
	}
	return nil
}

// ShowPlan returns `show -json <planFile>`.
func (x *Exec) ShowPlan(ctx context.Context, planFile string) (*tfjson.Plan, error) {
	p, err := x.tf.ShowPlanFile(ctx, planFile)
	if err != nil {
		return nil, &Error{Stage: StageShow, Detail: err}
	}
	return p, nil
}

// Backend reads the backend binding recorded by Init.
func (x *Exec) Backend() (Backend, error) { return ReadBackend(x.dir) }

// StatePull returns the current state from the configured backend. An empty
// result means the key holds no state.
func (x *Exec) StatePull(ctx context.Context) ([]byte, error) {
	out, err := x.tf.StatePull(ctx)
	if err != nil {
		return nil, &Error{Stage: StagePull, Detail: err}
	}
	return []byte(out), nil
}

// Apply applies a saved plan file. It refuses anything that is not a
// regular file, so it can never fall back to planning and applying a
// directory's config. The engine rejects a plan made against a state that
// has since changed ("Saved plan is stale", both engines). The lock is
// taken explicitly.
func (x *Exec) Apply(ctx context.Context, planFile string) error {
	fi, err := os.Stat(planFile)
	if err != nil || !fi.Mode().IsRegular() {
		return &Error{Stage: StageApply, Detail: fmt.Errorf("%q is not a saved plan file", planFile)}
	}
	if err := x.tf.Apply(ctx, tfexec.DirOrPlan(planFile), tfexec.Lock(true), tfexec.LockTimeout("5m")); err != nil {
		return &Error{Stage: StageApply, Detail: err}
	}
	return nil
}

// StatePush pushes the state file at path. It always takes the backend lock
// (terraform-exec defaults to -lock=false) and never passes -force, so the
// engine's own lineage and serial checks stay on (ADR-0004 invariant 5).
func (x *Exec) StatePush(ctx context.Context, path string) error {
	if err := x.tf.StatePush(ctx, path, tfexec.Lock(true), tfexec.LockTimeout("5m"), tfexec.Force(false)); err != nil {
		return &Error{Stage: StagePush, Detail: err}
	}
	return nil
}
