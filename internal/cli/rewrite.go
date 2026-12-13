package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/evidence"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/rewrite"
	"github.com/mbeacom/groundstate/internal/target/azure"
	"github.com/mbeacom/groundstate/internal/verify"
)

// RewriteEvidenceSchema versions the rewrite evidence format.
const RewriteEvidenceSchema = "groundstate.dev/evidence/rewrite/v1alpha1"

// RewriteEvidence records paths and hashes, never file contents.
type RewriteEvidence struct {
	Schema      string         `json:"schema"`
	Workspace   string         `json:"workspace"`
	GeneratedAt time.Time      `json:"generatedAt"`
	Groundstate string         `json:"groundstateVersion"`
	Commit      string         `json:"commit,omitempty"`
	Result      rewrite.Result `json:"result"`
}

type rewriteOpts struct {
	workspaces []string
	checkout   string
	dryRun     bool
}

func newRewriteCmd(g *globals) *cobra.Command {
	o := &rewriteOpts{}
	cmd := &cobra.Command{
		Use:   "rewrite",
		Short: `Replace the HCP binding (cloud {} / backend "remote") with backend "azurerm"`,
		Long: "Edits <checkout>/<workspace path> in place with hclwrite, keeping comments and formatting.\n" +
			"The checkout must be a git repository with no uncommitted changes under that path, so the\n" +
			"edit is reviewable with git diff and revertible with git checkout. It does not commit, push\n" +
			"or open a pull request, and it never touches state.\n\n" +
			"Exit codes: 0 rewritten (or already correct), 1 tool error, 3 a workspace blocked.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runRewrite(cmd.Context(), cmd, g, o) },
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.workspaces, "workspace", nil, "workspace to rewrite (repeatable; required)")
	f.StringVar(&o.checkout, "checkout", "", "local clone of the workspaces' repo (required)")
	f.BoolVar(&o.dryRun, "dry-run", false, "print the new file contents; change nothing")
	return cmd
}

func runRewrite(ctx context.Context, cmd *cobra.Command, g *globals, o *rewriteOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(o.workspaces) == 0 {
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

	type job struct {
		ws  *manifest.Workspace
		dir string
		r   rewrite.Result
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
		if err := manifest.CheckTransition(ws.Strategy, ws.Status, manifest.PhaseRewritten); err != nil {
			return toolErr("workspace %q cannot be rewritten now: %w", name, err)
		}
		if ws.Path != "" && !filepath.IsLocal(ws.Path) {
			return toolErr("workspace %q path %q must be relative and stay inside the checkout", name, ws.Path)
		}
		dir := filepath.Join(o.checkout, filepath.FromSlash(ws.Path))
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return toolErr("workspace %q: %s is not a directory", name, dir)
		}
		cfg := azure.BackendConfig{StorageAccount: m.Target.Backend.StorageAccount, Container: ws.Container, Key: ws.Key}
		r, err := rewrite.Plan(dir, cfg, ws.Name)
		if err != nil {
			return toolErr("workspace %q: %w", name, err)
		}
		// Only an edit needs a clean tree (so it is reviewable and
		// revertible). A no-op or blocked result writes nothing, so a re-run
		// after an uncommitted rewrite, or after a crash between writing
		// files and saving the manifest, still completes.
		if r.Outcome == rewrite.OutcomeRewrite && !o.dryRun {
			if err := requireCleanGit(ctx, dir); err != nil {
				return toolErr("workspace %q: %w", name, err)
			}
		}
		jobs = append(jobs, job{ws, dir, r})
	}

	var results []wsResult
	var outcomes []verify.Outcome
	for _, j := range jobs {
		r := j.r
		if o.dryRun {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: would %s - %s\n", j.ws.Name, r.Outcome, r.Reason)
			for _, f := range r.Files {
				fmt.Fprintf(cmd.OutOrStdout(), "--- %s\n%s", f.Path, r.Contents(f.Path))
			}
			for _, w := range r.Warnings {
				fmt.Fprintf(cmd.OutOrStdout(), "  warning: %s\n", w)
			}
			continue
		}
		if err := rewrite.Apply(j.dir, r); err != nil {
			return toolErr("workspace %q: write: %w", j.ws.Name, err)
		}

		t := now()
		ev := RewriteEvidence{Schema: RewriteEvidenceSchema, Workspace: j.ws.Name, GeneratedAt: t.UTC(),
			Groundstate: Version, Commit: gitOutput(ctx, j.dir, "rev-parse", "HEAD"), Result: r}
		rel, err := evidence.Write(root, j.ws.Name, "rewrite", t, ev)
		if err != nil {
			return toolErr("workspace %q: write evidence: %w", j.ws.Name, err)
		}
		phase, outcome := manifest.PhaseRewritten, verify.OutcomeVerified
		if r.Outcome == rewrite.OutcomeBlocked {
			phase, outcome = manifest.PhaseBlocked, verify.OutcomeBlocked
		}
		if err := j.ws.Record(phase, r.Reason, t); err != nil {
			return toolErr("workspace %q: %w", j.ws.Name, err)
		}
		j.ws.Status.Evidence = rel
		j.ws.Status.Plan = nil
		if err := m.Save(g.manifest); err != nil {
			return toolErr("save manifest: %w", err)
		}
		results = append(results, wsResult{Name: j.ws.Name, Phase: phase, Evidence: rel, Reason: r.Reason, Blocking: []string{}, Warnings: r.Warnings})
		outcomes = append(outcomes, outcome)
		if g.output != "json" {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s - %s\n  evidence: %s\n", j.ws.Name, phase, r.Reason, rel)
			for _, f := range r.Files {
				fmt.Fprintf(cmd.OutOrStdout(), "  changed: %s\n", filepath.ToSlash(filepath.Join(j.ws.Path, f.Path)))
			}
			for _, w := range r.Warnings {
				fmt.Fprintf(cmd.OutOrStdout(), "  warning: %s\n", w)
			}
		}
	}
	if o.dryRun {
		return nil
	}
	if g.output == "json" {
		if err := writeJSON(cmd.OutOrStdout(), results); err != nil {
			return err
		}
	}
	if code := verify.ExitCode(outcomes); code != verify.ExitOK {
		return &exitError{code: code}
	}
	return nil
}

// requireCleanGit refuses unless dir is inside a git work tree with no
// uncommitted or untracked changes under dir.
func requireCleanGit(ctx context.Context, dir string) error {
	if gitOutput(ctx, dir, "rev-parse", "--is-inside-work-tree") != "true" {
		return fmt.Errorf("%s is not inside a git work tree; rewrite edits must be reviewable", dir)
	}
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--", ".").Output()
	if err != nil {
		return fmt.Errorf("git status failed in %s", dir)
	}
	if strings.TrimSpace(string(out)) != "" {
		return fmt.Errorf("%s has uncommitted changes; commit or stash them first", dir)
	}
	return nil
}

func gitOutput(ctx context.Context, dir string, args ...string) string {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
