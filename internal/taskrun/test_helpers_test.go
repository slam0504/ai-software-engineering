package taskrun

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/gatepolicy"
	"github.com/slam0504/sdlc-workbench/internal/plan"
	"github.com/slam0504/sdlc-workbench/internal/spec"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

type noopEmitter struct{}

func (noopEmitter) EmitGateEvent(kind string, bindings []gate.Binding, payload any) {}

type testGitRunner struct{ root string }

func (g testGitRunner) Git(args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", g.root}, args...)...)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("git %v: %s: %w", args, strings.TrimSpace(stderr.String()), err)
	}
	return out.Bytes(), nil
}

type testPlanLoader struct{ git GitRunner }

func (l testPlanLoader) LoadAt(commitOID, planID string) (plan.Plan, plan.RiskPolicy, error) {
	pRaw, err := l.git.Git("show", commitOID+":plan/"+planID+".yaml")
	if err != nil {
		return plan.Plan{}, plan.RiskPolicy{}, err
	}
	pl, err := plan.Parse(pRaw)
	if err != nil {
		return plan.Plan{}, plan.RiskPolicy{}, err
	}
	rRaw, err := l.git.Git("show", commitOID+":plan/risk-policy.yaml")
	if err != nil {
		return plan.Plan{}, plan.RiskPolicy{}, err
	}
	pol, err := plan.ParseRiskPolicy(rRaw)
	if err != nil {
		return plan.Plan{}, plan.RiskPolicy{}, err
	}
	return pl, pol, nil
}

func (l testPlanLoader) LoadOracleAt(commitOID string) (evidence.OracleDecl, error) {
	raw, err := l.git.Git("show", commitOID+":plan/oracle-surface.yaml")
	if err != nil {
		return evidence.OracleDecl{}, err
	}
	return evidence.ParseOracleDecl(raw)
}

type testEvidenceAdapter struct {
	j      *evidence.Journal
	casDir string
}

func (a testEvidenceAdapter) Get(id string) (evidence.EvidenceRun, error) {
	run, err := a.j.Get(id)
	if err != nil {
		return evidence.EvidenceRun{}, err
	}
	if _, err := evidence.OpenCAS(a.casDir, run.StdoutDigest); err != nil {
		return evidence.EvidenceRun{}, err
	}
	if _, err := evidence.OpenCAS(a.casDir, run.StderrDigest); err != nil {
		return evidence.EvidenceRun{}, err
	}
	return run, nil
}

func (a testEvidenceAdapter) Mutation(id string) (evidence.Mutation, error) {
	m, err := a.j.GetMutation(id)
	if err != nil {
		return evidence.Mutation{}, err
	}
	if _, err := evidence.OpenCAS(a.casDir, m.Digest); err != nil {
		return evidence.Mutation{}, err
	}
	return m, nil
}

type taskrunHarness struct {
	root        string
	stateDir    string
	casDir      string
	wtRegPath   string
	git         testGitRunner
	loader      testPlanLoader
	gateJournal *gate.Journal
	gateSvc     *gate.Service
	evJournal   *evidence.Journal
	trJournal   *Journal
	wsReg       *wsregistry.Store
	svc         *Service
	auditsMu    sync.Mutex
	audits      []map[string]any
	frozenWSIDs map[string]bool
	liveWSIDs   map[string]bool
	freezeErr   error
	callLog     []string

	planCommit string
	testCommit string
	implCommit string
	gate1ID    string
	gate2ID    string
	tcaID      string
}

func mustWriteFile(t *testing.T, root, rel, content string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func newTaskRunHarness(t *testing.T) *taskrunHarness {
	t.Helper()
	root := t.TempDir()
	stateDir := t.TempDir()
	casDir := filepath.Join(stateDir, "cas")
	wtRegPath := filepath.Join(stateDir, "wt.jsonl")

	mustGit(t, root, "init", "-q")
	mustGit(t, root, "config", "user.email", "test@example.com")
	mustGit(t, root, "config", "user.name", "Tester")

	// Commit 1: Spec + initial app target + test script
	mustWriteFile(t, root, "spec/features/f1.feature", "Feature: F1\n  @S1\n  Scenario: S1\n    Given x\n")
	mustWriteFile(t, root, "src/app.sh", "#!/bin/sh\nexit 1\n")
	mustWriteFile(t, root, "tests/run_test.sh", "#!/bin/sh\nsh src/app.sh\n")
	mustGit(t, root, "add", "-A")
	mustGit(t, root, "commit", "-q", "-m", "spec baseline")
	specCommit := mustGit(t, root, "rev-parse", "HEAD")

	// Commit 2: Plan + risk policy + oracle + permissions v1
	planYAML := fmt.Sprintf(`plan_id: P1
analysis_base_commit: %s
spec_manifest: unused
risk_policy: plan/risk-policy.yaml
tasks:
  - id: T1
    title: Task 1
    scenarios: [S1]
    depends_on: []
    impact:
      contexts: [core]
      modules: [app]
    completion: [done]
    minimum_risk_tier: medium
    planner_risk_tier: medium
    permissions_ref: permissions/T1.yaml
    test_contract:
      command:
        executable: sh
        argv: [tests/run_test.sh]
      expected_failure:
        test_ids: [S1]
        matcher: FAIL
`, specCommit)
	mustWriteFile(t, root, "plan/P1.yaml", planYAML)
	mustWriteFile(t, root, "plan/risk-policy.yaml", "version: 1\ndefault_tier: medium\nrules: []\n")
	mustWriteFile(t, root, "plan/oracle-surface.yaml", "version: 1\npatterns:\n  - tests/**\n")
	mustWriteFile(t, root, "plan/permissions/T1.yaml", "permission_schema: 1\nallow:\n  - Read\n  - Bash(sh tests/run_test.sh)\nask:\n  - Bash(touch *)\ndeny:\n  - Read(.env)\n")
	mustGit(t, root, "add", "-A")
	mustGit(t, root, "commit", "-q", "-m", "plan commit")
	planCommit := mustGit(t, root, "rev-parse", "HEAD")

	// Commit 3: Test commit (touches only tests/run_test.sh inside oracle surface)
	mustWriteFile(t, root, "tests/run_test.sh", "#!/bin/sh\nif sh src/app.sh; then exit 0; fi\necho \"FAIL: S1\"\nexit 1\n")
	mustGit(t, root, "add", "-A")
	mustGit(t, root, "commit", "-q", "-m", "test commit")
	testCommit := mustGit(t, root, "rev-parse", "HEAD")

	gRunner := testGitRunner{root: root}
	ld := testPlanLoader{git: gRunner}
	specRepo := spec.NewGitRepo(root, spec.SpecScope)
	planRepo := spec.NewGitRepo(root, spec.PlanScope)

	gj, err := gate.OpenJournal(filepath.Join(stateDir, "gate.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gj.Close() })

	evj, err := evidence.OpenJournal(filepath.Join(stateDir, "evidence.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = evj.Close() })

	trj, err := OpenJournal(filepath.Join(stateDir, "taskrun.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = trj.Close() })

	wsReg, err := wsregistry.Open(filepath.Join(stateDir, "workspace-sessions.json"))
	if err != nil {
		t.Fatal(err)
	}

	h := &taskrunHarness{
		root:        root,
		stateDir:    stateDir,
		casDir:      casDir,
		wtRegPath:   wtRegPath,
		git:         gRunner,
		loader:      ld,
		gateJournal: gj,
		evJournal:   evj,
		trJournal:   trj,
		wsReg:       wsReg,
		frozenWSIDs: map[string]bool{},
		liveWSIDs:   map[string]bool{},
		planCommit:  planCommit,
		testCommit:  testCommit,
		implCommit:  testCommit,
	}

	ulidFn := func() string { return contract.NewULID(time.Now()) }
	nowFn := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	currentSpec := func() (string, error) { return spec.BuildCurrentManifest(specRepo) }
	currentPlan := func() (string, error) { return spec.BuildCurrentManifestScoped(planRepo, spec.PlanScope) }
	currentRisk := func() (string, error) {
		b, err := os.ReadFile(filepath.Join(root, "plan/risk-policy.yaml"))
		if err != nil {
			return "", err
		}
		return "sha256:" + spec.HashBytes(b), nil
	}
	currentPerm := func() (string, error) {
		b, err := os.ReadFile(filepath.Join(root, "plan/permissions/T1.yaml"))
		if err != nil {
			return "", err
		}
		return permissionManifestScope.ManifestDigest([]spec.FileEntry{{Path: "plan/permissions/T1.yaml", SHA256: spec.HashBytes(b)}})
	}
	currentOracle := func(decl evidence.OracleDecl) (string, error) {
		return spec.BuildCurrentManifestScoped(spec.NewGitRepo(root, decl.Scope()), decl.Scope())
	}

	evStore := testEvidenceAdapter{j: evj, casDir: casDir}
	var reg gate.Registry
	var gateSvc *gate.Service
	gateSvc = gate.NewService(gj, nil, ulidFn, nowFn, noopEmitter{})
	reg = gate.Registry{
		"gate1":                  gate.NewGate1Policy(currentSpec),
		"gate2":                  gatepolicy.NewGate2Policy(ld, gRunner, currentPlan, currentSpec, currentRisk, currentPerm),
		"test_contract_approval": gatepolicy.NewTCAPolicy(evStore, gateSvc, ld, gRunner, currentOracle),
		"gate3_promotion": gatepolicy.NewGate3Policy(gatepolicy.Gate3Deps{
			OnTaskRunStale: func(taskRunID, snapshotDigest string) (bool, string, error) {
				return h.svc.CheckTaskRunStale(taskRunID, snapshotDigest)
			},
		}),
	}
	gateSvc = gate.NewService(gj, reg, ulidFn, nowFn, noopEmitter{})
	// Rebind TCA policy with final gateSvc
	reg["test_contract_approval"] = gatepolicy.NewTCAPolicy(evStore, gateSvc, ld, gRunner, currentOracle)
	h.gateSvc = gateSvc

	// Submit & approve Gate 1
	specDigest, specBase, err := spec.BuildCommittedSnapshot(specRepo)
	if err != nil {
		t.Fatal(err)
	}
	g1ID, err := gateSvc.Submit("gate1", "workspace", []gate.Binding{
		{Kind: "spec_manifest", Ref: "spec/", Digest: specDigest},
		{Kind: "base_commit", Ref: "HEAD", Digest: specBase},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := gateSvc.Decide(g1ID, "approved", "", gate.Approver{ID: "u1", Method: "test"}, gate.DecisionInput{}); err != nil {
		t.Fatal(err)
	}
	h.gate1ID = g1ID

	// Submit & approve Gate 2
	planDigest, err := spec.BuildCurrentManifestScoped(planRepo, spec.PlanScope)
	if err != nil {
		t.Fatal(err)
	}
	riskD, _ := currentRisk()
	permD, _ := currentPerm()
	g2ID, err := gateSvc.Submit("gate2", "plan:P1", []gate.Binding{
		{Kind: "spec_manifest", Ref: "spec/", Digest: specDigest},
		{Kind: "plan", Ref: "plan/", Digest: planDigest},
		{Kind: "base_commit", Ref: "HEAD", Digest: "git:sha1:" + planCommit},
		{Kind: "risk_policy", Ref: "plan/risk-policy.yaml", Digest: riskD},
		{Kind: "permission_manifest", Ref: "plan/permissions/", Digest: permD},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := gateSvc.Decide(g2ID, "approved", "", gate.Approver{ID: "u1", Method: "test"}, gate.DecisionInput{
		RiskSelections: []gate.RiskSelection{{TaskID: "T1", SelectedRiskTier: "medium"}},
	}); err != nil {
		t.Fatal(err)
	}
	h.gate2ID = g2ID

	// Produce expected_red + mutation + negative_control evidence
	redRun, err := evidence.Run(t.Context(), root, casDir, wtRegPath, ld, evidence.RunSpec{
		Kind: "expected_red", PlanID: "P1", TaskID: "T1", PlanCommit: planCommit, TestCommit: testCommit,
	}, ulidFn, nowFn)
	if err != nil {
		t.Fatal(err)
	}
	if err := evj.AppendEvidenceRun(redRun); err != nil {
		t.Fatal(err)
	}
	redDigest, err := evidence.EvidenceRunDigest(redRun)
	if err != nil {
		t.Fatal(err)
	}

	patch := []byte("diff --git a/src/app.sh b/src/app.sh\n--- a/src/app.sh\n+++ b/src/app.sh\n@@ -1,2 +1,2 @@\n #!/bin/sh\n-exit 1\n+exit 2\n")
	mutDigest, _, err := evidence.PutCAS(casDir, patch)
	if err != nil {
		t.Fatal(err)
	}
	mutID := ulidFn()
	if err := evj.AppendMutation(evidence.Mutation{
		MutationID: mutID, TaskRef: "P1/T1", Digest: mutDigest, CreatedAt: nowFn(),
	}); err != nil {
		t.Fatal(err)
	}

	negRun, err := evidence.Run(t.Context(), root, casDir, wtRegPath, ld, evidence.RunSpec{
		Kind: "negative_control", PlanID: "P1", TaskID: "T1", PlanCommit: planCommit, TestCommit: testCommit, MutationPatch: patch,
	}, ulidFn, nowFn)
	if err != nil {
		t.Fatal(err)
	}
	if err := evj.AppendEvidenceRun(negRun); err != nil {
		t.Fatal(err)
	}
	negDigest, err := evidence.EvidenceRunDigest(negRun)
	if err != nil {
		t.Fatal(err)
	}

	g2Rec, _, err := gateSvc.Lookup(g2ID)
	if err != nil {
		t.Fatal(err)
	}
	g2RecDigest, err := gate.RecordDigest(*g2Rec)
	if err != nil {
		t.Fatal(err)
	}

	tcaID, err := gateSvc.Submit("test_contract_approval", "task:P1/T1", []gate.Binding{
		{Kind: "gate2_approval", Ref: "approval:" + g2ID, Digest: g2RecDigest},
		{Kind: "base_commit", Ref: "HEAD", Digest: "git:sha1:" + planCommit},
		{Kind: "oracle_surface", Ref: testCommit, Digest: redRun.OracleSurfaceDigest},
		{Kind: "evidence_run", Role: "expected_red", Ref: redRun.EvidenceID, Digest: redDigest},
		{Kind: "evidence_run", Role: "negative_control", Ref: negRun.EvidenceID, Digest: negDigest},
		{Kind: "mutation", Ref: mutID, Digest: mutDigest},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := gateSvc.Decide(tcaID, "approved", "", gate.Approver{ID: "u1", Method: "test"}, gate.DecisionInput{}); err != nil {
		t.Fatal(err)
	}
	h.tcaID = tcaID

	svc, err := NewService(ServiceDeps{
		Journal:  trj,
		Gates:    gateSvc,
		Evidence: evStore,
		Loader:   ld,
		Git:      gRunner,
		Registry: NewWSRegistryAdapter(wsReg),
		ULID:     ulidFn,
		Now:      nowFn,
		FreezeSession: func(wsid, reason string) error {
			h.callLog = append(h.callLog, "freeze:"+wsid)
			h.frozenWSIDs[wsid] = true
			return h.freezeErr
		},
		DriveRemove: func(wsid string) error {
			h.callLog = append(h.callLog, "drive_remove:"+wsid)
			delete(h.liveWSIDs, wsid)
			return h.wsReg.Remove(wsid, "repair_abandoned")
		},
		IsLiveSession: func(wsid string) bool {
			return h.liveWSIDs[wsid]
		},
		Audit: func(kind string, payload map[string]any) {
			h.auditsMu.Lock()
			defer h.auditsMu.Unlock()
			h.audits = append(h.audits, map[string]any{"kind": kind, "payload": payload})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	return h
}
