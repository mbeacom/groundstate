package engine

import (
	"context"
	"errors"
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
	out, err := exec.Command(path, "version").Output()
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
