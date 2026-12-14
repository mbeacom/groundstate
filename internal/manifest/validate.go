package manifest

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
)

var (
	guidRE   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	semverRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`) // exact pin; no ranges (ADR-0006)
	saNameRE = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	// wsNameRE matches HCP workspace names (letters, digits, -, _; max 90).
	// Names become directory names (evidence/, .groundstate/work/), so no
	// dots or separators: nothing can resolve outside those directories.
	wsNameRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,89}$`)
	contNameRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$`)
)

// StateSourceKind identifies a parsed stateSource scheme (spec §3.1).
type StateSourceKind string

const (
	StateSourceNone   StateSourceKind = ""
	StateSourceBackup StateSourceKind = "backup" // path relative to the manifest
	StateSourceFile   StateSourceKind = "file"   // absolute local path
	StateSourceHCP    StateSourceKind = "hcp"    // org/workspace via the HCP/TFE API
)

// StateSource is a parsed stateSource value.
type StateSource struct {
	Kind StateSourceKind
	// Path for backup/file; "org/workspace" for hcp.
	Ref string
}

// ParseStateSource parses and checks a stateSource value. Empty means no copy
// exists (plan selects reconstruct).
func ParseStateSource(v string) (StateSource, error) {
	if v == "" {
		return StateSource{}, nil
	}
	scheme, rest, ok := strings.Cut(v, "://")
	if !ok || rest == "" {
		return StateSource{}, fmt.Errorf("stateSource %q: want backup://, file:// or hcp://", v)
	}
	switch scheme {
	case "backup":
		if strings.HasPrefix(rest, "/") {
			return StateSource{}, fmt.Errorf("stateSource %q: backup:// paths are relative to the manifest", v)
		}
		clean := path.Clean(rest)
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return StateSource{}, fmt.Errorf("stateSource %q: backup:// path escapes the manifest directory", v)
		}
		return StateSource{Kind: StateSourceBackup, Ref: clean}, nil
	case "file":
		if !strings.HasPrefix(rest, "/") {
			return StateSource{}, fmt.Errorf("stateSource %q: file:// needs an absolute path", v)
		}
		return StateSource{Kind: StateSourceFile, Ref: path.Clean(rest)}, nil
	case "hcp":
		org, ws, ok := strings.Cut(rest, "/")
		if !ok || org == "" || ws == "" || strings.Contains(ws, "/") {
			return StateSource{}, fmt.Errorf("stateSource %q: want hcp://<org>/<workspace>", v)
		}
		return StateSource{Kind: StateSourceHCP, Ref: rest}, nil
	}
	return StateSource{}, fmt.Errorf("stateSource %q: unknown scheme %q", v, scheme)
}

// Validate checks semantic rules (spec §3, §3.1). It returns every problem
// found, joined, so a user can fix them in one pass.
func (m *Manifest) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if m.APIVersion != APIVersion {
		add("apiVersion %q: this build supports only %q", m.APIVersion, APIVersion)
	}
	if m.Kind != Kind {
		add("kind %q: want %q", m.Kind, Kind)
	}
	if m.Metadata.Name == "" {
		add("metadata.name is required")
	}
	if err := validateEngine("engine", m.Engine); err != nil {
		errs = append(errs, err)
	}

	switch m.Source.Type {
	case SourceHCP:
		if m.Source.Organization == "" {
			add("source.organization is required for type hcp")
		}
	case SourceTFE:
		if m.Source.Organization == "" || m.Source.Hostname == "" {
			add("source.organization and source.hostname are required for type tfe")
		}
	case SourceOffline:
	default:
		add("source.type %q: want hcp, tfe or offline", m.Source.Type)
	}

	b := m.Target.Backend
	if !guidRE.MatchString(b.SubscriptionID) {
		add("target.backend.subscriptionId must be a GUID")
	}
	if b.ResourceGroup == "" {
		add("target.backend.resourceGroup is required")
	}
	if !saNameRE.MatchString(b.StorageAccount) {
		add("target.backend.storageAccount %q: 3-24 lowercase letters and digits", b.StorageAccount)
	}
	switch m.Target.Pipeline {
	case PipelineGitHubActions, PipelineAzureDevOps:
	default:
		add("target.pipeline %q: want github-actions or azure-devops", m.Target.Pipeline)
	}
	id := m.Target.Identity
	if id.Type != "federated" {
		add("target.identity.type %q: only federated is supported in v1", id.Type)
	}
	if !guidRE.MatchString(id.TenantID) {
		add("target.identity.tenantId must be a GUID")
	}
	if !guidRE.MatchString(id.ClientID) {
		add("target.identity.clientId must be a GUID")
	}

	seen := map[string]bool{}
	blobs := map[string]string{}
	for i := range m.Workspaces {
		w := &m.Workspaces[i]
		at := fmt.Sprintf("workspaces[%d]", i)
		if w.Name != "" {
			at = fmt.Sprintf("workspace %q", w.Name)
		}
		if w.Name == "" {
			add("%s: name is required", at)
		} else if !wsNameRE.MatchString(w.Name) {
			add("%s: name must be letters, digits, - or _ (max 90), starting with a letter or digit", at)
		} else if seen[w.Name] {
			add("%s: duplicate name", at)
		}
		seen[w.Name] = true

		if w.Repo == "" {
			add("%s: repo is required", at)
		}
		if _, ok := Sequence(w.Strategy); !ok {
			add("%s: strategy %q: want move, reconstruct or defer", at, w.Strategy)
		}
		ss, err := ParseStateSource(w.StateSource)
		if err != nil {
			add("%s: %v", at, err)
		}
		if ss.Kind == StateSourceHCP && m.Source.Type == SourceOffline {
			add("%s: hcp:// stateSource needs source.type hcp or tfe", at)
		}
		if w.Strategy == StrategyMove && err == nil && ss.Kind == StateSourceNone {
			add("%s: strategy move needs a stateSource", at)
		}
		if w.Scope != nil && w.Scope.Subscription != "" && !guidRE.MatchString(w.Scope.Subscription) {
			add("%s: scope.subscription must be a GUID", at)
		}
		if w.Scope != nil {
			for _, x := range w.Scope.Exclude {
				if strings.TrimSpace(x) == "" || !strings.Contains(x, ".") {
					add("%s: scope.exclude entry %q is not a resource address", at, x)
				}
			}
		}
		if w.Strategy != StrategyDefer {
			if !contNameRE.MatchString(w.Container) {
				add("%s: container %q is not a valid blob container name", at, w.Container)
			}
			if w.Key == "" {
				add("%s: key is required", at)
			}
			blob := w.Container + "/" + w.Key
			if other, dup := blobs[blob]; dup {
				add("%s: container/key %s is already used by workspace %q", at, blob, other)
			} else {
				blobs[blob] = w.Name
			}
		}
		if w.Engine != nil {
			if err := validateEngine(at+": engine", *w.Engine); err != nil {
				errs = append(errs, err)
			}
		}
		errs = append(errs, validateStatus(at, w.Strategy, w.Status)...)
	}

	return errors.Join(errs...)
}

func validateEngine(at string, e Engine) error {
	switch e.Name {
	case EngineTerraform, EngineTofu:
	default:
		return fmt.Errorf("%s.name %q: want terraform or tofu", at, e.Name)
	}
	if !semverRE.MatchString(e.Version) {
		return fmt.Errorf("%s.version %q: want an exact X.Y.Z pin", at, e.Version)
	}
	return nil
}

func validateStatus(at string, s Strategy, st Status) []error {
	var errs []error
	seq, ok := Sequence(s)
	if !ok {
		return nil // already reported
	}
	if st.Phase == "" {
		errs = append(errs, fmt.Errorf("%s: status.phase is required", at))
	} else if st.Phase.IsTerminalError() {
		if strings.TrimSpace(st.Reason) == "" {
			errs = append(errs, fmt.Errorf("%s: status.reason is required when phase is %s", at, st.Phase))
		}
		if indexOf(seq, st.LastGoodPhase) < 0 {
			errs = append(errs, fmt.Errorf("%s: status.lastGoodPhase must be a %s phase when phase is %s", at, s, st.Phase))
		}
	} else if indexOf(seq, st.Phase) < 0 {
		errs = append(errs, fmt.Errorf("%s: phase %q is not valid for strategy %q", at, st.Phase, s))
	}
	if st.UpdatedAt != "" {
		if _, err := time.Parse(time.RFC3339, st.UpdatedAt); err != nil {
			errs = append(errs, fmt.Errorf("%s: status.updatedAt %q is not RFC 3339", at, st.UpdatedAt))
		}
	}
	if st.Evidence != "" && !strings.HasPrefix(path.Clean(st.Evidence), "evidence/") {
		errs = append(errs, fmt.Errorf("%s: status.evidence must be under evidence/", at))
	}
	return errs
}
