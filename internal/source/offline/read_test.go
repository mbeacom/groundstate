package offline

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mbeacom/groundstate/internal/manifest"
)

func TestRead(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "backups", "a.tfstate"), []byte("A"), 0o600)
	os.WriteFile(filepath.Join(outside, "secret"), []byte("S"), 0o600)
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "backups", "link")); err != nil {
		t.Fatal(err)
	}

	if b, err := Read(root, manifest.StateSource{Kind: manifest.StateSourceBackup, Ref: "backups/a.tfstate"}); err != nil || string(b) != "A" {
		t.Fatalf("backup: %q %v", b, err)
	}
	if _, err := Read(root, manifest.StateSource{Kind: manifest.StateSourceBackup, Ref: "backups/link"}); err == nil {
		t.Fatal("symlink escaped the manifest directory")
	}
	if _, err := Read(root, manifest.StateSource{Kind: manifest.StateSourceBackup, Ref: "../x"}); err == nil {
		t.Fatal("dot-dot escaped the manifest directory")
	}
	if b, err := Read(root, manifest.StateSource{Kind: manifest.StateSourceFile, Ref: filepath.Join(outside, "secret")}); err != nil || string(b) != "S" {
		t.Fatalf("file: %q %v", b, err)
	}
	if _, err := Read(root, manifest.StateSource{Kind: manifest.StateSourceHCP, Ref: "o/w"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("hcp: %v", err)
	}
}
