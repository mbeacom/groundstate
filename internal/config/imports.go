package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Import is an import block found in config.
type Import struct {
	To   string `json:"to"`
	ID   string `json:"id,omitempty"` // empty when not a literal
	File string `json:"file"`
	Line int    `json:"line"`
	// ForEach: the block uses for_each, so To is the block address
	// (type.name) and every instance of it counts as covered; ID is empty.
	ForEach bool `json:"forEach,omitempty"`
}

// ParseImports returns the import blocks in one HCL file. A for_each block
// is returned with its block address (it covers every instance). Blocks
// whose `to` isn't a static address are noted and skipped.
func ParseImports(src []byte, name string) ([]Import, []string, error) {
	f, diags := hclsyntax.ParseConfig(src, name, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, nil, fmt.Errorf("%w: %s does not parse", ErrUnreadable, name)
	}
	var out []Import
	var notes []string
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		if b.Type != "import" {
			continue
		}
		at := fmt.Sprintf("%s:%d", name, b.TypeRange.Start.Line)
		to := b.Body.Attributes["to"]
		if to == nil {
			continue
		}
		if b.Body.Attributes["for_each"] != nil {
			expr := to.Expr
			if ix, ok := expr.(*hclsyntax.IndexExpr); ok {
				expr = ix.Collection
			}
			addr, ok := renderAddress(expr)
			if !ok || strings.Count(addr, ".") != 1 || strings.Contains(addr, "[") {
				notes = append(notes, "import block with for_each at "+at+" has a `to` that is not resource.name[key]")
				continue
			}
			out = append(out, Import{To: addr, File: name, Line: b.TypeRange.Start.Line, ForEach: true})
			continue
		}
		addr, ok := renderAddress(to.Expr)
		if !ok {
			notes = append(notes, "import block at "+at+" has a `to` that is not a static address")
			continue
		}
		imp := Import{To: addr, File: name, Line: b.TypeRange.Start.Line}
		if a := b.Body.Attributes["id"]; a != nil {
			if v, ok := literal(a.Expr, nil); ok && v.Type() == cty.String {
				imp.ID = v.AsString()
			}
		}
		out = append(out, imp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].To < out[j].To })
	return out, notes, nil
}

// UserImports reads import blocks from every .tf file in dir except skip
// (groundstate's own file).
func UserImports(dir, skip string) ([]Import, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var out []Import
	var notes []string
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".tf") || n == skip {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return nil, nil, err
		}
		imps, ns, err := ParseImports(src, n)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, imps...)
		notes = append(notes, ns...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].To < out[j].To })
	return out, notes, nil
}

// renderAddress renders a static traversal the way instance addresses are
// rendered (keys quoted with hclQuote), so the two compare as strings.
func renderAddress(expr hcl.Expression) (string, bool) {
	tr, diags := hcl.AbsTraversalForExpr(expr)
	if diags.HasErrors() || len(tr) == 0 {
		return "", false
	}
	var b strings.Builder
	for _, step := range tr {
		switch s := step.(type) {
		case hcl.TraverseRoot:
			b.WriteString(s.Name)
		case hcl.TraverseAttr:
			b.WriteString("." + s.Name)
		case hcl.TraverseIndex:
			switch {
			case s.Key.Type() == cty.String:
				q, ok := hclQuote(s.Key.AsString())
				if !ok {
					return "", false
				}
				b.WriteString("[" + q + "]")
			case s.Key.Type() == cty.Number:
				bf := s.Key.AsBigFloat()
				n, acc := bf.Int64()
				if !bf.IsInt() || acc != 0 || n < 0 {
					return "", false
				}
				b.WriteString("[" + strconv.FormatInt(n, 10) + "]")
			default:
				return "", false
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}
