package reconstruct

import (
	"fmt"
	"sort"
	"strings"
)

// Pending lists what still needs a human before imports may be applied.
// With inState nil it is exactly what blocks a plain reconstruct:
// unconfirmed inferred matches, ambiguous, missing and gaps.
//
// inState is the target state's root-module instances (address → id, see
// state.Managed). The latest state wins:
//   - an address already in state no longer needs a human, whatever its
//     rule; for an unexpanded block, any instance under it is enough, since
//     the import-only gate catches instances still missing (as creates);
//   - a match whose address is in state under a different ID is pending:
//     the engine silently ignores an import block for an address it already
//     manages (both engines, verified), so the mismatch would go unseen.
func (r Result) Pending(inState map[string]string) []Unmatched {
	in := func(addr string) bool {
		if _, ok := inState[addr]; ok {
			return true
		}
		for a := range inState {
			if strings.HasPrefix(a, addr+"[") {
				return true
			}
		}
		return false
	}
	var out []Unmatched
	for _, m := range r.Matches {
		if id, ok := inState[m.Address]; ok {
			if id != "" && !strings.EqualFold(id, m.ID) && !strings.EqualFold(id, m.ImportID) {
				out = append(out, Unmatched{Address: m.Address, Type: m.Type, Candidates: []string{m.ImportID},
					Reason: fmt.Sprintf("the target state already tracks %s here; reconstruct matched %s (%s). The engine ignores an import for a managed address, so resolve this by hand", id, m.ImportID, m.Rule)})
			}
			continue
		}
		if m.Inferred && !m.Confirmed {
			out = append(out, Unmatched{Address: m.Address, Type: m.Type, Candidates: []string{m.ImportID}, Reason: "inferred (" + string(m.Rule) + "): confirm it by uncommenting"})
		}
	}
	// Your own import blocks hit the same hazard: if state already tracks
	// another ID at that address, the engine ignores your block.
	for _, x := range r.Resolved {
		if id, ok := inState[x.Address]; ok && x.ID != "" && id != "" && !strings.EqualFold(id, x.ID) {
			out = append(out, Unmatched{Address: x.Address, Candidates: []string{x.ID},
				Reason: fmt.Sprintf("the target state already tracks %s here, but your import block at %s uses %s. The engine ignores an import for a managed address, so resolve this by hand", id, x.At, x.ID)})
		}
	}
	for _, group := range [][]Unmatched{r.Ambiguous, r.Missing, r.Gaps} {
		for _, u := range group {
			if !in(u.Address) {
				out = append(out, u)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out
}
