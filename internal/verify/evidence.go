package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mbeacom/groundstate/internal/engine"
)

// EvidenceSchema versions the evidence file format.
const EvidenceSchema = "groundstate.dev/evidence/v1alpha1"

// Evidence is one verify run's record (spec §4.1). It is value-free by
// construction: it holds addresses, action names, versions and hashes, never
// resource or output values (ADR-0004 invariant 4). That is stricter than
// "plan JSON with sensitive values removed": no values are kept at all.
type Evidence struct {
	Schema      string    `json:"schema"`
	Workspace   string    `json:"workspace"`
	GeneratedAt time.Time `json:"generatedAt"`
	Groundstate string    `json:"groundstateVersion"`
	Engine      struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"engine"`
	// Commit is the HEAD of the workspace checkout, if it is a git repo.
	Commit string `json:"commit,omitempty"`
	// TreeDirty is true when the checkout had uncommitted changes, so the
	// plan may not correspond to Commit.
	TreeDirty bool `json:"treeDirty,omitempty"`
	// Backend is the backend init bound the directory to.
	Backend *engine.Backend `json:"backend,omitempty"`
	// LockFileSHA256 hashes .terraform.lock.hcl (provider pins and hashes).
	LockFileSHA256 string `json:"lockFileSha256,omitempty"`
	// ClientID is the identity that ran the plan, when known (an ID, never a token).
	ClientID string  `json:"clientId,omitempty"`
	Outcome  Outcome `json:"outcome"`
	Reason   string  `json:"reason,omitempty"`
	// FailedStage is set when an engine step failed (init, plan, show).
	FailedStage string `json:"failedStage,omitempty"`
	Result      Result `json:"result"`
}

// NewEvidence assembles evidence for a run in workspace dir.
func NewEvidence(workspace, dir, groundstateVersion, engineName, engineVersion string, rr RunResult, now time.Time) Evidence {
	e := Evidence{
		Schema:      EvidenceSchema,
		Workspace:   workspace,
		GeneratedAt: now.UTC(),
		Groundstate: groundstateVersion,
		Commit:      gitHead(dir),
		TreeDirty:   gitDirty(dir),
		Backend:     rr.Backend,
		ClientID:    os.Getenv("ARM_CLIENT_ID"),
		Outcome:     rr.Outcome,
		Reason:      rr.Reason,
		Result:      rr.Result,
	}
	e.Engine.Name, e.Engine.Version = engineName, engineVersion
	if rr.EngineErr != nil {
		e.FailedStage = string(rr.EngineErr.Stage)
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".terraform.lock.hcl")); err == nil {
		sum := sha256.Sum256(b)
		e.LockFileSHA256 = hex.EncodeToString(sum[:])
	}
	return e
}

// Write stores evidence under root/evidence/<workspace>/<timestamp>.json with
// owner-only permissions and returns the path relative to root, which is what
// the manifest records. evidence/ is gitignored.
func (e Evidence) Write(root string) (string, error) {
	if strings.ContainsAny(e.Workspace, `/\`) || e.Workspace == "" || e.Workspace == "." || e.Workspace == ".." {
		return "", fmt.Errorf("workspace name %q cannot be used as a directory", e.Workspace)
	}
	rel := filepath.ToSlash(filepath.Join("evidence", e.Workspace, e.GeneratedAt.Format("2006-01-02T15-04-05Z")+".json"))
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return "", err
	}
	return rel, f.Close()
}

func gitDirty(dir string) bool {
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "--", ".").Output()
	return err == nil && len(strings.TrimSpace(string(out))) > 0
}

func gitHead(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
