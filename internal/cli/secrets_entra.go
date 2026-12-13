package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/spf13/cobra"

	"github.com/mbeacom/groundstate/internal/entra"
	"github.com/mbeacom/groundstate/internal/evidence"
	"github.com/mbeacom/groundstate/internal/manifest"
)

// EntraEvidenceSchema versions the Entra trust report evidence.
const EntraEvidenceSchema = "groundstate.dev/evidence/entra/v1alpha1"

// tenantEvidenceDir holds tenant-wide evidence; a leading underscore is
// not a valid workspace name, so it cannot collide with one.
const tenantEvidenceDir = "_tenant"

// EntraEvidence records the report: names, IDs and metadata only.
type EntraEvidence struct {
	Schema        string       `json:"schema"`
	GeneratedAt   time.Time    `json:"generatedAt"`
	Groundstate   string       `json:"groundstateVersion"`
	Subscriptions []string     `json:"subscriptions,omitempty"`
	Report        entra.Report `json:"report"`
}

// entraFactory builds the read-only clients; tests replace it.
var entraFactory = func(subscriptions []string) (entra.Directory, []entra.Identities, error) {
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, nil, err
	}
	var ids []entra.Identities
	for _, s := range subscriptions {
		ids = append(ids, entra.ManagedIdentities{Cred: cred, SubscriptionID: s})
	}
	return entra.Graph{Cred: cred}, ids, nil
}

type entraOpts struct {
	issuers       []string
	clientIDs     []string
	subscriptions []string
	noIdentities  bool
}

func newSecretsEntraCmd(g *globals) *cobra.Command {
	o := &entraOpts{}
	cmd := &cobra.Command{
		Use:   "entra",
		Short: "Find Entra federated credentials that trust HCP/TFE, and those apps' secrets (read-only)",
		Long: "Lists every federated identity credential whose issuer is HCP Terraform (" + entra.HCPIssuer + ")\n" +
			"or the manifest's TFE host, on app registrations (Microsoft Graph) and on user-assigned\n" +
			"managed identities in the target subscription (ARM), plus the password and certificate\n" +
			"credentials of those apps. It reads only, never prints secret material, and changes nothing.\n" +
			"Uses DefaultAzureCredential (az login works); Graph needs directory read access.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runSecretsEntra(cmd.Context(), cmd, g, o) },
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.issuers, "issuer", nil, "another issuer URL to match (repeatable)")
	f.StringArrayVar(&o.clientIDs, "client-id", nil, "client ID of an app HCP used by secret or certificate (repeatable)")
	f.StringArrayVar(&o.subscriptions, "subscription", nil, "subscription to scan for managed identities (repeatable; default: the manifest's target subscription only — pass every subscription your workloads use)")
	f.BoolVar(&o.noIdentities, "no-managed-identities", false, "skip managed identities")
	return cmd
}

func runSecretsEntra(ctx context.Context, cmd *cobra.Command, g *globals, o *entraOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m, err := manifest.Load(g.manifest)
	if err != nil {
		return toolErr("%w", err)
	}
	issuers := []string{entra.HCPIssuer}
	if h := m.Source.Hostname; h != "" && !strings.EqualFold(h, manifest.DefaultHCPHostname) {
		issuers = append(issuers, "https://"+h)
	}
	issuers = append(issuers, o.issuers...)
	var names []string
	for _, w := range m.Workspaces {
		names = append(names, w.Name)
	}
	subs := o.subscriptions
	if len(subs) == 0 && m.Target.Backend.SubscriptionID != "" {
		subs = []string{m.Target.Backend.SubscriptionID}
	}
	if o.noIdentities {
		subs = nil
	}
	dir, ids, err := entraFactory(subs)
	if err != nil {
		return toolErr("azure credentials: %v", err)
	}
	r, err := entra.Scan(ctx, dir, ids, entra.Options{Issuers: issuers, Workspaces: names, ClientIDs: o.clientIDs})
	if err != nil {
		return toolErr("%v", err)
	}
	t := now()
	rel, err := evidence.Write(filepath.Dir(g.manifest), tenantEvidenceDir, "entra", t,
		EntraEvidence{Schema: EntraEvidenceSchema, GeneratedAt: t.UTC(), Groundstate: Version, Subscriptions: subs, Report: r})
	if err != nil {
		return toolErr("write evidence: %w", err)
	}
	if g.output == "json" {
		return writeJSON(cmd.OutOrStdout(), r)
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "issuers: %s (plus any credential with an HCP-shaped subject)\n", strings.Join(r.Issuers, ", "))
	for _, s := range r.Scanned {
		fmt.Fprintf(out, "scanned: %s\n", s)
	}
	for _, s := range r.Incomplete {
		fmt.Fprintf(out, "INCOMPLETE: %s\n", s)
	}
	if len(r.Trusts) == 0 {
		fmt.Fprintln(out, "no HCP/TFE trusts found in what was scanned (only the scopes above)")
	}
	for _, tr := range r.Trusts {
		fmt.Fprintf(out, "TRUST %s %q (client %s): credential %q, issuer %s, subject %q, matched by %s", tr.OwnerKind, tr.Owner, tr.ClientID, tr.Credential.Name, tr.Credential.Issuer, tr.Credential.Subject, tr.Match)
		if len(tr.Workspaces) > 0 {
			fmt.Fprintf(out, ", workspace %s", strings.Join(tr.Workspaces, ","))
		}
		fmt.Fprintf(out, "\n  %s\n", tr.Action)
	}
	for _, a := range r.Apps {
		fmt.Fprintf(out, "APP %q (client %s, %s): %d credentials\n", a.App, a.ClientID, a.Why, len(a.Creds))
		for _, c := range a.Creds {
			fmt.Fprintf(out, "  %s %s %q expires %s\n", c.Kind, c.KeyID, c.DisplayName, c.EndDateTime)
		}
		fmt.Fprintf(out, "  %s\n", a.Action)
	}
	for _, n := range r.Notes {
		fmt.Fprintf(out, "note: %s\n", n)
	}
	fmt.Fprintf(out, "evidence: %s\n", rel)
	return nil
}
