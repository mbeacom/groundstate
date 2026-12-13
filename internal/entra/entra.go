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
	"fmt"
	"regexp"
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
// credentials, for one subscription. It returns what it could read plus
// notes for what it could not; err means nothing could be listed.
type Identities interface {
	Scope() string
	List(ctx context.Context) ([]Identity, []string, error)
}

// hcpSubjectRE is the subject HCP Terraform and TFE put in workload
// identity tokens. A credential with this subject shape is reported even
// when its issuer is not one we were told about (another HCP region, a TFE
// host missing from the manifest).
var hcpSubjectRE = regexp.MustCompile(`^organization:[^:]+:project:.+:workspace:[^:]+:run_phase:[^:]+$`)

// Trust is one federated credential that trusts an HCP/TFE issuer.
type Trust struct {
	OwnerKind string `json:"ownerKind"` // "app" or "managed-identity"
	Owner     string `json:"owner"`     // display or resource name
	ClientID  string `json:"clientId"`
	// Ref is the app object ID or the identity's resource ID.
	Ref        string `json:"ref"`
	Credential FIC    `json:"credential"`
	// Match is "issuer" or "subject-shape" (unknown issuer, HCP-style subject).
	Match      string   `json:"match"`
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
	Issuers []string `json:"issuers"`
	// Scanned names what was read, so an empty Trusts is never mistaken
	// for "the tenant is clean".
	Scanned []string   `json:"scanned"`
	Trusts  []Trust    `json:"trusts"`
	Apps    []AppCreds `json:"appCredentials"`
	// Incomplete lists what could not be read.
	Incomplete []string `json:"incomplete,omitempty"`
	Notes      []string `json:"notes,omitempty"`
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

// Scan reads apps and managed identities and reports every federated
// credential trusting one of opts.Issuers (or carrying an HCP-shaped
// subject), plus the password/certificate credentials of those apps and of
// opts.ClientIDs. A source that fails is recorded in Incomplete and the
// rest is still reported; err only when nothing could be read.
func Scan(ctx context.Context, dir Directory, ids []Identities, opts Options) (Report, error) {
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

	match := func(f FIC) string {
		switch {
		case want[normIssuer(f.Issuer)]:
			return "issuer"
		case hcpSubjectRE.MatchString(f.Subject):
			return "subject-shape"
		}
		return ""
	}
	trust := func(kind, owner, clientID, ref string, f FIC, how string) Trust {
		t := Trust{OwnerKind: kind, Owner: owner, ClientID: clientID, Ref: ref, Credential: f, Match: how}
		if kind == "app" {
			t.Action = fmt.Sprintf("Export it (az ad app federated-credential list --id %s -o json), then delete it (az ad app federated-credential delete --id %s --federated-credential-id %s): anyone who can mint tokens from this issuer can act as this identity.", clientID, clientID, f.Name)
		} else {
			t.Action = fmt.Sprintf("Export it (az identity federated-credential list --ids %s -o json), then delete it by name (%s): anyone who can mint tokens from this issuer can act as this identity.", ref, f.Name)
		}
		if how == "subject-shape" {
			t.Action += " Its issuer was not in the list, but the subject has HCP's shape: confirm the issuer is an HCP/TFE host."
		}
		if f.Subject == "" {
			t.Action += " It uses a claims-matching expression; inspect which workspaces it admits."
		} else if ws := subjectWorkspace(f.Subject); ws != "" && known[ws] {
			t.Workspaces = []string{ws}
		}
		return t
	}

	var failures int
	apps, err := dir.Applications(ctx)
	if err != nil {
		failures++
		r.Incomplete = append(r.Incomplete, "app registrations (Microsoft Graph) could not be read: "+err.Error())
	} else {
		r.Scanned = append(r.Scanned, fmt.Sprintf("app registrations (Microsoft Graph): %d", len(apps)))
	}
	for _, a := range apps {
		trusted := false
		for _, f := range a.FICs {
			if how := match(f); how != "" {
				trusted = true
				r.Trusts = append(r.Trusts, trust("app", a.DisplayName, a.AppID, a.ObjectID, f, how))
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
	if err == nil {
		for c := range extra {
			r.Notes = append(r.Notes, "client ID "+c+" was not found among app registrations you can read")
		}
	}

	if len(ids) == 0 {
		r.Incomplete = append(r.Incomplete, "managed identities were not scanned (no subscription)")
	}
	for _, src := range ids {
		list, notes, err := src.List(ctx)
		r.Incomplete = append(r.Incomplete, notes...)
		if err != nil {
			failures++
			r.Incomplete = append(r.Incomplete, "managed identities in "+src.Scope()+" could not be listed: "+err.Error())
			continue
		}
		r.Scanned = append(r.Scanned, fmt.Sprintf("managed identities in %s: %d", src.Scope(), len(list)))
		for _, id := range list {
			for _, f := range id.FICs {
				if how := match(f); how != "" {
					r.Trusts = append(r.Trusts, trust("managed-identity", id.Name, id.ClientID, id.ResourceID, f, how))
				}
			}
		}
	}
	if failures > 0 && failures == 1+len(ids) {
		return Report{}, fmt.Errorf("nothing could be read: %s", strings.Join(r.Incomplete, "; "))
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
