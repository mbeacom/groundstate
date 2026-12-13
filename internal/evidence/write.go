// Package evidence writes evidence files (spec §4.1). Callers pass
// value-free records; this package only handles placement and permissions.
package evidence

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Write stores v as evidence/<workspace>/<UTC ms timestamp>-<kind>[-N].json
// under root, mode 0600, never overwriting. It returns the path relative to root,
// which is what the manifest records.
func Write(root, workspace, kind string, t time.Time, v any) (string, error) {
	for _, n := range []string{workspace, kind} {
		if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\`) {
			return "", fmt.Errorf("%q cannot be used in an evidence path", n)
		}
	}
	dir := filepath.Join("evidence", workspace)
	if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	// Millisecond timestamps; a numeric suffix if two runs still collide.
	// O_EXCL means an existing file is never overwritten.
	base := t.UTC().Format("2006-01-02T15-04-05.000Z") + "-" + kind
	var f *os.File
	var rel string
	for i := 1; ; i++ {
		name := base + ".json"
		if i > 1 {
			name = fmt.Sprintf("%s-%d.json", base, i)
		}
		rel = filepath.ToSlash(filepath.Join(dir, name))
		f, err = os.OpenFile(filepath.Join(root, filepath.FromSlash(rel)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || i >= 100 {
			return "", err
		}
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return "", err
	}
	return rel, f.Close()
}
