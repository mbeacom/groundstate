package state

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/mbeacom/groundstate/internal/config"
)

// Managed lists the root-module managed resource instances of a state as
// address → the instance's `id` attribute. No other attribute is read, so
// the result is safe for evidence (ADR-0004 invariant 4). Instances in
// child modules aren't comparable with root-module config and are counted
// in notes instead. Empty input (no state at the key) is an empty map.
func Managed(raw []byte) (map[string]string, []string, error) {
	out := map[string]string{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return out, nil, nil
	}
	if _, err := Inspect(raw); err != nil {
		return nil, nil, err
	}
	var doc struct {
		Resources []struct {
			Module    string `json:"module"`
			Mode      string `json:"mode"`
			Type      string `json:"type"`
			Name      string `json:"name"`
			Instances []struct {
				IndexKey   any `json:"index_key"`
				Attributes struct {
					ID any `json:"id"`
				} `json:"attributes"`
			} `json:"instances"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, ErrNotState
	}
	var notes []string
	inModules := 0
	for _, r := range doc.Resources {
		if r.Mode != "managed" {
			continue
		}
		if r.Module != "" {
			inModules += len(r.Instances)
			continue
		}
		for _, in := range r.Instances {
			addr, ok := config.InstanceAddress(r.Type, r.Name, in.IndexKey)
			if !ok {
				notes = append(notes, fmt.Sprintf("a %s.%s instance has an index key groundstate can't render", r.Type, r.Name))
				continue
			}
			id, _ := in.Attributes.ID.(string)
			out[addr] = id
		}
	}
	if inModules > 0 {
		notes = append(notes, fmt.Sprintf("%d instance(s) in child modules of the target state are not compared", inModules))
	}
	return out, notes, nil
}
