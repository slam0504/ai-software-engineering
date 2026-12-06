package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/audit"
	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/forge"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/gatepolicy"
	"github.com/slam0504/sdlc-workbench/internal/taskrun"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

// ---- TaskRun / Gate3 integration fixtures ----

const taskRunPermissionsV1YAML = "permission_schema: 1\n" +
	"allow:\n" +
	"  - Read\n" +
	"  - Bash(sh run_test.sh)\n" +
	"ask:\n" +
	"  - Bash(touch *)\n" +
	"deny:\n" +
	"  - Read(.env)\n"

func newTestAppTaskRun(t *testing.T) (*App, *uiCapture) {
	t.Helper()
	a, ui := newTestAppEvidence(t)
	a.publishToolsDir(t.TempDir(), "test")
	if _, err := a.loadSessionRegistry(); err != nil {
		t.Fatalf("loadSessionRegistry: %v", err)
	}
	return a, ui
}

// setupTaskRunApprovedUpstream commits baseline spec/impl/test, approves Gate 1,
// commits plan P1 with permission_schema: 1, approves Gate 2, runs expected_red +
// negative_control evidence, and approves TCA. Returns (planCommit, tcaID, expectedSettingsJSON).
func setupTaskRunApprovedUpstream(t *testing.T, a *App, planID string) (planCommit, tcaID, expectedSettingsJSON string) {
	t.Helper()
	writeFile(t, filepath.Join(a.workspaceDir, "spec", "glossary.md"), "term v1")
	writeFile(t, filepath.Join(a.workspaceDir, "src", "app.sh"), "#!/bin/sh\necho 'FAIL: TestX'\nexit 1\n")
	writeFile(t, filepath.Join(a.workspaceDir, "run_test.sh"), "#!/bin/sh\nsh src/app.sh\n")
	writeFile(t, filepath.Join(a.workspaceDir, "other.txt"), "unrelated content\n")
	runGit(t, a, "add", "-A")
	runGit(t, a, "commit", "-m", "baseline")

	gate1ID, err := a.SubmitForApproval()
	if err != nil {
		t.Fatalf("SubmitForApproval: %v", err)
	}
	if err := a.GateDecide(gate1ID, "approved", "ok", nil); err != nil {
		t.Fatalf("GateDecide(gate1): %v", err)
	}
	headOID := revParseHead(t, a)

	writeFile(t, filepath.Join(a.workspaceDir, "plan", planID+".yaml"), evidencePlanYAML(planID, headOID))
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "risk-policy.yaml"), testRiskPolicyYAML)
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "permissions", "T1.yaml"), taskRunPermissionsV1YAML)
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "oracle-surface.yaml"), "version: 1\npatterns: [run_test.sh]\n")
	commitAllPlan(t, a)
	planCommit = revParseHead(t, a)

	permCfg, err := claude.ParsePermissionConfig([]byte(taskRunPermissionsV1YAML))
	if err != nil {
		t.Fatalf("ParsePermissionConfig: %v", err)
	}
	expectedSettingsJSON, err = permCfg.SettingsJSON()
	if err != nil {
		t.Fatalf("SettingsJSON: %v", err)
	}

	gate2ID, err := a.SubmitPlanForApproval(planID)
	if err != nil {
		t.Fatalf("SubmitPlanForApproval: %v", err)
	}
	sel := []gate.RiskSelection{{TaskID: "T1", SelectedRiskTier: "medium"}}
	if err := a.GateDecide(gate2ID, "approved", "ok", sel); err != nil {
		t.Fatalf("GateDecide(gate2): %v", err)
	}

	redID, err := a.RunEvidence(gate2ID, planID, "T1", planCommit, "expected_red", "")
	if err != nil {
		t.Fatalf("RunEvidence(expected_red): %v", err)
	}

	writeFile(t, filepath.Join(a.workspaceDir, "other.txt"), "unrelated content\nmutated\n")
	patchOut, err := a.planGit.Git("diff", "HEAD")
	if err != nil {
		t.Fatalf("git diff: %v", err)
	}
	runGit(t, a, "checkout", "--", ".")

	mutID, err := a.RegisterMutation(planID+"/T1", string(patchOut))
	if err != nil {
		t.Fatalf("RegisterMutation: %v", err)
	}
	negID, err := a.RunEvidence(gate2ID, planID, "T1", planCommit, "negative_control", mutID)
	if err != nil {
		t.Fatalf("RunEvidence(negative_control): %v", err)
	}

	tcaID, err = a.SubmitTestContract(planID, "T1", planCommit, redID, negID, mutID)
	if err != nil {
		t.Fatalf("SubmitTestContract: %v", err)
	}
	if err := a.GateDecide(tcaID, "approved", "ok", nil); err != nil {
		t.Fatalf("GateDecide(tca): %v", err)
	}
	return planCommit, tcaID, expectedSettingsJSON
}

// writeCaptureClaude writes a multi-turn fake claude CLI that records argv,
// TASK_RUN_ID, and WORKBENCH_TASK_RUN_ID on every invocation into captureLog,
// emits an init event with a unique per-session session_id (preserving --resume
// when resuming), and answers stdin turns.
func writeCaptureClaude(t *testing.T, a *App, captureLog string) {
	t.Helper()
	bin := a.claudeCLIPath()
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"SESS_ID=\"\"\n" +
		"PREV=\"\"\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$PREV\" = \"--resume\" ]; then SESS_ID=\"$arg\"; break; fi\n" +
		"  PREV=\"$arg\"\n" +
		"done\n" +
		"if [ -z \"$SESS_ID\" ]; then\n" +
		"  if [ -n \"$TASK_RUN_ID\" ]; then SESS_ID=\"claude-tr-$TASK_RUN_ID-$$\"; else SESS_ID=\"claude-casual-$$\"; fi\n" +
		"fi\n" +
		"printf 'ENV_TASK_RUN_ID=%s\\nENV_WORKBENCH_TASK_RUN_ID=%s\\nARGV=%s\\n---\\n' \"$TASK_RUN_ID\" \"$WORKBENCH_TASK_RUN_ID\" \"$*\" >> " + captureLog + "\n" +
		"printf '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"%s\"}\\n' \"$SESS_ID\"\n" +
		"while read -r _line; do\n" +
		"  printf '%s\\n' '{\"type\":\"assistant\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"ok\"}]}}'\n" +
		"  printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false}'\n" +
		"done\n" +
		"exit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// ---- C1a: StartTaskRunSession & Preconditions & Binding ----

func TestTaskRunStartSession_PreconditionsSettingsEnvAndBinding(t *testing.T) {
	a, _ := newTestAppTaskRun(t)

	// Before any upstream gate approvals -> StartTaskRunSession fails closed (B5 §2.2).
	if _, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"}); !errors.Is(err, taskrun.ErrPreconditionFailed) {
		t.Fatalf("expected ErrPreconditionFailed without approved gates, got %v", err)
	}

	_, _, expectedSettings := setupTaskRunApprovedUpstream(t, a, "P1")

	// Copied-field disagreement fails loud before allocating session slot.
	if _, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{
		PlanID:           "P1",
		TaskID:           "T1",
		SelectedRiskTier: "high", // Gate 2 selected "medium"
	}); !errors.Is(err, taskrun.ErrPreconditionFailed) {
		t.Fatalf("expected ErrPreconditionFailed on copied-field mismatch, got %v", err)
	}
	if got := a.manager.SlotCount(contract.ProviderClaude); got != 0 {
		t.Fatalf("precondition failure must not leak session slot, got %d", got)
	}

	captureLog := filepath.Join(a.stateDir, "claude-capture.log")
	writeCaptureClaude(t, a, captureLog)

	res, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{
		PlanID: "P1",
		TaskID: "T1",
		Prompt: "implement T1",
	})
	if err != nil {
		t.Fatalf("StartTaskRunSession: %v", err)
	}
	t.Cleanup(func() { _ = a.EndSession(res.WSID) })

	if res.TaskRunID == "" || res.SnapshotDigest == "" || res.WSID == "" {
		t.Fatalf("StartTaskRunSession returned incomplete result: %+v", res)
	}
	if res.PlanID != "P1" || res.TaskID != "T1" {
		t.Fatalf("unexpected plan/task in result: %+v", res)
	}

	// Verify child env TASK_RUN_ID and deterministic --settings JSON from gate2 base_commit.
	waitFor(t, "claude capture log", func() bool {
		b, rerr := os.ReadFile(captureLog)
		return rerr == nil && strings.Contains(string(b), "ENV_TASK_RUN_ID="+res.TaskRunID)
	})
	captured, err := os.ReadFile(captureLog)
	if err != nil {
		t.Fatal(err)
	}
	capText := string(captured)
	if !strings.Contains(capText, "ENV_WORKBENCH_TASK_RUN_ID="+res.TaskRunID) {
		t.Fatalf("expected WORKBENCH_TASK_RUN_ID=%s in child env, got:\n%s", res.TaskRunID, capText)
	}
	if !strings.Contains(capText, expectedSettings) {
		t.Fatalf("expected deterministic permission_schema:1 SettingsJSON %s in argv, got:\n%s", expectedSettings, capText)
	}

	// Verify MCP config carries TASK_RUN_ID.
	mcpBytes, err := os.ReadFile(filepath.Join(a.stateDir, "mcp-"+res.WSID+".json"))
	if err != nil {
		t.Fatalf("read mcp config: %v", err)
	}
	var mcpDoc struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(mcpBytes, &mcpDoc); err != nil {
		t.Fatalf("unmarshal mcp config: %v", err)
	}
	if got := mcpDoc.MCPServers["workbench"].Env["TASK_RUN_ID"]; got != res.TaskRunID {
		t.Fatalf("mcp config TASK_RUN_ID = %q, want %q", got, res.TaskRunID)
	}

	// Verify 1:1 wsregistry.Entry binding + ListSessions DTO propagation.
	regEntry, ok := a.wsReg.Get(res.WSID)
	if !ok || regEntry.TaskRunID != res.TaskRunID || regEntry.SnapshotDigest != res.SnapshotDigest {
		t.Fatalf("wsregistry entry binding mismatch: ok=%v entry=%+v", ok, regEntry)
	}
	sessions, err := a.ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	var foundSess bool
	for _, s := range sessions {
		if s.WSID == res.WSID {
			foundSess = true
			if s.TaskRunID != res.TaskRunID || s.SnapshotDigest != res.SnapshotDigest {
				t.Fatalf("SessionInfo missing TaskRun binding: %+v", s)
			}
		}
	}
	if !foundSess {
		t.Fatalf("ListSessions did not return %s", res.WSID)
	}

	// Verify GetTaskRun & ListTaskRuns projection.
	summary, err := a.GetTaskRun(res.TaskRunID)
	if err != nil {
		t.Fatalf("GetTaskRun: %v", err)
	}
	if summary.State != string(taskrun.StateBound) || summary.WSID != res.WSID || summary.SelectedRiskTier != "medium" {
		t.Fatalf("unexpected GetTaskRun summary: %+v", summary)
	}
	all, err := a.ListTaskRuns()
	if err != nil || len(all) != 1 || all[0].TaskRunID != res.TaskRunID {
		t.Fatalf("ListTaskRuns = %+v, err=%v", all, err)
	}
}

// ---- C1a: ResumeTaskRunSession & StartSession Resume-to-Original ----

func TestTaskRunResumeAndStartSessionResumeToOriginal(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	_, _, expectedSettings := setupTaskRunApprovedUpstream(t, a, "P1")

	captureLog := filepath.Join(a.stateDir, "claude-resume.log")
	writeCaptureClaude(t, a, captureLog)

	res, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1", Prompt: "initial"})
	if err != nil {
		t.Fatalf("StartTaskRunSession: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res.WSID))
	if err := a.EndSession(res.WSID); err != nil {
		t.Fatalf("EndSession: %v", err)
	}

	// Casual non-TaskRun session remains completely unaffected by TaskRun store,
	// while ResumeTaskRunSession rejects non-TaskRun WSID with ErrNotFound.
	casualWSID, err := a.CreateSession("claude", "casual-chat")
	if err != nil {
		t.Fatalf("CreateSession(casual): %v", err)
	}
	if _, err := a.ResumeTaskRunSession(casualWSID, "nope", ""); !errors.Is(err, taskrun.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for ResumeTaskRunSession on casual WSID, got %v", err)
	}
	if err := a.StartSession(casualWSID, "casual hi", "", "", "casual-chat", ""); err != nil {
		t.Fatalf("StartSession(casual): %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(casualWSID))
	if err := a.EndSession(casualWSID); err != nil {
		t.Fatalf("EndSession(casual): %v", err)
	}

	// StartSession on the TaskRun WSID MUST enforce resume-to-original + inject SettingsJSON & TASK_RUN_ID.
	if err := os.WriteFile(captureLog, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.StartSession(res.WSID, "continue via StartSession", "", "", "P1/T1", ""); err != nil {
		t.Fatalf("StartSession(taskrun wsid): %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res.WSID))
	capBytes, err := os.ReadFile(captureLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(capBytes), "ENV_TASK_RUN_ID="+res.TaskRunID) ||
		!strings.Contains(string(capBytes), expectedSettings) {
		t.Fatalf("StartSession resume-to-original missed TASK_RUN_ID or SettingsJSON:\n%s", string(capBytes))
	}
	if err := a.EndSession(res.WSID); err != nil {
		t.Fatalf("EndSession after StartSession: %v", err)
	}

	// ResumeTaskRunSession succeeds on bound TaskRun.
	resumed, err := a.ResumeTaskRunSession(res.WSID, "continue via ResumeTaskRunSession", "")
	if err != nil {
		t.Fatalf("ResumeTaskRunSession: %v", err)
	}
	if resumed.TaskRunID != res.TaskRunID || resumed.SnapshotDigest != res.SnapshotDigest {
		t.Fatalf("resumed DTO mismatch: %+v vs %+v", resumed, res)
	}
	waitTurnSettled(t, a, appcore.WSID(res.WSID))
	if err := a.EndSession(res.WSID); err != nil {
		t.Fatalf("EndSession after ResumeTaskRunSession: %v", err)
	}

	// snapshot_digest mismatch in wsregistry.Entry -> fail closed on BOTH resume paths.
	entry, ok := a.wsReg.Get(res.WSID)
	if !ok {
		t.Fatal("missing wsregistry entry")
	}
	tampered := entry
	tampered.SnapshotDigest = "sha256:" + strings.Repeat("f", 64)
	if err := a.wsReg.Put(tampered); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ResumeTaskRunSession(res.WSID, "tampered", ""); !errors.Is(err, taskrun.ErrSnapshotDigestMismatch) {
		t.Fatalf("ResumeTaskRunSession must fail closed on snapshot_digest mismatch, got %v", err)
	}
	if err := a.StartSession(res.WSID, "tampered", "", "", "P1/T1", ""); !errors.Is(err, taskrun.ErrSnapshotDigestMismatch) {
		t.Fatalf("StartSession must fail closed on snapshot_digest mismatch, got %v", err)
	}
	// Restore matching digest so subsequent STALE / completed / abandoned checks run cleanly.
	if err := a.wsReg.Put(entry); err != nil {
		t.Fatal(err)
	}

	// Abandoned TaskRun (via RemoveSession) -> fail closed on ResumeTaskRunSession.
	res2, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("StartTaskRunSession #2: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res2.WSID))
	if err := a.RemoveSession(res2.WSID); err != nil {
		t.Fatalf("RemoveSession #2: %v", err)
	}
	if _, err := a.ResumeTaskRunSession(res2.WSID, "after remove", ""); !errors.Is(err, taskrun.ErrSessionTombstoned) {
		t.Fatalf("ResumeTaskRunSession must reject removed/abandoned session, got %v", err)
	}

	// Completed TaskRun -> fail closed on ResumeTaskRunSession & StartSession.
	res3, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("StartTaskRunSession #3: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res3.WSID))
	if err := a.EndSession(res3.WSID); err != nil {
		t.Fatalf("EndSession #3: %v", err)
	}
	a.workflowMu.Lock()
	cErr := a.taskRunSvc.CompleteTaskRun(res3.TaskRunID, "01ARZ3NDEKTSV4RRFFQ69G5G3A")
	a.workflowMu.Unlock()
	if cErr != nil {
		t.Fatalf("CompleteTaskRun: %v", cErr)
	}
	if _, err := a.ResumeTaskRunSession(res3.WSID, "after complete", ""); !errors.Is(err, taskrun.ErrInvalidTransition) {
		t.Fatalf("ResumeTaskRunSession must reject completed TaskRun, got %v", err)
	}
	if err := a.StartSession(res3.WSID, "after complete", "", "", "P1/T1", ""); !errors.Is(err, taskrun.ErrInvalidTransition) {
		t.Fatalf("StartSession must reject completed TaskRun, got %v", err)
	}

	// STALE TaskRun -> fail closed on BOTH resume paths.
	// (Run last because DetectTaskRunStale permanently marks the upstream Gate 2 approval stale.)
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "permissions", "T1.yaml"), "permission_schema: 1\nallow:\n  - Bash(echo mutated)\n")
	if _, err := a.DetectTaskRunStale(); err != nil {
		t.Fatalf("DetectTaskRunStale: %v", err)
	}
	if _, err := a.ResumeTaskRunSession(res.WSID, "stale", ""); !errors.Is(err, taskrun.ErrTaskRunStale) {
		t.Fatalf("ResumeTaskRunSession must fail closed on STALE TaskRun, got %v", err)
	}
	if err := a.StartSession(res.WSID, "stale", "", "", "P1/T1", ""); !errors.Is(err, taskrun.ErrTaskRunStale) {
		t.Fatalf("StartSession must fail closed on STALE TaskRun, got %v", err)
	}
}

// ---- C1a: STALE Protocol (HEAD Advance vs Binding Mismatch & gateListReconciled) ----

func TestTaskRunStaleProtocol_HEADAdvanceVsBindingMismatchAndGateListReconciled(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	_, _, _ = setupTaskRunApprovedUpstream(t, a, "P1")
	writeMultiTurnClaude(t, a)

	res, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("StartTaskRunSession: %v", err)
	}
	t.Cleanup(func() { _ = a.EndSession(res.WSID) })
	waitTurnSettled(t, a, appcore.WSID(res.WSID))

	// 1. Simple HEAD advance MUST NOT trigger STALE.
	writeFile(t, filepath.Join(a.workspaceDir, "src", "app.sh"), "#!/bin/sh\necho ok\nexit 0\n")
	runGit(t, a, "add", "-A", "--", "src/")
	runGit(t, a, "commit", "-m", "impl commit 1")

	staleRes, err := a.DetectTaskRunStale()
	if err != nil {
		t.Fatalf("DetectTaskRunStale on HEAD advance: %v", err)
	}
	if len(staleRes) != 0 {
		t.Fatalf("HEAD advance must NOT trigger STALE, got %+v", staleRes)
	}
	summary, err := a.GetTaskRun(res.TaskRunID)
	if err != nil || summary.State != string(taskrun.StateBound) || summary.Latched {
		t.Fatalf("TaskRun must stay bound and unlatched after HEAD advance, got %+v err=%v", summary, err)
	}

	// Seed a pending approval on the live session before triggering STALE.
	apprID := seedApproval(t, a, appcore.WSID(res.WSID))

	// 2. Upstream Gate 2 permission_manifest change -> STALE freeze + gate-first reconcile.
	writeFile(t, filepath.Join(a.workspaceDir, "plan", "permissions", "T1.yaml"), "permission_schema: 1\nallow:\n  - Bash(echo evil)\n")

	// GateList is detect-only and MUST NOT persist TaskRun stale.
	if _, err := a.GateList(); err != nil {
		t.Fatalf("GateList: %v", err)
	}
	summaryBefore, err := a.GetTaskRun(res.TaskRunID)
	if err != nil || summaryBefore.State != string(taskrun.StateBound) {
		t.Fatalf("GateList detect-only must not persist taskrun_stale, got %+v err=%v", summaryBefore, err)
	}

	// gateListReconciled reconciles BOTH Gate and TaskRun under workflowMu!
	a.workflowMu.Lock()
	gateEntries, err := a.gateListReconciled()
	a.workflowMu.Unlock()
	if err != nil {
		t.Fatalf("gateListReconciled: %v", err)
	}
	var g2Stale bool
	for _, ge := range gateEntries {
		if ge.Gate == "gate2" && ge.State == "stale" {
			g2Stale = true
		}
	}
	if !g2Stale {
		t.Fatalf("expected gate2 to be reconciled to stale, got %+v", gateEntries)
	}

	summaryAfter, err := a.GetTaskRun(res.TaskRunID)
	if err != nil {
		t.Fatalf("GetTaskRun after gateListReconciled: %v", err)
	}
	if summaryAfter.State != string(taskrun.StateStale) || !summaryAfter.Latched {
		t.Fatalf("expected TaskRun STALE + Latched after gateListReconciled, got %+v", summaryAfter)
	}
	// Pending approval on frozen session was drained/denied fail-closed (cannot be allowed).
	if err := a.ResolveApproval(apprID, true, "try allow"); err == nil {
		t.Fatal("frozen session must reject allow approval")
	}
	if _, err := a.RunImplementationEvidence(res.TaskRunID, "HEAD"); !errors.Is(err, taskrun.ErrTaskRunStale) {
		t.Fatalf("RunImplementationEvidence must reject STALE TaskRun, got %v", err)
	}
}

// ---- Mock GitHub REST API Server (net/http/httptest) for C1b + rev7 ----

type mockGitHubPR struct {
	Number     int
	State      string
	HeadBranch string
	BaseBranch string
	HeadOID    string
	BaseOID    string
	Title      string
	Body       string
}

type mockGitHubCheckRun struct {
	ID         int64
	Name       string
	AppID      int64
	HeadSHA    string
	Status     string
	Conclusion string
	StartedAt  string
}

type mockGitHubReview struct {
	ID          int64
	Login       string
	State       string
	CommitID    string
	SubmittedAt string
}

type mockGitHubForgeServer struct {
	mu             sync.Mutex
	owner          string
	repo           string
	prs            map[int]*mockGitHubPR
	nextPRNum      int
	seedHeadOID    string
	seedBaseOID    string
	requiredChecks []struct {
		Context string
		AppID   *int64
	}
	checkRuns   []mockGitHubCheckRun
	reviews     map[int][]mockGitHubReview
	permissions map[string]string
	srv         *httptest.Server
}

func newMockGitHubForgeServer(t *testing.T, owner, repo string) *mockGitHubForgeServer {
	t.Helper()
	m := &mockGitHubForgeServer{
		owner:       owner,
		repo:        repo,
		prs:         map[int]*mockGitHubPR{},
		nextPRNum:   1,
		reviews:     map[int][]mockGitHubReview{},
		permissions: map[string]string{},
	}
	mux := http.NewServeMux()
	prefix := fmt.Sprintf("/repos/%s/%s", owner, repo)

	mux.HandleFunc(prefix+"/pulls", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			headFilter := r.URL.Query().Get("head")
			baseFilter := r.URL.Query().Get("base")
			stateFilter := r.URL.Query().Get("state")
			var out []map[string]any
			for _, pr := range m.prs {
				if stateFilter != "" && stateFilter != "all" && pr.State != stateFilter {
					continue
				}
				if headFilter != "" && headFilter != m.owner+":"+pr.HeadBranch {
					continue
				}
				if baseFilter != "" && baseFilter != pr.BaseBranch {
					continue
				}
				out = append(out, m.prJSON(pr))
			}
			if out == nil {
				out = []map[string]any{}
			}
			writeMockJSON(w, http.StatusOK, out)
		case http.MethodPost:
			var req struct {
				Title string `json:"title"`
				Body  string `json:"body"`
				Head  string `json:"head"`
				Base  string `json:"base"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			num := m.nextPRNum
			m.nextPRNum++
			pr := &mockGitHubPR{
				Number:     num,
				State:      "open",
				HeadBranch: req.Head,
				BaseBranch: req.Base,
				HeadOID:    m.defaultHeadOID(),
				BaseOID:    m.defaultBaseOID(),
				Title:      req.Title,
				Body:       req.Body,
			}
			m.prs[num] = pr
			writeMockJSON(w, http.StatusCreated, m.prJSON(pr))
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc(prefix+"/pulls/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, prefix+"/pulls/")
		parts := strings.Split(rest, "/")
		num, err := strconv.Atoi(parts[0])
		if err != nil {
			http.NotFound(w, r)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		pr, ok := m.prs[num]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if len(parts) == 1 {
			writeMockJSON(w, http.StatusOK, m.prJSON(pr))
			return
		}
		if len(parts) == 2 && parts[1] == "reviews" {
			revs := m.reviews[num]
			out := make([]map[string]any, 0, len(revs))
			for _, rv := range revs {
				out = append(out, map[string]any{
					"id":           rv.ID,
					"user":         map[string]any{"login": rv.Login},
					"state":        rv.State,
					"commit_id":    rv.CommitID,
					"submitted_at": rv.SubmittedAt,
				})
			}
			writeMockJSON(w, http.StatusOK, out)
			return
		}
		http.NotFound(w, r)
	})

	mux.HandleFunc(prefix+"/rules/branches/", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		var checks []map[string]any
		for _, rc := range m.requiredChecks {
			checks = append(checks, map[string]any{
				"context":        rc.Context,
				"integration_id": rc.AppID,
			})
		}
		rules := []map[string]any{{
			"type": "required_status_checks",
			"parameters": map[string]any{
				"required_status_checks": checks,
			},
		}}
		writeMockJSON(w, http.StatusOK, rules)
	})

	mux.HandleFunc(prefix+"/branches/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})

	mux.HandleFunc(prefix+"/commits/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, prefix+"/commits/")
		parts := strings.Split(rest, "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		sha := parts[0]
		m.mu.Lock()
		defer m.mu.Unlock()
		switch parts[1] {
		case "check-runs":
			var runs []map[string]any
			for _, cr := range m.checkRuns {
				if cr.HeadSHA != sha {
					continue
				}
				runs = append(runs, map[string]any{
					"id":         cr.ID,
					"name":       cr.Name,
					"head_sha":   cr.HeadSHA,
					"status":     cr.Status,
					"conclusion": cr.Conclusion,
					"started_at": cr.StartedAt,
					"app":        map[string]any{"id": cr.AppID},
				})
			}
			writeMockJSON(w, http.StatusOK, map[string]any{"check_runs": runs})
		case "status":
			writeMockJSON(w, http.StatusOK, map[string]any{"sha": sha, "statuses": []any{}})
		default:
			http.NotFound(w, r)
		}
	})

	mux.HandleFunc(prefix+"/collaborators/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, prefix+"/collaborators/")
		parts := strings.Split(rest, "/")
		if len(parts) != 2 || parts[1] != "permission" {
			http.NotFound(w, r)
			return
		}
		login := parts[0]
		m.mu.Lock()
		defer m.mu.Unlock()
		perm, ok := m.permissions[login]
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeMockJSON(w, http.StatusOK, map[string]any{
			"permission": perm,
			"user":       map[string]any{"login": login},
		})
	})

	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockGitHubForgeServer) prJSON(pr *mockGitHubPR) map[string]any {
	return map[string]any{
		"number": pr.Number,
		"state":  pr.State,
		"merged": false,
		"body":   pr.Body,
		"head": map[string]any{
			"ref":   pr.HeadBranch,
			"sha":   pr.HeadOID,
			"label": m.owner + ":" + pr.HeadBranch,
			"user":  map[string]any{"login": m.owner},
		},
		"base": map[string]any{
			"ref": pr.BaseBranch,
			"sha": pr.BaseOID,
		},
	}
}

func (m *mockGitHubForgeServer) defaultHeadOID() string {
	if m.seedHeadOID != "" {
		return m.seedHeadOID
	}
	for _, cr := range m.checkRuns {
		if cr.HeadSHA != "" {
			return cr.HeadSHA
		}
	}
	return ""
}

func (m *mockGitHubForgeServer) defaultBaseOID() string {
	return m.seedBaseOID
}

func writeMockJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func configureAppForge(a *App, srv *mockGitHubForgeServer) {
	a.forgeBaseURLOverride = srv.srv.URL
	a.forgeTokenOverride = "test-gh-token"
	repo := forge.RepoID{Owner: srv.owner, Repo: srv.repo}
	a.forgeRepoOverride = &repo
}

// ---- C1b: ImplementationEvidence + PR + Gate 3 Preview/Submit/Decide ----

func TestTaskRunImplEvidenceGate3HappyPath(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	planCommit, _, _ := setupTaskRunApprovedUpstream(t, a, "P1")
	writeMultiTurnClaude(t, a)

	res, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("StartTaskRunSession: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res.WSID))
	t.Cleanup(func() { _ = a.EndSession(res.WSID) })

	// Advance HEAD with passing implementation (src/app.sh only, oracle untouched).
	writeFile(t, filepath.Join(a.workspaceDir, "src", "app.sh"), "#!/bin/sh\necho all-green\nexit 0\n")
	runGit(t, a, "add", "-A", "--", "src/")
	runGit(t, a, "commit", "-m", "implement T1")
	implHead := revParseHead(t, a)

	evDTO, err := a.RunImplementationEvidence(res.TaskRunID, "HEAD")
	if err != nil {
		t.Fatalf("RunImplementationEvidence: %v", err)
	}
	if evDTO.Result != "green" || evDTO.ExitCode != 0 || evDTO.HeadCommit != implHead || evDTO.PlanCommit != planCommit {
		t.Fatalf("unexpected ImplementationEvidenceDTO: %+v", evDTO)
	}
	evs, err := a.ListImplementationEvidence(res.TaskRunID)
	if err != nil || len(evs) != 1 || evs[0].EvidenceID != evDTO.EvidenceID {
		t.Fatalf("ListImplementationEvidence = %+v, err=%v", evs, err)
	}

	// Setup mock GitHub Forge server (PR created via POST /pulls, then idempotent on 2nd call).
	srv := newMockGitHubForgeServer(t, "acme", "workbench")
	configureAppForge(a, srv)

	appID := int64(42)
	srv.mu.Lock()
	srv.seedHeadOID = implHead
	srv.seedBaseOID = planCommit
	srv.requiredChecks = []struct {
		Context string
		AppID   *int64
	}{{Context: "ci/test", AppID: &appID}}
	srv.checkRuns = []mockGitHubCheckRun{{
		ID: 1001, Name: "ci/test", AppID: appID, HeadSHA: implHead,
		Status: "completed", Conclusion: "success", StartedAt: "2026-10-01T00:00:00Z",
	}}
	srv.reviews[1] = []mockGitHubReview{{
		ID: 501, Login: "alice", State: "APPROVED", CommitID: implHead, SubmittedAt: "2026-10-01T00:05:00Z",
	}}
	srv.permissions["alice"] = "maintain"
	srv.mu.Unlock()

	prRes, err := a.EnsureTaskRunPullRequest(Gate3PRInputDTO{
		TaskRunID:  res.TaskRunID,
		HeadBranch: "feat/t1",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("EnsureTaskRunPullRequest (create): %v", err)
	}
	if prRes.PRNumber != 1 || prRes.HeadOID != implHead || prRes.BaseOID != planCommit {
		t.Fatalf("unexpected EnsureTaskRunPullRequest result: %+v", prRes)
	}
	prRes2, err := a.EnsureTaskRunPullRequest(Gate3PRInputDTO{
		TaskRunID:  res.TaskRunID,
		HeadBranch: "feat/t1",
		BaseBranch: "main",
	})
	if err != nil || prRes2.PRNumber != prRes.PRNumber {
		t.Fatalf("EnsureTaskRunPullRequest must be idempotent: %+v err=%v", prRes2, err)
	}

	preview, err := a.GetGate3Preview(res.TaskRunID, prRes.PRNumber, "", "")
	if err != nil {
		t.Fatalf("GetGate3Preview: %v", err)
	}
	if !preview.Ready || len(preview.Issues) != 0 || preview.RequiredCheckDigest == "" || preview.ProvenanceDigest == "" {
		t.Fatalf("expected Ready Gate 3 preview, got %+v", preview)
	}
	if len(preview.Checks) != 1 || len(preview.Reviews) != 1 || len(preview.Evidence) != 1 {
		t.Fatalf("expected checks/reviews/evidence populated in preview: %+v", preview)
	}

	g3ID, err := a.SubmitGate3(Gate3SubmitInputDTO{TaskRunID: res.TaskRunID, PRNumber: prRes.PRNumber})
	if err != nil {
		t.Fatalf("SubmitGate3: %v", err)
	}
	if err := a.GateDecide(g3ID, "approved", "lgtm", nil); err != nil {
		t.Fatalf("GateDecide(gate3 approved): %v", err)
	}

	summary, err := a.GetTaskRun(res.TaskRunID)
	if err != nil {
		t.Fatalf("GetTaskRun after Gate 3: %v", err)
	}
	if summary.State != string(taskrun.StateCompleted) || summary.Gate3ApprovalID != g3ID || summary.PendingCompleted {
		t.Fatalf("expected completed TaskRun with Gate3ApprovalID=%s, got %+v", g3ID, summary)
	}
}

func TestTaskRunGate3MismatchExpiresPending(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	planCommit, _, _ := setupTaskRunApprovedUpstream(t, a, "P1")
	writeMultiTurnClaude(t, a)

	res, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("StartTaskRunSession: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res.WSID))
	t.Cleanup(func() { _ = a.EndSession(res.WSID) })

	writeFile(t, filepath.Join(a.workspaceDir, "src", "app.sh"), "#!/bin/sh\necho ok\nexit 0\n")
	runGit(t, a, "add", "-A", "--", "src/")
	runGit(t, a, "commit", "-m", "implement T1")
	implHead := revParseHead(t, a)

	if _, err := a.RunImplementationEvidence(res.TaskRunID, "HEAD"); err != nil {
		t.Fatalf("RunImplementationEvidence: %v", err)
	}

	srv := newMockGitHubForgeServer(t, "acme", "workbench")
	configureAppForge(a, srv)
	appID := int64(42)
	srv.mu.Lock()
	srv.requiredChecks = []struct {
		Context string
		AppID   *int64
	}{{Context: "ci/test", AppID: &appID}}
	srv.checkRuns = []mockGitHubCheckRun{{
		ID: 1002, Name: "ci/test", AppID: appID, HeadSHA: implHead,
		Status: "completed", Conclusion: "success", StartedAt: "2026-10-01T00:00:00Z",
	}}
	srv.prs[1] = &mockGitHubPR{
		Number: 1, State: "open", HeadBranch: "feat/t1", BaseBranch: "main",
		HeadOID: implHead, BaseOID: planCommit,
		Body: "<!-- taskrun:" + res.TaskRunID + " -->",
	}
	srv.reviews[1] = []mockGitHubReview{{
		ID: 502, Login: "alice", State: "APPROVED", CommitID: implHead, SubmittedAt: "2026-10-01T00:10:00Z",
	}}
	srv.permissions["alice"] = "admin"
	srv.mu.Unlock()

	g3ID, err := a.SubmitGate3(Gate3SubmitInputDTO{TaskRunID: res.TaskRunID, PRNumber: 1})
	if err != nil {
		t.Fatalf("SubmitGate3: %v", err)
	}

	// Mutate PR head OID on Forge before GateDecide -> ErrGate3Mismatch -> Expired + TerminalCause.
	srv.mu.Lock()
	srv.prs[1].HeadOID = strings.Repeat("d", 40)
	srv.mu.Unlock()

	err = a.GateDecide(g3ID, "approved", "stale pr", nil)
	if !errors.Is(err, gatepolicy.ErrGate3Mismatch) {
		t.Fatalf("expected ErrGate3Mismatch when PR head drifted, got %v", err)
	}
	gates, err := a.GateList()
	if err != nil {
		t.Fatal(err)
	}
	gEntry := findGateEntry(gates, g3ID)
	if gEntry == nil || gEntry.State != "expired" || gEntry.TerminalCause == "" {
		t.Fatalf("expected Gate 3 request to transition to expired with TerminalCause, got %+v", gEntry)
	}
}

// ---- rev7 Full-Review Re-Read Anti-Drop Test ----

func TestGate3Rev7AntiDrop_EligibleChangesRequestedFailsClosed(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	planCommit, _, _ := setupTaskRunApprovedUpstream(t, a, "P1")
	writeMultiTurnClaude(t, a)

	res, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("StartTaskRunSession: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res.WSID))
	t.Cleanup(func() { _ = a.EndSession(res.WSID) })

	writeFile(t, filepath.Join(a.workspaceDir, "src", "app.sh"), "#!/bin/sh\nexit 0\n")
	runGit(t, a, "add", "-A", "--", "src/")
	runGit(t, a, "commit", "-m", "impl ready")
	implHead := revParseHead(t, a)

	if _, err := a.RunImplementationEvidence(res.TaskRunID, "HEAD"); err != nil {
		t.Fatalf("RunImplementationEvidence: %v", err)
	}

	srv := newMockGitHubForgeServer(t, "acme", "workbench")
	configureAppForge(a, srv)
	appID := int64(42)
	srv.mu.Lock()
	srv.requiredChecks = []struct {
		Context string
		AppID   *int64
	}{{Context: "ci/test", AppID: &appID}}
	srv.checkRuns = []mockGitHubCheckRun{{
		ID: 2001, Name: "ci/test", AppID: appID, HeadSHA: implHead,
		Status: "completed", Conclusion: "success", StartedAt: "2026-10-01T00:00:00Z",
	}}
	srv.prs[10] = &mockGitHubPR{
		Number: 10, State: "open", HeadBranch: "feat/rev7", BaseBranch: "main",
		HeadOID: implHead, BaseOID: planCommit,
		Body: "<!-- taskrun:" + res.TaskRunID + " -->",
	}
	// Eligible reviewer alice approves, eligible reviewer bob requests changes.
	srv.reviews[10] = []mockGitHubReview{
		{ID: 601, Login: "alice", State: "APPROVED", CommitID: implHead, SubmittedAt: "2026-10-01T00:05:00Z"},
		{ID: 602, Login: "bob", State: "CHANGES_REQUESTED", CommitID: implHead, SubmittedAt: "2026-10-01T00:06:00Z"},
	}
	srv.permissions["alice"] = "admin"
	srv.permissions["bob"] = "write"
	srv.mu.Unlock()

	// 1. GetGate3Preview MUST fail closed and never return Ready=true.
	preview, err := a.GetGate3Preview(res.TaskRunID, 10, "", "")
	if err != nil {
		t.Fatalf("GetGate3Preview: %v", err)
	}
	if preview.Ready {
		t.Fatalf("rev7 anti-drop: GetGate3Preview must NOT be Ready when eligible reviewer has CHANGES_REQUESTED: %+v", preview)
	}
	if !strings.Contains(strings.Join(preview.Issues, "; "), "CHANGES_REQUESTED") {
		t.Fatalf("expected CHANGES_REQUESTED in preview.Issues, got %v", preview.Issues)
	}
	if _, err := a.SubmitGate3(Gate3SubmitInputDTO{TaskRunID: res.TaskRunID, PRNumber: 10}); err == nil {
		t.Fatal("SubmitGate3 must reject when eligible reviewer has CHANGES_REQUESTED")
	}

	// 2. Even if Gate 3 was submitted BEFORE bob's CHANGES_REQUESTED, GateDecide re-reads
	//    the full review list from Forge and MUST fail closed (never produce a false green!).
	srv.mu.Lock()
	srv.reviews[10] = []mockGitHubReview{
		{ID: 601, Login: "alice", State: "APPROVED", CommitID: implHead, SubmittedAt: "2026-10-01T00:05:00Z"},
	}
	srv.mu.Unlock()

	g3ID, err := a.SubmitGate3(Gate3SubmitInputDTO{TaskRunID: res.TaskRunID, PRNumber: 10})
	if err != nil {
		t.Fatalf("SubmitGate3 (before CR): %v", err)
	}

	srv.mu.Lock()
	srv.reviews[10] = append(srv.reviews[10], mockGitHubReview{
		ID: 602, Login: "bob", State: "CHANGES_REQUESTED", CommitID: implHead, SubmittedAt: "2026-10-01T00:06:00Z",
	})
	srv.mu.Unlock()

	err = a.GateDecide(g3ID, "approved", "try approve", nil)
	if err == nil {
		t.Fatal("rev7 anti-drop: GateDecide must fail closed when Forge has eligible CHANGES_REQUESTED")
	}
	if !errors.Is(err, gatepolicy.ErrGate3Mismatch) {
		t.Fatalf("expected ErrGate3Mismatch wrapped in decide error, got %v", err)
	}
	if summary, _ := a.GetTaskRun(res.TaskRunID); summary.State == string(taskrun.StateCompleted) {
		t.Fatalf("TaskRun must NOT be completed on rejected Gate 3: %+v", summary)
	}
}

// ---- RemoveSession taskrun_abandoned pre-deny_approvals & pending-completed block ----

func TestTaskRunRemoveSession_AbandonedPreDenyAndPendingCompletedBlock(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	_, _, _ = setupTaskRunApprovedUpstream(t, a, "P1")
	writeMultiTurnClaude(t, a)

	res, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("StartTaskRunSession: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res.WSID))
	_ = seedApproval(t, a, appcore.WSID(res.WSID))

	// Verify taskrun_abandoned is durably recorded BEFORE deny_approvals step runs.
	var stateAtDeny string
	a.hookRemoveStep = func(step string) {
		if step == "deny_approvals" {
			if sum, lerr := a.taskRunSvc.Lookup(res.TaskRunID); lerr == nil {
				stateAtDeny = string(sum.State)
			}
		}
	}
	if err := a.RemoveSession(res.WSID); err != nil {
		t.Fatalf("RemoveSession: %v", err)
	}
	a.hookRemoveStep = nil
	if stateAtDeny != string(taskrun.StateAbandoned) {
		t.Fatalf("expected TaskRun state=abandoned BEFORE deny_approvals, got %q", stateAtDeny)
	}
	sum, err := a.GetTaskRun(res.TaskRunID)
	if err != nil || sum.State != string(taskrun.StateAbandoned) {
		t.Fatalf("expected abandoned TaskRun, got %+v err=%v", sum, err)
	}

	// Start a second TaskRun session, mark pending-completed -> RemoveSession MUST block.
	res2, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("StartTaskRunSession #2: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(res2.WSID))
	appr2 := seedApproval(t, a, appcore.WSID(res2.WSID))

	a.workflowMu.Lock()
	if err := a.taskRunSvc.MarkPendingCompleted(res2.TaskRunID); err != nil {
		a.workflowMu.Unlock()
		t.Fatalf("MarkPendingCompleted: %v", err)
	}
	a.workflowMu.Unlock()

	if err := a.RemoveSession(res2.WSID); !errors.Is(err, taskrun.ErrPendingCompleted) {
		t.Fatalf("RemoveSession must fail with ErrPendingCompleted while pending-completed, got %v", err)
	}
	if a.pendingByID(appr2) == nil {
		t.Fatal("blocked RemoveSession must NOT deny pending approval")
	}
	if got := a.manager.SlotCount(contract.ProviderClaude); got != 1 {
		t.Fatalf("blocked RemoveSession must keep session slot, got %d", got)
	}

	// Complete TaskRun -> RemoveSession now succeeds cleanly.
	a.workflowMu.Lock()
	if err := a.taskRunSvc.CompleteTaskRun(res2.TaskRunID, "01ARZ3NDEKTSV4RRFFQ69G5G3B"); err != nil {
		a.workflowMu.Unlock()
		t.Fatalf("CompleteTaskRun: %v", err)
	}
	a.workflowMu.Unlock()

	if err := a.RemoveSession(res2.WSID); err != nil {
		t.Fatalf("RemoveSession after CompleteTaskRun: %v", err)
	}
}

func TestTaskRunStartupRepairedLatchNotSetOnError(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	_, _, _ = setupTaskRunApprovedUpstream(t, a, "P1")

	trSvc, err := a.ensureTaskRun()
	if err != nil {
		t.Fatalf("ensureTaskRun: %v", err)
	}
	a.workflowMu.Lock()
	snap, err := trSvc.BeginCreateTaskRun(taskrun.CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		a.workflowMu.Unlock()
		t.Fatalf("BeginCreateTaskRun: %v", err)
	}
	if _, err := trSvc.BindTaskRun(snap.TaskRunID, "ws-r4"); err != nil {
		a.workflowMu.Unlock()
		t.Fatalf("BindTaskRun: %v", err)
	}
	if err := trSvc.AbandonOnRemove("ws-r4", "user_removed"); err != nil {
		a.workflowMu.Unlock()
		t.Fatalf("AbandonOnRemove: %v", err)
	}
	a.workflowMu.Unlock()

	// Seed an untombstoned registry entry for ws-r4 and inject remove failure so Row 4 StartupRepair fails.
	stubReg := &stubRegistry{removeErr: errors.New("injected tombstone fail")}
	_ = stubReg.Put(wsregistry.Entry{WSID: "ws-r4", Provider: "claude", CreatedAt: "2026-10-01T00:00:00Z"})
	a.wsReg = stubReg

	a.workflowMu.Lock()
	_, rerr := a.ensureTaskRunRepairedLocked(trSvc)
	latchedAfterErr := a.taskRunStartupRepaired
	a.workflowMu.Unlock()
	if rerr == nil {
		t.Fatal("expected StartupRepair error when wsReg.Remove fails on Row 4")
	}
	if latchedAfterErr {
		t.Fatal("taskRunStartupRepaired must remain false when StartupRepair returns an error")
	}

	// Clear injected error, create a Row 1 un-bound TaskRun, and verify next call still runs StartupRepair (aborts Row 1).
	stubReg.mu.Lock()
	stubReg.removeErr = nil
	stubReg.mu.Unlock()
	a.workflowMu.Lock()
	createdSnap, err := trSvc.BeginCreateTaskRun(taskrun.CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		a.workflowMu.Unlock()
		t.Fatalf("BeginCreateTaskRun #2: %v", err)
	}
	rep, rerr2 := a.ensureTaskRunRepairedLocked(trSvc)
	latchedAfterOK := a.taskRunStartupRepaired
	a.workflowMu.Unlock()
	if rerr2 != nil {
		t.Fatalf("second ensureTaskRunRepairedLocked: %v", rerr2)
	}
	if !latchedAfterOK {
		t.Fatal("taskRunStartupRepaired must become true once StartupRepair succeeds")
	}
	if len(rep.AbortedCreated) != 1 || rep.AbortedCreated[0] != createdSnap.TaskRunID {
		t.Fatalf("expected retry of StartupRepair to abort Row 1 %s, got %+v", createdSnap.TaskRunID, rep)
	}
}

// ---- D2a VerifyAuditLog & Fail-Closed & Rollback Chain Integrity ----

func TestVerifyAuditLog_D2a(t *testing.T) {
	a, _ := newTestAppTaskRun(t)

	// Legacy prefix lines + chained lines -> valid verification via ResumeChainFromFile.
	auditPath := filepath.Join(a.stateDir, "audit.jsonl")
	legacyContent := `{"ts":"2026-09-01T00:00:00Z","kind":"legacy_event_1","data":{"x":1}}` + "\n" +
		`{"ts":"2026-09-01T00:00:01Z","kind":"legacy_event_2","data":{"x":2}}` + "\n"
	if err := os.WriteFile(auditPath, []byte(legacyContent), 0o644); err != nil {
		t.Fatal(err)
	}
	enableAudit(t, a)
	a.auditMu.Lock()
	a.auditChain = nil
	a.auditMu.Unlock()

	a.audit("chained_event_1", map[string]any{"ok": true})
	a.audit("chained_event_2", map[string]any{"n": 2})

	res, err := a.VerifyAuditLog()
	if err != nil {
		t.Fatalf("VerifyAuditLog(valid): %v", err)
	}
	if !res.Valid || res.TotalLines != 4 || res.LegacyLines != 2 || res.ChainedLines != 2 ||
		res.FirstChainedLine != 3 || res.LastSeq != 2 || res.LastHash == "" {
		t.Fatalf("unexpected AuditVerifyResultDTO: %+v", res)
	}

	// Tamper with a chained line -> VerifyAuditLog MUST fail closed.
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(raw), `"chained_event_1"`, `"tampered_event"`, 1)
	if tampered == string(raw) {
		t.Fatal("failed to tamper audit line")
	}
	if err := os.WriteFile(auditPath, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	badRes, err := a.VerifyAuditLog()
	if err == nil || badRes.Valid || badRes.Error == "" {
		t.Fatalf("VerifyAuditLog must fail on tampered line, got res=%+v err=%v", badRes, err)
	}
}

func TestAuditFailClosedOnCorruptChain_D2a(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	auditPath := filepath.Join(a.stateDir, "audit.jsonl")

	// Seed a valid chained log, then tamper by appending an un-chained line.
	enableAudit(t, a)
	a.audit("initial_event", map[string]any{"n": 1})
	a.auditMu.Lock()
	a.auditChain = nil
	a.auditMu.Unlock()

	f, err := os.OpenFile(auditPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"ts":"2026-09-01T00:00:02Z","kind":"injected_unchained","data":{}}` + "\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	beforeBytes, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}

	// Subsequent App.audit and auditWriter.Write MUST fail closed without appending
	// un-chained lines or resetting chain_seq=1.
	a.audit("must_not_append", map[string]any{"n": 2})
	if n, werr := a.auditWriterFor().Write([]byte(`{"kind":"must_not_write"}` + "\n")); werr == nil || n != 0 {
		t.Fatalf("auditWriter.Write must fail closed on corrupt chain, got n=%d err=%v", n, werr)
	}

	afterBytes, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != string(beforeBytes) {
		t.Fatalf("App.audit/auditWriter must not append to corrupt audit log:\nbefore:\n%s\nafter:\n%s", beforeBytes, afterBytes)
	}
	if !strings.Contains(a.startupErrText(), "不變量破壞") {
		t.Fatalf("expected invariant-broken notice in startupErrText, got %q", a.startupErrText())
	}
}

func TestReadyAckRollbackPreservesAuditChainAndVerifyFile_D2a(t *testing.T) {
	runCase := func(t *testing.T, name string, injectFailure func(a *App)) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			a, _ := newTestApp(t)
			enableAudit(t, a)
			a.publishWorkspace(a.workspaceDir, "env")
			a.startupData.publishReady()

			a.audit("startup", map[string]any{"marker": name})
			a.auditMu.Lock()
			seqBefore, hashBefore := a.auditChain.State()
			a.auditMu.Unlock()
			if seqBefore != 1 || hashBefore == "" {
				t.Fatalf("precondition failed: expected seq=1 and non-empty hash, got seq=%d hash=%q", seqBefore, hashBefore)
			}

			auditPath := filepath.Join(a.stateDir, "audit.jsonl")
			priorRaw, err := os.ReadFile(auditPath)
			if err != nil {
				t.Fatal(err)
			}

			injectFailure(a)
			if err := a.ReadyAck(); err == nil {
				t.Fatal("expected ReadyAck to fail under injected failure")
			}

			afterFailRaw, err := os.ReadFile(auditPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(afterFailRaw) != string(priorRaw) {
				t.Fatalf("audit.jsonl not rolled back cleanly:\ngot:  %q\nwant: %q", afterFailRaw, priorRaw)
			}

			a.auditMu.Lock()
			seqAfterFail, hashAfterFail := a.auditChain.State()
			a.auditMu.Unlock()
			if seqAfterFail != seqBefore || hashAfterFail != hashBefore {
				t.Fatalf("auditChain state advanced across rollback: got (%d, %q), want (%d, %q)",
					seqAfterFail, hashAfterFail, seqBefore, hashBefore)
			}

			a.hookAuditErrSync = nil
			a.hookAuditErrWrite = nil
			if err := a.ReadyAck(); err != nil {
				t.Fatalf("ReadyAck retry after rollback failed: %v", err)
			}

			res, err := audit.VerifyFile(auditPath)
			if err != nil {
				t.Fatalf("audit.VerifyFile failed after rollback+retry: %v", err)
			}
			if !res.Valid || res.TotalLines != 2 || res.ChainedLines != 2 || res.LastSeq != 2 {
				t.Fatalf("unexpected VerifyFile result after rollback+retry: %+v", res)
			}
			dto, err := a.VerifyAuditLog()
			if err != nil || !dto.Valid || dto.TotalLines != 2 || dto.ChainedLines != 2 || dto.LastSeq != 2 {
				t.Fatalf("VerifyAuditLog failed after rollback+retry: dto=%+v err=%v", dto, err)
			}
		})
	}

	runCase(t, "sync_failure", func(a *App) {
		a.hookAuditErrSync = func(_ *os.File) error {
			return errors.New("injected sync failure")
		}
	})
	runCase(t, "partial_write_failure", func(a *App) {
		a.hookAuditErrWrite = func(f *os.File, p []byte) error {
			if len(p) <= 7 {
				return errors.New("unexpectedly short payload")
			}
			if _, err := f.Write(p[:7]); err != nil {
				return err
			}
			return errors.New("injected partial write failure")
		}
	})
}

func TestAuditOpenStateWritersFailsClosedOnCorruptChain_D2a(t *testing.T) {
	a := auditLifecycleApp(t)
	auditPath := filepath.Join(a.stateDir, "audit.jsonl")
	corrupt := `{"ts":"2026-09-01T00:00:00Z","kind":"startup","data":{},"chain_v":1,"chain_seq":1,"prev_hash":"sha256:genesis","entry_hash":"sha256:` + strings.Repeat("0", 64) + `"}` + "\n"
	if err := os.WriteFile(auditPath, []byte(corrupt), 0o644); err != nil {
		t.Fatal(err)
	}
	lease := acquireLease(t, a)
	if a.openStateWriters(lease) {
		t.Fatal("openStateWriters must fail closed when audit.jsonl chain is corrupt")
	}
	if a.auditState != auditUnavailable || a.auditF != nil || a.auditChain != nil {
		t.Fatalf("failed openStateWriters must leave audit writer unavailable, got state=%d f=%v chain=%v",
			a.auditState, a.auditF != nil, a.auditChain != nil)
	}
	if a.registry != nil || a.eventSink != nil || a.manager != nil {
		t.Fatalf("failed openStateWriters must not open downstream writers")
	}
	if !strings.Contains(a.startupErrText(), "稽核雜湊鏈驗證失敗") {
		t.Fatalf("expected startup blocker message for corrupt chain, got %q", a.startupErrText())
	}
}

func TestAuditOpenStateWritersFailsClosedOnMissingTrailingNewline_D2a(t *testing.T) {
	chainedLine, err := audit.FormatChainedLine(0, "", []byte(`{"ts":"2026-09-01T00:00:00Z","kind":"startup","data":{}}`))
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		content []byte
	}{
		{
			name:    "legacy_without_trailing_newline",
			content: []byte(`{"ts":"2026-09-01T00:00:00Z","kind":"legacy_boot","data":{}}`),
		},
		{
			name:    "chained_without_trailing_newline",
			content: chainedLine.RawLine,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := auditLifecycleApp(t)
			auditPath := filepath.Join(a.stateDir, "audit.jsonl")
			if err := os.WriteFile(auditPath, tc.content, 0o644); err != nil {
				t.Fatal(err)
			}
			lease := acquireLease(t, a)
			if a.openStateWriters(lease) {
				t.Fatal("openStateWriters must fail closed when audit.jsonl is missing trailing newline")
			}
			if a.auditState != auditUnavailable || a.auditF != nil || a.auditChain != nil {
				t.Fatalf("failed openStateWriters must leave audit writer unavailable, got state=%d f=%v chain=%v",
					a.auditState, a.auditF != nil, a.auditChain != nil)
			}
			if a.registry != nil || a.eventSink != nil || a.manager != nil {
				t.Fatalf("failed openStateWriters must not open downstream writers")
			}
			if !strings.Contains(a.startupErrText(), "稽核雜湊鏈驗證失敗") {
				t.Fatalf("expected startup blocker message, got %q", a.startupErrText())
			}
		})
	}
}

func TestAuditWriterDoesNotFallbackOnPartialWriteIOError_D2a(t *testing.T) {
	runPartialCase := func(t *testing.T, name string, returnErr error, wantErrIs error) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			a, _ := newTestApp(t)
			enableAudit(t, a)
			a.audit("startup", map[string]any{"marker": name})

			a.auditMu.Lock()
			seqBefore, hashBefore := a.auditChain.State()
			a.auditMu.Unlock()

			auditPath := filepath.Join(a.stateDir, "audit.jsonl")
			priorRaw, err := os.ReadFile(auditPath)
			if err != nil {
				t.Fatal(err)
			}

			// First write leaves partial bytes on disk and fails; second write would succeed
			// if auditWriter wrongly fell back to cli-stream.
			writeCalls := 0
			a.hookAuditWriterWrite = func(f *os.File, p []byte) (int, error) {
				writeCalls++
				if writeCalls == 1 {
					if len(p) <= 7 {
						t.Fatalf("payload unexpectedly short: %d", len(p))
					}
					n, werr := f.Write(p[:7])
					if werr != nil {
						return n, werr
					}
					return n, returnErr
				}
				return f.Write(p)
			}

			input := []byte(`{"ts":"2026-12-06T00:00:00Z","kind":"broker_event","data":{"id":"req-1"}}` + "\n")
			n, werr := a.auditWriterFor().Write(input)
			if werr == nil || n != 0 {
				t.Fatalf("auditWriter.Write must return (0, err) on partial write, got (%d, %v)", n, werr)
			}
			if wantErrIs != nil && !errors.Is(werr, wantErrIs) {
				t.Fatalf("expected errors.Is(%v), got %v", wantErrIs, werr)
			}
			if writeCalls != 1 {
				t.Fatalf("auditWriter.Write must not retry via cli-stream fallback after I/O error, got %d write calls", writeCalls)
			}

			a.auditMu.Lock()
			seqAfter, hashAfter := a.auditChain.State()
			a.auditMu.Unlock()
			if seqAfter != seqBefore || hashAfter != hashBefore {
				t.Fatalf("auditChain state must not advance on write error: got (%d, %q), want (%d, %q)",
					seqAfter, hashAfter, seqBefore, hashBefore)
			}
			if !strings.Contains(a.startupErrText(), "不變量破壞") {
				t.Fatalf("expected invariant-broken notice in startupErrText, got %q", a.startupErrText())
			}

			afterRaw, err := os.ReadFile(auditPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(afterRaw), "cli-stream") {
				t.Fatalf("audit.jsonl must not contain cli-stream fallback entry after I/O error:\n%s", afterRaw)
			}
			if string(afterRaw) != string(priorRaw) {
				t.Fatalf("partial write must be rolled back cleanly:\ngot:  %q\nwant: %q", afterRaw, priorRaw)
			}
			res, err := audit.VerifyFile(auditPath)
			if err != nil || !res.Valid || res.TotalLines != 1 || res.LastSeq != 1 {
				t.Fatalf("audit.VerifyFile failed after partial-write rollback: res=%+v err=%v", res, err)
			}
		})
	}

	injectedErr := errors.New("injected partial write error")
	runPartialCase(t, "partial_write_with_error", injectedErr, injectedErr)
	runPartialCase(t, "short_write_without_error", nil, io.ErrShortWrite)

	// Non-object / invalid-JSON / reserved-field inputs still wrap as cli-stream when I/O succeeds.
	t.Run("invalid_or_reserved_inputs_use_cli_stream_wrapper", func(t *testing.T) {
		a, _ := newTestApp(t)
		enableAudit(t, a)
		auditPath := filepath.Join(a.stateDir, "audit.jsonl")

		payload := strings.Join([]string{
			`plain stderr line`,
			`[1,2,3]`,
			`{"kind":"reserved","chain_seq":99}`,
			`{"ts":"2026-12-06T00:00:01Z","kind":"direct_json","data":{"ok":true}}`,
		}, "\n") + "\n"
		n, err := a.auditWriterFor().Write([]byte(payload))
		if err != nil || n != len(payload) {
			t.Fatalf("auditWriter.Write failed: n=%d err=%v", n, err)
		}

		res, err := audit.VerifyFile(auditPath)
		if err != nil || !res.Valid || res.TotalLines != 4 || res.ChainedLines != 4 || res.LastSeq != 4 {
			t.Fatalf("VerifyFile after mixed auditWriter inputs failed: res=%+v err=%v", res, err)
		}
		raw, err := os.ReadFile(auditPath)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		if len(lines) != 4 {
			t.Fatalf("expected 4 lines, got %d", len(lines))
		}
		for i := 0; i < 3; i++ {
			if !strings.Contains(lines[i], `"kind":"cli-stream"`) {
				t.Fatalf("line %d expected cli-stream fallback, got: %s", i+1, lines[i])
			}
		}
		if !strings.Contains(lines[3], `"kind":"direct_json"`) {
			t.Fatalf("line 4 expected direct_json passthrough, got: %s", lines[3])
		}
	})
}
