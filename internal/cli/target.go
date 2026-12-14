package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/evidence"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/target/azure"
	"github.com/mbeacom/groundstate/internal/verify"
)

// listerFactory builds the read-only blob lister; tests replace it.
var listerFactory = func(account string) (azure.Lister, error) {
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, err
	}
	return azure.NewBlobLister(account, cred)
}

// TargetEvidenceSchema versions the target evidence format.
const TargetEvidenceSchema = "groundstate.dev/evidence/target/v1alpha1"

// TargetEvidence names what was checked and with which credential; it
// holds no token, key or state.
type TargetEvidence struct {
	Schema         string    `json:"schema"`
	Workspace      string    `json:"workspace"`
	GeneratedAt    time.Time `json:"generatedAt"`
	Groundstate    string    `json:"groundstateVersion"`
	Mode           string    `json:"mode"`
	StorageAccount string    `json:"storageAccount"`
	Credential     string    `json:"credential"`
	// CredentialClientID is AZURE_CLIENT_ID when the credential came from the
	// environment or a managed identity; empty for az login.
	CredentialClientID string            `json:"credentialClientId,omitempty"`
	Result             azure.CheckResult `json:"result"`
	Notes              []string          `json:"notes"`
}

type targetOpts struct {
	workspaces []string
	dryRun     bool
}

func newTargetCmd(g *globals) *cobra.Command {
	o := &targetOpts{}
	cmd := &cobra.Command{
		Use:   "target",
		Short: "Check that each workspace's backend container exists and can be read (check-only, spec §4.7)",
		Long: "For each planned workspace, lists its key in target.backend.storageAccount/<container>\n" +
			"with an Entra ID credential (DefaultAzureCredential; az login works). It creates,\n" +
			"writes and leases nothing. A container that is missing, or that the credential may\n" +
			"not list, blocks the workspace; otherwise it is recorded as targeted. Write and lease\n" +
			"access, and access for target.identity.clientId, are not proven by this check and are\n" +
			"listed as unverified in the evidence. Provisioning (target --apply) is M2.\n\n" +
			"Exit codes: 0 all targeted, 1 tool error, 2 a workspace failed, 3 a workspace blocked.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runTarget(cmd.Context(), cmd, g, o) },
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.workspaces, "workspace", nil, "workspace to check (repeatable; default every planned workspace)")
	f.BoolVar(&o.dryRun, "dry-run", false, "check, but record nothing and write no evidence")
	return cmd
}

func runTarget(ctx context.Context, cmd *cobra.Command, g *globals, o *targetOpts) error {
	if ctx == nil {
		ctx = context.Background()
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
	explicit := len(o.workspaces) > 0
	sel, err := selectWorkspaces(m, o.workspaces)
	if err != nil {
		return err
	}

	// Decide everything before contacting Azure.
	var jobs []*manifest.Workspace
	var results []planResult
	for _, ws := range sel {
		skip := func(note string) {
			results = append(results, planResult{Name: ws.Name, Strategy: ws.Strategy, Phase: ws.Status.Phase, Skipped: true, Notes: []string{note}})
		}
		switch {
		case ws.Strategy == manifest.StrategyDefer:
			if explicit {
				return toolErr("workspace %q has strategy defer; it is never targeted", ws.Name)
			}
			continue
		case targetable(ws.Status):
			jobs = append(jobs, ws)
		case ws.Status.Phase.IsTerminalError() && ws.Status.LastGoodPhase != manifest.PhaseDiscovered:
			// Blocked by a later step (move, reconstruct, ...): its reason
			// stays, and so does the phase it may resume from.
			skip(fmt.Sprintf("%s after %s by a later step: re-run that step", ws.Status.Phase, ws.Status.LastGoodPhase))
		case pastTargeted(ws):
			skip(fmt.Sprintf("already %s; nothing to check", ws.Status.Phase))
		default:
			if explicit {
				return toolErr("workspace %q is %s: run plan first", ws.Name, ws.Status.Phase)
			}
			skip(fmt.Sprintf("%s; run plan first", ws.Status.Phase))
		}
	}

	account := m.Target.Backend.StorageAccount
	var lister azure.Lister
	if len(jobs) > 0 {
		if lister, err = listerFactory(account); err != nil {
			return toolErr("credential: %w", err)
		}
	}

	var outcomes []verify.Outcome
	for _, ws := range jobs {
		cr, err := azure.Check(ctx, lister, account, ws.Container, ws.Key)
		if err != nil {
			// Nothing is recorded: the error says nothing about the target.
			return toolErr("workspace %q: %w", ws.Name, err)
		}
		t := now()
		ev := TargetEvidence{Schema: TargetEvidenceSchema, Workspace: ws.Name, GeneratedAt: t.UTC(), Groundstate: Version,
			Mode: "check-only", StorageAccount: account, Credential: "DefaultAzureCredential", CredentialClientID: os.Getenv("AZURE_CLIENT_ID"),
			Result: cr, Notes: targetNotes(ws, cr)}

		phase, outcome := manifest.PhaseTargeted, verify.OutcomeVerified
		switch cr.Outcome {
		case azure.CheckBlocked:
			phase, outcome = manifest.PhaseBlocked, verify.OutcomeBlocked
		case azure.CheckFailed:
			phase, outcome = manifest.PhaseFailed, verify.OutcomeFailed
		}
		outcomes = append(outcomes, outcome)
		r := planResult{Name: ws.Name, Strategy: ws.Strategy, Phase: phase, Reason: cr.Reason, Notes: ev.Notes}
		if !o.dryRun {
			rel, err := evidence.Write(root, ws.Name, "target", t, ev)
			if err != nil {
				return toolErr("workspace %q: write evidence: %w", ws.Name, err)
			}
			if err := ws.Record(phase, cr.Reason, t); err != nil {
				return toolErr("workspace %q: %w", ws.Name, err)
			}
			if phase.IsTerminalError() {
				// A failed re-check revokes targeted: the last good phase is
				// planned, so move and reconstruct cannot step past the block.
				ws.Status.LastGoodPhase = manifest.PhasePlanned
			}
			ws.Status.Evidence, ws.Status.Plan = rel, nil
			if err := m.Save(g.manifest); err != nil {
				return toolErr("save manifest: %w", err)
			}
			r.Evidence = rel
		}
		results = append(results, r)
	}

	if g.output == "json" {
		if err := writeJSON(cmd.OutOrStdout(), results); err != nil {
			return err
		}
	} else {
		out := cmd.OutOrStdout()
		for _, r := range results {
			line := fmt.Sprintf("%s: %s", r.Name, r.Phase)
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

// targetable reports whether target may (re)check the workspace: it is
// planned or targeted, or was failed/blocked by target itself (last good
// phase planned).
func targetable(st manifest.Status) bool {
	if st.Phase.IsTerminalError() {
		return st.LastGoodPhase == manifest.PhasePlanned
	}
	return st.Phase == manifest.PhasePlanned || st.Phase == manifest.PhaseTargeted
}

// pastTargeted reports whether the workspace's (last good) phase comes after
// targeted in its sequence, so re-checking it would be a regression.
func pastTargeted(ws *manifest.Workspace) bool {
	seq, ok := manifest.Sequence(ws.Strategy)
	if !ok {
		return false
	}
	p := ws.Status.Phase
	if p.IsTerminalError() {
		p = ws.Status.LastGoodPhase
	}
	ti, pi := -1, -1
	for i, x := range seq {
		if x == manifest.PhaseTargeted {
			ti = i
		}
		if x == p {
			pi = i
		}
	}
	return ti >= 0 && pi > ti
}

func targetNotes(ws *manifest.Workspace, cr azure.CheckResult) []string {
	notes := []string{}
	if cr.Outcome != azure.CheckOK {
		return notes
	}
	if cr.KeyExists {
		switch ws.Strategy {
		case manifest.StrategyMove:
			notes = append(notes, fmt.Sprintf("%s/%s already exists; move compares its lineage and serial before pushing (§4.2)", cr.Container, cr.Key))
		case manifest.StrategyReconstruct:
			notes = append(notes, fmt.Sprintf("%s/%s already exists; reconstruct --apply-imports treats addresses already in it as resolved", cr.Container, cr.Key))
		}
		if cr.KeyLease == "leased" {
			notes = append(notes, "the key blob is leased (state locked): a run may be in progress")
		}
	}
	for _, u := range cr.Unverified {
		notes = append(notes, "unverified: "+u)
	}
	return notes
}
