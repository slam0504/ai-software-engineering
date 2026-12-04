package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/spec"
)

// ---- test fixtures／helpers（鏡射 app_gate_test.go／app_assist_test.go 慣例）----

// commitAllPlan：納管 plan/ 全部異動 add＋commit（測試用；production 走
// Preview/ConfirmPlanCommit 兩階段流程，未在此重造，同 commitAll 之於 spec/）。
func commitAllPlan(t *testing.T, a *App) {
	t.Helper()
	runGit(t, a, "add", "-A", "--", "plan/")
	runGit(t, a, "commit", "-m", "plan update")
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func revParseHead(t *testing.T, a *App) string {
	t.Helper()
	out, err := exec.Command("git", "-C", a.workspaceDir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

const testRiskPolicyYAML = "version: 1\ndefault_tier: medium\nrules: []\n"

// testPlanYAML builds a single-task plan document that passes plan.Validate
// under testRiskPolicyYAML (no rules -> ComputeMinimum always "medium").
func testPlanYAML(planID, analysisBase string, scenarios []string) string {
	scenList := "[]"
	if len(scenarios) > 0 {
		scenList = "[" + strings.Join(scenarios, ", ") + "]"
	}
	return "" +
		"plan_id: " + planID + "\n" +
		"analysis_base_commit: " + analysisBase + "\n" +
		"spec_manifest: sha256:" + strings.Repeat("a", 64) + "\n" +
		"risk_policy: sha256:" + strings.Repeat("a", 64) + "\n" +
		"tasks:\n" +
		"  - id: T1\n" +
		"    title: Task 1\n" +
		"    scenarios: " + scenList + "\n" +
		"    depends_on: []\n" +
		"    impact:\n" +
		"      contexts: []\n" +
		"      modules: []\n" +
		"    completion: []\n" +
		"    minimum_risk_tier: medium\n" +
		"    planner_risk_tier: medium\n" +
		"    permissions_ref: permissions/T1.yaml\n" +
		"    test_contract:\n" +
		"      command: {executable: go, argv: [test]}\n" +
		"      expected_failure: {test_ids: [T1], matcher: FAIL}\n"
}

func writePlanFixture(t *testing.T, a *App, planID, analysisBase string, scenarios []string) {
	t.Helper()
	writeFile(t, filepath.Join(a.workspaceDir, "plan", planID+".yaml"), testPlanYAML(planID, analysisBase, scenarios))
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "risk-policy.yaml"), testRiskPolicyYAML)
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "permissions", "T1.yaml"), "allow: []\n")
}

// setupApprovedGate1AndPlan: commit spec/glossary.md（＋選填 feature 檔），approve
// gate1，再 commit 一份合法 plan（analysis_base_commit＝gate1 之 base commit）
// 與其 risk-policy.yaml／permissions/T1.yaml。回傳 gate1 approval id。
func setupApprovedGate1AndPlan(t *testing.T, a *App, planID string, featureContent string, scenarios []string) string {
	t.Helper()
	if featureContent != "" {
		if _, err := a.SpecWrite("spec/features/x.feature", featureContent, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.SpecWrite("spec/glossary.md", "term v1", ""); err != nil {
		t.Fatal(err)
	}
	commitAll(t, a)
	gate1ID, err := a.SubmitForApproval()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.GateDecide(gate1ID, "approved", "ok", nil); err != nil {
		t.Fatal(err)
	}
	headOID := revParseHead(t, a)
	writePlanFixture(t, a, planID, headOID, scenarios)
	commitAllPlan(t, a)
	return gate1ID
}

func findGateEntry(list []GateEntryDTO, id string) *GateEntryDTO {
	for i := range list {
		if list[i].ApprovalID == id {
			return &list[i]
		}
	}
	return nil
}

// ---- appGitRunner：ExitError chain（task-12 brief 明確警示）----

func TestAppGitRunnerPreservesExitErrorChain(t *testing.T) {
	dir := t.TempDir()
	if err := exec.Command("git", "-C", dir, "init").Run(); err != nil {
		t.Fatal(err)
	}
	r := appGitRunner{root: dir}
	_, err := r.Git("rev-parse", "--verify", "--quiet", strings.Repeat("f", 40)+"^{commit}")
	if err == nil {
		t.Fatal("rev-parse of a nonexistent oid must fail")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("appGitRunner.Git must preserve *exec.ExitError in the error chain, got %v (%T)", err, err)
	}
	if ee.ExitCode() != 1 {
		t.Fatalf("want exit 1 for a missing commit, got %d", ee.ExitCode())
	}
}

// ---- parseScenarioTags（pure function）----

func TestParseScenarioTagsExtractsTagAboveScenario(t *testing.T) {
	content := "Feature: X\n\n" +
		"  @E1\n  Scenario: A\n    Given x\n\n" +
		"  Scenario: B (no tag)\n    Given y\n\n" +
		"  @E2 @wip\n  Scenario Outline: C\n    Given z\n"
	ids := parseScenarioTags(content)
	want := []string{"E1", "E2", "wip"}
	if len(ids) != len(want) {
		t.Fatalf("want %v, got %v", want, ids)
	}
	for _, k := range want {
		if !ids[k] {
			t.Fatalf("missing id %q in %v", k, ids)
		}
	}
	if ids["B (no tag)"] {
		t.Fatal("an untagged scenario must not contribute an id")
	}
}

// ---- PlanWrite／PlanRead（鏡射 SpecWrite／SpecRead 基本行為）----

// @bdd-scenario: SPE-02
func TestPlanWriteAndReadRoundTrip(t *testing.T) {
	a, _ := newTestApp(t)
	d, err := a.PlanWrite("plan/P1.yaml", "plan_id: P1\n", "")
	if err != nil {
		t.Fatal(err)
	}
	pf, err := a.PlanRead("plan/P1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if pf.Digest != d {
		t.Fatal("read digest must match write digest")
	}
}

// @bdd-scenario: SPE-11
func TestPlanWriteConflictOnStaleExpectedDigest(t *testing.T) {
	a, _ := newTestApp(t)
	if _, err := a.PlanWrite("plan/P1.yaml", "v1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PlanWrite("plan/P1.yaml", "v2", "sha256:wrong"); !errors.Is(err, ErrPlanWriteConflict) {
		t.Fatalf("stale expected_digest must conflict: %v", err)
	}
}

func TestPlanWriteRejectsOutOfScope(t *testing.T) {
	a, _ := newTestApp(t)
	if _, err := a.PlanWrite("app.go", "x", ""); err == nil {
		t.Fatal("out-of-scope write must reject")
	}
}

// ---- Preview/ConfirmPlanCommit：AnalysisBase binding／staleness ----

// @bdd-scenario: PG-01
func TestPreviewAndConfirmPlanCommitBindsAnalysisBase(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "x")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	headOID := revParseHead(t, a)

	writePlanFixture(t, a, "P1", headOID, nil)

	preview, err := a.PreviewPlanCommit()
	if err != nil {
		t.Fatal(err)
	}
	if preview.Token.AnalysisBase != headOID {
		t.Fatalf("token.AnalysisBase must equal worktree plan's analysis_base_commit, want %q got %q",
			headOID, preview.Token.AnalysisBase)
	}
	if err := a.ConfirmPlanCommit(preview.Token, "plan: add P1"); err != nil {
		t.Fatal(err)
	}

	// 拿新的 preview token，但在 Confirm 前把 worktree plan 的 analysis_base_commit
	// 改掉——token 與目前 worktree plan 不符，須回 ErrCommitStale。
	preview2, err := a.PreviewPlanCommit()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "P1.yaml"), testPlanYAML("P1", strings.Repeat("9", 40), nil))
	if err := a.ConfirmPlanCommit(preview2.Token, "plan: tweak"); !errors.Is(err, spec.ErrCommitStale) {
		t.Fatalf("changed analysis_base_commit before confirm must yield ErrCommitStale, got %v", err)
	}
}

func TestPreviewPlanCommitRejectsMissingAnalysisBase(t *testing.T) {
	a := newTestAppGit(t)
	// plan/ 底下沒有任何可解析為 plan.Plan 的檔案。
	if _, err := a.PreviewPlanCommit(); err == nil {
		t.Fatal("preview with no worktree plan document must reject")
	}
}

// ---- SubmitPlanForApproval：committed context 閉環（brief Step 1）----

func TestSubmitPlanForApprovalRejectsWithoutActiveGate1(t *testing.T) {
	a := newTestAppGit(t)
	writePlanFixture(t, a, "P1", strings.Repeat("0", 40), nil)
	commitAllPlan(t, a)

	_, err := a.SubmitPlanForApproval("P1")
	if err == nil || !strings.Contains(err.Error(), "Gate 1") {
		t.Fatalf("without active Gate 1 must reject, got %v", err)
	}
}

func TestSubmitPlanForApprovalRejectsDirtyPlanTree(t *testing.T) {
	a := newTestAppGit(t)
	setupApprovedGate1AndPlan(t, a, "P1", "", nil)

	// 修改 plan 檔但不 commit：plan scope dirty。
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "P1.yaml"),
		testPlanYAML("P1", revParseHead(t, a), nil)+"# dirty\n")

	if _, err := a.SubmitPlanForApproval("P1"); err == nil {
		t.Fatal("dirty plan tree must reject submission")
	}
}

func TestSubmitPlanForApprovalRejectsPlanIDMismatch(t *testing.T) {
	a := newTestAppGit(t)
	setupApprovedGate1AndPlan(t, a, "P1", "", nil)

	// plan/P1.yaml（檔名派生 ID＝P1）內容的 plan_id 欄位改成 P2——
	// committed plan 與檔名派生 ID 不符，須拒核。
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "P1.yaml"),
		testPlanYAML("P2", revParseHead(t, a), nil))
	commitAllPlan(t, a)

	if _, err := a.SubmitPlanForApproval("P1"); err == nil || !strings.Contains(err.Error(), "plan_id") {
		t.Fatalf("plan_id/filename mismatch must reject submission, got %v", err)
	}
}

// TestSubmitPlanForApprovalRejectsMissingPermissionsRef guards
// permissionRefEntries' load-time check (app.go): a task's permissions_ref
// must resolve to a committed file at the plan's HEAD, or submission must
// fail loud with the offending path in the error — not silently proceed
// with an incomplete permission_manifest binding. Mirrors
// setupApprovedGate1AndPlan/writePlanFixture but deliberately omits
// plan/permissions/T1.yaml.
func TestSubmitPlanForApprovalRejectsMissingPermissionsRef(t *testing.T) {
	a := newTestAppGit(t)
	if _, err := a.SpecWrite("spec/glossary.md", "term v1", ""); err != nil {
		t.Fatal(err)
	}
	commitAll(t, a)
	gate1ID, err := a.SubmitForApproval()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.GateDecide(gate1ID, "approved", "ok", nil); err != nil {
		t.Fatal(err)
	}
	headOID := revParseHead(t, a)
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "P1.yaml"), testPlanYAML("P1", headOID, nil))
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "risk-policy.yaml"), testRiskPolicyYAML)
	// deliberately no plan/permissions/T1.yaml
	commitAllPlan(t, a)

	_, err = a.SubmitPlanForApproval("P1")
	if err == nil || !strings.Contains(err.Error(), "permissions/T1.yaml") {
		t.Fatalf("missing permissions_ref file must reject submission with the path in the error, got %v", err)
	}
}

// @bdd-scenario: PG-01
func TestSubmitPlanForApprovalSucceeds(t *testing.T) {
	a := newTestAppGit(t)
	setupApprovedGate1AndPlan(t, a, "P1", "", nil)

	list, err := a.GateList()
	if err != nil {
		t.Fatal(err)
	}
	wantSpecManifest, _, ok := activeGate1Binding(list)
	if !ok || wantSpecManifest == "" {
		t.Fatalf("expected an active gate1 entry with a spec_manifest binding, got ok=%v digest=%q", ok, wantSpecManifest)
	}

	id, err := a.SubmitPlanForApproval("P1")
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}

	list, err = a.GateList()
	if err != nil {
		t.Fatal(err)
	}
	found := findGateEntry(list, id)
	if found == nil {
		t.Fatal("submitted gate2 entry not found in GateList")
	}
	if found.Gate != "gate2" || found.Subject != "plan:P1" || found.State != string(gate.Pending) {
		t.Fatalf("unexpected gate2 entry: %+v", found)
	}
	if got := bindingDigest(found.Bindings, "spec_manifest"); got != wantSpecManifest {
		t.Fatalf("gate2 spec_manifest binding must equal Gate 1's binding, want %q got %q", wantSpecManifest, got)
	}
}

func TestSubmitPlanForApprovalIncludesScenarioReferencedByTag(t *testing.T) {
	a := newTestAppGit(t)
	feature := "Feature: X\n\n  @E1\n  Scenario: does the thing\n    Given a thing\n"
	setupApprovedGate1AndPlan(t, a, "P1", feature, []string{"E1"})

	if _, err := a.SubmitPlanForApproval("P1"); err != nil {
		t.Fatalf("task referencing a tagged scenario must be accepted, got %v", err)
	}
}

func TestSubmitPlanForApprovalRejectsUnknownScenario(t *testing.T) {
	a := newTestAppGit(t)
	setupApprovedGate1AndPlan(t, a, "P1", "", []string{"E9"}) // E9 未在任何 committed feature 宣告

	if _, err := a.SubmitPlanForApproval("P1"); err == nil {
		t.Fatal("task referencing an unknown/untagged scenario must be rejected")
	}
}

// ---- GateDecisionContext：committed 而非 worktree ----

func TestGateDecisionContextUsesCommittedPlanNotWorktree(t *testing.T) {
	a := newTestAppGit(t)
	setupApprovedGate1AndPlan(t, a, "P1", "", nil)

	id, err := a.SubmitPlanForApproval("P1")
	if err != nil {
		t.Fatal(err)
	}

	// 送核後修改 worktree plan（不 commit，甚至不是合法 YAML）——
	// GateDecisionContext 完全不讀 worktree，這裡的破壞不得影響回傳值。
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "P1.yaml"), "not: even a valid plan document\n")

	ctx, err := a.GateDecisionContext(id)
	if err != nil {
		t.Fatalf("must not depend on worktree plan, got err: %v", err)
	}
	if len(ctx.Tasks) != 1 || ctx.Tasks[0].TaskID != "T1" || ctx.Tasks[0].Title != "Task 1" ||
		ctx.Tasks[0].MinimumRiskTier != "medium" || ctx.Tasks[0].PlannerRiskTier != "medium" {
		t.Fatalf("must reflect the committed plan bound at submit time, got %+v", ctx.Tasks)
	}
}

// ---- mutation-before-decide（Gate 2）：Task 5 的 current-binding validation ----

func TestGateDecideRejectsMutationBeforeDecide(t *testing.T) {
	a := newTestAppGit(t)
	setupApprovedGate1AndPlan(t, a, "P1", "", nil)

	id, err := a.SubmitPlanForApproval("P1")
	if err != nil {
		t.Fatal(err)
	}

	// 送核後、核可前：commit 一份新版 plan（plan manifest digest 改變）。
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "P1.yaml"),
		testPlanYAML("P1", revParseHead(t, a), nil)+"# revised after submit\n")
	commitAllPlan(t, a)

	sel := []gate.RiskSelection{{TaskID: "T1", SelectedRiskTier: "medium"}}
	if err := a.GateDecide(id, "approved", "ok", sel); err == nil {
		t.Fatal("plan mutated after submit but before decide must reject GateDecide (current-binding validation)")
	}
}

// ---- PreviewAnalysisBaseBump／ConfirmAnalysisBaseBump（Task 5, §3.2）----

func TestPreviewAnalysisBaseBumpRejectsNonFullOID(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")

	buffer := testPlanYAML("P1", "abc123", nil)
	if _, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer); err == nil || !strings.Contains(err.Error(), "PlannerAssist") {
		t.Fatalf("non-full-OID old must reject with PlannerAssist guidance, got %v", err)
	}
}

func TestPreviewAnalysisBaseBumpRejectsNonexistentOID(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")

	buffer := testPlanYAML("P1", strings.Repeat("f", 40), nil)
	if _, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer); err == nil || !strings.Contains(err.Error(), "PlannerAssist") {
		t.Fatalf("nonexistent old OID must reject with PlannerAssist guidance, got %v", err)
	}
}

func TestPreviewAnalysisBaseBumpRejectsNonAncestor(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")

	// 岔開一條分支，其 head 不是原分支後續 commit 的祖先。
	runGit(t, a, "checkout", "-b", "other")
	writeFile(t, filepath.Join(a.workspaceDir, "other.txt"), "x")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "other")
	otherOID := revParseHead(t, a)
	runGit(t, a, "checkout", "-")

	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c1")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c1")

	buffer := testPlanYAML("P1", otherOID, nil)
	if _, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer); err == nil || !strings.Contains(err.Error(), "PlannerAssist") {
		t.Fatalf("non-ancestor old must reject with PlannerAssist guidance, got %v", err)
	}
}

func TestPreviewAnalysisBaseBumpNoBumpNeededWhenOldEqualsHead(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	headOID := revParseHead(t, a)

	buffer := testPlanYAML("P1", headOID, nil)
	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}
	if !preview.NoBumpNeeded {
		t.Fatal("old == HEAD must report NoBumpNeeded")
	}
	if preview.Token != (BumpToken{}) {
		t.Fatalf("NoBumpNeeded must not issue a token, got %+v", preview.Token)
	}
}

func TestPreviewAnalysisBaseBumpNoBumpNeededWhenOnlyPlanChanged(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	writePlanFixture(t, a, "P1", oldOID, nil)
	commitAllPlan(t, a)
	headOID := revParseHead(t, a)

	buffer := testPlanYAML("P1", oldOID, nil)
	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}
	if !preview.NoBumpNeeded {
		t.Fatalf("old..HEAD touching only plan/** must report NoBumpNeeded, got %+v", preview)
	}
	if preview.Head != headOID {
		t.Fatalf("Head must equal current HEAD, want %q got %q", headOID, preview.Head)
	}
	if preview.Token != (BumpToken{}) {
		t.Fatal("NoBumpNeeded must not issue a token")
	}
}

func TestPreviewAnalysisBaseBumpSucceeds(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c1: touch non-plan file")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c1")
	headOID := revParseHead(t, a)

	buffer := testPlanYAML("P1", oldOID, nil)
	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}
	if preview.NoBumpNeeded {
		t.Fatal("touching a non-plan/** file must not report NoBumpNeeded")
	}
	if preview.Token.PlanRel != "plan/P1.yaml" || preview.Token.Old != oldOID || preview.Token.Head != headOID {
		t.Fatalf("unexpected token: %+v", preview.Token)
	}
	if wantDigest := spec.HashBytes([]byte(buffer)); preview.Token.BufferDigest != wantDigest {
		t.Fatalf("token digest must be backend sha256(buffer), want %q got %q", wantDigest, preview.Token.BufferDigest)
	}
	if len(preview.Commits) != 1 || preview.Commits[0].OID != headOID {
		t.Fatalf("commits must list old..HEAD, got %+v", preview.Commits)
	}
	if len(preview.TouchedFiles) != 1 || preview.TouchedFiles[0] != "README.md" {
		t.Fatalf("touchedFiles must list README.md, got %v", preview.TouchedFiles)
	}
}

func TestConfirmAnalysisBaseBumpReplacesValuePreservingBytes(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c1")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c1")
	headOID := revParseHead(t, a)

	buffer := "plan_id: P1\n" +
		"# analysis base comment\n" +
		"analysis_base_commit: " + oldOID + "  # base commit\n" +
		"spec_manifest: sha256:" + strings.Repeat("a", 64) + "\n"

	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}

	updated, err := a.ConfirmAnalysisBaseBump(preview.Token, "plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}

	want := "plan_id: P1\n" +
		"# analysis base comment\n" +
		"analysis_base_commit: " + headOID + "  # base commit\n" +
		"spec_manifest: sha256:" + strings.Repeat("a", 64) + "\n"
	if updated != want {
		t.Fatalf("updated buffer must byte-for-byte match except the replaced value\nwant:\n%s\ngot:\n%s", want, updated)
	}
}

func TestConfirmAnalysisBaseBumpRejectsHeadMovedAfterPreview(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c1")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c1")

	buffer := testPlanYAML("P1", oldOID, nil)
	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}

	// HEAD 在 preview 之後前移。
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c2")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c2")

	if _, err := a.ConfirmAnalysisBaseBump(preview.Token, "plan/P1.yaml", buffer); err == nil {
		t.Fatal("HEAD moved since preview must reject confirm")
	}
}

func TestConfirmAnalysisBaseBumpRejectsBufferChanged(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c1")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c1")

	buffer := testPlanYAML("P1", oldOID, nil)
	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}

	changedBuffer := buffer + "# edited after preview\n"
	if _, err := a.ConfirmAnalysisBaseBump(preview.Token, "plan/P1.yaml", changedBuffer); err == nil {
		t.Fatal("buffer changed since preview (digest mismatch) must reject confirm")
	}
}

func TestConfirmAnalysisBaseBumpRejectsPlanRelMismatch(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c1")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c1")

	buffer := testPlanYAML("P1", oldOID, nil)
	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := a.ConfirmAnalysisBaseBump(preview.Token, "plan/P2.yaml", buffer); err == nil {
		t.Fatal("planRel mismatch must reject confirm")
	}
}

// TestConfirmAnalysisBaseBumpRejectsDuplicateAnalysisBaseCommitLine 直接建構
// token（而非透過 Preview）：一份含兩處 analysis_base_commit: 的 buffer 在
// Preview 階段就會因 yaml 重複鍵值而解析失敗，無法走到這裡；這裡驗證的是
// Confirm 自己獨立守住的「恰一處」不變量——digest／planRel／HEAD 全部對得
// 上時，仍必須靠這條規則擋下無法安全定位替換的 buffer。
func TestConfirmAnalysisBaseBumpRejectsDuplicateAnalysisBaseCommitLine(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	headOID := revParseHead(t, a)

	buffer := "analysis_base_commit: " + headOID + "\n" +
		"analysis_base_commit: " + headOID + "\n"
	tok := BumpToken{
		PlanRel:      "plan/P1.yaml",
		Old:          headOID,
		Head:         headOID,
		BufferDigest: spec.HashBytes([]byte(buffer)),
	}

	if _, err := a.ConfirmAnalysisBaseBump(tok, "plan/P1.yaml", buffer); err == nil {
		t.Fatal("buffer with two analysis_base_commit lines must reject confirm (恰一處 rule)")
	}
}

// TestConfirmAnalysisBaseBumpRejectsBlockScalarFalsePositiveNotDeadlock
// (review F1)：一個 block scalar（`notes: |`）內容行若恰好以
// "analysis_base_commit:" 開頭，舊版純計數的「恰一處」規則會把它跟真正的
// key 行一起算成 2 處，永遠拒絕——即使 buffer 完全沒變、重跑 Preview 也拿
// 不到能通過的新 token，形成死鎖。現在的規則要求每一處匹配到的行，其值都
// 必須等於 tok.Old；這裡的假匹配行值不等於 tok.Old，預期得到一個明確指出
// 「值不符」的拒絕（而非舊版那種暗示「重跑 preview」但其實永遠無效的訊
// 息），驗證行為是可診斷的拒絕，不是死鎖。
func TestConfirmAnalysisBaseBumpRejectsBlockScalarFalsePositiveNotDeadlock(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c1")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c1")

	buffer := "plan_id: P1\n" +
		"notes: |\n" +
		"  analysis_base_commit: this line is prose inside a block scalar, not a real key\n" +
		"analysis_base_commit: " + oldOID + "\n" +
		"spec_manifest: sha256:" + strings.Repeat("a", 64) + "\n"

	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatalf("preview must succeed — real yaml decoding must see through the block scalar, got %v", err)
	}
	if preview.NoBumpNeeded {
		t.Fatal("expected a normal (non-NoBumpNeeded) preview for this fixture")
	}

	_, err = a.ConfirmAnalysisBaseBump(preview.Token, "plan/P1.yaml", buffer)
	if err == nil {
		t.Fatal("a block-scalar line that coincidentally starts with analysis_base_commit: but holds a different value must reject confirm")
	}
	if !strings.Contains(err.Error(), "not the expected old value") {
		t.Fatalf("rejection must diagnose the value mismatch specifically (not a generic 'found N, re-run preview'), got %v", err)
	}
}

// TestConfirmAnalysisBaseBumpRejectsMalformedEmptyValueLine (review F3)：偽造
// 一個帶有 analysis_base_commit: 但值為空的行（冒號後沒有任何 token）——
// 舊版 replaceAnalysisBaseCommitLine 對 FindStringSubmatch 回傳 nil 直接
// m[1] 會 panic；新版必須回傳一個明確錯誤，不能 panic。
func TestConfirmAnalysisBaseBumpRejectsMalformedEmptyValueLine(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	headOID := revParseHead(t, a)

	buffer := "analysis_base_commit:\n"
	tok := BumpToken{
		PlanRel:      "plan/P1.yaml",
		Old:          headOID,
		Head:         headOID,
		BufferDigest: spec.HashBytes([]byte(buffer)),
	}

	if _, err := a.ConfirmAnalysisBaseBump(tok, "plan/P1.yaml", buffer); err == nil {
		t.Fatal("an analysis_base_commit line with no value must reject confirm, not panic")
	}
}

// TestConfirmAnalysisBaseBumpPreservesQuotesAroundValue (review F4)：值以雙
// 引號包住時，替換後引號本身必須保留（舊版 `(\S+)` 會把值連著結尾引號一起
// 當成 value 吃掉，破壞輸出的引號結構）。
func TestConfirmAnalysisBaseBumpPreservesQuotesAroundValue(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c0")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	writeFile(t, filepath.Join(a.workspaceDir, "README.md"), "c1")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c1")
	headOID := revParseHead(t, a)

	buffer := "plan_id: P1\n" +
		"analysis_base_commit: \"" + oldOID + "\"\n" +
		"spec_manifest: sha256:" + strings.Repeat("a", 64) + "\n"

	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := a.ConfirmAnalysisBaseBump(preview.Token, "plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}

	want := "plan_id: P1\n" +
		"analysis_base_commit: \"" + headOID + "\"\n" +
		"spec_manifest: sha256:" + strings.Repeat("a", 64) + "\n"
	if updated != want {
		t.Fatalf("quoted value replacement must preserve the surrounding quotes\nwant:\n%s\ngot:\n%s", want, updated)
	}
}

// TestPreviewAnalysisBaseBumpRenameIntoPlanIsNotNoBumpNeeded (review F2)：
// `git diff --name-only` 只回傳 rename 後的新路徑；一個從 plan/ 外搬進
// plan/ 的檔案（`git mv src.txt plan/moved.txt`），舊版判斷邏輯只看新路徑
// 落在 plan/** 內就誤判成 NoBumpNeeded——但實質上 code tree（src.txt 所在
// 位置）確實變了。改用 --name-status -z --find-renames 後，rename 記錄的
// 兩側路徑都要落在 plan/** 內才算 plan-only。
func TestPreviewAnalysisBaseBumpRenameIntoPlanIsNotNoBumpNeeded(t *testing.T) {
	a := newTestAppGit(t)
	writeFile(t, filepath.Join(a.workspaceDir, "src.txt"), strings.Repeat("x", 200))
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "c0")
	oldOID := revParseHead(t, a)

	if err := os.MkdirAll(filepath.Join(a.workspaceDir, "plan"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, a, "mv", "src.txt", "plan/moved.txt")
	runGit(t, a, "commit", "-m", "move src.txt into plan/")
	headOID := revParseHead(t, a)

	buffer := testPlanYAML("P1", oldOID, nil)
	preview, err := a.PreviewAnalysisBaseBump("plan/P1.yaml", buffer)
	if err != nil {
		t.Fatal(err)
	}
	if preview.NoBumpNeeded {
		t.Fatalf("a rename whose old path is outside plan/** must not be treated as plan-only, got %+v", preview)
	}
	if preview.Head != headOID || preview.Token.Old != oldOID {
		t.Fatalf("unexpected preview: %+v", preview)
	}
}
