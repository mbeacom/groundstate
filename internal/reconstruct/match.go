package reconstruct

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"

	"github.com/mbeacom/groundstate/internal/config"
)

// AddressTag is the Azure tag that pins a resource to a Terraform address.
const AddressTag = "groundstate:address"

// Live is a resource enumerated in Azure. Only identifying fields: no
// properties, so nothing secret can pass through. Tags are used for
// matching but never serialised, since tag values can hold anything.
type Live struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	ResourceGroup string            `json:"resourceGroup,omitempty"`
	Kind          string            `json:"kind,omitempty"`
	OSType        string            `json:"osType,omitempty"`
	Tags          map[string]string `json:"-"`
	// subnets is a virtual network's subnet count from Resource Graph, -1
	// when not reported; used to prove the subnet listing is complete.
	subnets int
}

// kindFits narrows a type the Azure ID alone can't settle, using the
// resource's kind (web/function/logic apps) or OS type (VMs). known is false
// when the live data doesn't say.
func kindFits(tfType string, l Live) (fits, known bool) {
	k := strings.ToLower(l.Kind)
	has := func(s string) bool {
		for _, p := range strings.Split(k, ",") {
			if strings.TrimSpace(p) == s {
				return true
			}
		}
		return false
	}
	switch tfType {
	case "azurerm_linux_web_app", "azurerm_windows_web_app", "azurerm_linux_function_app", "azurerm_windows_function_app", "azurerm_logic_app_standard":
		if k == "" {
			return false, false
		}
		linux, fn, wf := has("linux"), has("functionapp"), has("workflowapp")
		switch tfType {
		case "azurerm_logic_app_standard":
			return wf, true
		case "azurerm_linux_function_app":
			return fn && linux && !wf, true
		case "azurerm_windows_function_app":
			return fn && !linux && !wf, true
		case "azurerm_linux_web_app":
			return !fn && !wf && linux, true
		default:
			return !fn && !wf && !linux, true
		}
	case "azurerm_linux_virtual_machine", "azurerm_windows_virtual_machine":
		if l.OSType == "" {
			return false, false
		}
		return strings.EqualFold(l.OSType, strings.TrimSuffix(strings.TrimPrefix(tfType, "azurerm_"), "_virtual_machine")), true
	}
	return true, false
}

// Rule names how a match was made, strongest first.
type Rule string

const (
	// RuleTag: the live resource's groundstate:address tag names the address.
	RuleTag Rule = "tag"
	// RuleNameRG: literal name and literal resource group both equal.
	RuleNameRG Rule = "name+resource-group"
	// RuleNameParent: a child resource (subnet) whose literal name, literal
	// parent name and literal resource group (when set) all equal.
	RuleNameParent Rule = "name+parent"
	// RuleName: literal name equal, resource group not literal in config,
	// and exactly one live resource of that type has the name.
	RuleName Rule = "name"
	// RuleUniqueType: no literal name, but config has exactly one instance
	// of the type and the scope has exactly one live resource of it. Always
	// inferred.
	RuleUniqueType Rule = "unique-type"
)

// Match is one expected address bound to one live resource.
type Match struct {
	Address  string `json:"address"`
	Type     string `json:"type"`
	ID       string `json:"id"`
	ImportID string `json:"importId"`
	Rule     Rule   `json:"rule"`
	// Inferred matches are emitted commented out for a human to confirm:
	// unique-type matches, and name matches on child or extension
	// resources, whose name is only unique under a parent the config
	// doesn't pin (a subnet "default" exists in every virtual network).
	Inferred bool `json:"inferred"`
	// Confirmed: an inferred match a human uncommented in the previous
	// imports file, with the same address and import ID. Emitted live.
	Confirmed bool   `json:"confirmed,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Resolution is an address the user's own import block already covers.
type Resolution struct {
	Address string `json:"address"`
	ID      string `json:"id,omitempty"`
	At      string `json:"at"` // file:line
	Note    string `json:"note,omitempty"`
}

// Options are the human inputs to matching.
type Options struct {
	// Exclude lists addresses, or block addresses (type.name) covering all
	// their instances, that must not be imported.
	Exclude []string
	// UserImports are import blocks in the user's own files: their
	// addresses are resolved, and their IDs are claimed.
	UserImports []config.Import
	// Confirmed are the inferred import blocks a human uncommented in the
	// previous groundstate imports file (see Confirmations).
	Confirmed []config.Import
}

func countPrefix(m map[string]config.Import, prefix string) int {
	n := 0
	for k := range m {
		if strings.HasPrefix(k, prefix) {
			n++
		}
	}
	return n
}

func excluded(addr string, ex []string) bool {
	for _, x := range ex {
		if addr == x || strings.HasPrefix(addr, x+"[") {
			return true
		}
	}
	return false
}

// Unmatched is an expected address with no match, or an ambiguous one.
type Unmatched struct {
	Address    string   `json:"address"`
	Type       string   `json:"type"`
	Reason     string   `json:"reason"`
	Candidates []string `json:"candidates,omitempty"` // live IDs
	missing    bool
}

// Orphan is a live resource no expected address claimed.
type Orphan struct {
	ID     string   `json:"id"`
	Types  []string `json:"types,omitempty"`
	Reason string   `json:"reason"`
}

// Result is the matcher's output.
type Result struct {
	Matches   []Match     `json:"matches"`
	Ambiguous []Unmatched `json:"ambiguous"`
	Missing   []Unmatched `json:"missing"`
	// Gaps are config resources reconstruct can't import from Azure at all.
	Gaps    []Unmatched `json:"gaps"`
	Orphans []Orphan    `json:"orphans"`
	// Resolved addresses are covered by the user's own import blocks;
	// Excluded ones are listed in scope.exclude. Neither is emitted.
	Resolved []Resolution `json:"resolved,omitempty"`
	Excluded []Unmatched  `json:"excluded,omitempty"`
	// Warnings are human inputs that matched nothing.
	Warnings   []string `json:"warnings,omitempty"`
	Incomplete []string `json:"incomplete,omitempty"`
}

// Counts summarises a result.
func (r Result) Counts() map[string]int {
	inferred, confirmed := 0, 0
	for _, m := range r.Matches {
		switch {
		case m.Confirmed:
			confirmed++
		case m.Inferred:
			inferred++
		}
	}
	return map[string]int{"matched": len(r.Matches) - inferred, "inferred": inferred, "confirmed": confirmed,
		"ambiguous": len(r.Ambiguous), "missing": len(r.Missing), "gaps": len(r.Gaps), "orphans": len(r.Orphans),
		"resolved": len(r.Resolved), "excluded": len(r.Excluded)}
}

type pair struct {
	live Live
	c    Candidate
}

func tag(l Live, key string) (string, bool) {
	for k, v := range l.Tags {
		if strings.EqualFold(k, key) { // Azure tag names are case-insensitive
			return v, true
		}
	}
	return "", false
}

// Match binds expected config instances to live resources. Every match is
// one-to-one: a live resource claimed by two addresses makes both ambiguous.
func MatchResources(res config.Resources, live []Live, tm TypeMapper) Result {
	return MatchWith(res, live, tm, Options{})
}

// MatchWith is MatchResources with the human inputs: exclusions, the
// user's own import blocks, and confirmations from the previous file.
func MatchWith(res config.Resources, live []Live, tm TypeMapper, opts Options) Result {
	r := Result{Incomplete: append([]string(nil), res.Incomplete...)}
	userBy := map[string]config.Import{}
	userIDs := map[string]bool{}
	for _, imp := range opts.UserImports {
		userBy[imp.To] = imp
		if imp.ID != "" {
			userIDs[strings.ToLower(imp.ID)] = true
		}
	}
	confirmed := map[string]config.Import{}
	for _, imp := range opts.Confirmed {
		confirmed[imp.To] = imp
	}
	known := map[string]bool{}

	var pairs []pair
	for _, l := range live {
		cs, err := tm.Map(l.ID)
		if err != nil {
			r.Orphans = append(r.Orphans, Orphan{ID: l.ID, Reason: err.Error()})
			continue
		}
		if len(cs) == 0 {
			r.Orphans = append(r.Orphans, Orphan{ID: l.ID, Reason: "no azurerm resource type"})
			continue
		}
		if userIDs[strings.ToLower(l.ID)] {
			continue // claimed by the user's own import block
		}
		for _, c := range cs {
			if userIDs[strings.ToLower(c.ImportID)] {
				continue
			}
			if !c.Exact {
				if fits, known := kindFits(c.TFType, l); known {
					if !fits {
						continue // kind/OS rules this type out
					}
					c.Exact = true
				}
			}
			pairs = append(pairs, pair{l, c})
		}
	}

	// How many expected instances (and unexpanded blocks) of each type.
	perType := map[string]int{}
	unexpanded := map[string]bool{}
	for _, b := range res.Blocks {
		perType[b.Type] += len(b.Instances)
		if b.Unexpanded != "" {
			unexpanded[b.Type] = true
		}
	}

	var proposed []Match
	unexpandedBlocks := map[string]bool{}
	for _, b := range res.Blocks {
		blockAddr := b.Type + "." + b.Label
		known[blockAddr] = true
		for _, e := range b.Instances {
			known[e.Address] = true
		}
		azure := strings.HasPrefix(b.Type, "azurerm_")
		fe, hasFE := userBy[blockAddr]
		hasFE = hasFE && fe.ForEach
		if b.Unexpanded != "" {
			unexpandedBlocks[blockAddr] = true
			switch {
			case excluded(blockAddr, opts.Exclude):
				r.Excluded = append(r.Excluded, Unmatched{Address: blockAddr, Type: b.Type, Reason: "listed in scope.exclude: not imported"})
			case hasFE:
				r.Resolved = append(r.Resolved, Resolution{Address: blockAddr, At: fmt.Sprintf("%s:%d", fe.File, fe.Line), Note: "for_each import block: covers every instance"})
			case !azure:
				r.Gaps = append(r.Gaps, Unmatched{Address: blockAddr, Type: b.Type,
					Reason: "not an azurerm resource (" + b.Unexpanded + "): reconstruct can't import it from Azure; plan will propose creating it"})
			default:
				reason := b.Unexpanded + ": instances unknown, so none are matched"
				if n := countPrefix(userBy, blockAddr+"["); n > 0 {
					reason += fmt.Sprintf("; your import blocks cover %d key(s), but whether that is all of them isn't known", n)
				}
				r.Missing = append(r.Missing, Unmatched{Address: blockAddr, Type: b.Type, Reason: reason})
			}
			continue
		}
		for _, e := range b.Instances {
			if excluded(e.Address, opts.Exclude) {
				r.Excluded = append(r.Excluded, Unmatched{Address: e.Address, Type: b.Type, Reason: "listed in scope.exclude: not imported"})
				continue
			}
			var m *Match
			var u *Unmatched
			if azure {
				var pool []pair
				for _, p := range pairs {
					if p.c.TFType == b.Type {
						pool = append(pool, p)
					}
				}
				// Unique-type needs to know every instance of the type, so it
				// is off when anything in the module wasn't read.
				only := perType[b.Type] == 1 && !unexpanded[b.Type] && len(res.Incomplete) == 0
				m, u = matchOne(b.Type, e, pool, only)
			}
			imp, ok := userBy[e.Address]
			if !ok && hasFE {
				imp, ok = fe, true
			}
			if ok {
				res := Resolution{Address: e.Address, ID: imp.ID, At: fmt.Sprintf("%s:%d", imp.File, imp.Line)}
				if m != nil && imp.ID != "" && !strings.EqualFold(m.ImportID, imp.ID) {
					res.Note = fmt.Sprintf("your import block uses %s, but reconstruct matched %s (%s)", imp.ID, m.ImportID, m.Rule)
				}
				r.Resolved = append(r.Resolved, res)
				continue
			}
			if !azure {
				r.Gaps = append(r.Gaps, Unmatched{Address: e.Address, Type: b.Type,
					Reason: "not an azurerm resource: reconstruct can't import it from Azure; plan will propose creating it"})
				continue
			}
			if u != nil {
				if u.missing {
					r.Missing = append(r.Missing, *u)
				} else {
					r.Ambiguous = append(r.Ambiguous, *u)
				}
				continue
			}
			proposed = append(proposed, *m)
		}
	}
	isKnown := func(addr string) bool {
		if known[addr] {
			return true
		}
		for blk := range unexpandedBlocks {
			if strings.HasPrefix(addr, blk+"[") {
				return true
			}
		}
		return false
	}

	// One-to-one: a live ID claimed twice makes every claimant ambiguous.
	claims := map[string][]int{}
	for i, m := range proposed {
		k := strings.ToLower(m.ID)
		claims[k] = append(claims[k], i)
	}
	claimed := map[string]bool{}
	for _, m := range proposed {
		k := strings.ToLower(m.ID)
		if len(claims[k]) > 1 {
			var addrs []string
			for _, i := range claims[k] {
				addrs = append(addrs, proposed[i].Address)
			}
			r.Ambiguous = append(r.Ambiguous, Unmatched{Address: m.Address, Type: m.Type, Candidates: []string{m.ID},
				Reason: "the same live resource also matches " + strings.Join(without(addrs, m.Address), ", ")})
			continue
		}
		claimed[k] = true
		if c, ok := confirmed[m.Address]; ok && m.Inferred {
			// Only an exact repeat keeps a human's confirmation; anything
			// else is re-commented, with the reason.
			if c.ID == m.ImportID {
				m.Confirmed = true
			} else {
				m.Note = strings.TrimPrefix(m.Note+"; previously confirmed with a different ID ("+c.ID+"), so commented out again", "; ")
			}
		}
		r.Matches = append(r.Matches, m)
	}
	for _, imp := range opts.UserImports {
		if !isKnown(imp.To) {
			r.Warnings = append(r.Warnings, fmt.Sprintf("import block at %s:%d targets %s, which is not a resource in this module's config", imp.File, imp.Line, imp.To))
		}
	}
	for _, x := range opts.Exclude {
		hit := false
		for a := range known {
			if a == x || strings.HasPrefix(a, x+"[") {
				hit = true
				break
			}
		}
		if !hit {
			r.Warnings = append(r.Warnings, fmt.Sprintf("scope.exclude entry %s matches no resource in this module's config", x))
		}
	}
	sort.Strings(r.Warnings)

	seen := map[string]bool{}
	for _, p := range pairs {
		k := strings.ToLower(p.live.ID)
		if claimed[k] || seen[k] {
			continue
		}
		seen[k] = true
		var types []string
		for _, q := range pairs {
			if strings.EqualFold(q.live.ID, p.live.ID) {
				types = append(types, q.c.TFType)
			}
		}
		r.Orphans = append(r.Orphans, Orphan{ID: p.live.ID, Types: types, Reason: "no config address matched it"})
	}

	sort.Slice(r.Matches, func(i, j int) bool { return r.Matches[i].Address < r.Matches[j].Address })
	for _, s := range [][]Unmatched{r.Ambiguous, r.Missing, r.Gaps} {
		sort.Slice(s, func(i, j int) bool { return s[i].Address < s[j].Address })
	}
	sort.Slice(r.Orphans, func(i, j int) bool { return r.Orphans[i].ID < r.Orphans[j].ID })
	sort.Slice(r.Resolved, func(i, j int) bool { return r.Resolved[i].Address < r.Resolved[j].Address })
	sort.Slice(r.Excluded, func(i, j int) bool { return r.Excluded[i].Address < r.Excluded[j].Address })
	return r
}

const reasonMissing = "no live resource of this type listed in scope"

func reasonNotFound(e config.Instance) string {
	return fmt.Sprintf("no live resource of this type named %q listed in scope", e.Name)
}

func ids(ps []pair) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.live.ID)
	}
	sort.Strings(out)
	return out
}

func without(xs []string, x string) []string {
	var out []string
	for _, y := range xs {
		if y != x {
			out = append(out, y)
		}
	}
	return out
}

func matchOf(t string, e config.Instance, p pair, rule Rule) *Match {
	m := &Match{Address: e.Address, Type: t, ID: p.live.ID, ImportID: p.c.ImportID, Rule: rule}
	var notes []string
	switch {
	case rule == RuleUniqueType:
		m.Inferred = true
	case rule != RuleTag && rule != RuleNameParent && !topLevel(p.live.ID):
		m.Inferred = true
		notes = append(notes, "child or extension resource: its name is only unique under a parent the config doesn't pin")
	}
	if rule == RuleTag {
		// Found live: unless config sets or ignores the tag, plan proposes
		// removing it, which is an update and fails the import-only gate.
		notes = append(notes, "remove the "+AddressTag+" tag in Azure once this file is written (or add it to config/ignore_changes): otherwise plan proposes removing it")
	}
	if !p.c.Exact {
		notes = append(notes, "the Azure ID maps to several azurerm types; the config's type was used")
	}
	m.Note = strings.Join(notes, "; ")
	return m
}

// parentName is the name of id's parent resource, "" if none.
func parentName(id string) string {
	rid, err := arm.ParseResourceID(id)
	if err != nil || rid.Parent == nil {
		return ""
	}
	return rid.Parent.Name
}

// topLevel reports whether id is a resource group, or a resource directly
// in one (not a child like a subnet, nor an extension like a diagnostic
// setting).
func topLevel(id string) bool {
	rid, err := arm.ParseResourceID(id)
	if err != nil {
		return false
	}
	if strings.EqualFold(rid.ResourceType.String(), arm.ResourceGroupResourceType.String()) {
		return true
	}
	return rid.Parent != nil && strings.EqualFold(rid.Parent.ResourceType.String(), arm.ResourceGroupResourceType.String())
}

// matchOne applies the rules in order. A rule that finds more than one
// candidate stops the search (ambiguous) rather than falling through to a
// weaker rule.
func matchOne(t string, e config.Instance, pool []pair, onlyOfType bool) (*Match, *Unmatched) {
	un := func(reason string, cands []pair) *Unmatched {
		return &Unmatched{Address: e.Address, Type: t, Reason: reason, Candidates: ids(cands)}
	}
	gone := func(reason string) *Unmatched {
		u := un(reason, nil)
		u.missing = true
		return u
	}
	if len(pool) == 0 {
		return nil, gone(reasonMissing)
	}

	var tagged, untagged []pair
	for _, p := range pool {
		v, ok := tag(p.live, AddressTag)
		switch {
		case ok && v == e.Address:
			tagged = append(tagged, p)
		case !ok:
			// A resource tagged for another address is never claimed by a
			// weaker rule.
			untagged = append(untagged, p)
		}
	}
	switch len(tagged) {
	case 1:
		return matchOf(t, e, tagged[0], RuleTag), nil
	case 0:
	default:
		return nil, un("several live resources carry the "+AddressTag+" tag for this address", tagged)
	}
	if len(untagged) == 0 {
		return nil, gone("every live resource of this type is tagged for another address")
	}
	pool = untagged

	if e.Name != "" {
		var named []pair
		for _, p := range pool {
			if strings.EqualFold(p.live.Name, e.Name) {
				named = append(named, p)
			}
		}
		if e.Parent != "" {
			var under []pair
			for _, p := range named {
				if strings.EqualFold(parentName(p.live.ID), e.Parent) && (e.ResourceGroup == "" || strings.EqualFold(p.live.ResourceGroup, e.ResourceGroup)) {
					under = append(under, p)
				}
			}
			switch len(under) {
			case 1:
				return matchOf(t, e, under[0], RuleNameParent), nil
			case 0:
				if len(named) > 0 {
					return nil, un(fmt.Sprintf("a live resource has this name, but not under %q", e.Parent), named)
				}
				return nil, gone(reasonNotFound(e))
			default:
				return nil, un("several live resources have this name under the same parent", under)
			}
		}
		if e.ResourceGroup != "" {
			var inRG []pair
			for _, p := range named {
				if strings.EqualFold(p.live.ResourceGroup, e.ResourceGroup) {
					inRG = append(inRG, p)
				}
			}
			switch len(inRG) {
			case 1:
				return matchOf(t, e, inRG[0], RuleNameRG), nil
			case 0:
				if len(named) > 0 {
					return nil, un(fmt.Sprintf("a live resource has this name, but not in resource group %q", e.ResourceGroup), named)
				}
				return nil, gone(reasonNotFound(e))
			default:
				return nil, un("several live resources have this name and resource group", inRG)
			}
		}
		switch len(named) {
		case 1:
			return matchOf(t, e, named[0], RuleName), nil
		case 0:
			return nil, gone(reasonNotFound(e))
		default:
			return nil, un("several live resources have this name; the resource group is not a literal in config", named)
		}
	}

	// A literal resource group narrows the unique-type rule; it never widens.
	scoped := pool
	if e.ResourceGroup != "" {
		scoped = nil
		for _, p := range pool {
			if strings.EqualFold(p.live.ResourceGroup, e.ResourceGroup) {
				scoped = append(scoped, p)
			}
		}
		if len(scoped) == 0 {
			return nil, gone(fmt.Sprintf("no live resource of this type in resource group %q", e.ResourceGroup))
		}
	}
	if onlyOfType && len(scoped) == 1 {
		return matchOf(t, e, scoped[0], RuleUniqueType), nil
	}
	return nil, un(fmt.Sprintf("name is not a literal in config and %d live resources of this type are candidates", len(scoped)), scoped)
}
