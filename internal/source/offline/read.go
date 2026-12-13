// Package offline reads source state from local files (spec §3.1
// stateSource schemes backup:// and file://).
package offline

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mbeacom/groundstate/internal/manifest"
)

// ErrUnsupported means the scheme needs an online adapter.
var ErrUnsupported = errors.New("stateSource scheme is not readable offline")

// Read returns the raw state bytes for ss. backup:// paths are resolved
// inside root (the manifest's directory) through os.Root, so neither ".."
// nor a symlink can escape it.
func Read(root string, ss manifest.StateSource) ([]byte, error) {
	switch ss.Kind {
	case manifest.StateSourceBackup:
		r, err := os.OpenRoot(root)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return r.ReadFile(filepath.FromSlash(ss.Ref))
	case manifest.StateSourceFile:
		return os.ReadFile(ss.Ref)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, ss.Kind)
	}
}
