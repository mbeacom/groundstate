package reconstruct

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestQueryValidatesScope(t *testing.T) {
	good := "00000000-0000-0000-0000-000000000000"
	q, err := Query(Scope{Subscription: good, ResourceGroups: []string{"rg-a", "RG_b.(x)"}})
	// "kind = ''" is a parser failure in Resource Graph (found live).
	if err != nil || !strings.Contains(q, "in~ ('rg-a', 'RG_b.(x)')") || !strings.Contains(q, "resourcecontainers") || strings.Contains(q, " kind = ") {
		t.Fatalf("%v\n%s", err, q)
	}
	for _, s := range []Scope{
		{Subscription: good}, // empty scope is refused, never widened
		{Subscription: "sub", ResourceGroups: []string{"rg"}}, // not an ID
		{Subscription: good, ResourceGroups: []string{"a') | project secrets //"}},
		{Subscription: good, ResourceGroups: []string{"rg."}},
		{Subscription: good, ResourceGroups: []string{strings.Repeat("a", 91)}},
	} {
		if _, err := Query(s); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestRows(t *testing.T) {
	var data any
	json.Unmarshal([]byte(`[{"id":"/subscriptions/s/resourceGroups/RG/providers/Microsoft.Web/sites/a","name":"a","resourceGroup":"rg","kind":"app,linux","os":"","tags":{"groundstate:address":"x.y","n":1}},{"id":"/subscriptions/s/resourceGroups/RG","name":"RG","resourceGroup":"","tags":null}]`), &data)
	rows, err := Rows(data)
	if err != nil || len(rows) != 2 || rows[0].Kind != "app,linux" || rows[0].Tags["groundstate:address"] != "x.y" || len(rows[0].Tags) != 1 {
		t.Fatalf("%v %+v", err, rows)
	}
	// The id column is kept verbatim (casing included), never rebuilt from
	// the lowercased resourceGroup column.
	if !strings.Contains(rows[0].ID, "/resourceGroups/RG/") {
		t.Fatalf("id rebuilt: %s", rows[0].ID)
	}
	// Tags never reach JSON (evidence).
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), "groundstate:address") {
		t.Fatalf("tags serialised: %s", b)
	}
	if _, err := Rows([]any{map[string]any{"name": "x"}}); err == nil {
		t.Fatal("row without id accepted")
	}
}
