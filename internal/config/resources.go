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
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
)

// Instance is one resource instance a managed resource block declares.
type Instance struct {
	Address string `json:"address"`
	// Name and ResourceGroup are the `name` and `resource_group_name`
	// arguments when they evaluate to a literal from the config alone;
	// empty when they depend on variables, data sources or other resources.
	Name          string `json:"name,omitempty"`
	ResourceGroup string `json:"resourceGroup,omitempty"`
	// Parent is the literal name of the parent resource for child types
	// (ParentAttr), such as a subnet's virtual network.
	Parent string `json:"parent,omitempty"`
}

// ParentAttr names, for child resource types, the argument holding the
// parent's name. A child matches strongly only when this pins the parent.
var ParentAttr = map[string]string{
	"azurerm_subnet": "virtual_network_name",
}

// ResourceBlock is a managed resource block, with its instances expanded
// when count/for_each are statically known.
type ResourceBlock struct {
	Type      string     `json:"type"`
	Label     string     `json:"label"`
	File      string     `json:"file"`
	Line      int        `json:"line"`
	Instances []Instance `json:"instances,omitempty"`
	// Unexpanded is set when count/for_each can't be evaluated statically;
	// Instances is then empty.
	Unexpanded string `json:"unexpanded,omitempty"`
}

// Resources is the result of ManagedResources.
type Resources struct {
	Blocks []ResourceBlock
	// Incomplete names what wasn't read: child modules, .tf.json, .tofu.
	Incomplete []string
}

// staticFuncs are the only functions available when evaluating: pure type
// conversions commonly used in for_each.
var staticFuncs = map[string]function.Function{
	"toset":  stdlib.MakeToFunc(cty.Set(cty.DynamicPseudoType)),
	"tolist": stdlib.MakeToFunc(cty.List(cty.DynamicPseudoType)),
	"tomap":  stdlib.MakeToFunc(cty.Map(cty.DynamicPseudoType)),
}

// ManagedResources reads the root module's .tf files with hclsyntax and
// returns every managed resource block. It evaluates expressions against
// literals only: locals that are themselves literal, the names of
// azurerm_resource_group blocks with a literal name, each.key/each.value and
// count.index. Variables are never resolved, because their values can come
// from tfvars, the environment or (in HCP) workspace settings that override
// both.
func ManagedResources(dir string) (Resources, error) {
	var out Resources
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	type parsed struct {
		file string
		body *hclsyntax.Body
	}
	var files []parsed
	overridden := map[string]string{}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() {
			continue
		}
		switch {
		case isOverride(n):
			// Override files merge into other blocks; their effect isn't
			// modelled, so every address they touch is marked unexpanded.
			out.Incomplete = append(out.Incomplete, n+" is an override file: addresses it overrides are not matched")
			if src, err := os.ReadFile(filepath.Join(dir, n)); err == nil {
				if f, diags := hclsyntax.ParseConfig(src, n, hcl.InitialPos); !diags.HasErrors() {
					for _, b := range f.Body.(*hclsyntax.Body).Blocks {
						if b.Type == "resource" && len(b.Labels) == 2 {
							overridden[b.Labels[0]+"."+b.Labels[1]] = n
						}
					}
				}
			}
			continue
		case strings.HasSuffix(n, ".tf.json"), strings.HasSuffix(n, ".tofu"), strings.HasSuffix(n, ".tofu.json"):
			out.Incomplete = append(out.Incomplete, n+" was not read")
			continue
		case !strings.HasSuffix(n, ".tf"):
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return out, err
		}
		f, diags := hclsyntax.ParseConfig(src, n, hcl.InitialPos)
		if diags.HasErrors() {
			return out, fmt.Errorf("%w: %s does not parse", ErrUnreadable, n)
		}
		files = append(files, parsed{n, f.Body.(*hclsyntax.Body)})
	}
	if len(files) == 0 {
		return out, ErrNoConfig
	}

	// Literal locals, resolved iteratively so locals may use other locals.
	pending := map[string]hcl.Expression{}
	for _, f := range files {
		for _, b := range f.body.Blocks {
			if b.Type == "locals" {
				for name, a := range b.Body.Attributes {
					pending[name] = a.Expr
				}
			}
		}
	}
	locals := map[string]cty.Value{}
	for changed := true; changed; {
		changed = false
		ctx := &hcl.EvalContext{Variables: map[string]cty.Value{"local": cty.ObjectVal(locals)}, Functions: staticFuncs}
		for name, expr := range pending {
			if v, ok := literal(expr, ctx); ok {
				locals[name] = v
				delete(pending, name)
				changed = true
			}
		}
	}

	var blocks []*hclsyntax.Block
	fileOf := map[*hclsyntax.Block]string{}
	for _, f := range files {
		for _, b := range f.body.Blocks {
			switch {
			case b.Type == "resource" && len(b.Labels) == 2:
				blocks = append(blocks, b)
				fileOf[b] = f.file
			case b.Type == "module" && len(b.Labels) == 1:
				out.Incomplete = append(out.Incomplete, fmt.Sprintf("module %q (%s): resources in child modules are not matched yet", b.Labels[0], f.file))
			}
		}
	}

	declared := map[string]int{}
	for _, b := range blocks {
		declared[b.Labels[0]+"."+b.Labels[1]]++
	}

	// <type>.<label>.name resolves for any block with a literal name and no
	// count/for_each (declared once, not overridden), iteratively so a name
	// may use another block's name.
	names := map[string]map[string]cty.Value{}
	varsOf := func() map[string]cty.Value {
		v := map[string]cty.Value{"local": cty.ObjectVal(locals)}
		for t, labels := range names {
			v[t] = cty.ObjectVal(labels)
		}
		return v
	}
	for changed := true; changed; {
		changed = false
		ctx := &hcl.EvalContext{Variables: varsOf(), Functions: staticFuncs}
		for _, b := range blocks {
			t, l := b.Labels[0], b.Labels[1]
			if _, done := names[t][l]; done {
				continue
			}
			if b.Body.Attributes["count"] != nil || b.Body.Attributes["for_each"] != nil || declared[t+"."+l] > 1 || overridden[t+"."+l] != "" {
				continue
			}
			a := b.Body.Attributes["name"]
			if a == nil {
				continue
			}
			if v, ok := literal(a.Expr, ctx); ok && v.Type() == cty.String {
				if names[t] == nil {
					names[t] = map[string]cty.Value{}
				}
				names[t][l] = cty.ObjectVal(map[string]cty.Value{"name": v})
				changed = true
			}
		}
	}
	vars := varsOf()

	for _, b := range blocks {
		rb := ResourceBlock{Type: b.Labels[0], Label: b.Labels[1], File: fileOf[b], Line: b.TypeRange.Start.Line}
		addr := rb.Type + "." + rb.Label
		switch {
		case !hclsyntax.ValidIdentifier(rb.Type) || !hclsyntax.ValidIdentifier(rb.Label):
			rb.Unexpanded = "resource type or name is not a valid identifier"
		case declared[addr] > 1:
			rb.Unexpanded = "declared more than once"
		case overridden[addr] != "":
			rb.Unexpanded = "overridden in " + overridden[addr]
		}
		if rb.Unexpanded != "" {
			out.Blocks = append(out.Blocks, rb)
			continue
		}
		ctx := &hcl.EvalContext{Variables: vars, Functions: staticFuncs}
		inst := func(suffix string, extra map[string]cty.Value) {
			c := ctx.NewChild()
			c.Variables = extra
			rb.Instances = append(rb.Instances, Instance{
				Address:       addr + suffix,
				Name:          literalString(b.Body.Attributes["name"], c),
				ResourceGroup: literalString(b.Body.Attributes["resource_group_name"], c),
				Parent:        literalString(b.Body.Attributes[ParentAttr[rb.Type]], c),
			})
		}
		switch {
		case b.Body.Attributes["count"] != nil:
			v, ok := literal(b.Body.Attributes["count"].Expr, ctx)
			if !ok || v.Type() != cty.Number {
				rb.Unexpanded = "count is not a literal"
				break
			}
			bf := v.AsBigFloat()
			n, acc := bf.Int64()
			if !bf.IsInt() || acc != 0 || n < 0 || n > 10000 {
				rb.Unexpanded = "count is not a whole number in range"
				break
			}
			for i := 0; i < int(n); i++ {
				inst("["+strconv.Itoa(i)+"]", map[string]cty.Value{"count": cty.ObjectVal(map[string]cty.Value{"index": cty.NumberIntVal(int64(i))})})
			}
		case b.Body.Attributes["for_each"] != nil:
			v, ok := literal(b.Body.Attributes["for_each"].Expr, ctx)
			if !ok {
				rb.Unexpanded = "for_each is not a literal"
				break
			}
			keys, vals, err := forEachKeys(v)
			if err != nil {
				rb.Unexpanded = err.Error()
				break
			}
			for i, k := range keys {
				each := cty.ObjectVal(map[string]cty.Value{"key": cty.StringVal(k), "value": vals[i]})
				q, ok := hclQuote(k)
				if !ok {
					rb.Instances, rb.Unexpanded = nil, "for_each key contains control characters"
					break
				}
				inst("["+q+"]", map[string]cty.Value{"each": each})
			}
		default:
			inst("", nil)
		}
		out.Blocks = append(out.Blocks, rb)
	}
	sort.SliceStable(out.Blocks, func(i, j int) bool {
		if out.Blocks[i].Type != out.Blocks[j].Type {
			return out.Blocks[i].Type < out.Blocks[j].Type
		}
		return out.Blocks[i].Label < out.Blocks[j].Label
	})
	sort.Strings(out.Incomplete)
	return out, nil
}

// literal evaluates expr and reports whether it is wholly known and
// non-null (no unknowns, no references outside ctx).
func literal(expr hcl.Expression, ctx *hcl.EvalContext) (cty.Value, bool) {
	v, diags := expr.Value(ctx)
	if diags.HasErrors() || v.IsNull() || !v.IsWhollyKnown() {
		return cty.NilVal, false
	}
	return v, true
}

func literalString(a *hclsyntax.Attribute, ctx *hcl.EvalContext) string {
	if a == nil {
		return ""
	}
	v, ok := literal(a.Expr, ctx)
	if !ok || v.Type() != cty.String {
		return ""
	}
	return v.AsString()
}

// forEachKeys returns the instance keys of a for_each value: a map or
// object's keys, or a set of strings' elements (key and value equal).
func forEachKeys(v cty.Value) ([]string, []cty.Value, error) {
	t := v.Type()
	var keys []string
	var vals []cty.Value
	switch {
	case t.IsMapType() || t.IsObjectType():
		for it := v.ElementIterator(); it.Next(); {
			k, e := it.Element()
			keys = append(keys, k.AsString())
			vals = append(vals, e)
		}
	case t.IsSetType():
		for it := v.ElementIterator(); it.Next(); {
			_, e := it.Element()
			if e.IsNull() || e.Type() != cty.String {
				return nil, nil, fmt.Errorf("for_each set is not of strings")
			}
			keys = append(keys, e.AsString())
			vals = append(vals, e)
		}
	default:
		return nil, nil, fmt.Errorf("for_each must be a map or a set of strings")
	}
	return keys, vals, nil
}

// hclQuote quotes s as an HCL string literal, escaping template sequences
// so the result is the literal key. Control characters are refused.
func hclQuote(s string) (string, bool) {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case (c == '$' || c == '%') && i+1 < len(s) && s[i+1] == '{':
			b.WriteByte(c)
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String(), true
}

// isOverride reports Terraform's override file naming: override.tf,
// override.tf.json, and *_override.tf(.json).
func isOverride(n string) bool {
	base := strings.TrimSuffix(strings.TrimSuffix(n, ".json"), ".tf")
	return (strings.HasSuffix(n, ".tf") || strings.HasSuffix(n, ".tf.json")) && (base == "override" || strings.HasSuffix(base, "_override"))
}

// InstanceAddress renders a root-module resource instance address exactly
// as ManagedResources does: key is nil (no count/for_each), a whole number
// (count) or a string (for_each, HCL-quoted). ok is false for anything else.
func InstanceAddress(typ, name string, key any) (string, bool) {
	addr := typ + "." + name
	switch k := key.(type) {
	case nil:
		return addr, true
	case float64:
		if k < 0 || k != float64(int64(k)) {
			return "", false
		}
		return addr + "[" + strconv.FormatInt(int64(k), 10) + "]", true
	case int:
		if k < 0 {
			return "", false
		}
		return addr + "[" + strconv.Itoa(k) + "]", true
	case string:
		q, ok := hclQuote(k)
		if !ok {
			return "", false
		}
		return addr + "[" + q + "]", true
	}
	return "", false
}
