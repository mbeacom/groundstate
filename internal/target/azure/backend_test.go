package azure

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestBackendHCLGolden(t *testing.T) {
	got := BackendHCL(BackendConfig{StorageAccount: "stplatformtfstate", Container: "payments", Key: "prod.tfstate"})
	golden := filepath.Join("testdata", "backend.tf.golden")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// Names with quotes or interpolation syntax must stay inert strings.
func TestBackendHCLEscapes(t *testing.T) {
	got := string(BackendHCL(BackendConfig{StorageAccount: "a", Container: "b", Key: `x"${file("/etc/passwd")}`}))
	if want := `key                  = "x\"$${file(\"/etc/passwd\")}"`; !strings.Contains(got, want) {
		t.Fatalf("not escaped:\n%s", got)
	}
}
