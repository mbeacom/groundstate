// Package entra finds, read-only, the Entra trust and credentials an HCP
// Terraform/TFE incident exposes (ADR-0008 item 3, proposed): federated
// identity credentials whose issuer is HCP or a TFE host, on app
// registrations and on user-assigned managed identities, and the password
// and certificate credentials of those apps.
//
// It never writes to Entra or Azure. It never decodes a credential's secret,
// hint (the first characters of a password) or key material: the types
// below have no field for them.
package entra

import (
	"context"
	"sort"
	"strings"
)

// HCPIssuer is HCP Terraform's workload identity token issuer.
const HCPIssuer = "https://app.terraform.io"

// FIC is a federated identity credential, as both Graph and ARM describe it.
type FIC struct {
	Name    string `json:"name"`
	Issuer  string `json:"issuer"`
	Subject string `json:"subject,omitempty"` // empty for claims-matching expressions
}

// Cred is a password or certificate credential's metadata.
type Cred struct {
	Kind        string `json:"kind"` // "password" or "certificate"
	KeyID       string `json:"keyId"`
	DisplayName string `json:"displayName,omitempty"`
	EndDateTime string `json:"endDateTime,omitempty"`
}

// App is an app registration.
type App struct {
	ObjectID    string
	AppID       string
	DisplayName string
	FICs        []FIC
	Creds       []Cred
}

// Identity is a user-assigned managed identity.
type Identity struct {
	ResourceID string
	Name       string
	ClientID   string
	FICs       []FIC
}

// Directory lists app registrations with their federated credentials.
type Directory interface {
	Applications(ctx context.Context) ([]App, error)
}

// Identities lists user-assigned managed identities with their federated
// credentials, for one subscription.
type Identities interface {
	List(ctx context.Context) ([]Identity, error)
}

// Trust is one federated credential that trusts an HCP/TFE issuer.
type Trust struct {
	OwnerKind string `json:"ownerKind"` // "app" or "managed-identity"
	Owner     string `json:"owner"`     // display or resource name
	ClientID  string `json:"clientId"`
	// Ref is the app object ID or the identity's resource ID.
	Ref        string   `json:"ref"`
	Credential FIC      `json:"credential"`
	Workspaces []string `json:"workspaces,omitempty"` // manifest workspaces the subject names
	Action     string   `json:"action"`
}

// AppCreds are the credentials of an app that HCP trusted or was told to use.
type AppCreds struct {
	App      string `json:"app"`
	ClientID string `json:"clientId"`
	Why      string `json:"why"`
	Creds    []Cred `json:"credentials"`
	Action   string `json:"action"`
}

// Report is the result of Scan.
type Report struct {
	Issuers []string   `json:"issuers"`
	Trusts  []Trust    `json:"trusts"`
	Apps    []AppCreds `json:"appCredentials"`
	Notes   []string   `json:"notes,omitempty"`
}

// Options selects what Scan looks for.
type Options struct {
	// Issuers to match, e.g. HCPIssuer and "https://tfe.example.com".
	Issuers []string
	// Workspaces are manifest workspace names, to map HCP subjects back.
	Workspaces []string
	// ClientIDs are extra apps whose credentials HCP may have held as
	// ARM_CLIENT_SECRET/certificates (for example the manifest's identity).
	ClientIDs []string
}

func normIssuer(s string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(s)), "/")
}

// subjectWorkspace extracts the workspace from an HCP subject,
// organization:<o>:project:<p>:workspace:<w>:run_phase:<phase>.
func subjectWorkspace(subject string) string {
	parts := strings.Split(subject, ":")
	for i := 0; i+1 < len(parts); i += 2 {
		if parts[i] == "workspace" {
			return parts[i+1]
		}
	}
	return ""
}

// Scan reads apps and (if ids is non-nil) managed identities and reports
// every federated credential trusting one of opts.Issuers, plus the
// password/certificate credentials of those apps and of opts.ClientIDs.
func Scan(ctx context.Context, dir Directory, ids Identities, opts Options) (Report, error) {
	r := Report{}
	want := map[string]bool{}
	for _, i := range opts.Issuers {
		n := normIssuer(i)
		if n != "" && !want[n] {
			want[n] = true
			r.Issuers = append(r.Issuers, n)
		}
	}
	sort.Strings(r.Issuers)
	known := map[string]bool{}
	for _, w := range opts.Workspaces {
		known[w] = true
	}
	extra := map[string]bool{}
	for _, c := range opts.ClientIDs {
		if c != "" {
			extra[strings.ToLower(c)] = true
		}
	}

	trust := func(kind, owner, clientID, ref string, f FIC) Trust {
		t := Trust{OwnerKind: kind, Owner: owner, ClientID: clientID, Ref: ref, Credential: f,
			Action: "Delete this federated credential: anyone who can mint tokens from this issuer can act as this identity."}
		if f.Subject == "" {
			t.Action += " It uses a claims-matching expression; inspect which workspaces it admits."
		} else if ws := subjectWorkspace(f.Subject); ws != "" && known[ws] {
			t.Workspaces = []string{ws}
		}
		return t
	}

	apps, err := dir.Applications(ctx)
	if err != nil {
		return Report{}, err
	}
	for _, a := range apps {
		trusted := false
		for _, f := range a.FICs {
			if want[normIssuer(f.Issuer)] {
				trusted = true
				r.Trusts = append(r.Trusts, trust("app", a.DisplayName, a.AppID, a.ObjectID, f))
			}
		}
		why := ""
		switch {
		case trusted:
			why = "trusts an HCP/TFE issuer"
		case extra[strings.ToLower(a.AppID)]:
			why = "named as an identity HCP used"
		}
		if why == "" {
			continue
		}
		ac := AppCreds{App: a.DisplayName, ClientID: a.AppID, Why: why, Creds: a.Creds}
		if len(a.Creds) == 0 {
			ac.Action = "No password or certificate credentials."
		} else {
			ac.Action = "HCP may have held any of these (as ARM_CLIENT_SECRET or a certificate). Delete them, or rotate them and store the new one in Key Vault; prefer a federated credential for the new pipeline."
		}
		r.Apps = append(r.Apps, ac)
		delete(extra, strings.ToLower(a.AppID))
	}
	for c := range extra {
		r.Notes = append(r.Notes, "client ID "+c+" was not found among app registrations you can read")
	}

	if ids == nil {
		r.Notes = append(r.Notes, "managed identities were not scanned (no subscription)")
	} else {
		list, err := ids.List(ctx)
		if err != nil {
			return Report{}, err
		}
		for _, id := range list {
			for _, f := range id.FICs {
				if want[normIssuer(f.Issuer)] {
					r.Trusts = append(r.Trusts, trust("managed-identity", id.Name, id.ClientID, id.ResourceID, f))
				}
			}
		}
	}
	sort.SliceStable(r.Trusts, func(i, j int) bool {
		if r.Trusts[i].Owner != r.Trusts[j].Owner {
			return r.Trusts[i].Owner < r.Trusts[j].Owner
		}
		return r.Trusts[i].Credential.Name < r.Trusts[j].Credential.Name
	})
	sort.Strings(r.Notes)
	return r, nil
}
