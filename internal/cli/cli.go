// Package cli wires groundstate's cobra commands.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/verify"
)

// Version is set at build time with -ldflags "-X .../internal/cli.Version=...",
// or resolved at startup. Evidence files record it too, so there is one value.
var Version = "dev"

func init() {
	info, _ := debug.ReadBuildInfo()
	Version = resolveVersion(Version, info)
}

// resolveVersion prefers the version stamped at build time. Without one it
// falls back to the module version Go records, so `go install ...@v0.1.0`
// reports 0.1.0. The leading v is dropped to match release builds.
func resolveVersion(stamped string, info *debug.BuildInfo) string {
	if stamped != "dev" || info == nil || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return stamped
	}
	return strings.TrimPrefix(info.Main.Version, "v")
}

// exitError carries a specific process exit code (spec §4.1) up to main.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit %d", e.code)
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

// Execute runs the root command and returns the process exit code.
func Execute(args []string, stdout, stderr io.Writer) int {
	return ExecuteContext(context.Background(), args, stdout, stderr)
}

// ExecuteContext is Execute with a context; cancelling it (main wires
// SIGINT/SIGTERM) stops the engine and unwinds cleanly, releasing the
// manifest lock and removing temporary plan files.
func ExecuteContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	root := newRoot(stdout, stderr)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return verify.ExitOK
	}
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.err != nil {
			fmt.Fprintln(stderr, "groundstate:", ee.err)
		}
		return ee.code
	}
	fmt.Fprintln(stderr, "groundstate:", err)
	return verify.ExitToolError
}

type globals struct {
	manifest string
	output   string
}

func newRoot(stdout, stderr io.Writer) *cobra.Command {
	g := &globals{}
	root := &cobra.Command{
		Use:           "groundstate",
		Version:       Version,
		Short:         "Exit HCP Terraform onto plain Azure primitives, and prove it",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if g.output != "table" && g.output != "json" {
				return &exitError{code: verify.ExitToolError, err: fmt.Errorf("--output %q: want table or json", g.output)}
			}
			return nil
		},
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetVersionTemplate("{{.Version}}\n")
	root.PersistentFlags().StringVar(&g.manifest, "manifest", "groundstate.yaml", "path to the manifest")
	root.PersistentFlags().StringVarP(&g.output, "output", "o", "table", "output format: table or json")

	root.AddCommand(newVersionCmd(), newManifestCmd(g), newVerifyCmd(g), newMoveCmd(g), newRewriteCmd(g), newDiscoverCmd(g), newPlanCmd(g), newTargetCmd(g), newSecretsCmd(g), newReconstructCmd(g))
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the groundstate version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), Version)
			return nil
		},
	}
}

func newManifestCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{Use: "manifest", Short: "Work with groundstate.yaml"}
	cmd.AddCommand(&cobra.Command{
		Use:   "validate",
		Short: "Strictly load and validate the manifest",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := manifest.Load(g.manifest)
			if err != nil {
				return &exitError{code: verify.ExitToolError, err: err}
			}
			if g.output == "json" {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"valid": true, "workspaces": len(m.Workspaces)})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: valid (%d workspaces)\n", g.manifest, len(m.Workspaces))
			return nil
		},
	})
	return cmd
}

func newVerifyCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{Use: "verify", Short: "Zero-diff acceptance gate (spec §4.1)"}
	cmd.AddCommand(&cobra.Command{
		Use:   "classify <plan.json>",
		Short: "Classify `terraform show -json <planfile>` output without running an engine",
		Long: "Classify plan JSON against the verify allowlist (ADR-0004 invariant 3).\n\n" +
			"Exit codes: 0 clean, 2 import-only or dirty, 1 unreadable or malformed plan.\n" +
			"Use - to read from stdin.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := readInput(cmd, args[0])
			if err != nil {
				return &exitError{code: verify.ExitToolError, err: err}
			}
			p, err := verify.ParsePlan(data)
			if err != nil {
				return &exitError{code: verify.ExitToolError, err: err}
			}
			res, err := verify.Classify(p)
			if err != nil {
				return &exitError{code: verify.ExitToolError, err: err}
			}
			outcome, reason := verify.OutcomeFor(res)
			if g.output == "json" {
				if err := writeJSON(cmd.OutOrStdout(), struct {
					verify.Result
					Outcome verify.Outcome `json:"outcome"`
					Reason  string         `json:"reason,omitempty"`
				}{res, outcome, reason}); err != nil {
					return err
				}
			} else {
				writeTable(cmd.OutOrStdout(), res, outcome, reason)
			}
			if code := verify.ExitCode([]verify.Outcome{outcome}); code != verify.ExitOK {
				return &exitError{code: code}
			}
			return nil
		},
	})
	cmd.AddCommand(newVerifyRunCmd(g))
	return cmd
}

func readInput(cmd *cobra.Command, name string) ([]byte, error) {
	if name == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(name)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeTable(w io.Writer, r verify.Result, o verify.Outcome, reason string) {
	fmt.Fprintf(w, "classification: %s\noutcome: %s\n", r.Classification, o)
	if reason != "" {
		fmt.Fprintf(w, "reason: %s\n", reason)
	}
	fmt.Fprintf(w, "imports: %d  blocking: %d  output changes: %d  drift: %d\n",
		len(r.Imports), len(r.Blocking), len(r.OutputChanges), r.DriftCount)
	if len(r.Blocking) > 0 {
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "\nADDRESS\tACTIONS\tREASON")
		for _, b := range r.Blocking {
			fmt.Fprintf(tw, "%s\t%v\t%s\n", b.Address, b.Actions, b.Reason)
		}
		tw.Flush()
	}
}
