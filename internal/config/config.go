// Package config reads what a Terraform/OpenTofu root module declares:
// variables, resources, providers and module calls, plus the variable names
// that *.tfvars files set. It is shared by `secrets` (ADR-0008) and, later,
// `reconstruct` step 1 (spec §5).
//
// It is names-only by construction: variable defaults, descriptions and
// tfvars values are never copied into its types, so nothing built on it can
// leak them (ADR-0004 invariant 4).
package config

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/hashicorp/terraform-config-inspect/tfconfig"
)

// ErrUnreadable means the module could not be parsed. Its message never
// quotes configuration.
var ErrUnreadable = errors.New("configuration does not parse")

// ErrNoConfig means the directory has no *.tf or *.tf.json files.
var ErrNoConfig = errors.New("no *.tf files in the directory")

// Variable is a declared input variable, without its default or description.
type Variable struct {
	// The type expression is not kept: optional(T, default) embeds values.
	Name      string `json:"name"`
	Sensitive bool   `json:"sensitive"`
	// Required is true when the variable has no default.
	Required bool `json:"required"`
}

// Resource is a managed or data resource block.
type Resource struct {
	Mode     string `json:"mode"` // "managed" or "data"
	Type     string `json:"type"`
	Name     string `json:"name"`
	Provider string `json:"provider"` // local name, e.g. "azurerm"
}

// Address is the resource's address in the root module.
func (r Resource) Address() string {
	if r.Mode == "data" {
		return "data." + r.Type + "." + r.Name
	}
	return r.Type + "." + r.Name
}

// Module is a root module's declarations, sorted for stable output.
type Module struct {
	Variables []Variable `json:"variables"`
	Resources []Resource `json:"resources"`
	// Providers are the local names of required or configured providers.
	Providers   []string `json:"providers"`
	ModuleCalls []string `json:"moduleCalls,omitempty"`
	// Unread lists config files present but not read (*.tofu,
	// *.tofu.json: OpenTofu loads them, terraform-config-inspect doesn't).
	Unread []string `json:"unread,omitempty"`
}

// Load reads the root module in dir (not its child modules).
func Load(dir string) (Module, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Module{}, err
	}
	var unread []string
	hasTF := false
	for _, e := range entries {
		n := e.Name()
		switch {
		case strings.HasSuffix(n, ".tf") || strings.HasSuffix(n, ".tf.json"):
			hasTF = true
		case strings.HasSuffix(n, ".tofu") || strings.HasSuffix(n, ".tofu.json"):
			unread = append(unread, n)
		}
	}
	if !hasTF {
		return Module{}, ErrNoConfig
	}
	m, diags := tfconfig.LoadModule(dir)
	if diags.HasErrors() {
		return Module{}, ErrUnreadable
	}
	out := Module{Unread: unread}
	for _, v := range m.Variables {
		out.Variables = append(out.Variables, Variable{Name: v.Name, Sensitive: v.Sensitive, Required: v.Required})
	}
	add := func(mode string, rs map[string]*tfconfig.Resource) {
		for _, r := range rs {
			out.Resources = append(out.Resources, Resource{Mode: mode, Type: r.Type, Name: r.Name, Provider: r.Provider.Name})
		}
	}
	add("managed", m.ManagedResources)
	add("data", m.DataResources)
	provs := map[string]bool{}
	for n := range m.RequiredProviders {
		provs[n] = true
	}
	for _, p := range m.ProviderConfigs {
		provs[p.Name] = true
	}
	for _, r := range out.Resources {
		if r.Provider != "" {
			provs[r.Provider] = true
		}
	}
	for p := range provs {
		out.Providers = append(out.Providers, p)
	}
	for n := range m.ModuleCalls {
		out.ModuleCalls = append(out.ModuleCalls, n)
	}
	sort.Slice(out.Variables, func(i, j int) bool { return out.Variables[i].Name < out.Variables[j].Name })
	sort.Slice(out.Resources, func(i, j int) bool { return out.Resources[i].Address() < out.Resources[j].Address() })
	sort.Strings(out.Providers)
	sort.Strings(out.ModuleCalls)
	return out, nil
}

// VarFile is one *.tfvars(.json) file and the variable names it sets.
type VarFile struct {
	File string `json:"file"` // base name
	// Auto is true for files the engine loads without -var-file:
	// terraform.tfvars(.json) and *.auto.tfvars(.json).
	Auto  bool     `json:"auto"`
	Names []string `json:"names"`
	// Unreadable is set when the file does not parse; Names is then empty.
	Unreadable bool `json:"unreadable,omitempty"`
}

// VarFiles lists the *.tfvars and *.tfvars.json files directly in dir and
// the names each sets. Values are never evaluated or kept.
func VarFiles(dir string) ([]VarFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []VarFile
	for _, e := range entries {
		n := e.Name()
		isJSON := strings.HasSuffix(n, ".tfvars.json")
		if !e.Type().IsRegular() || (!strings.HasSuffix(n, ".tfvars") && !isJSON) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		vf := VarFile{File: n, Auto: n == "terraform.tfvars" || n == "terraform.tfvars.json" ||
			strings.HasSuffix(n, ".auto.tfvars") || strings.HasSuffix(n, ".auto.tfvars.json")}
		var f *hcl.File
		var diags hcl.Diagnostics
		if isJSON {
			f, diags = hcljson.Parse(src, n)
		} else {
			f, diags = hclsyntax.ParseConfig(src, n, hcl.InitialPos)
		}
		if diags.HasErrors() {
			vf.Unreadable = true
			out = append(out, vf)
			continue
		}
		attrs, diags := f.Body.JustAttributes()
		if diags.HasErrors() {
			vf.Unreadable = true
		}
		for name := range attrs {
			vf.Names = append(vf.Names, name)
		}
		sort.Strings(vf.Names)
		out = append(out, vf)
	}
	return out, nil
}
