package manifest

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

// ErrLocked means another process holds the manifest lock.
var ErrLocked = errors.New("manifest is locked by another groundstate process")

// Lock takes the advisory lock next to the manifest (spec §3.1: one writer at
// a time). It returns an unlock function. A stale lock (from a crashed run)
// must be removed by hand; groundstate never steals a lock.
func Lock(manifestPath string) (func() error, error) {
	p := manifestPath + ".lock"
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("%w: %s exists; if no run is active, remove it", ErrLocked, p)
		}
		return nil, err
	}
	_, werr := fmt.Fprintf(f, "pid=%s\nstarted=%s\n", strconv.Itoa(os.Getpid()), time.Now().UTC().Format(time.RFC3339))
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(p)
		return nil, err
	}
	return func() error { return os.Remove(p) }, nil
}
