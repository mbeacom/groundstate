package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
)

// engineUnderTest returns the engine named by GROUNDSTATE_TEST_ENGINE
// ("terraform" or "tofu", default terraform) and its pinned version from
// GROUNDSTATE_TEST_ENGINE_VERSION. The test is skipped when the binary is
// missing, unless GROUNDSTATE_REQUIRE_ENGINE=1 (CI sets it).
func engineUnderTest(t *testing.T) (manifest.Engine, string) {
	t.Helper()
	name := os.Getenv("GROUNDSTATE_TEST_ENGINE")
	if name == "" {
		name = "terraform"
	}
	path, err := exec.LookPath(name)
	if err != nil {
		if os.Getenv("GROUNDSTATE_REQUIRE_ENGINE") == "1" {
			t.Fatalf("%s required but not on PATH", name)
		}
		t.Skipf("%s not on PATH", name)
	}
	out, err := exec.Command(path, "version").Output() // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- test runs the terraform/tofu binary found on PATH, fixed args, no shell
	if err != nil {
		t.Fatal(err)
	}
	v := strings.TrimPrefix(strings.Fields(string(out))[1], "v")
	if want := os.Getenv("GROUNDSTATE_TEST_ENGINE_VERSION"); want != "" && want != v {
		t.Fatalf("%s reports %s, want %s", name, v, want)
	}
	return manifest.Engine{Name: manifest.EngineName(name), Version: v}, path
}

func copyDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func TestResolvePinnedVersion(t *testing.T) {
	e, path := engineUnderTest(t)
	ctx := context.Background()
	if got, err := Resolve(ctx, e, ""); err != nil || got != path {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
	wrong := e
	wrong.Version = "0.0.1"
	if _, err := Resolve(ctx, wrong, ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("wrong pin: err = %v, want ErrUnavailable", err)
	}
	if _, err := Resolve(ctx, e, filepath.Join(t.TempDir(), "nope")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("bad path: err = %v", err)
	}
}

func TestExecPlanAndShow(t *testing.T) {
	e, path := engineUnderTest(t)
	ctx := context.Background()
	for dir, wantChanges := range map[string]int{"clean": 0, "dirty": 1} {
		t.Run(string(e.Name)+"/"+dir, func(t *testing.T) {
			work := copyDir(t, filepath.Join("testdata", dir))
			x, err := New(work, path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := x.Init(ctx); err != nil {
				t.Fatalf("init: %v", errors.Unwrap(err))
			}
			pf := filepath.Join(t.TempDir(), "p.tfplan")
			if err := x.Plan(ctx, pf); err != nil {
				t.Fatalf("plan: %v", err.(*Error).Detail)
			}
			p, err := x.ShowPlan(ctx, pf)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.ResourceChanges) != wantChanges {
				t.Fatalf("resource changes = %d, want %d", len(p.ResourceChanges), wantChanges)
			}
		})
	}
}

func TestEngineErrorMessageIsGeneric(t *testing.T) {
	e := &Error{Stage: StagePlan, Detail: errors.New("password=hunter2")}
	if strings.Contains(e.Error(), "hunter2") {
		t.Fatal("Error() leaks Detail")
	}
}

func TestResolveRejectsOtherProduct(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "terraform")
	// A binary that claims the right version number but is the other engine.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'OpenTofu v1.13.3'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Resolve(context.Background(), manifest.Engine{Name: manifest.EngineTerraform, Version: "1.13.3"}, bin)
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "OpenTofu") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadBackend(t *testing.T) {
	dir := t.TempDir()
	if b, err := ReadBackend(dir); err != nil || b != (Backend{Type: "local"}) {
		t.Fatalf("no record: %+v %v", b, err)
	}
	rec := `{"version":3,"backend":{"type":"azurerm","config":{"storage_account_name":"sa","container_name":"c","key":"k.tfstate","use_azuread_auth":true,"client_secret":null},"hash":1}}`
	if err := os.MkdirAll(filepath.Join(dir, ".terraform"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".terraform", "terraform.tfstate"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	want := Backend{Type: "azurerm", StorageAccount: "sa", Container: "c", Key: "k.tfstate"}
	if b, err := ReadBackend(dir); err != nil || b != want {
		t.Fatalf("azurerm: %+v %v", b, err)
	}
	t.Setenv("TF_DATA_DIR", "elsewhere")
	if b, _ := ReadBackend(dir); b.Type != "local" {
		t.Fatalf("TF_DATA_DIR ignored: %+v", b)
	}
}

// The engine's own backend record must parse the same way on both engines.
func TestExecBackendRecord(t *testing.T) {
	e, path := engineUnderTest(t)
	ctx := context.Background()
	work := copyDir(t, filepath.Join("testdata", "localbackend"))
	x, err := New(work, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Init(ctx); err != nil {
		t.Fatalf("init: %v", err.(*Error).Detail)
	}
	b, err := x.Backend()
	if err != nil || b.Type != "local" {
		t.Fatalf("%s backend = %+v, %v", e.Name, b, err)
	}
	if _, err := os.Stat(filepath.Join(work, ".terraform", "terraform.tfstate")); err != nil {
		t.Fatalf("%s did not write a backend record: %v", e.Name, err)
	}
}

type cmdLog struct{ lines []string }

func (c *cmdLog) Printf(f string, a ...any) { c.lines = append(c.lines, fmt.Sprintf(f, a...)) }

// Pull and push against a real local backend on both engines, and prove the
// push command line takes the lock and never forces (ADR-0004 invariant 5).
func TestInvariant5_ExecStatePushLocksAndNeverForces(t *testing.T) {
	_, path := engineUnderTest(t)
	ctx := context.Background()
	work := copyDir(t, filepath.Join("testdata", "localbackend"))
	x, err := New(work, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	log := &cmdLog{}
	x.SetLogger(log)
	if err := x.Init(ctx); err != nil {
		t.Fatalf("init: %v", err.(*Error).Detail)
	}
	if got, err := x.StatePull(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty pull = %q, %v", got, err)
	}

	src := filepath.Join(t.TempDir(), "src.tfstate")
	res := `[{"mode":"managed","type":"terraform_data","name":"x","provider":"provider[\"terraform.io/builtin/terraform\"]","instances":[]}]`
	state := `{"version":4,"terraform_version":"1.0.0","serial":3,"lineage":"lin-1","outputs":{},"resources":` + res + `}`
	if err := os.WriteFile(src, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := x.StatePush(ctx, src); err != nil {
		t.Fatalf("push: %v", err.(*Error).Detail)
	}
	// Note: OpenTofu bumps the serial on push even on the local backend
	// (3 lands as 4), like azurerm; Terraform's local backend keeps it.
	baseline, err := x.StatePull(ctx)
	if err != nil || !strings.Contains(string(baseline), `"lin-1"`) {
		t.Fatalf("pull after push = %q, %v", baseline, err)
	}

	// Without -force the engine itself refuses these over a non-empty
	// target: the second layer behind state.Decide (spec §4.2). Over an
	// empty target it accepts anything, which is why the target above has a
	// resource.
	for name, doc := range map[string]string{
		"lower serial":                 `{"version":4,"terraform_version":"1.0.0","serial":1,"lineage":"lin-1","outputs":{},"resources":` + res + `}`,
		"equal serial, different data": `{"version":4,"terraform_version":"1.0.0","serial":3,"lineage":"lin-1","outputs":{},"resources":[]}`,
		"other lineage":                `{"version":4,"terraform_version":"1.0.0","serial":9,"lineage":"other","outputs":{},"resources":` + res + `}`,
	} {
		os.WriteFile(src, []byte(doc), 0o600)
		if err := x.StatePush(ctx, src); err == nil {
			t.Fatalf("engine accepted %s without -force", name)
		}
	}
	if got, _ := x.StatePull(ctx); string(got) != string(baseline) {
		t.Fatalf("target changed by refused pushes:\nbefore %s\nafter  %s", baseline, got)
	}

	var pushes int
	for _, l := range log.lines {
		if !strings.Contains(l, " state push ") {
			continue
		}
		pushes++
		if !strings.Contains(l, "-lock=true") || strings.Contains(l, "-force") {
			t.Fatalf("push command line: %s", l)
		}
	}
	if pushes != 4 {
		t.Fatalf("saw %d push commands in log: %v", pushes, log.lines)
	}
}

// Apply refuses anything but a regular file before running the engine:
// with a stand-in binary that always succeeds, a directory or missing path
// must still fail at StageApply.
func TestExecApplyRefusesNonPlanFiles(t *testing.T) {
	ok, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true binary")
	}
	dir := t.TempDir()
	x, err := New(dir, ok, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, filepath.Join(dir, "missing.tfplan"), ""} {
		var ee *Error
		if err := x.Apply(context.Background(), p); !errors.As(err, &ee) || ee.Stage != StageApply {
			t.Fatalf("Apply(%q) = %v", p, err)
		}
	}
	pf := filepath.Join(dir, "p.tfplan")
	os.WriteFile(pf, []byte("x"), 0o600)
	if err := x.Apply(context.Background(), pf); err != nil {
		t.Fatalf("a regular file should reach the engine: %v", err)
	}
}
