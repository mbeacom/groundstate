package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/config"
	"github.com/mbeacom/groundstate/internal/evidence"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/secrets"
	"github.com/mbeacom/groundstate/internal/source/offline"
)

// SecretsEvidenceSchema versions the secrets inventory evidence.
const SecretsEvidenceSchema = "groundstate.dev/evidence/secrets/v1alpha1"

// SecretsEvidence is the inventory as recorded: names and paths only.
type SecretsEvidence struct {
	Schema      string         `json:"schema"`
	Workspace   string         `json:"workspace"`
	GeneratedAt time.Time      `json:"generatedAt"`
	Groundstate string         `json:"groundstateVersion"`
	Report      secrets.Report `json:"report"`
}

type secretsOpts struct {
	workspaces []string
	checkout   string
}

func newSecretsCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secrets",
		Short: "Inventory variables and secrets, and report rotations (ADR-0008, proposed)",
	}
	o := &secretsOpts{}
	inv := &cobra.Command{
		Use:   "inventory",
		Short: "List each workspace's inputs and secret-bearing state, names only, with rotation steps",
		Long: "Reads the workspace's configuration, *.tfvars files and state source, and lists the\n" +
			"inputs it needs and the secrets HCP held or state contains, with a proposed Key Vault\n" +
			"name, pipeline wiring and rotation step for each. It never reads or prints a value,\n" +
			"never rotates anything, and never changes the manifest.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runSecretsInventory(cmd, g, o) },
	}
	f := inv.Flags()
	f.StringArrayVar(&o.workspaces, "workspace", nil, "workspace to inventory (repeatable; required)")
	f.StringVar(&o.checkout, "checkout", "", "local clone of the workspaces' repo (required)")
	cmd.AddCommand(inv, newSecretsEntraCmd(g))
	return cmd
}

func runSecretsInventory(cmd *cobra.Command, g *globals, o *secretsOpts) error {
	if len(o.workspaces) == 0 || o.checkout == "" {
		return toolErr("pass --workspace and --checkout")
	}
	m, err := manifest.Load(g.manifest)
	if err != nil {
		return toolErr("%w", err)
	}
	root := filepath.Dir(g.manifest)
	t := now()
	var reports []secrets.Report
	var evs []string
	for _, name := range o.workspaces {
		ws := findWorkspace(m, name)
		if ws == nil {
			return toolErr("workspace %q is not in the manifest", name)
		}
		if ws.Path != "" && !filepath.IsLocal(ws.Path) {
			return toolErr("workspace %q: path must be relative to the checkout", name)
		}
		dir := filepath.Join(o.checkout, filepath.FromSlash(ws.Path))
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return toolErr("workspace %q: %s is not a directory", name, dir)
		}
		mod, err := config.Load(dir)
		if err != nil {
			return toolErr("workspace %q: %v", name, err)
		}
		vars, err := config.VarFiles(dir)
		if err != nil {
			return toolErr("workspace %q: read tfvars: %v", name, err)
		}
		var raw []byte
		var stateFile string
		if ss, err := manifest.ParseStateSource(ws.StateSource); err == nil && ss.Kind != manifest.StateSourceNone {
			if b, err := offline.Read(root, ss); err == nil {
				raw, stateFile = b, ws.StateSource
			}
		}
		r := secrets.Build(name, mod, vars, raw, stateFile)
		if raw == nil && ws.StateSource != "" {
			r.Incomplete = append(r.Incomplete, "stateSource "+ws.StateSource+" could not be read offline")
		}
		rel, err := evidence.Write(root, name, "secrets", t, SecretsEvidence{
			Schema: SecretsEvidenceSchema, Workspace: name, GeneratedAt: t.UTC(), Groundstate: Version, Report: r})
		if err != nil {
			return toolErr("workspace %q: write evidence: %w", name, err)
		}
		reports = append(reports, r)
		evs = append(evs, rel)
	}

	if g.output == "json" {
		return writeJSON(cmd.OutOrStdout(), reports)
	}
	out := cmd.OutOrStdout()
	for i, r := range reports {
		in, sec, rot := r.Counts()
		fmt.Fprintf(out, "%s: %d inputs, %d secret items, %d rotations\n", r.Workspace, in, sec, rot)
		for _, it := range r.Items {
			fmt.Fprintf(out, "  [%s] %s (%s, %s)\n", it.Rotation, it.Name, it.Kind, it.Sensitivity)
			if len(it.Paths) > 0 {
				fmt.Fprintf(out, "      paths: %v\n", it.Paths)
			}
			fmt.Fprintf(out, "      %s\n", it.Step)
		}
		for _, n := range r.Incomplete {
			fmt.Fprintf(out, "  incomplete: %s\n", n)
		}
		fmt.Fprintf(out, "  evidence: %s\n", evs[i])
	}
	return nil
}
