package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/engine"
	"github.com/mbeacom/groundstate/internal/state"
	"github.com/mbeacom/groundstate/internal/verify"
)

// ADR-0004 invariant 2 with the real engine binary (skipped when absent;
// CI runs it on both engines). terraform_data imports as a plain no-op
// import, so this needs no cloud. It proves what --apply-imports rests on:
//   - an override file's backend replaces a cloud {} block at init;
//   - an import-only plan applies, and a re-run applies nothing;
//   - the engine rejects a saved plan whose state changed since;
//   - Exec.Apply refuses anything but a plan file.
func TestInvariant2_RealEngineApplyImports(t *testing.T) {
	name := os.Getenv("GROUNDSTATE_TEST_ENGINE")
	if name == "" {
		name = "terraform"
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		if os.Getenv("GROUNDSTATE_REQUIRE_ENGINE") == "1" {
			t.Fatalf("%s required", name)
		}
		t.Skipf("%s not on PATH", name)
	}
	ctx := context.Background()
	work, stateDir := t.TempDir(), t.TempDir()
	const id = "11111111-2222-3333-4444-555555555555"
	writeFile(t, filepath.Join(work, "main.tf"), `terraform {
  cloud {
    organization = "contoso"
    workspaces {
      name = "net-prod"
    }
  }
}

resource "terraform_data" "a" {}

import {
  to = terraform_data.a
  id = "`+id+`"
}
`)
	writeFile(t, filepath.Join(work, BackendOverrideFile), overrideMarker+"terraform {\n  backend \"local\" {\n    path = \""+filepath.ToSlash(filepath.Join(stateDir, "s.tfstate"))+"\"\n  }\n}\n")

	x, err := engine.New(work, bin, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Init(ctx); err != nil {
		t.Fatalf("init: %v", err.(*engine.Error).Detail)
	}
	if b, err := x.Backend(); err != nil || b.Type != "local" {
		t.Fatalf("override did not replace cloud {}: %+v %v", b, err)
	}

	res, err := verify.ApplyImports(ctx, x)
	if err != nil || !res.Applied || !res.Done || res.Before.Classification != verify.ImportOnly {
		t.Fatalf("first run: %+v %v", res, err)
	}
	raw, _ := x.StatePull(ctx)
	got, _, err := state.Managed(raw)
	if err != nil || got["terraform_data.a"] != id {
		t.Fatalf("state after apply: %v %v", got, err)
	}
	if res, err := verify.ApplyImports(ctx, x); err != nil || res.Applied || !res.Done {
		t.Fatalf("re-run: %+v %v", res, err)
	}

	// A saved plan made before the state changed is refused at apply.
	writeFile(t, filepath.Join(work, "b.tf"), "resource \"terraform_data\" \"b\" {}\nimport {\n  to = terraform_data.b\n  id = \"22222222-2222-3333-4444-555555555555\"\n}\n")
	stale := filepath.Join(t.TempDir(), "stale.tfplan")
	if err := x.Plan(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if res, err := verify.ApplyImports(ctx, x); err != nil || !res.Applied || !res.Done {
		t.Fatalf("second import: %+v %v", res, err)
	}
	err = x.Apply(ctx, stale)
	if err == nil {
		t.Fatal("engine applied a stale saved plan")
	}
	if ee, ok := err.(*engine.Error); !ok || ee.Stage != engine.StageApply || !strings.Contains(strings.ToLower(ee.Detail.Error()), "stale") {
		t.Fatalf("stale apply error = %v", err)
	}

	for _, p := range []string{work, filepath.Join(work, "missing.tfplan")} {
		if err := x.Apply(ctx, p); err == nil || err.(*engine.Error).Stage != engine.StageApply {
			t.Fatalf("Apply(%s) = %v, want a refusal", p, err)
		}
	}
}
