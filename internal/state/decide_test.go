package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stateJSON builds a minimal v4 state document.
func stateJSON(t *testing.T, lineage string, serial int, tfVersion string, resources ...string) []byte {
	t.Helper()
	rs := make([]map[string]any, len(resources))
	for i, name := range resources {
		rs[i] = map[string]any{"mode": "managed", "type": "terraform_data", "name": name,
			"instances": []any{map[string]any{"attributes": map[string]any{"id": name + "-id"}}}}
	}
	b, err := json.Marshal(map[string]any{
		"version": 4, "terraform_version": tfVersion, "serial": serial, "lineage": lineage,
		"outputs": map[string]any{}, "resources": rs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func snap(t *testing.T, raw []byte) Snapshot {
	t.Helper()
	s, err := Inspect(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestInspectPayloadIgnoresSerialAndVersion(t *testing.T) {
	a := snap(t, stateJSON(t, "L", 1, "1.13.3", "a", "b"))
	b := snap(t, stateJSON(t, "L", 2, "1.13.4", "a", "b")) // azurerm bumped the serial
	c := snap(t, stateJSON(t, "L", 1, "1.13.3", "a"))
	if a.PayloadHash != b.PayloadHash {
		t.Fatal("payload hash depends on serial or terraform_version")
	}
	if a.PayloadHash == c.PayloadHash {
		t.Fatal("payload hash ignores resource changes")
	}
	if a.Resources != 2 || a.Serial != 1 || a.Lineage != "L" || a.FormatVersion != 4 {
		t.Fatalf("snapshot = %+v", a)
	}
}

func TestInspectKeyOrderDoesNotMatter(t *testing.T) {
	x := []byte(`{"version":4,"lineage":"L","serial":3,"terraform_version":"1.13.3","outputs":{},"resources":[]}`)
	y := []byte(`{"resources":[],"outputs":{},"serial":9,"lineage":"L","version":4,"terraform_version":"1.0.0"}`)
	if snap(t, x).PayloadHash != snap(t, y).PayloadHash {
		t.Fatal("payload hash depends on key order")
	}
}

func TestInspectRejectsNonState(t *testing.T) {
	for name, raw := range map[string]string{
		"garbage":        `not json`,
		"no lineage":     `{"version":4,"serial":1}`,
		"no serial":      `{"version":4,"lineage":"L"}`,
		"no version":     `{"lineage":"L","serial":1}`,
		"negative":       `{"version":4,"lineage":"L","serial":-1}`,
		"fractional":     `{"version":4,"lineage":"L","serial":1.5}`,
		"plan not state": `{"format_version":"1.2","resource_changes":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Inspect([]byte(raw)); !errors.Is(err, ErrNotState) {
				t.Fatalf("err = %v, want ErrNotState", err)
			}
		})
	}
}

// ADR-0004 invariant 4: an error from Inspect must not quote state content.
func TestInvariant4_InspectErrorsDoNotLeakContent(t *testing.T) {
	const secret = "hunter2-SUPER-SECRET"
	for _, raw := range []string{
		`{"version":4,"lineage":"L","serial":"` + secret + `"}`,
		`{"version":4,"lineage":"L","serial":1,"resources":[` + secret + `]}`,
		secret,
	} {
		_, err := Inspect([]byte(raw))
		if err == nil {
			t.Fatalf("accepted %q", raw)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaks content: %v", err)
		}
	}
}

// ADR-0004 invariant 5 and the spec §4.2 decision table, one case per row.
func TestInvariant5_DecisionTable(t *testing.T) {
	src := snap(t, stateJSON(t, "L", 5, "1.13.3", "a", "b"))
	same := src
	bumped := snap(t, stateJSON(t, "L", 6, "1.13.3", "a", "b")) // same payload, higher serial
	older := snap(t, stateJSON(t, "L", 4, "1.13.3", "a"))
	sameSerialDiff := snap(t, stateJSON(t, "L", 5, "1.13.3", "a", "zzz"))
	newer := snap(t, stateJSON(t, "L", 9, "1.13.3", "a", "b", "c"))
	otherLineage := snap(t, stateJSON(t, "OTHER", 1, "1.13.3", "a"))
	emptyOther := snap(t, stateJSON(t, "FRESH", 1, "1.13.3"))
	emptyHigher := snap(t, stateJSON(t, "L", 50, "1.13.3"))

	tests := []struct {
		name       string
		target     *Snapshot
		force      bool
		want       Action
		forced     bool
		forceWould bool
	}{
		{"empty target: push", nil, false, ActionPush, false, false},
		{"identical: noop", &same, false, ActionNoop, false, false},
		{"azurerm bumped serial, same payload: noop", &bumped, false, ActionNoop, false, false},
		{"source newer: push", &older, false, ActionPush, false, false},
		{"equal serial, different content: refuse", &sameSerialDiff, false, ActionRefuse, false, false},
		{"equal serial, different content: --force does not override", &sameSerialDiff, true, ActionRefuse, false, false},
		{"target newer: refuse", &newer, false, ActionRefuse, false, true},
		{"target newer: --force pushes", &newer, true, ActionPush, true, false},
		{"lineage differs: refuse", &otherLineage, false, ActionRefuse, false, true},
		{"lineage differs: --force pushes", &otherLineage, true, ActionPush, true, false},
		{"identical with --force is still a noop", &same, true, ActionNoop, false, false},
		{"empty target, other lineage (azurerm first init): push", &emptyOther, false, ActionPush, false, false},
		{"empty target, same lineage, higher serial: refuse", &emptyHigher, false, ActionRefuse, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(Input{Source: src, Target: tt.target, EngineVersion: "1.13.3", Force: tt.force})
			if d.Action != tt.want || d.Forced != tt.forced || d.ForceWouldAllow != tt.forceWould {
				t.Fatalf("Decide = %+v, want action=%s forced=%v forceWouldAllow=%v", d, tt.want, tt.forced, tt.forceWould)
			}
			if d.Reason == "" {
				t.Fatal("decision has no reason")
			}
		})
	}
}

// Invariant 5's core guarantee, stated directly: without --force, Decide never
// pushes over a target whose serial is higher than the source's.
func TestInvariant5_NeverOverwriteHigherSerialWithoutForce(t *testing.T) {
	for srcSerial := 0; srcSerial < 4; srcSerial++ {
		for tgtSerial := 0; tgtSerial < 4; tgtSerial++ {
			for _, lineage := range []string{"L", "OTHER"} {
				for _, empty := range []bool{false, true} {
					src := snap(t, stateJSON(t, "L", srcSerial, "1.13.3", "a"))
					var tgt Snapshot
					if empty {
						tgt = snap(t, stateJSON(t, lineage, tgtSerial, "1.13.3"))
					} else {
						tgt = snap(t, stateJSON(t, lineage, tgtSerial, "1.13.3", "b"))
					}
					d := Decide(Input{Source: src, Target: &tgt, EngineVersion: "1.13.3"})
					// The only push over an equal-or-higher serial or a foreign
					// lineage is the empty, foreign-lineage target (spec §4.2).
					allowed := lineage == "L" && srcSerial > tgtSerial || empty && lineage != "L"
					if d.Action == ActionPush && !allowed {
						t.Fatalf("pushed src %d over target %d lineage %s empty %v: %+v", srcSerial, tgtSerial, lineage, empty, d)
					}
					if d.Forced {
						t.Fatalf("Forced without --force: %+v", d)
					}
				}
			}
		}
	}
}

func TestDecidePrechecksBeatForce(t *testing.T) {
	v3 := Snapshot{FormatVersion: 3, Lineage: "L", Serial: 1}
	if d := Decide(Input{Source: v3, EngineVersion: "1.13.3", Force: true}); d.Action != ActionRefuse {
		t.Fatalf("v3 state: %+v", d)
	}
	newerWriter := snap(t, stateJSON(t, "L", 1, "1.14.0", "a"))
	if d := Decide(Input{Source: newerWriter, EngineVersion: "1.13.3", Force: true}); d.Action != ActionRefuse {
		t.Fatalf("state from newer engine: %+v", d)
	}
	if d := Decide(Input{Source: snap(t, stateJSON(t, "L", 1, "1.13.3", "a")), EngineVersion: "latest"}); d.Action != ActionRefuse {
		t.Fatalf("unparseable engine version: %+v", d)
	}
	olderWriter := snap(t, stateJSON(t, "L", 1, "1.5.7", "a"))
	if d := Decide(Input{Source: olderWriter, EngineVersion: "1.13.3"}); d.Action != ActionPush {
		t.Fatalf("state from older engine should push to empty target: %+v", d)
	}
}

func TestEmptyMeansNoResourcesAndNoOutputs(t *testing.T) {
	if !snap(t, stateJSON(t, "L", 1, "1.13.3")).Empty {
		t.Fatal("no resources, no outputs: want empty")
	}
	if snap(t, stateJSON(t, "L", 1, "1.13.3", "a")).Empty {
		t.Fatal("has a resource: want not empty")
	}
	withOutput := []byte(`{"version":4,"serial":1,"lineage":"L","outputs":{"o":{"value":1,"type":"number"}},"resources":[]}`)
	s := snap(t, withOutput)
	if s.Empty {
		t.Fatal("has an output: want not empty")
	}
	// A non-empty foreign target is still refused.
	src := snap(t, stateJSON(t, "L", 1, "1.13.3", "a"))
	if d := Decide(Input{Source: src, Target: &s, EngineVersion: "1.13.3"}); d.Action != ActionRefuse {
		t.Fatalf("output-only foreign target: %+v", d)
	}
}

func TestInspectDetectsOpenTofuEncryption(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "opentofu_encrypted_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Inspect(raw)
	if !errors.Is(err, ErrEncrypted) {
		t.Fatalf("err = %v, want ErrEncrypted", err)
	}
	if s.Lineage == "" || s.Serial != 1 || s.PayloadHash != "" {
		t.Fatalf("snapshot = %+v", s)
	}
	f := &fakeBackend{}
	r := move(t, f, raw)
	if r.Outcome != OutcomeBlocked || f.pushes != 0 || !strings.Contains(r.Reason, "decrypt it outside groundstate") {
		t.Fatalf("move: %+v", r)
	}
}
