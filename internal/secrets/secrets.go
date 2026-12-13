// Package secrets builds the value-free variable and secret inventory and
// rotation report of ADR-0008 (proposed). It never reads, keeps or emits a
// value: inputs come from internal/config (names only), and state is
// decoded into types that have no field for attribute or output values.
//
// It reports; it does not rotate, write to Key Vault, or call Azure.
package secrets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	version "github.com/hashicorp/go-version"

	"github.com/mbeacom/groundstate/internal/config"
	"github.com/mbeacom/groundstate/internal/state"
)

// Kind is what an item is.
type Kind string

const (
	KindInput      Kind = "input"               // a declared variable
	KindUndeclared Kind = "undeclared-input"    // set in tfvars, not declared
	KindProvider   Kind = "provider-credential" // env vars a provider needs
	KindState      Kind = "state-secret"        // a resource holding secret attributes
	KindOutput     Kind = "sensitive-output"
	KindArtifact   Kind = "secret-artifact" // a file that holds values in plaintext
)

// Sensitivity is how sure we are an item is secret.
type Sensitivity string

const (
	Sensitive    Sensitivity = "sensitive"     // declared sensitive
	LikelySecret Sensitivity = "likely-secret" // name suggests a secret
	Unknown      Sensitivity = "unknown"       // treated as sensitive
	NotSensitive Sensitivity = "not-sensitive"
)

// Rotation classes (ADR-0008).
const (
	RotateAtSource    = "rotate-at-source"
	RotateInTerraform = "rotate-in-terraform"
	RotateInEntra     = "rotate-in-entra"
	RotateUnknown     = "unknown"
	RotateNone        = "none"
	ProtectArtifact   = "protect"
)

// Item is one line of the inventory. It holds names and paths only.
type Item struct {
	Kind        Kind        `json:"kind"`
	Name        string      `json:"name"`
	Sensitivity Sensitivity `json:"sensitivity"`
	Required    bool        `json:"required,omitempty"`
	// Source says where the name was found.
	Source string `json:"source"`
	// Paths are attribute paths for state secrets, e.g. "result".
	Paths []string `json:"paths,omitempty"`
	// KeyVaultSecret and Wiring are proposals for inputs.
	KeyVaultSecret string `json:"keyVaultSecret,omitempty"`
	Wiring         string `json:"wiring,omitempty"`
	Rotation       string `json:"rotation"`
	Step           string `json:"step"`
}

// Report is the inventory for one workspace.
type Report struct {
	Workspace string `json:"workspace"`
	Items     []Item `json:"items"`
	// Incomplete lists why the inventory may be missing items.
	Incomplete []string `json:"incomplete,omitempty"`
}

// Counts summarizes a report.
func (r Report) Counts() (inputs, secrets, rotations int) {
	for _, it := range r.Items {
		if it.Kind == KindInput || it.Kind == KindUndeclared {
			inputs++
		}
		if it.Sensitivity != NotSensitive {
			secrets++
		}
		if it.Rotation != RotateNone && it.Rotation != ProtectArtifact {
			rotations++
		}
	}
	return
}

var likelySecretRE = regexp.MustCompile(`(?i)(passw(or)?d|secret|token|api_?key|private_?key|access_?key|sas|conn(ection)?_?str|credential|cert|pat$|pwd)`)

func sensitivityFor(name string, declared bool) Sensitivity {
	switch {
	case declared:
		return Sensitive
	case likelySecretRE.MatchString(name):
		return LikelySecret
	}
	return NotSensitive
}

var kvUnsafe = regexp.MustCompile(`[^0-9A-Za-z-]+`)

// keyVaultName proposes a Key Vault secret name (1-127 of [0-9A-Za-z-]).
func keyVaultName(workspace, variable string) string {
	n := strings.Trim(kvUnsafe.ReplaceAllString(workspace+"--"+variable, "-"), "-")
	if len(n) > 127 {
		n = n[:127]
	}
	return n
}

// providerCreds maps a provider local name to the env vars it reads and
// what to do with them. Unlisted providers get a generic "check" item.
var providerCreds = map[string]struct{ env, rotation, step string }{
	"azurerm": {"ARM_CLIENT_ID, ARM_TENANT_ID, ARM_SUBSCRIPTION_ID, ARM_USE_OIDC", RotateInEntra,
		"Use OIDC (ARM_USE_OIDC=true) with a federated credential for the new pipeline. If HCP held ARM_CLIENT_SECRET or a certificate for this app, delete that credential in Entra; delete any federated credential whose issuer is app.terraform.io."},
	"azuread":    {"ARM_CLIENT_ID, ARM_TENANT_ID, ARM_USE_OIDC", RotateInEntra, "Same identity as azurerm: OIDC, and remove secrets and app.terraform.io trusts HCP held."},
	"azapi":      {"ARM_CLIENT_ID, ARM_TENANT_ID, ARM_SUBSCRIPTION_ID, ARM_USE_OIDC", RotateInEntra, "Same identity as azurerm: OIDC, and remove secrets and app.terraform.io trusts HCP held."},
	"github":     {"GITHUB_TOKEN or GITHUB_APP_*", RotateAtSource, "Revoke the token or app key HCP held; issue a new one into Key Vault."},
	"tfe":        {"TFE_TOKEN", RotateAtSource, "Revoke every HCP/TFE API token; it is part of the incident."},
	"datadog":    {"DD_API_KEY, DD_APP_KEY", RotateAtSource, "Revoke and reissue both keys in Datadog."},
	"helm":       {"(kubeconfig)", RotateAtSource, "Rotate the cluster credentials HCP used."},
	"kubernetes": {"(kubeconfig)", RotateAtSource, "Rotate the cluster credentials HCP used."},
}

// Providers that need no credentials.
var noCreds = map[string]bool{"random": true, "tls": true, "null": true, "terraform": true, "time": true, "local": true, "archive": true, "http": true, "external": true, "cloudinit": true}

type secretType struct{ rotation, step string }

// secretTypes are resource types known to hold generated or issued secrets
// in state. A type absent here but with sensitive_attributes is reported
// with rotation "unknown".
var secretTypes = map[string]secretType{
	"random_password":                    {RotateInTerraform, "After verify: apply -replace for %s (add the instance key for count/for_each), then update every consumer."},
	"random_string":                      {RotateInTerraform, "If used as a secret: apply -replace for %s after verify (add the instance key for count/for_each)."},
	"tls_private_key":                    {RotateInTerraform, "After verify: apply -replace for %s and reissue anything signed with it."},
	"tls_self_signed_cert":               {RotateInTerraform, "After verify: apply -replace for %s."},
	"azuread_application_password":       {RotateInTerraform, "After verify: apply -replace for %s; better, replace the password with a federated credential."},
	"azuread_service_principal_password": {RotateInTerraform, "After verify: apply -replace for %s; better, replace the password with a federated credential."},
	"azuread_application_certificate":    {RotateInTerraform, "After verify: issue a new certificate and apply."},
	"azurerm_storage_account":            {RotateAtSource, "Regenerate both access keys of %s (one at a time, moving consumers between them); better, disable shared-key access."},
	"azurerm_key_vault_secret":           {RotateAtSource, "Issue a new value for %s at its real source, then update the input that feeds it."},
	"azurerm_cosmosdb_account":           {RotateAtSource, "Regenerate each key kind of %s, one at a time."},
	"azurerm_redis_cache":                {RotateAtSource, "Regenerate the primary and secondary access keys of %s, one at a time."},
	"azurerm_container_registry":         {RotateAtSource, "Regenerate the admin credentials of %s, or disable the admin user."},
	"azurerm_servicebus_namespace":       {RotateAtSource, "Regenerate the authorization rule keys of %s."},
	"azurerm_eventhub_namespace":         {RotateAtSource, "Regenerate the authorization rule keys of %s."},
	"azurerm_kubernetes_cluster":         {RotateAtSource, "Rotate the cluster certificates of %s and any kubeconfig HCP stored."},
	"azurerm_mssql_server":               {RotateInTerraform, "Change the admin password input for %s and apply after verify; better, use Entra-only auth."},
	"azurerm_postgresql_flexible_server": {RotateInTerraform, "Change the admin password input for %s and apply after verify."},
	"azurerm_mysql_flexible_server":      {RotateInTerraform, "Change the admin password input for %s and apply after verify."},
	"azurerm_linux_virtual_machine":      {RotateInTerraform, "Change the admin password/SSH key input for %s and apply after verify."},
	"azurerm_windows_virtual_machine":    {RotateInTerraform, "Change the admin password input for %s and apply after verify."},
	"azurerm_search_service":             {RotateAtSource, "Regenerate the admin keys of %s."},
	"azurerm_cognitive_account":          {RotateAtSource, "Regenerate the access keys of %s, one at a time."},
}

// Build assembles the report. raw is the workspace's state, or nil when no
// usable state is available (the report is then marked incomplete).
func Build(workspace string, mod config.Module, vars []config.VarFile, raw []byte, stateFile string) Report {
	r := Report{Workspace: workspace}
	unsourced := false
	declared := map[string]bool{}
	setBy := map[string][]string{}
	for _, vf := range vars {
		if vf.Unreadable {
			r.Incomplete = append(r.Incomplete, vf.File+" does not parse; the names it sets are unknown")
		}
		for _, n := range vf.Names {
			setBy[n] = append(setBy[n], vf.File)
		}
	}

	for _, v := range mod.Variables {
		declared[v.Name] = true
		it := Item{Kind: KindInput, Name: v.Name, Sensitivity: sensitivityFor(v.Name, v.Sensitive), Required: v.Required,
			Source: "variable block", Wiring: "TF_VAR_" + v.Name}
		files := setBy[v.Name]
		if it.Sensitivity == NotSensitive && v.Required && len(files) == 0 {
			// Its value lived only in HCP, where it may have been marked
			// sensitive: unknown counts as secret (ADR-0008).
			it.Sensitivity = Unknown
		}
		secret := it.Sensitivity == Sensitive || it.Sensitivity == LikelySecret
		switch {
		case secret:
			it.KeyVaultSecret = keyVaultName(workspace, v.Name)
			it.Rotation = RotateAtSource
			it.Step = "HCP held this value; presume it exposed. Issue a new value where it was created, store it as Key Vault secret " + it.KeyVaultSecret + ", and map it to " + it.Wiring + " in the pipeline."
			if len(files) > 0 {
				it.Step += " It is also set in " + strings.Join(files, ", ") + ": remove it from the repo and rotate it."
			}
		case len(files) > 0:
			it.Rotation = RotateNone
			it.Step = "Set in " + strings.Join(files, ", ") + ". HCP workspace variables and priority variable sets overwrite tfvars (and TFE ignores terraform.tfvars), so check HCP did not set a different value; files that aren't auto-loaded need -var-file."
		case v.Required:
			it.Rotation = RotateUnknown
			it.Step = "No default and no tfvars: the value lived only in HCP, possibly marked sensitive there. Re-enter it as " + it.Wiring + "; if it is a credential, issue a new one and store it in Key Vault as " + keyVaultName(workspace, v.Name) + "."
			unsourced = true
		default:
			it.Rotation = RotateNone
			it.Step = "Has a default; check HCP did not override it."
		}
		r.Items = append(r.Items, it)
	}
	var undeclared []string
	for n := range setBy {
		if !declared[n] {
			undeclared = append(undeclared, n)
		}
	}
	sort.Strings(undeclared)
	for _, n := range undeclared {
		r.Items = append(r.Items, Item{Kind: KindUndeclared, Name: n, Sensitivity: Unknown, Source: strings.Join(setBy[n], ", "),
			Rotation: RotateAtSource, Step: "Set in tfvars but not declared, so the engine ignores it; it may still be a secret committed to the repo. Rotate it and remove it."})
	}

	for _, p := range mod.Providers {
		if noCreds[p] {
			continue
		}
		pc, ok := providerCreds[p]
		if !ok {
			r.Items = append(r.Items, Item{Kind: KindProvider, Name: p, Sensitivity: Unknown, Source: "provider",
				Rotation: RotateUnknown, Step: "Check this provider's docs for the credentials HCP supplied, then rotate them."})
			continue
		}
		r.Items = append(r.Items, Item{Kind: KindProvider, Name: p + " (" + pc.env + ")", Sensitivity: Sensitive, Source: "provider",
			Rotation: pc.rotation, Step: pc.step})
	}
	if unsourced {
		r.Incomplete = append(r.Incomplete, "some required inputs have no visible source; tfvars passed with -var-file from outside the module directory are not read")
	}
	for _, f := range mod.Unread {
		r.Incomplete = append(r.Incomplete, f+" is not read (OpenTofu-only file); variables or providers it declares are missing")
	}
	if len(mod.ModuleCalls) > 0 {
		r.Incomplete = append(r.Incomplete, fmt.Sprintf("child modules (%s) are not scanned; their providers and generated secrets appear only through state", strings.Join(mod.ModuleCalls, ", ")))
	}

	if raw == nil {
		r.Incomplete = append(r.Incomplete, "no usable state: secrets Terraform generated or read (passwords, keys) are not listed")
	} else {
		items, notes := fromState(raw)
		r.Items = append(r.Items, items...)
		r.Incomplete = append(r.Incomplete, notes...)
		if stateFile != "" {
			r.Items = append(r.Items, Item{Kind: KindArtifact, Name: stateFile, Sensitivity: Sensitive, Source: "stateSource",
				Rotation: ProtectArtifact, Step: "State holds every secret above in plaintext. Keep the backup encrypted and access-controlled, and delete stray copies once the move is verified."})
		}
	}
	return r
}

// The state decoding types deliberately have no field for "value" or
// "attributes": the JSON decoder skips them, so values never enter memory
// we keep.
type stateDoc struct {
	TerraformVersion string `json:"terraform_version"`
	Outputs          map[string]struct {
		Sensitive bool `json:"sensitive"`
	} `json:"outputs"`
	Resources []struct {
		Module    string `json:"module"`
		Mode      string `json:"mode"`
		Type      string `json:"type"`
		Name      string `json:"name"`
		Instances []struct {
			SensitiveAttributes json.RawMessage `json:"sensitive_attributes"`
		} `json:"instances"`
	} `json:"resources"`
}

type pathStep struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

// renderPaths turns sensitive_attributes into attribute paths. Index keys
// are rendered as [*]: a map key could itself be sensitive.
func renderPaths(raw json.RawMessage) ([]string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	var paths [][]pathStep
	if err := json.Unmarshal(raw, &paths); err != nil {
		return nil, true // present but unrecognized shape
	}
	var out []string
	for _, p := range paths {
		var b strings.Builder
		for _, s := range p {
			if s.Type == "get_attr" {
				var name string
				if json.Unmarshal(s.Value, &name) == nil {
					if b.Len() > 0 {
						b.WriteByte('.')
					}
					b.WriteString(name)
					continue
				}
			}
			b.WriteString("[*]")
		}
		out = append(out, b.String())
	}
	return out, true
}

func fromState(raw []byte) ([]Item, []string) {
	var notes []string
	if k, _ := state.Classify(raw); k != state.KindState {
		return nil, []string{"the state source is " + string(k) + ", not readable state: " + k.Explain()}
	}
	var doc stateDoc
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&doc); err != nil {
		return nil, []string{"state does not decode"}
	}
	if v, err := version.NewVersion(doc.TerraformVersion); err == nil && v.LessThan(version.Must(version.NewVersion("0.15.0"))) {
		notes = append(notes, "state was written by "+doc.TerraformVersion+", before sensitive_attributes existed (0.15); only known secret types are listed")
	}
	byAddr := map[string]*Item{}
	var order []string
	for _, res := range doc.Resources {
		addr := res.Type + "." + res.Name
		if res.Mode == "data" {
			addr = "data." + addr
		}
		if res.Module != "" {
			addr = res.Module + "." + addr
		}
		set := map[string]bool{}
		for _, in := range res.Instances {
			ps, _ := renderPaths(in.SensitiveAttributes)
			for _, p := range ps {
				set[p] = true
			}
		}
		st, known := secretTypes[res.Type]
		if res.Mode == "data" {
			known = false // a data source reads a secret; it doesn't own it
		}
		if len(set) == 0 && !known {
			continue
		}
		it := byAddr[addr]
		if it == nil {
			it = &Item{Kind: KindState, Name: addr, Sensitivity: Sensitive, Source: "state"}
			if known {
				it.Rotation, it.Step = st.rotation, fmt.Sprintf(st.step, addr)
			} else if res.Mode == "data" {
				it.Rotation, it.Step = RotateAtSource, "A data source read this secret at plan time and HCP stored it in state; rotate it where it lives."
			} else {
				it.Rotation, it.Step = RotateUnknown, "Attributes derived from sensitive values; find where the value comes from and rotate it there."
			}
			byAddr[addr] = it
			order = append(order, addr)
		}
		for p := range set {
			it.Paths = append(it.Paths, p)
		}
	}
	var items []Item
	for _, a := range order {
		it := byAddr[a]
		sort.Strings(it.Paths)
		items = append(items, *it)
	}
	var outs []string
	for n, o := range doc.Outputs {
		if o.Sensitive {
			outs = append(outs, n)
		}
	}
	sort.Strings(outs)
	for _, n := range outs {
		items = append(items, Item{Kind: KindOutput, Name: "output." + n, Sensitivity: Sensitive, Source: "state",
			Rotation: RotateNone, Step: "Derived from a secret above; consumers reading it (terraform_remote_state, tfe_outputs) need the new value after rotation."})
	}
	return items, notes
}
