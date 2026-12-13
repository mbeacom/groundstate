// Package discover builds manifest workspaces offline, from repo checkouts
// (which directories bind which HCP workspace) and state backups (spec §3,
// offline mode). It never contacts HCP and never reads sensitive values:
// backups are reduced to state.Snapshot (lineage, serial, hashes, counts).
package discover

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	version "github.com/hashicorp/go-version"

	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/rewrite"
	"github.com/mbeacom/groundstate/internal/state"
)

// DefaultKey is the blob name given to discovered workspaces; the operator
// may change it (and the container) before the planned phase.
const DefaultKey = "terraform.tfstate"

// Config is one directory that binds an HCP workspace.
type Config struct {
	Repo    string          `json:"repo"`
	Path    string          `json:"path"` // slash-separated, relative to the checkout
	Binding rewrite.Binding `json:"binding"`
}

// Backup is one state backup, reduced to metadata.
type Backup struct {
	File     string         `json:"file"` // absolute path
	SHA256   string         `json:"sha256"`
	ModTime  time.Time      `json:"modTime"`
	Snapshot state.Snapshot `json:"snapshot"`
	// Problem is "encrypted" or "unusable" when Snapshot is incomplete.
	Problem string `json:"problem,omitempty"`
}

// Skipped is an input that produced no workspace, with why.
type Skipped struct {
	What   string `json:"what"`
	Reason string `json:"reason"`
}

// Candidate is a workspace discover proposes to add.
type Candidate struct {
	Workspace manifest.Workspace `json:"workspace"`
	Name      string             `json:"name"`
	Strategy  manifest.Strategy  `json:"strategy"`
	Backup    *Backup            `json:"backup,omitempty"`
	Warnings  []string           `json:"warnings,omitempty"`
}

// Report is the result of Build.
type Report struct {
	Candidates []Candidate `json:"candidates"`
	Skipped    []Skipped   `json:"skipped,omitempty"`
	// Orphans are backups no scanned directory binds: VCS-driven
	// workspaces (no cloud block in config) or repos not scanned.
	Orphans []string `json:"orphanBackups,omitempty"`
}

var skipDirs = map[string]bool{".git": true, ".terraform": true, "node_modules": true, ".groundstate": true}

// ScanRepo walks checkout and returns every directory whose *.tf files hold
// a cloud/backend binding. repo is the normalized repo identifier. Symlinked
// directories are not followed.
func ScanRepo(checkout, repo string) ([]Config, []Skipped, error) {
	var configs []Config
	var skipped []Skipped
	err := filepath.WalkDir(checkout, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if p != checkout && skipDirs[d.Name()] {
			return filepath.SkipDir
		}
		b, err := rewrite.FindBinding(p)
		if err != nil {
			return err
		}
		if b == (rewrite.Binding{}) {
			return nil
		}
		rel, _ := filepath.Rel(checkout, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			rel = ""
		}
		where := repo + "//" + rel
		switch {
		case b.Problem != "":
			skipped = append(skipped, Skipped{where, b.Problem})
		case !b.HCP():
			skipped = append(skipped, Skipped{where, fmt.Sprintf("backend %q is not an HCP binding", b.Kind)})
		default:
			configs = append(configs, Config{Repo: repo, Path: rel, Binding: b})
		}
		return nil
	})
	return configs, skipped, err
}

var wsNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,89}$`)

// ScanBackups reads dir (not recursively). A file belongs to workspace W
// when it is named W.tfstate or W.<anything>.tfstate; workspace names have
// no dots, so the text before the first dot is the name.
func ScanBackups(dir string) (map[string][]Backup, []Skipped, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	out := map[string][]Backup{}
	var skipped []Skipped
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".tfstate") {
			continue
		}
		if !e.Type().IsRegular() {
			skipped = append(skipped, Skipped{name, "not a regular file"})
			continue
		}
		ws := strings.SplitN(name, ".", 2)[0]
		if !wsNameRE.MatchString(ws) {
			skipped = append(skipped, Skipped{name, "file name does not start with a valid workspace name"})
			continue
		}
		p := filepath.Join(dir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, err
		}
		info, err := e.Info()
		if err != nil {
			return nil, nil, err
		}
		abs, _ := filepath.Abs(p)
		sum := sha256.Sum256(raw)
		b := Backup{File: abs, SHA256: hex.EncodeToString(sum[:]), ModTime: info.ModTime().UTC()}
		snap, err := state.Inspect(raw)
		b.Snapshot = snap
		switch {
		case errors.Is(err, state.ErrEncrypted):
			b.Problem = "encrypted"
		case err != nil:
			b.Problem = "unusable"
		}
		out[ws] = append(out[ws], b)
	}
	return out, skipped, nil
}

// Build joins configs and backups into candidates. manifestDir decides
// between backup:// (inside it) and file:// sources; engineVersion is the
// manifest's pinned engine, for the writer-version warning. existing are
// the manifest's workspaces: a candidate whose derived container/key is
// already used by another workspace (or an earlier candidate) is skipped.
func Build(configs []Config, backups map[string][]Backup, manifestDir, engineVersion string, existing []manifest.Workspace) Report {
	var r Report
	blobs := map[string]string{}
	for _, w := range existing {
		if w.Strategy != manifest.StrategyDefer {
			blobs[w.Container+"/"+w.Key] = w.Name
		}
	}
	byName := map[string][]Config{}
	for _, c := range configs {
		byName[c.Binding.Workspace] = append(byName[c.Binding.Workspace], c)
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)

	lineageOwners := map[string][]string{}
	for _, name := range names {
		cs := byName[name]
		if len(cs) > 1 {
			for _, c := range cs {
				r.Skipped = append(r.Skipped, Skipped{c.Repo + "//" + c.Path, fmt.Sprintf("HCP workspace %q is bound by %d directories", name, len(cs))})
			}
			continue
		}
		if !wsNameRE.MatchString(name) {
			r.Skipped = append(r.Skipped, Skipped{cs[0].Repo + "//" + cs[0].Path, fmt.Sprintf("HCP workspace name %q is not a valid manifest name", name)})
			continue
		}
		c := cs[0]
		cand := Candidate{Name: name}
		w := manifest.Workspace{Name: name, Repo: c.Repo, Path: c.Path, Container: containerName(name), Key: DefaultKey,
			Status: manifest.Status{Phase: manifest.PhaseDiscovered}}
		chosen, strategy, warns := choose(backups[name], engineVersion)
		w.Strategy, cand.Strategy, cand.Warnings = strategy, strategy, warns
		if chosen != nil {
			cand.Backup = chosen
			w.StateSource = stateSource(manifestDir, chosen.File)
			lineageOwners[chosen.Snapshot.Lineage] = append(lineageOwners[chosen.Snapshot.Lineage], name)
		}
		if strategy == manifest.StrategyDefer {
			w.Container, w.Key = "", ""
		} else if other, dup := blobs[w.Container+"/"+w.Key]; dup && other != name {
			r.Skipped = append(r.Skipped, Skipped{c.Repo + "//" + c.Path,
				fmt.Sprintf("derived container/key %s/%s is already used by workspace %q; add this workspace by hand", w.Container, w.Key, other)})
			continue
		} else {
			blobs[w.Container+"/"+w.Key] = name
		}
		cand.Workspace = w
		r.Candidates = append(r.Candidates, cand)
	}
	// Two workspaces whose backups share a lineage hold copies of one state.
	for lin, owners := range lineageOwners {
		if len(owners) < 2 {
			continue
		}
		for i := range r.Candidates {
			for _, o := range owners {
				if r.Candidates[i].Name == o {
					r.Candidates[i].Warnings = append(r.Candidates[i].Warnings,
						fmt.Sprintf("backup lineage %s is shared with %s; one of them is a copy", lin, strings.Join(owners, ", ")))
				}
			}
		}
	}
	for ws := range backups {
		if _, ok := byName[ws]; !ok {
			r.Orphans = append(r.Orphans, ws)
		}
	}
	sort.Strings(r.Orphans)
	return r
}

// choose picks the backup to move, or explains why a human must.
func choose(bs []Backup, engineVersion string) (*Backup, manifest.Strategy, []string) {
	if len(bs) == 0 {
		return nil, manifest.StrategyReconstruct, []string{"no backup found; state must be reconstructed from Azure"}
	}
	var usable []Backup
	var warns []string
	for _, b := range bs {
		switch b.Problem {
		case "encrypted":
			warns = append(warns, filepath.Base(b.File)+" is OpenTofu-encrypted; groundstate cannot read it, decrypt it outside groundstate")
		case "unusable":
			warns = append(warns, filepath.Base(b.File)+" is not a usable state file")
		default:
			usable = append(usable, b)
		}
	}
	if len(usable) == 0 {
		return nil, manifest.StrategyDefer, append(warns, "no usable backup; decrypt or repair one outside groundstate, or reconstruct")
	}
	lineages := map[string]bool{}
	for _, b := range usable {
		lineages[b.Snapshot.Lineage] = true
	}
	if len(lineages) > 1 {
		return nil, manifest.StrategyDefer, append(warns, fmt.Sprintf("%d backups disagree on lineage; choose one and set stateSource", len(lineages)))
	}
	sort.Slice(usable, func(i, j int) bool { return usable[i].Snapshot.Serial > usable[j].Snapshot.Serial })
	best := usable[0]
	for _, b := range usable[1:] {
		if b.Snapshot.Serial == best.Snapshot.Serial && b.Snapshot.PayloadHash != best.Snapshot.PayloadHash {
			return nil, manifest.StrategyDefer, append(warns, fmt.Sprintf("two backups have serial %d with different content; choose one", best.Snapshot.Serial))
		}
	}
	if len(usable) > 1 {
		warns = append(warns, fmt.Sprintf("chose the highest serial (%d) of %d backups", best.Snapshot.Serial, len(usable)))
	}
	if best.Snapshot.Empty {
		warns = append(warns, "backup is empty (no resources, no outputs)")
	}
	if sv, err := version.NewVersion(best.Snapshot.TerraformVersion); err == nil {
		if ev, err := version.NewVersion(engineVersion); err == nil && sv.GreaterThan(ev) {
			warns = append(warns, fmt.Sprintf("backup was written by %s, newer than the pinned engine %s; move will block until the pin is raised", sv, ev))
		}
	}
	b := best
	return &b, manifest.StrategyMove, warns
}

func stateSource(manifestDir, file string) string {
	absDir, err := filepath.Abs(manifestDir)
	if err == nil {
		if rel, err := filepath.Rel(absDir, file); err == nil && filepath.IsLocal(rel) {
			return "backup://" + filepath.ToSlash(rel)
		}
	}
	return "file://" + file
}

// containerName derives a valid blob container name (3-63 of [a-z0-9-],
// no leading, trailing or doubled hyphen) from a workspace name.
func containerName(ws string) string {
	s := strings.ToLower(strings.ReplaceAll(ws, "_", "-"))
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	s = strings.Trim(s, "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	for len(s) < 3 {
		s += "-tf"
		s = strings.TrimLeft(s, "-")
	}
	return s
}

// NormalizeRemote turns a git remote URL into host/path form and drops any
// credentials (https://user:token@host/... must never reach the manifest).
func NormalizeRemote(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty remote URL")
	}
	var host, path string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return "", errors.New("remote URL does not parse")
		}
		host, path = u.Hostname(), u.Path
	} else if i := strings.Index(raw, ":"); i > 0 && !strings.Contains(raw[:i], "/") {
		// scp-like: [user@]host:path
		host, path = raw[:i], raw[i+1:]
		if j := strings.LastIndex(host, "@"); j >= 0 {
			host = host[j+1:]
		}
	} else {
		return "", errors.New("remote URL has no host")
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return "", errors.New("remote URL has no host or path")
	}
	return strings.ToLower(host) + "/" + path, nil
}
