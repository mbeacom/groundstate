package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/config"
	"github.com/mbeacom/groundstate/internal/evidence"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/reconstruct"
	"github.com/mbeacom/groundstate/internal/verify"
)

// ReconstructEvidenceSchema versions the reconstruct evidence.
const ReconstructEvidenceSchema = "groundstate.dev/evidence/reconstruct/v1alpha1"

// ReconstructEvidence records addresses, IDs and rules; never tags or
// resource properties.
type ReconstructEvidence struct {
	Schema       string    `json:"schema"`
	Workspace    string    `json:"workspace"`
	GeneratedAt  time.Time `json:"generatedAt"`
	Groundstate  string    `json:"groundstateVersion"`
	Commit       string    `json:"commit,omitempty"`
	Subscription string    `json:"subscription"`
	// SubscriptionFrom is "manifest", "flag" or "manifest+flag".
	SubscriptionFrom string             `json:"subscriptionFrom"`
	Scope            []string           `json:"resourceGroups"`
	File             string             `json:"file,omitempty"`
	Counts           map[string]int     `json:"counts"`
	Result           reconstruct.Result `json:"result"`
}

// reconstructLister builds the live-resource lister; tests replace it.
var reconstructLister = func() (reconstruct.Lister, error) {
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, err
	}
	return reconstruct.Graph{Cred: cred}, nil
}

type reconstructOpts struct {
	workspaces   []string
	checkout     string
	subscription string
	dryRun       bool
}

func newReconstructCmd(g *globals) *cobra.Command {
	o := &reconstructOpts{}
	cmd := &cobra.Command{
		Use:   "reconstruct",
		Short: "Match config to live Azure resources and write import blocks (no state needed)",
		Long: "For a workspace with no state copy: reads the config at <checkout>/<path>, lists live\n" +
			"resources in the workspace's scope.resourceGroups with Azure Resource Graph (read-only),\n" +
			"matches them (spec §5) and writes " + reconstruct.ImportsFile + " with an import block per match.\n" +
			"Inferred matches are written commented out. It never writes resource config, never\n" +
			"imports or applies, and never scans outside the listed resource groups.\n\n" +
			"The checkout must be a clean git work tree under that path. Anything that needs a human\n" +
			"(ambiguous, missing, inferred, gaps) records the workspace as blocked.\n\n" +
			"Exit codes: 0 every address matched, 1 tool error, 3 a workspace blocked.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runReconstruct(cmd.Context(), cmd, g, o) },
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.workspaces, "workspace", nil, "workspace to reconstruct (repeatable; required)")
	f.StringVar(&o.checkout, "checkout", "", "local clone of the workspaces' repo (required)")
	f.StringVar(&o.subscription, "subscription", "", "subscription holding the workspaces' resource groups, when scope.subscription is not set (must agree with it when it is; the backend's subscription is never assumed)")
	f.BoolVar(&o.dryRun, "dry-run", false, "print the imports file and the report; write nothing")
	return cmd
}

func runReconstruct(ctx context.Context, cmd *cobra.Command, g *globals, o *reconstructOpts) error {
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
		ws    *manifest.Workspace
		dir   string
		scope reconstruct.Scope
		from  string
		res   config.Resources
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
		if ws.Strategy != manifest.StrategyReconstruct {
			return toolErr("workspace %q has strategy %q, not reconstruct", name, ws.Strategy)
		}
		// Generating imports does not advance the phase (applying them
		// will), but it is only valid where reconstructed would be next.
		if err := manifest.CheckTransition(ws.Strategy, ws.Status, manifest.PhaseReconstructed); err != nil {
			return toolErr("workspace %q cannot be reconstructed now: %w", name, err)
		}
		if ws.Scope == nil || len(ws.Scope.ResourceGroups) == 0 {
			return toolErr("workspace %q has no scope.resourceGroups; reconstruct never scans a whole subscription", name)
		}
		sub, from, err := resolveSubscription(ws.Scope.Subscription, o.subscription)
		if err != nil {
			return toolErr("workspace %q: %v", name, err)
		}
		scope := reconstruct.Scope{Subscription: sub, ResourceGroups: ws.Scope.ResourceGroups}
		if _, err := reconstruct.Query(scope); err != nil {
			return toolErr("workspace %q: %v", name, err)
		}
		if ws.Path != "" && !filepath.IsLocal(ws.Path) {
			return toolErr("workspace %q path %q must be relative and stay inside the checkout", name, ws.Path)
		}
		dir := filepath.Join(o.checkout, filepath.FromSlash(ws.Path))
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return toolErr("workspace %q: %s is not a directory", name, dir)
		}
		res, err := config.ManagedResources(dir)
		if err != nil {
			return toolErr("workspace %q: read config: %v", name, err)
		}
		jobs = append(jobs, job{ws, dir, scope, from, res})
	}

	lister, err := reconstructLister()
	if err != nil {
		return toolErr("azure credentials: %v", err)
	}
	var results []wsResult
	var outcomes []verify.Outcome
	out := cmd.OutOrStdout()
	for _, j := range jobs {
		live, err := lister.List(ctx, j.scope)
		if err != nil {
			return toolErr("workspace %q: %v", j.ws.Name, err)
		}
		opts := reconstruct.Options{Exclude: j.ws.Scope.Exclude}
		user, notes, err := config.UserImports(j.dir, reconstruct.ImportsFile)
		if err != nil {
			return toolErr("workspace %q: read import blocks: %v", j.ws.Name, err)
		}
		opts.UserImports = user
		// Confirmations come only from a file groundstate wrote.
		if prev, err := os.ReadFile(filepath.Join(j.dir, reconstruct.ImportsFile)); err == nil {
			conf, err := reconstruct.Confirmations(prev)
			if err != nil {
				return toolErr("workspace %q: %s: %v", j.ws.Name, reconstruct.ImportsFile, err)
			}
			opts.Confirmed = conf
		}
		r := reconstruct.MatchWith(j.res, live, reconstruct.Aztft{}, opts)
		r.Incomplete = append(r.Incomplete, notes...)
		r.Incomplete = append(r.Incomplete, reconstruct.NotEnumerated)
		content := reconstruct.Render(r)
		counts := r.Counts()
		needsHuman := counts["inferred"]+counts["ambiguous"]+counts["missing"]+counts["gaps"] > 0
		reason := fmt.Sprintf("%d matched (%d confirmed), %d inferred, %d ambiguous, %d missing, %d gaps, %d resolved by your imports, %d excluded, %d orphans",
			counts["matched"], counts["confirmed"], counts["inferred"], counts["ambiguous"], counts["missing"], counts["gaps"], counts["resolved"], counts["excluded"], counts["orphans"])

		if o.dryRun {
			fmt.Fprintf(out, "%s: %s\n--- %s\n%s", j.ws.Name, reason, reconstruct.ImportsFile, content)
			printReport(out, r)
			continue
		}

		rel := filepath.ToSlash(filepath.Join(j.ws.Path, reconstruct.ImportsFile))
		existing, rerr := os.ReadFile(filepath.Join(j.dir, reconstruct.ImportsFile))
		if rerr == nil && !strings.HasPrefix(string(existing), reconstruct.Marker+"\n") {
			return toolErr("workspace %q: %v", j.ws.Name, reconstruct.ErrNotOurs)
		}
		if rerr != nil || string(existing) != string(content) {
			// Only an edit needs a clean tree, as for rewrite.
			if err := requireCleanGit(ctx, j.dir); err != nil {
				return toolErr("workspace %q: %w", j.ws.Name, err)
			}
		}
		if _, err := reconstruct.Write(j.dir, content); err != nil {
			if errors.Is(err, reconstruct.ErrNotOurs) {
				return toolErr("workspace %q: %v", j.ws.Name, err)
			}
			return toolErr("workspace %q: write: %w", j.ws.Name, err)
		}

		t := now()
		ev := ReconstructEvidence{Schema: ReconstructEvidenceSchema, Workspace: j.ws.Name, GeneratedAt: t.UTC(),
			Groundstate: Version, Commit: gitOutput(ctx, j.dir, "rev-parse", "HEAD"), Subscription: j.scope.Subscription,
			SubscriptionFrom: j.from, Scope: j.scope.ResourceGroups, File: rel, Counts: counts, Result: r}
		evRel, err := evidence.Write(root, j.ws.Name, "reconstruct", t, ev)
		if err != nil {
			return toolErr("workspace %q: write evidence: %w", j.ws.Name, err)
		}
		phase, outcome := j.ws.Status.Phase, verify.OutcomeVerified
		switch {
		case needsHuman:
			phase, outcome = manifest.PhaseBlocked, verify.OutcomeBlocked
			if err := j.ws.Record(phase, "reconstruct: "+reason+"; see evidence", t); err != nil {
				return toolErr("workspace %q: %w", j.ws.Name, err)
			}
		case j.ws.Status.Phase.IsTerminalError():
			// A clean re-run after blocked/failed returns to the phase it
			// left, clearing the stale reason.
			phase = j.ws.Status.LastGoodPhase
			if err := j.ws.Record(phase, "", t); err != nil {
				return toolErr("workspace %q: %w", j.ws.Name, err)
			}
		}
		j.ws.Status.Evidence = evRel
		if err := m.Save(g.manifest); err != nil {
			return toolErr("save manifest: %w", err)
		}
		results = append(results, wsResult{Name: j.ws.Name, Phase: phase, Evidence: evRel, Reason: reason, Blocking: []string{}})
		outcomes = append(outcomes, outcome)
		if g.output != "json" {
			fmt.Fprintf(out, "%s: %s - %s\n  wrote: %s\n  evidence: %s\n", j.ws.Name, phase, reason, rel, evRel)
			printReport(out, r)
		}
	}
	if o.dryRun {
		return nil
	}
	if g.output == "json" {
		if err := writeJSON(out, results); err != nil {
			return err
		}
	}
	if code := verify.ExitCode(outcomes); code != verify.ExitOK {
		return &exitError{code: code}
	}
	return nil
}

func printReport(w interface{ Write([]byte) (int, error) }, r reconstruct.Result) {
	for _, m := range r.Matches {
		tag := "match"
		switch {
		case m.Confirmed:
			tag = "CONFIRMED"
		case m.Inferred:
			tag = "INFERRED"
		}
		fmt.Fprintf(w, "  %-8s %s <- %s (%s)\n", tag, m.Address, m.ID, m.Rule)
	}
	for _, u := range r.Ambiguous {
		fmt.Fprintf(w, "  AMBIGUOUS %s: %s\n", u.Address, u.Reason)
	}
	for _, u := range r.Missing {
		fmt.Fprintf(w, "  MISSING  %s: %s\n", u.Address, u.Reason)
	}
	for _, u := range r.Gaps {
		fmt.Fprintf(w, "  GAP      %s: %s\n", u.Address, u.Reason)
	}
	for _, x := range r.Resolved {
		fmt.Fprintf(w, "  resolved %s by your import at %s", x.Address, x.At)
		if x.Note != "" {
			fmt.Fprintf(w, " - %s", x.Note)
		}
		fmt.Fprintln(w)
	}
	for _, x := range r.Excluded {
		fmt.Fprintf(w, "  excluded %s: plan will propose creating it, which verify blocks until ADR-0004 says otherwise\n", x.Address)
	}
	for _, x := range r.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", x)
	}
	for _, o := range r.Orphans {
		fmt.Fprintf(w, "  orphan   %s: %s\n", o.ID, o.Reason)
	}
	for _, n := range r.Incomplete {
		fmt.Fprintf(w, "  note: %s\n", n)
	}
}

// resolveSubscription picks the scope's subscription: the manifest field,
// the flag, or both when they agree. A contradiction is an error, since one
// flag across workspaces in different subscriptions would silently scan the
// wrong place.
func resolveSubscription(field, flag string) (sub, from string, err error) {
	switch {
	case field != "" && flag != "":
		if !strings.EqualFold(field, flag) {
			return "", "", fmt.Errorf("--subscription %s contradicts scope.subscription %s", flag, field)
		}
		return field, "manifest+flag", nil
	case field != "":
		return field, "manifest", nil
	case flag != "":
		return flag, "flag", nil
	}
	return "", "", errors.New("no subscription: set scope.subscription or pass --subscription")
}
