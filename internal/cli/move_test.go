package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mbeacom/groundstate/internal/engine"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/state"
	"github.com/mbeacom/groundstate/internal/verify"
)

type memTarget struct {
	dir      string
	bound    engine.Backend
	stored   []byte
	pushes   int
	failAt   engine.Stage
	dirFiles []string
}

func (m *memTarget) Init(context.Context) error {
	entries, _ := os.ReadDir(m.dir)
	for _, e := range entries {
		m.dirFiles = append(m.dirFiles, e.Name())
	}
	if m.failAt == engine.StageInit {
		return &engine.Error{Stage: engine.StageInit, Detail: errors.New(leak)}
	}
	return nil
}
func (m *memTarget) Backend() (engine.Backend, error)          { return m.bound, nil }
func (m *memTarget) StatePull(context.Context) ([]byte, error) { return m.stored, nil }
func (m *memTarget) StatePush(_ context.Context, p string) error {
	m.pushes++
	b, err := os.ReadFile(p)
	m.stored = b
	return err
}

func stateDoc(lineage string, serial int, res ...string) []byte {
	rs := []any{}
	for _, r := range res {
		rs = append(rs, map[string]any{"mode": "managed", "type": "terraform_data", "name": r, "instances": []any{}})
	}
	b, _ := json.Marshal(map[string]any{"version": 4, "terraform_version": "1.13.3", "serial": serial, "lineage": lineage, "outputs": map[string]any{}, "resources": rs})
	return b
}

// setupMove writes a manifest whose first workspace is at `phase` with its
// backup:// source present, and installs an in-memory target.
func setupMove(t *testing.T, phase manifest.Phase, src []byte, tgt *memTarget) string {
	t.Helper()
	mpath, _ := setup(t, phase)
	m, _ := manifest.Load(mpath)
	ss, _ := manifest.ParseStateSource(m.Workspaces[0].StateSource)
	p := filepath.Join(filepath.Dir(mpath), filepath.FromSlash(ss.Ref))
	os.MkdirAll(filepath.Dir(p), 0o700)
	if src != nil {
		os.WriteFile(p, src, 0o600)
	}
	if tgt.bound == (engine.Backend{}) {
		tgt.bound = targetOf(t, mpath)
	}
	oldP, oldR := pusherFactory, resolveEngine
	pusherFactory = func(dir, _ string, _ io.Writer) (state.Pusher, error) { tgt.dir = dir; return tgt, nil }
	resolveEngine = func(context.Context, manifest.Engine, string) (string, error) { return "/fake/terraform", nil }
	t.Cleanup(func() { pusherFactory, resolveEngine = oldP, oldR })
	return mpath
}

func TestMoveToEmptyTargetThenRerunIsNoop(t *testing.T) {
	tgt := &memTarget{}
	mpath := setupMove(t, manifest.PhaseTargeted, stateDoc("L", 1, "a"), tgt)
	ws := wsName(t, mpath)
	code, out, errs := run(t, "move", "--manifest", mpath, "--workspace", ws)
	if code != 0 || tgt.pushes != 1 {
		t.Fatalf("exit %d pushes %d\n%s%s", code, tgt.pushes, out, errs)
	}
	st := status(t, mpath)
	if st.Phase != manifest.PhaseMoved || !strings.HasSuffix(st.Evidence, "-move.json") {
		t.Fatalf("status = %+v", st)
	}
	if strings.Join(tgt.dirFiles, ",") != "backend.tf" {
		t.Fatalf("scratch dir held %v, want only backend.tf", tgt.dirFiles)
	}
	if _, err := os.Stat(tgt.dir); !os.IsNotExist(err) {
		t.Fatal("scratch dir not removed")
	}
	if code, _, errs := run(t, "move", "--manifest", mpath, "--workspace", ws); code != 0 || tgt.pushes != 1 {
		t.Fatalf("re-run: exit %d pushes %d: %s", code, tgt.pushes, errs)
	}
}

// ADR-0004 invariant 5 through the CLI: a newer target is never overwritten.
func TestInvariant5_MoveCLIRefusesNewerTarget(t *testing.T) {
	newer := stateDoc("L", 9, "a", "b")
	tgt := &memTarget{stored: newer}
	mpath := setupMove(t, manifest.PhaseTargeted, stateDoc("L", 1, "a"), tgt)
	code, _, _ := run(t, "move", "--manifest", mpath, "--workspace", wsName(t, mpath))
	if code != verify.ExitBlocked || tgt.pushes != 0 || string(tgt.stored) != string(newer) {
		t.Fatalf("exit %d pushes %d", code, tgt.pushes)
	}
	if st := status(t, mpath); st.Phase != manifest.PhaseBlocked || st.LastGoodPhase != manifest.PhaseTargeted {
		t.Fatalf("status = %+v", st)
	}
}

func TestInvariant4_MoveCLIDoesNotLeak(t *testing.T) {
	tgt := &memTarget{failAt: engine.StageInit}
	mpath := setupMove(t, manifest.PhaseTargeted, stateDoc("L", 1, leak), tgt)
	code, out, errs := run(t, "move", "--manifest", mpath, "--workspace", wsName(t, mpath))
	if code != verify.ExitFailed {
		t.Fatalf("exit %d", code)
	}
	st := status(t, mpath)
	mb, _ := os.ReadFile(mpath)
	eb, _ := os.ReadFile(filepath.Join(filepath.Dir(mpath), st.Evidence))
	for where, s := range map[string]string{"manifest": string(mb), "evidence": string(eb), "stdout": out, "stderr": errs} {
		if strings.Contains(s, leak) {
			t.Fatalf("%s leaks", where)
		}
	}
}

func TestMoveRefusesBeforeRunningEngine(t *testing.T) {
	tests := []struct {
		name   string
		phase  manifest.Phase
		src    []byte
		mutate func(m *manifest.Manifest)
		args   func(ws string) []string
	}{
		{"no workspace", manifest.PhaseTargeted, stateDoc("L", 1), nil, func(string) []string { return nil }},
		{"phase too early", manifest.PhasePlanned, stateDoc("L", 1), nil, nil},
		{"missing source", manifest.PhaseTargeted, nil, nil, nil},
		{"hcp source", manifest.PhaseTargeted, stateDoc("L", 1), func(m *manifest.Manifest) {
			m.Source = manifest.Source{Type: manifest.SourceHCP, Organization: "contoso"}
			m.Workspaces[0].StateSource = "hcp://contoso/payments"
		}, nil},
		{"not a move workspace", manifest.PhaseTargeted, stateDoc("L", 1), nil, func(string) []string { return []string{"--workspace", "ledger-prod"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tgt := &memTarget{}
			mpath := setupMove(t, tt.phase, tt.src, tgt)
			if tt.mutate != nil {
				m, _ := manifest.Load(mpath)
				tt.mutate(m)
				if err := m.Save(mpath); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(mpath)
			args := []string{"--workspace", wsName(t, mpath)}
			if tt.args != nil {
				args = tt.args(wsName(t, mpath))
			}
			code, _, errs := run(t, append([]string{"move", "--manifest", mpath}, args...)...)
			if code != verify.ExitToolError || tgt.pushes != 0 || tgt.dir != "" {
				t.Fatalf("exit %d pushes %d dir %q: %s", code, tgt.pushes, tgt.dir, errs)
			}
			after, _ := os.ReadFile(mpath)
			if string(before) != string(after) {
				t.Fatal("manifest changed")
			}
		})
	}
}
