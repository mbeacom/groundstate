package verify

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
)

func loadFixture(t *testing.T, name string) *tfjson.Plan {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "plans", name))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParsePlan(b)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return p
}

func TestClassifyFixtures(t *testing.T) {
	tests := []struct {
		fixture      string
		want         Classification
		wantImports  []string
		wantBlocking map[string][]string // address -> actions
		wantOutputs  []string
	}{
		{fixture: "clean.json", want: Clean},
		{fixture: "output_only.json", want: Clean, wantOutputs: []string{"o"}},
		{fixture: "import_only.json", want: ImportOnly, wantImports: []string{"terraform_data.keep"}},
		{
			fixture:      "import_update.json",
			want:         Dirty,
			wantImports:  []string{"terraform_data.keep"},
			wantBlocking: map[string][]string{"terraform_data.upd": {"update"}},
		},
		{
			fixture: "dirty.json",
			want:    Dirty,
			wantBlocking: map[string][]string{
				"terraform_data.del": {"delete"},
				"terraform_data.fgt": {"forget"},
				"terraform_data.new": {"create"},
				"terraform_data.rep": {"delete", "create"},
				"terraform_data.upd": {"update"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			got, err := Classify(loadFixture(t, tt.fixture))
			if err != nil {
				t.Fatal(err)
			}
			if got.Classification != tt.want {
				t.Errorf("classification = %q, want %q", got.Classification, tt.want)
			}
			if !equalStrings(got.Imports, tt.wantImports) {
				t.Errorf("imports = %v, want %v", got.Imports, tt.wantImports)
			}
			gotBlocking := map[string][]string{}
			for _, b := range got.Blocking {
				gotBlocking[b.Address] = b.Actions
			}
			if len(gotBlocking) != len(tt.wantBlocking) {
				t.Errorf("blocking = %v, want %v", gotBlocking, tt.wantBlocking)
			}
			for addr, acts := range tt.wantBlocking {
				if !reflect.DeepEqual(gotBlocking[addr], acts) {
					t.Errorf("blocking[%s] = %v, want %v", addr, gotBlocking[addr], acts)
				}
			}
			if !equalStrings(got.OutputChanges, tt.wantOutputs) {
				t.Errorf("outputs = %v, want %v", got.OutputChanges, tt.wantOutputs)
			}
		})
	}
}

// ADR-0004 invariant 3: every action outside the allowlist blocks, including
// actions not yet known to this code. If someone weakens the switch in Classify
// to a denylist, the unknown-action case fails.
func TestInvariant3_AllowlistBlocksEverythingElse(t *testing.T) {
	managed := tfjson.ManagedResourceMode
	data := tfjson.DataResourceMode
	cases := []struct {
		name      string
		mode      tfjson.ResourceMode
		actions   tfjson.Actions
		importing bool
		blocks    bool
	}{
		{"no-op", managed, tfjson.Actions{tfjson.ActionNoop}, false, false},
		{"no-op import", managed, tfjson.Actions{tfjson.ActionNoop}, true, false},
		{"data read", data, tfjson.Actions{tfjson.ActionRead}, false, false},
		{"create", managed, tfjson.Actions{tfjson.ActionCreate}, false, true},
		{"update", managed, tfjson.Actions{tfjson.ActionUpdate}, false, true},
		{"delete", managed, tfjson.Actions{tfjson.ActionDelete}, false, true},
		{"replace destroy-first", managed, tfjson.Actions{tfjson.ActionDelete, tfjson.ActionCreate}, false, true},
		{"replace create-first", managed, tfjson.Actions{tfjson.ActionCreate, tfjson.ActionDelete}, false, true},
		{"forget", managed, tfjson.Actions{tfjson.ActionForget}, false, true},
		{"import and update", managed, tfjson.Actions{tfjson.ActionUpdate}, true, true},
		{"read on a managed resource", managed, tfjson.Actions{tfjson.ActionRead}, false, true},
		{"empty actions", managed, tfjson.Actions{}, false, true},
		{"unknown future action", managed, tfjson.Actions{tfjson.Action("teleport")}, false, true},
		{"no-op plus extra", managed, tfjson.Actions{tfjson.ActionNoop, tfjson.ActionCreate}, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ch := &tfjson.Change{Actions: c.actions}
			if c.importing {
				ch.Importing = &tfjson.Importing{ID: "x"}
			}
			p := &tfjson.Plan{FormatVersion: "1.2", ResourceChanges: []*tfjson.ResourceChange{
				{Address: "r.x", Mode: c.mode, Change: ch},
			}}
			got, err := Classify(p)
			if err != nil {
				t.Fatal(err)
			}
			if blocked := len(got.Blocking) > 0; blocked != c.blocks {
				t.Fatalf("blocked = %v, want %v (%+v)", blocked, c.blocks, got)
			}
			if c.blocks && got.Classification != Dirty {
				t.Fatalf("classification = %q, want dirty", got.Classification)
			}
		})
	}
}

// ADR-0004 invariants 2 and 3: a plan that does not cover the whole workspace
// cannot pass the gate, even if every listed change is allowed.
func TestInvariant3_IncompleteOrDeferredPlanBlocks(t *testing.T) {
	f := false
	incomplete := &tfjson.Plan{FormatVersion: "1.2", Complete: &f}
	deferred := &tfjson.Plan{FormatVersion: "1.2", DeferredChanges: []*tfjson.DeferredResourceChange{
		{ResourceChange: &tfjson.ResourceChange{Address: "r.later"}},
	}}
	for name, p := range map[string]*tfjson.Plan{"incomplete": incomplete, "deferred": deferred} {
		t.Run(name, func(t *testing.T) {
			got, err := Classify(p)
			if err != nil {
				t.Fatal(err)
			}
			if got.Classification != Dirty {
				t.Fatalf("classification = %q, want dirty", got.Classification)
			}
		})
	}
}

// A malformed plan is an error, never a pass.
func TestMalformedPlanFailsClosed(t *testing.T) {
	if _, err := Classify(nil); !errors.Is(err, ErrMalformedPlan) {
		t.Fatalf("nil plan: err = %v", err)
	}
	if _, err := Classify(&tfjson.Plan{}); !errors.Is(err, ErrMalformedPlan) {
		t.Fatalf("missing format_version: err = %v", err)
	}
	p := &tfjson.Plan{FormatVersion: "1.2", ResourceChanges: []*tfjson.ResourceChange{{Address: "r.x"}}}
	if _, err := Classify(p); !errors.Is(err, ErrMalformedPlan) {
		t.Fatalf("nil change: err = %v", err)
	}
	if _, err := ParsePlan([]byte(`{"format_version":"9.0"}`)); err == nil {
		t.Fatal("unsupported format_version accepted")
	}
	if _, err := ParsePlan([]byte(`not json`)); !errors.Is(err, ErrMalformedPlan) {
		t.Fatalf("garbage: err = %v", err)
	}
}

// ADR-0004 invariant 4: the result carries addresses and action names only.
// A sensitive value in the plan must not appear anywhere in the serialized result.
func TestInvariant4_ResultNeverContainsValues(t *testing.T) {
	const secret = "hunter2-SUPER-SECRET"
	p := &tfjson.Plan{FormatVersion: "1.2",
		ResourceChanges: []*tfjson.ResourceChange{{
			Address: "azurerm_mssql_server.db", Mode: tfjson.ManagedResourceMode,
			Change: &tfjson.Change{
				Actions:        tfjson.Actions{tfjson.ActionUpdate},
				Before:         map[string]any{"administrator_login_password": "old-" + secret},
				After:          map[string]any{"administrator_login_password": secret},
				AfterSensitive: map[string]any{"administrator_login_password": true},
			},
		}},
		OutputChanges: map[string]*tfjson.Change{
			"conn": {Actions: tfjson.Actions{tfjson.ActionUpdate}, After: secret},
		},
	}
	got, err := Classify(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) {
		t.Fatalf("result leaks a value: %s", b)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}
