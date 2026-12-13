package evidence

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	a, err := Write(root, "w", "move", at, map[string]int{"n": 1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Write(root, "w", "move", at, map[string]int{"n": 2})
	if err != nil {
		t.Fatal(err)
	}
	if a != "evidence/w/2026-12-13T18-00-00.000Z-move.json" || b != "evidence/w/2026-12-13T18-00-00.000Z-move-2.json" {
		t.Fatalf("paths %q %q", a, b)
	}
	got, _ := os.ReadFile(filepath.Join(root, a))
	if string(got) != "{\n  \"n\": 1\n}\n" {
		t.Fatalf("first file overwritten: %s", got)
	}
	fi, _ := os.Stat(filepath.Join(root, b))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	for _, bad := range []string{"", ".", "..", "a/b"} {
		if _, err := Write(root, bad, "move", at, 1); err == nil {
			t.Errorf("workspace %q accepted", bad)
		}
	}
}
