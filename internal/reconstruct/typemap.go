// Package reconstruct matches a workspace's config to live Azure resources
// and emits import blocks for the matches (spec §5; ADR-0007, proposed). It
// never writes resource config and never guesses: anything it can't match
// one-to-one by a recorded rule is reported for a human.
package reconstruct

import (
	"fmt"
	"strings"

	"github.com/magodo/aztft/aztft"
)

// Candidate is one azurerm type an Azure ID can be imported as.
type Candidate struct {
	TFType   string `json:"type"`
	ImportID string `json:"importId"`
	// Exact is false when the ID maps to several types (for example Linux
	// and Windows web apps) and only the config can tell which.
	Exact bool `json:"exact"`
}

// TypeMapper maps an Azure resource ID to candidate azurerm types.
type TypeMapper interface {
	Map(id string) ([]Candidate, error)
}

// Aztft maps with magodo/aztft, offline: allowAPI is always false, so it
// never builds Azure credentials or calls Azure. A type that needs the API
// to build its import ID is reported, never guessed.
type Aztft struct{}

// Map implements TypeMapper.
func (Aztft) Map(id string) ([]Candidate, error) {
	types, exact, err := aztft.QueryType(id, false)
	if err != nil {
		return nil, fmt.Errorf("unrecognised resource ID: %v", err)
	}
	var out []Candidate
	var needAPI []string
	for _, t := range types {
		if !strings.HasPrefix(t.TFType, "azurerm_") {
			continue
		}
		imp, err := aztft.QueryId(t.AzureId.String(), t.TFType, false)
		if err != nil {
			needAPI = append(needAPI, t.TFType)
			continue
		}
		out = append(out, Candidate{TFType: t.TFType, ImportID: imp, Exact: exact && len(types) == 1})
	}
	if len(out) == 0 && len(needAPI) > 0 {
		return nil, fmt.Errorf("import ID for %s needs an Azure API lookup, which reconstruct does not make", strings.Join(needAPI, ", "))
	}
	return out, nil
}
