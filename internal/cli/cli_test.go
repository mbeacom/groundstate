package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Execute(args, &out, &errb)
	return code, out.String(), errb.String()
}

func plan(name string) string { return filepath.Join("..", "verify", "testdata", "plans", name) }

func TestVerifyClassifyExitCodes(t *testing.T) {
	tests := []struct {
		fixture string
		code    int
		class   string
	}{
		{"clean.json", 0, "clean"},
		{"output_only.json", 0, "clean"},
		{"import_only.json", 2, "import-only"},
		{"import_update.json", 2, "dirty"},
		{"dirty.json", 2, "dirty"},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			code, out, _ := run(t, "verify", "classify", "-o", "json", plan(tt.fixture))
			if code != tt.code {
				t.Fatalf("exit = %d, want %d\n%s", code, tt.code, out)
			}
			var got struct{ Classification string }
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("json output: %v\n%s", err, out)
			}
			if got.Classification != tt.class {
				t.Fatalf("classification = %q, want %q", got.Classification, tt.class)
			}
		})
	}
}

func TestVerifyClassifyToolErrors(t *testing.T) {
	if code, _, _ := run(t, "verify", "classify", "does-not-exist.json"); code != 1 {
		t.Fatalf("missing file: exit = %d, want 1", code)
	}
	if code, _, _ := run(t, "verify", "classify", filepath.Join("..", "manifest", "testdata", "valid.yaml")); code != 1 {
		t.Fatalf("non-plan input: exit = %d, want 1", code)
	}
	if code, _, _ := run(t, "-o", "xml", "version"); code != 1 {
		t.Fatalf("bad --output: exit = %d, want 1", code)
	}
}

func TestVerifyClassifyTable(t *testing.T) {
	code, out, _ := run(t, "verify", "classify", plan("dirty.json"))
	if code != 2 || !strings.Contains(out, "terraform_data.rep") || !strings.Contains(out, "[delete create]") {
		t.Fatalf("exit %d, table:\n%s", code, out)
	}
}

func TestManifestValidate(t *testing.T) {
	good := filepath.Join("..", "manifest", "testdata", "valid.yaml")
	if code, out, errs := run(t, "manifest", "validate", "--manifest", good); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errs)
	}
	if code, _, _ := run(t, "manifest", "validate", "--manifest", "nope.yaml"); code != 1 {
		t.Fatalf("missing manifest: exit = %d, want 1", code)
	}
}

func TestResolveVersion(t *testing.T) {
	module := func(v string) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: v}}
	}
	tests := []struct {
		name    string
		stamped string
		info    *debug.BuildInfo
		want    string
	}{
		{"stamped release wins", "0.1.0", module("v9.9.9"), "0.1.0"},
		{"go install uses module version", "dev", module("v0.1.0"), "0.1.0"},
		{"devel build", "dev", module("(devel)"), "dev"},
		{"no module version", "dev", module(""), "dev"},
		{"no build info", "dev", nil, "dev"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveVersion(tt.stamped, tt.info); got != tt.want {
				t.Fatalf("resolveVersion = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestVersionFlagMatchesCommand(t *testing.T) {
	flagCode, flagOut, flagErr := run(t, "--version")
	cmdCode, cmdOut, cmdErr := run(t, "version")
	if flagCode != 0 || cmdCode != 0 {
		t.Fatalf("exit: --version = %d (%s), version = %d (%s)", flagCode, flagErr, cmdCode, cmdErr)
	}
	if strings.TrimSpace(cmdOut) == "" || flagOut != cmdOut {
		t.Fatalf("--version = %q, version = %q; want identical and non-empty", flagOut, cmdOut)
	}
}
