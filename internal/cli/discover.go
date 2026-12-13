package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/discover"
	"github.com/mbeacom/groundstate/internal/evidence"
	"github.com/mbeacom/groundstate/internal/manifest"
)

// DiscoverEvidenceSchema versions the discover evidence format.
const DiscoverEvidenceSchema = "groundstate.dev/evidence/discover/v1alpha1"

// DiscoverEvidence records which backup was chosen and why: metadata and
// hashes only, never state content.
type DiscoverEvidence struct {
	Schema      string             `json:"schema"`
	Workspace   string             `json:"workspace"`
	GeneratedAt time.Time          `json:"generatedAt"`
	Groundstate string             `json:"groundstateVersion"`
	Repo        string             `json:"repo"`
	Path        string             `json:"path"`
	Candidate   discover.Candidate `json:"candidate"`
	Backups     []discover.Backup  `json:"backupsConsidered,omitempty"`
}

type discoverOpts struct {
	repos    []string
	backups  string
	explicit []string
	dryRun   bool
}

func newDiscoverCmd(g *globals) *cobra.Command {
	o := &discoverOpts{}
	cmd := &cobra.Command{
		Use:   "discover",
		Short: "Add workspaces to the manifest from repo checkouts and state backups (offline)",
		Long: "Scans each --repo checkout for directories bound to an HCP workspace (cloud {} or\n" +
			"backend \"remote\" with a literal workspaces.name) and matches them to --backups files\n" +
			"named <workspace>.tfstate or <workspace>.<anything>.tfstate. It never contacts HCP.\n\n" +
			"New workspaces are appended to the existing manifest at phase discovered; workspaces\n" +
			"already in it are left unchanged. Review strategy, container and key before planning.\n" +
			"--repo takes a checkout path, or path=url when the checkout has no origin remote.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runDiscover(cmd.Context(), cmd, g, o) },
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.repos, "repo", nil, "repo checkout to scan, as path or path=url (repeatable; required)")
	f.StringVar(&o.backups, "backups", "", "directory of state backups, searched recursively (optional; without it every workspace is reconstruct)")
	f.StringArrayVar(&o.explicit, "backup", nil, "one backup for one workspace, as <workspace>=<file> (repeatable); for files whose name and directory don't say which workspace")
	f.BoolVar(&o.dryRun, "dry-run", false, "print what would be added; change nothing")
	return cmd
}

func runDiscover(ctx context.Context, cmd *cobra.Command, g *globals, o *discoverOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(o.repos) == 0 {
		return toolErr("no repo selected: pass --repo")
	}
	unlock, err := manifest.Lock(g.manifest)
	if err != nil {
		return toolErr("%w", err)
	}
	defer unlock()
	m, err := manifest.Load(g.manifest)
	if err != nil {
		return toolErr("%w (discover adds to an existing manifest; write its metadata, engine, source and target first)", err)
	}
	root := filepath.Dir(g.manifest)

	var configs []discover.Config
	var skipped []discover.Skipped
	for _, spec := range o.repos {
		path, rawURL, hasURL := strings.Cut(spec, "=")
		if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
			return toolErr("--repo %s is not a directory", path)
		}
		if !hasURL {
			// The origin must belong to this checkout, not a parent repo,
			// or every path would be relative to the wrong root.
			top := gitOutput(ctx, path, "rev-parse", "--show-toplevel")
			if top == "" || !sameDir(top, path) {
				return toolErr("--repo %s is not the root of a git work tree; pass the root, or %s=<repo url>", path, path)
			}
			rawURL = gitOutput(ctx, path, "remote", "get-url", "origin")
			if rawURL == "" {
				return toolErr("--repo %s has no origin remote; pass %s=<repo url>", path, path)
			}
		}
		repo, err := discover.NormalizeRemote(rawURL)
		if err != nil {
			// Never echo the URL: it may embed a token.
			return toolErr("--repo %s: %v", path, err)
		}
		cs, sk, err := discover.ScanRepo(path, repo)
		if err != nil {
			return toolErr("scan %s: %w", path, err)
		}
		configs, skipped = append(configs, cs...), append(skipped, sk...)
	}

	var backups []discover.Backup
	if o.backups != "" {
		b, sk, err := discover.ScanBackups(o.backups)
		if err != nil {
			return toolErr("scan backups: %w", err)
		}
		backups, skipped = b, append(skipped, sk...)
	}
	for _, spec := range o.explicit {
		ws, file, ok := strings.Cut(spec, "=")
		if !ok || ws == "" || file == "" {
			return toolErr("--backup %q: want <workspace>=<file>", spec)
		}
		b, err := discover.ReadBackup(file)
		if err != nil {
			return toolErr("--backup %s: cannot read the file", ws)
		}
		b.Names, b.Explicit = []string{ws}, true
		// An explicit mapping replaces any name-based one for the same file.
		kept := backups[:0]
		for _, o := range backups {
			if o.File != b.File {
				kept = append(kept, o)
			}
		}
		backups = append(kept, b)
	}

	r := discover.Build(configs, backups, root, m.Engine.Version, m.Workspaces)
	r.Skipped = append(skipped, r.Skipped...)

	var added, existing []string
	t := now()
	for _, c := range r.Candidates {
		if findWorkspace(m, c.Name) != nil {
			existing = append(existing, c.Name)
			continue
		}
		m.Workspaces = append(m.Workspaces, c.Workspace)
		added = append(added, c.Name)
	}
	if err := m.Validate(); err != nil {
		return toolErr("discovered workspaces do not validate (nothing saved): %w", err)
	}
	if !o.dryRun && len(added) > 0 {
		for _, c := range r.Candidates {
			if !contains(added, c.Name) {
				continue
			}
			ev := DiscoverEvidence{Schema: DiscoverEvidenceSchema, Workspace: c.Name, GeneratedAt: t.UTC(), Groundstate: Version,
				Repo: c.Workspace.Repo, Path: c.Workspace.Path, Candidate: c, Backups: c.Considered}
			rel, err := evidence.Write(root, c.Name, "discover", t, ev)
			if err != nil {
				return toolErr("workspace %q: write evidence: %w", c.Name, err)
			}
			ws := findWorkspace(m, c.Name)
			ws.Status.Evidence = rel
			ws.Status.UpdatedAt = t.UTC().Format(time.RFC3339)
		}
		if err := m.Save(g.manifest); err != nil {
			return toolErr("save manifest: %w", err)
		}
	}

	if g.output == "json" {
		return writeJSON(cmd.OutOrStdout(), struct {
			discover.Report
			Added    []string `json:"added"`
			Existing []string `json:"existing,omitempty"`
			DryRun   bool     `json:"dryRun"`
		}{r, nonNil(added), existing, o.dryRun})
	}
	out := cmd.OutOrStdout()
	verb := "added"
	if o.dryRun {
		verb = "would add"
	}
	for _, c := range r.Candidates {
		state := verb
		if contains(existing, c.Name) {
			state = "already in manifest, unchanged"
		}
		fmt.Fprintf(out, "%s: %s (%s)", c.Name, state, c.Strategy)
		if c.Workspace.StateSource != "" {
			fmt.Fprintf(out, " from %s", c.Workspace.StateSource)
		}
		fmt.Fprintln(out)
		for _, w := range c.Warnings {
			fmt.Fprintf(out, "  warning: %s\n", w)
		}
	}
	for _, s := range r.Skipped {
		fmt.Fprintf(out, "skipped %s: %s\n", s.What, s.Reason)
	}
	for _, o := range r.Orphans {
		fmt.Fprintf(out, "backup %s matches no scanned directory (VCS-driven workspace, or a repo not scanned)\n", o)
	}
	fmt.Fprintf(out, "%d %s, %d already present, %d skipped, %d orphan backups\n", len(added), verb, len(existing), len(r.Skipped), len(r.Orphans))
	return nil
}

func sameDir(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func nonNil(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}
