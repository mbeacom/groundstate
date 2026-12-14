// Package manifest defines groundstate.yaml (spec §3, ADR-0003): its types,
// strict loading, validation, and the per-strategy phase graph.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"
)

// APIVersion is the only manifest version this build understands.
const APIVersion = "groundstate.dev/v1alpha1"

// Kind is the only manifest kind.
const Kind = "Migration"

type Manifest struct {
	APIVersion  string        `yaml:"apiVersion"`
	Kind        string        `yaml:"kind"`
	Metadata    Metadata      `yaml:"metadata"`
	Engine      Engine        `yaml:"engine"`
	Source      Source        `yaml:"source"`
	Target      Target        `yaml:"target"`
	Workspaces  []Workspace   `yaml:"workspaces"`
	Unsupported []Unsupported `yaml:"unsupported,omitempty"`
}

type Metadata struct {
	Name string `yaml:"name"`
}

// Engine pins the binary that runs a workspace (ADR-0006).
type Engine struct {
	Name    EngineName `yaml:"name"`
	Version string     `yaml:"version"`
}

type EngineName string

const (
	EngineTerraform EngineName = "terraform"
	EngineTofu      EngineName = "tofu"
)

type Source struct {
	Type         SourceType `yaml:"type"`
	Organization string     `yaml:"organization,omitempty"`
	Hostname     string     `yaml:"hostname,omitempty"`
}

type SourceType string

const (
	SourceHCP     SourceType = "hcp"
	SourceTFE     SourceType = "tfe"
	SourceOffline SourceType = "offline"
)

// DefaultHCPHostname is used when source.type is hcp and hostname is empty.
const DefaultHCPHostname = "app.terraform.io"

type Target struct {
	Backend  Backend  `yaml:"backend"`
	Pipeline Pipeline `yaml:"pipeline"`
	Identity Identity `yaml:"identity"`
}

type Backend struct {
	SubscriptionID string `yaml:"subscriptionId"`
	ResourceGroup  string `yaml:"resourceGroup"`
	StorageAccount string `yaml:"storageAccount"`
}

type Pipeline string

const (
	PipelineGitHubActions Pipeline = "github-actions"
	PipelineAzureDevOps   Pipeline = "azure-devops"
)

// Identity holds IDs only — never secrets (ADR-0003, ADR-0004 invariant 4).
type Identity struct {
	Type     string `yaml:"type"`
	TenantID string `yaml:"tenantId"`
	ClientID string `yaml:"clientId"`
}

type Workspace struct {
	Name        string   `yaml:"name"`
	Repo        string   `yaml:"repo"`
	Path        string   `yaml:"path"`
	Strategy    Strategy `yaml:"strategy"`
	StateSource string   `yaml:"stateSource,omitempty"`
	Container   string   `yaml:"container"`
	Key         string   `yaml:"key"`
	Engine      *Engine  `yaml:"engine,omitempty"`
	Scope       *Scope   `yaml:"scope,omitempty"`
	Status      Status   `yaml:"status"`
}

type Scope struct {
	// Subscription holds ResourceGroups. Optional: --subscription supplies
	// it otherwise. It is never defaulted to the backend's subscription.
	Subscription   string   `yaml:"subscription,omitempty"`
	ResourceGroups []string `yaml:"resourceGroups,omitempty"`
	// Exclude lists addresses (or whole blocks, type.name) reconstruct must
	// not import, such as a random_password Terraform should recreate.
	Exclude []string `yaml:"exclude,omitempty"`
}

type Status struct {
	Phase Phase `yaml:"phase"`
	// LastGoodPhase is the last phase completed before failing or blocking.
	// Required when Phase is failed or blocked; a retry resumes from it.
	LastGoodPhase Phase        `yaml:"lastGoodPhase,omitempty"`
	Reason        string       `yaml:"reason,omitempty"`
	UpdatedAt     string       `yaml:"updatedAt,omitempty"` // RFC 3339, UTC
	Plan          *PlanSummary `yaml:"plan,omitempty"`
	Evidence      string       `yaml:"evidence,omitempty"` // path under evidence/ (gitignored)
}

// PlanSummary records counts only, never values.
type PlanSummary struct {
	Classification string `yaml:"classification"`
	Imports        int    `yaml:"imports"`
	Blocking       int    `yaml:"blocking"`
}

type Unsupported struct {
	Workspace string `yaml:"workspace"`
	Kind      string `yaml:"kind"`
	Name      string `yaml:"name"`
	Note      string `yaml:"note,omitempty"`
}

// EngineFor resolves a workspace's engine: its own override, else the default.
func (m *Manifest) EngineFor(w *Workspace) Engine {
	if w.Engine != nil {
		return *w.Engine
	}
	return m.Engine
}

// Decode parses a manifest strictly: unknown fields are an error under
// v1alpha1 (spec §3.1), so a typo never passes silently. It does not validate
// semantics; call Validate for that.
func Decode(r io.Reader) (*Manifest, error) {
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("manifest is empty")
		}
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	// Exactly one YAML document.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("manifest must contain exactly one YAML document")
	}
	return &m, nil
}

// Load reads, decodes and validates the manifest at path.
func Load(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m, err := Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return m, nil
}

// Encode serialises the manifest as YAML with two-space indentation.
func (m *Manifest) Encode(w io.Writer) error {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(m); err != nil {
		return err
	}
	return enc.Close()
}

// Save validates the manifest, then writes it atomically (temp file + rename)
// so an interrupted write never leaves a half-written manifest (ADR-0003).
func (m *Manifest) Save(path string) error {
	if err := m.Validate(); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := m.Encode(&buf); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".groundstate-manifest-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
