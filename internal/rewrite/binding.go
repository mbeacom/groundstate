package rewrite

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
)

// Binding is what a directory's configuration says about where its state
// lives. It holds names only.
type Binding struct {
	// Kind is "cloud", "remote", another backend label, or "" when the
	// directory has no binding.
	Kind         string `json:"kind"`
	Organization string `json:"organization,omitempty"`
	// Workspace is the literal workspaces.name, when there is exactly one.
	Workspace string `json:"workspace,omitempty"`
	// Problem is set when the binding cannot be mapped to one workspace
	// (prefix/tags, no name, several bindings, unparseable file).
	Problem string `json:"problem,omitempty"`
}

// HCP reports whether the binding points at HCP Terraform / TFE.
func (b Binding) HCP() bool { return b.Kind == "cloud" || b.Kind == "remote" }

// FindBinding reads the *.tf files directly in dir (not subdirectories).
func FindBinding(dir string) (Binding, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Binding{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var found []Binding
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(n, ".tf.json") || strings.HasSuffix(n, ".tofu") || strings.HasSuffix(n, ".tofu.json") {
			return Binding{Problem: n + ": JSON and .tofu configuration are not read; check this directory by hand"}, nil
		}
		if strings.HasSuffix(n, ".tf") && !e.Type().IsRegular() {
			return Binding{Problem: n + " is not a regular file (symlink?); check this directory by hand"}, nil
		}
		if !strings.HasSuffix(n, ".tf") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return Binding{}, err
		}
		f, diags := hclwrite.ParseConfig(src, e.Name(), hcl.InitialPos)
		if diags.HasErrors() {
			return Binding{Problem: e.Name() + " does not parse as HCL"}, nil
		}
		for _, b := range f.Body().Blocks() {
			if b.Type() != "terraform" {
				continue
			}
			for _, inner := range b.Body().Blocks() {
				var bd Binding
				switch inner.Type() {
				case "cloud":
					bd.Kind = "cloud"
				case "backend":
					if l := inner.Labels(); len(l) == 1 {
						bd.Kind = l[0]
					}
				default:
					continue
				}
				if bd.HCP() {
					bd.Organization, _ = literal(inner.Body().GetAttribute("organization"))
					name, why := boundWorkspace(inner)
					bd.Workspace, bd.Problem = name, why
				}
				found = append(found, bd)
			}
		}
	}
	switch len(found) {
	case 0:
		return Binding{}, nil
	case 1:
		return found[0], nil
	default:
		return Binding{Kind: found[0].Kind, Problem: "several cloud/backend blocks"}, nil
	}
}
