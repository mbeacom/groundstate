package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"

	"github.com/mbeacom/groundstate/internal/engine"
	"github.com/mbeacom/groundstate/internal/manifest"
	"github.com/mbeacom/groundstate/internal/state"
	"github.com/mbeacom/groundstate/internal/target/azure"
)

// leakyState is raw state whose only non-metadata value is the leak marker.
func leakyState(tfVersion string) []byte {
	b, _ := json.Marshal(map[string]any{"version": 4, "terraform_version": tfVersion, "serial": 3, "lineage": "L",
		"outputs": map[string]any{"pw": map[string]any{"value": leak, "type": "string", "sensitive": true}},
		"resources": []any{map[string]any{"mode": "managed", "type": "terraform_data", "name": "a",
			"instances": []any{map[string]any{"attributes": map[string]any{"input": leak}}}}}})
	return b
}

// setupPlan writes a manifest whose move workspace is at `phase`; src, when
// non-nil, is written to its backup:// stateSource.
func setupPlan(t *testing.T, phase manifest.Phase, src []byte) string {
	t.Helper()
	mpath, _ := setup(t, phase)
	if src != nil {
		m, _ := manifest.Load(mpath)
		ss, _ := manifest.ParseStateSource(m.Workspaces[0].StateSource)
		p := filepath.Join(filepath.Dir(mpath), filepath.FromSlash(ss.Ref))
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, src, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return mpath
}

func load(t *testing.T, mpath string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(mpath)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func readAll(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// evidenceText concatenates every evidence file under the manifest dir.
func evidenceText(t *testing.T, mpath string) string {
	t.Helper()
	var sb strings.Builder
	filepath.WalkDir(filepath.Join(filepath.Dir(mpath), "evidence"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			sb.Write(readAll(t, p))
		}
		return nil
	})
	return sb.String()
}

func TestPlanMoveRecordsPlannedAndIsIdempotent(t *testing.T) {
	mpath := setupPlan(t, manifest.PhaseDiscovered, leakyState("1.13.3"))
	for i := 0; i < 2; i++ {
		code, out, errOut := run(t, "plan", "--manifest", mpath, "--workspace", "payments-core-prod")
		if code != 0 {
			t.Fatalf("run %d: exit %d: %s %s", i, code, out, errOut)
		}
		st := load(t, mpath).Workspaces[0].Status
		if st.Phase != manifest.PhasePlanned || st.Evidence == "" {
			t.Fatalf("run %d: status %+v", i, st)
		}
	}
	ev := evidenceText(t, mpath)
	if !strings.Contains(ev, `"lineage": "L"`) || !strings.Contains(ev, PlanEvidenceSchema) {
		t.Errorf("evidence lacks source metadata: %s", ev)
	}
	if strings.Contains(ev, leak) {
		t.Error("plan evidence holds a state value")
	}
}

func TestPlanBlocksThenRetries(t *testing.T) {
	cases := []struct {
		name   string
		src    []byte
		reason string
	}{
		{"backup missing", nil, "read stateSource"},
		{"newer writer than the pinned engine", leakyState("9.0.0"), "newer than the pinned engine"},
		{"JSON export", []byte(`{"format_version":"1.0","terraform_version":"1.13.3","values":{"root_module":{}}}`), "not pushable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mpath := setupPlan(t, manifest.PhaseDiscovered, c.src)
			code, out, _ := run(t, "plan", "--manifest", mpath, "--workspace", "payments-core-prod")
			st := load(t, mpath).Workspaces[0].Status
			if code != 3 || st.Phase != manifest.PhaseBlocked || st.LastGoodPhase != manifest.PhaseDiscovered || !strings.Contains(st.Reason, c.reason) {
				t.Fatalf("exit %d status %+v out %s", code, st, out)
			}
			if strings.Contains(out+evidenceText(t, mpath), leak) {
				t.Error("a blocked plan leaked a state value")
			}
			// Fix the source; the retry resumes from lastGoodPhase.
			setupSrc(t, mpath, leakyState("1.13.3"))
			if code, out, _ := run(t, "plan", "--manifest", mpath, "--workspace", "payments-core-prod"); code != 0 {
				t.Fatalf("retry exit %d: %s", code, out)
			}
			if st := load(t, mpath).Workspaces[0].Status; st.Phase != manifest.PhasePlanned || st.Reason != "" || st.LastGoodPhase != "" {
				t.Errorf("after retry: %+v", st)
			}
		})
	}
}

func setupSrc(t *testing.T, mpath string, src []byte) {
	t.Helper()
	m := load(t, mpath)
	ss, _ := manifest.ParseStateSource(m.Workspaces[0].StateSource)
	p := filepath.Join(filepath.Dir(mpath), filepath.FromSlash(ss.Ref))
	os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, src, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPlanReconstructNeedsResourceGroups(t *testing.T) {
	mpath := setupPlan(t, manifest.PhaseDiscovered, nil)
	m := load(t, mpath)
	w := &m.Workspaces[1]
	w.Status = manifest.Status{Phase: manifest.PhaseDiscovered}
	w.Scope = nil
	m.Save(mpath)
	code, out, _ := run(t, "plan", "--manifest", mpath, "--workspace", "ledger-prod")
	if st := load(t, mpath).Workspaces[1].Status; code != 3 || st.Phase != manifest.PhaseBlocked || !strings.Contains(st.Reason, "scope.resourceGroups") {
		t.Fatalf("exit %d status %+v out %s", code, st, out)
	}
	// A scope with a subscription but no resource groups blocks too.
	m = load(t, mpath)
	m.Workspaces[1].Scope = &manifest.Scope{Subscription: "00000000-0000-0000-0000-000000000000"}
	m.Save(mpath)
	code, out, _ = run(t, "plan", "--manifest", mpath, "--workspace", "ledger-prod")
	if st := load(t, mpath).Workspaces[1].Status; code != 3 || st.Phase != manifest.PhaseBlocked || !strings.Contains(st.Reason, "scope.resourceGroups") {
		t.Fatalf("empty resourceGroups: exit %d status %+v out %s", code, st, out)
	}

	m = load(t, mpath)
	m.Workspaces[1].Scope = &manifest.Scope{ResourceGroups: []string{"rg-ledger-prod"}}
	m.Save(mpath)
	code, out, _ = run(t, "plan", "--manifest", mpath, "--workspace", "ledger-prod")
	if st := load(t, mpath).Workspaces[1].Status; code != 0 || st.Phase != manifest.PhasePlanned || !strings.Contains(out, "--subscription") {
		t.Fatalf("exit %d status %+v out %s", code, st, out)
	}
}

func TestPlanSkipsWorkspacesPastPlanned(t *testing.T) {
	// Workspace 0 is verified, workspace 1 blocked after targeted.
	mpath := setupPlan(t, manifest.PhaseVerified, nil)
	before := readAll(t, mpath)
	code, out, _ := run(t, "plan", "--manifest", mpath)
	if code != 0 || !strings.Contains(out, "already verified") || !strings.Contains(out, "already blocked") {
		t.Fatalf("exit %d out %s", code, out)
	}
	if !bytes.Equal(before, readAll(t, mpath)) {
		t.Error("plan changed workspaces it skipped")
	}
}

func TestPlanStrategyChange(t *testing.T) {
	t.Run("resets a moved workspace and re-checks it", func(t *testing.T) {
		mpath := setupPlan(t, manifest.PhaseMoved, nil)
		code, out, _ := run(t, "plan", "--manifest", mpath, "--workspace", "payments-core-prod", "--strategy", "reconstruct")
		w := load(t, mpath).Workspaces[0]
		// No scope yet: reset, then blocked with discovered as the last good phase.
		if code != 3 || w.Strategy != manifest.StrategyReconstruct || w.Status.Phase != manifest.PhaseBlocked || w.Status.LastGoodPhase != manifest.PhaseDiscovered {
			t.Fatalf("exit %d ws %+v out %s", code, w, out)
		}
		if !strings.Contains(evidenceText(t, mpath), `"previousStrategy": "move"`) {
			t.Error("evidence does not record the previous strategy")
		}
	})
	t.Run("defer to move fills only empty container and key", func(t *testing.T) {
		mpath := setupPlan(t, manifest.PhaseDiscovered, leakyState("1.13.3"))
		m := load(t, mpath)
		w := &m.Workspaces[0]
		w.Strategy, w.Container, w.Key, w.Status = manifest.StrategyDefer, "", "", manifest.Status{Phase: manifest.PhasePlanned}
		m.Save(mpath)
		if code, out, _ := run(t, "plan", "--manifest", mpath, "--workspace", w.Name, "--strategy", "move"); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		got := load(t, mpath).Workspaces[0]
		if got.Container != "payments-core-prod" || got.Key != "terraform.tfstate" || got.Status.Phase != manifest.PhasePlanned {
			t.Errorf("ws %+v", got)
		}

		// An operator's container survives a later change.
		m = load(t, mpath)
		m.Workspaces[0].Container = "mine"
		m.Save(mpath)
		run(t, "plan", "--manifest", mpath, "--workspace", w.Name, "--strategy", "defer")
		run(t, "plan", "--manifest", mpath, "--workspace", w.Name, "--strategy", "move")
		if got := load(t, mpath).Workspaces[0]; got.Container != "mine" {
			t.Errorf("container %q, want the operator's", got.Container)
		}
	})
	t.Run("refusals change nothing", func(t *testing.T) {
		mpath := setupPlan(t, manifest.PhaseVerified, nil)
		before := readAll(t, mpath)
		for _, args := range [][]string{
			{"--workspace", "payments-core-prod", "--strategy", "reconstruct"}, // verified
			{"--strategy", "move"}, // no workspace
			{"--workspace", "payments-core-prod", "--workspace", "ledger-prod", "--strategy", "move"},
			{"--workspace", "ledger-prod", "--strategy", "sideways"},
			{"--workspace", "nope"},
		} {
			code, _, errOut := run(t, append([]string{"plan", "--manifest", mpath}, args...)...)
			if code != 1 {
				t.Errorf("%v: exit %d (%s), want 1", args, code, errOut)
			}
		}
		if !bytes.Equal(before, readAll(t, mpath)) {
			t.Error("a refused plan changed the manifest")
		}
	})
}

func TestPlanDryRunChangesNothing(t *testing.T) {
	mpath := setupPlan(t, manifest.PhaseMoved, nil)
	before := readAll(t, mpath)
	code, out, _ := run(t, "plan", "--manifest", mpath, "--workspace", "payments-core-prod", "--strategy", "defer", "--dry-run")
	if code != 0 || !strings.Contains(out, "dry run: strategy not changed") {
		t.Fatalf("exit %d out %s", code, out)
	}
	if !bytes.Equal(before, readAll(t, mpath)) || evidenceText(t, mpath) != "" {
		t.Error("dry run wrote something")
	}
}

type fakeBlobs struct {
	err   error
	blobs []azure.Blob
	calls int
}

func (f *fakeBlobs) List(context.Context, string, string, int32) ([]azure.Blob, error) {
	f.calls++
	return f.blobs, f.err
}

func useBlobs(t *testing.T, f *fakeBlobs, factoryErr error) *string {
	t.Helper()
	var account string
	old := listerFactory
	listerFactory = func(a string) (azure.Lister, error) {
		account = a
		if factoryErr != nil {
			return nil, factoryErr
		}
		return f, nil
	}
	t.Cleanup(func() { listerFactory = old })
	return &account
}

// statusless returns the manifest with every workspace status cleared, so
// two manifests can be compared outside the status subtree.
func statusless(t *testing.T, mpath string) *manifest.Manifest {
	m := load(t, mpath)
	for i := range m.Workspaces {
		m.Workspaces[i].Status = manifest.Status{}
	}
	return m
}

func TestTargetRecordsTargetedAndChangesOnlyStatus(t *testing.T) {
	mpath := setupPlan(t, manifest.PhasePlanned, nil)
	before := statusless(t, mpath)
	f := &fakeBlobs{blobs: []azure.Blob{{Name: "prod.terraform.tfstate", LeaseState: "leased"}}}
	account := useBlobs(t, f, nil)
	code, out, errOut := run(t, "target", "--manifest", mpath, "--workspace", "payments-core-prod")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	if *account != "sttfstateprod001" || f.calls != 1 {
		t.Errorf("account %q calls %d", *account, f.calls)
	}
	if st := load(t, mpath).Workspaces[0].Status; st.Phase != manifest.PhaseTargeted || st.Evidence == "" {
		t.Fatalf("status %+v", st)
	}
	for _, want := range []string{"already exists; move compares", "leased", "unverified: write and lease", "unverified: access for the pipeline identity"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q: %s", want, out)
		}
	}
	ev := evidenceText(t, mpath)
	if !strings.Contains(ev, `"mode": "check-only"`) || !strings.Contains(ev, `"credential": "DefaultAzureCredential"`) {
		t.Errorf("evidence: %s", ev)
	}
	if after := statusless(t, mpath); !equalJSON(t, before, after) {
		t.Error("target changed the manifest outside status")
	}
	// A re-run stays targeted.
	if code, _, _ := run(t, "target", "--manifest", mpath, "--workspace", "payments-core-prod"); code != 0 || load(t, mpath).Workspaces[0].Status.Phase != manifest.PhaseTargeted {
		t.Errorf("re-run exit %d", code)
	}
}

func equalJSON(t *testing.T, a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}

func TestTargetBlocksThenRetries(t *testing.T) {
	mpath := setupPlan(t, manifest.PhasePlanned, nil)
	f := &fakeBlobs{err: &azcore.ResponseError{StatusCode: 404, ErrorCode: "ContainerNotFound"}}
	useBlobs(t, f, nil)
	code, out, _ := run(t, "target", "--manifest", mpath, "--workspace", "payments-core-prod")
	st := load(t, mpath).Workspaces[0].Status
	if code != 3 || st.Phase != manifest.PhaseBlocked || st.LastGoodPhase != manifest.PhasePlanned || !strings.Contains(st.Reason, "does not exist") {
		t.Fatalf("exit %d status %+v out %s", code, st, out)
	}
	f.err = nil
	if code, out, _ := run(t, "target", "--manifest", mpath, "--workspace", "payments-core-prod"); code != 0 {
		t.Fatalf("retry exit %d: %s", code, out)
	}
	if st := load(t, mpath).Workspaces[0].Status; st.Phase != manifest.PhaseTargeted || st.Reason != "" {
		t.Errorf("after retry %+v", st)
	}
}

func TestTargetServiceErrorFails(t *testing.T) {
	mpath := setupPlan(t, manifest.PhasePlanned, nil)
	useBlobs(t, &fakeBlobs{err: &azcore.ResponseError{StatusCode: 500, ErrorCode: "InternalError"}}, nil)
	code, _, _ := run(t, "target", "--manifest", mpath, "--workspace", "payments-core-prod")
	if st := load(t, mpath).Workspaces[0].Status; code != 2 || st.Phase != manifest.PhaseFailed {
		t.Fatalf("exit %d status %+v", code, st)
	}
}

func TestTargetRecordsNothingWithoutAnAnswer(t *testing.T) {
	cases := []struct {
		name       string
		phase      manifest.Phase
		args       []string
		f          *fakeBlobs
		factoryErr error
		code       int
		out        string
	}{
		{name: "no credential", phase: manifest.PhasePlanned, args: []string{"--workspace", "payments-core-prod"}, f: &fakeBlobs{}, factoryErr: errors.New("no credential"), code: 1},
		{name: "transport error", phase: manifest.PhasePlanned, args: []string{"--workspace", "payments-core-prod"}, f: &fakeBlobs{err: errors.New("dial tcp: timeout")}, code: 1},
		{name: "not planned yet", phase: manifest.PhaseDiscovered, args: []string{"--workspace", "payments-core-prod"}, f: &fakeBlobs{}, code: 1},
		{name: "defer", phase: manifest.PhasePlanned, args: []string{"--workspace", "payments-core-prod"}, f: &fakeBlobs{}, code: 1},
		{name: "past targeted", phase: manifest.PhaseMoved, args: []string{"--workspace", "payments-core-prod"}, f: &fakeBlobs{}, code: 0, out: "already moved"},
		{name: "dry run", phase: manifest.PhasePlanned, args: []string{"--workspace", "payments-core-prod", "--dry-run"}, f: &fakeBlobs{}, code: 0, out: "targeted"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mpath := setupPlan(t, c.phase, nil)
			if c.name == "defer" {
				m := load(t, mpath)
				m.Workspaces[0].Strategy, m.Workspaces[0].StateSource = manifest.StrategyDefer, ""
				m.Save(mpath)
			}
			before := readAll(t, mpath)
			useBlobs(t, c.f, c.factoryErr)
			code, out, errOut := run(t, append([]string{"target", "--manifest", mpath}, c.args...)...)
			if code != c.code || !strings.Contains(out, c.out) {
				t.Fatalf("exit %d out %q err %q", code, out, errOut)
			}
			if !bytes.Equal(before, readAll(t, mpath)) || evidenceText(t, mpath) != "" {
				t.Error("manifest or evidence changed")
			}
			if c.name == "not planned yet" || c.name == "defer" || c.name == "past targeted" {
				if c.f.calls != 0 {
					t.Errorf("Azure was contacted %d times", c.f.calls)
				}
			}
		})
	}
}

// discovered → plan → target → move with no phase edited by hand.
func TestChainDiscoveredToMovedWithoutHandEdits(t *testing.T) {
	src := stateDoc("L", 1, "a")
	mpath := setupPlan(t, manifest.PhaseDiscovered, src)
	useBlobs(t, &fakeBlobs{}, nil)
	tgt := &memTarget{}
	mpath2 := setupMoveAt(t, mpath, tgt)
	for _, args := range [][]string{
		{"plan", "--workspace", "payments-core-prod"},
		{"target", "--workspace", "payments-core-prod"},
		{"move", "--workspace", "payments-core-prod"},
	} {
		code, out, errOut := run(t, append(args, "--manifest", mpath2)...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s %s", args, code, out, errOut)
		}
	}
	if st := load(t, mpath2).Workspaces[0].Status; st.Phase != manifest.PhaseMoved {
		t.Fatalf("status %+v", st)
	}
	if tgt.pushes != 1 {
		t.Errorf("pushes %d", tgt.pushes)
	}
}

// setupMoveAt installs an in-memory move target for an existing manifest.
func setupMoveAt(t *testing.T, mpath string, tgt *memTarget) string {
	t.Helper()
	if tgt.bound == (engine.Backend{}) {
		tgt.bound = targetOf(t, mpath)
	}
	oldP, oldR := pusherFactory, resolveEngine
	pusherFactory = func(dir, _ string, _ io.Writer) (state.Pusher, error) { tgt.dir = dir; return tgt, nil }
	resolveEngine = func(context.Context, manifest.Engine, string) (string, error) { return "/fake/terraform", nil }
	t.Cleanup(func() { pusherFactory, resolveEngine = oldP, oldR })
	return mpath
}
