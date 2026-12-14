package manifest

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadValid(t *testing.T) *Manifest {
	t.Helper()
	m, err := Load(filepath.Join("testdata", "valid.yaml"))
	if err != nil {
		t.Fatalf("load valid.yaml: %v", err)
	}
	return m
}

func TestLoadValid(t *testing.T) {
	m := loadValid(t)
	if len(m.Workspaces) != 2 {
		t.Fatalf("workspaces = %d", len(m.Workspaces))
	}
	if got := m.EngineFor(&m.Workspaces[0]); got != (Engine{EngineTerraform, "1.13.3"}) {
		t.Errorf("default engine = %+v", got)
	}
	if got := m.EngineFor(&m.Workspaces[1]); got != (Engine{EngineTofu, "1.13.11"}) {
		t.Errorf("override engine = %+v", got)
	}
}

func TestRoundTrip(t *testing.T) {
	m := loadValid(t)
	var buf bytes.Buffer
	if err := m.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	again, err := Decode(&buf)
	if err != nil {
		t.Fatalf("decode encoded manifest: %v", err)
	}
	if !reflect.DeepEqual(m, again) {
		t.Fatalf("round trip changed the manifest:\n%#v\n%#v", m, again)
	}
}

func TestSaveIsAtomicAndValidated(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "groundstate.yaml")
	m := loadValid(t)
	if err := m.Save(p); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err != nil {
		t.Fatalf("reload: %v", err)
	}
	before, _ := os.ReadFile(p)

	m.Workspaces[0].Status.Phase = "nonsense"
	if err := m.Save(p); err == nil {
		t.Fatal("Save accepted an invalid manifest")
	}
	after, _ := os.ReadFile(p)
	if !bytes.Equal(before, after) {
		t.Fatal("failed Save modified the file on disk")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestDecodeRejectsUnknownFields(t *testing.T) {
	b, _ := os.ReadFile(filepath.Join("testdata", "valid.yaml"))
	typo := strings.Replace(string(b), "strategy: move", "stratgey: move", 1)
	if _, err := Decode(strings.NewReader(typo)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestDecodeRejectsMultipleDocuments(t *testing.T) {
	b, _ := os.ReadFile(filepath.Join("testdata", "valid.yaml"))
	if _, err := Decode(strings.NewReader(string(b) + "\n---\nkind: Migration\n")); err == nil {
		t.Fatal("second YAML document accepted")
	}
}

func TestValidateRules(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(m *Manifest)
		wantErr string // substring; empty means valid
	}{
		{"valid", func(m *Manifest) {}, ""},
		{"scope subscription must be a GUID", func(m *Manifest) {
			m.Workspaces[0].Scope = &Scope{Subscription: "prod", ResourceGroups: []string{"rg"}}
		}, "scope.subscription must be a GUID"},
		{"scope subscription GUID ok", func(m *Manifest) {
			m.Workspaces[0].Scope = &Scope{Subscription: "00000000-0000-0000-0000-000000000000", ResourceGroups: []string{"rg"}}
		}, ""},
		{"wrong apiVersion", func(m *Manifest) { m.APIVersion = "groundstate.dev/v2" }, "apiVersion"},
		{"engine range not allowed", func(m *Manifest) { m.Engine.Version = "~> 1.13" }, "exact X.Y.Z"},
		{"unknown engine", func(m *Manifest) { m.Engine.Name = "pulumi" }, "terraform or tofu"},
		{"tfe needs hostname", func(m *Manifest) { m.Source = Source{Type: SourceTFE, Organization: "o"} }, "hostname"},
		{"offline forbids hcp source", func(m *Manifest) {
			m.Source = Source{Type: SourceOffline}
			m.Workspaces[0].StateSource = "hcp://contoso/payments"
		}, "needs source.type hcp or tfe"},
		{"move needs stateSource", func(m *Manifest) { m.Workspaces[0].StateSource = "" }, "needs a stateSource"},
		{"backup path escape", func(m *Manifest) { m.Workspaces[0].StateSource = "backup://../../etc/x" }, "escapes"},
		{"file must be absolute", func(m *Manifest) { m.Workspaces[0].StateSource = "file://rel/x" }, "absolute"},
		{"unknown scheme", func(m *Manifest) { m.Workspaces[0].StateSource = "s3://b/k" }, "unknown scheme"},
		{"duplicate workspace", func(m *Manifest) { m.Workspaces[1].Name = m.Workspaces[0].Name }, "duplicate"},
		{"workspace name traversal", func(m *Manifest) { m.Workspaces[0].Name = "../../x" }, "name must be"},
		{"workspace name dot", func(m *Manifest) { m.Workspaces[0].Name = ".." }, "name must be"},
		{"workspace name separator", func(m *Manifest) { m.Workspaces[0].Name = `a\b` }, "name must be"},
		{"bad container", func(m *Manifest) { m.Workspaces[0].Container = "Bad_Name" }, "container"},
		{"identity GUIDs", func(m *Manifest) { m.Target.Identity.ClientID = "not-a-guid" }, "clientId"},
		{"blocked needs reason", func(m *Manifest) { m.Workspaces[1].Status.Reason = "" }, "reason is required"},
		{"blocked needs lastGoodPhase", func(m *Manifest) { m.Workspaces[1].Status.LastGoodPhase = "" }, "lastGoodPhase"},
		{"phase must match strategy", func(m *Manifest) { m.Workspaces[1].Status = Status{Phase: PhaseMoved} }, "not valid for strategy"},
		{"evidence under evidence/", func(m *Manifest) { m.Workspaces[0].Status.Evidence = "/tmp/e.json" }, "under evidence/"},
		{"updatedAt RFC 3339", func(m *Manifest) { m.Workspaces[0].Status.UpdatedAt = "yesterday" }, "RFC 3339"},
		{"defer needs no container", func(m *Manifest) {
			w := &m.Workspaces[1]
			w.Strategy, w.Container, w.Key = StrategyDefer, "", ""
			w.Status = Status{Phase: PhasePlanned}
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := loadValid(t)
			tt.mutate(m)
			err := m.Validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.wantErr != "" && err == nil:
				t.Fatalf("want error containing %q, got nil", tt.wantErr)
			case tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr):
				t.Fatalf("error %q does not contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseStateSource(t *testing.T) {
	tests := []struct {
		in   string
		want StateSource
		ok   bool
	}{
		{"", StateSource{}, true},
		{"backup://backups/a.tfstate", StateSource{StateSourceBackup, "backups/a.tfstate"}, true},
		{"backup://./x/../a.tfstate", StateSource{StateSourceBackup, "a.tfstate"}, true},
		{"file:///abs/a.tfstate", StateSource{StateSourceFile, "/abs/a.tfstate"}, true},
		{"hcp://contoso/payments", StateSource{StateSourceHCP, "contoso/payments"}, true},
		{"hcp://contoso", StateSource{}, false},
		{"hcp://contoso/a/b", StateSource{}, false},
		{"backup:///abs", StateSource{}, false},
		{"just-a-path.tfstate", StateSource{}, false},
	}
	for _, tt := range tests {
		got, err := ParseStateSource(tt.in)
		if (err == nil) != tt.ok {
			t.Errorf("ParseStateSource(%q) err = %v, want ok=%v", tt.in, err, tt.ok)
			continue
		}
		if tt.ok && got != tt.want {
			t.Errorf("ParseStateSource(%q) = %+v, want %+v", tt.in, got, tt.want)
		}
	}
}

func TestValidateRejectsSharedBlob(t *testing.T) {
	m, err := Load(filepath.Join("testdata", "valid.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m.Workspaces[1].Container, m.Workspaces[1].Key = m.Workspaces[0].Container, m.Workspaces[0].Key
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "already used by workspace") {
		t.Fatalf("err = %v", err)
	}
}
