package main

import (
	"context"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/audit"
	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/forge"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/gatepolicy"
	"github.com/slam0504/sdlc-workbench/internal/ports"
	"github.com/slam0504/sdlc-workbench/internal/recorder"
	"github.com/slam0504/sdlc-workbench/internal/taskrun"
	"github.com/slam0504/sdlc-workbench/internal/wirelog"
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

// ---- D4 Admission Status & App Integration ----

func TestAdmissionStatus_D4(t *testing.T) {
	a, _ := newTestAppTaskRun(t)

	a.admission = appcore.NewAdmissionController(appcore.AdmissionConfig{
		DefaultMaxSessionsPerProvider: 2,
		MaxConcurrentEvidenceRuns:     1,
		MaxContextBytes:               64 * 1024,
		MaxLogBytes:                   1024 * 1024,
		Clock:                         func() time.Time { return time.Unix(1700000000, 0).UTC() },
	})

	w1, err := a.CreateSession("claude", "s1")
	if err != nil {
		t.Fatalf("CreateSession #1: %v", err)
	}
	w2, err := a.CreateSession("claude", "s2")
	if err != nil {
		t.Fatalf("CreateSession #2: %v", err)
	}
	if _, err := a.CreateSession("claude", "s3"); !errors.Is(err, appcore.ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected on 3rd session over cap 2, got %v", err)
	}

	snap, err := a.AdmissionStatus()
	if err != nil {
		t.Fatalf("AdmissionStatus: %v", err)
	}
	if snap.ActiveByProvider["claude"] != 2 || snap.ActiveEvidenceSlots != 0 {
		t.Fatalf("unexpected AdmissionStatus after 2 creates: %+v", snap)
	}

	slot, err := a.admission.AcquireEvidenceSlot()
	if err != nil {
		t.Fatalf("AcquireEvidenceSlot: %v", err)
	}
	snapBusy, err := a.AdmissionStatus()
	if err != nil || snapBusy.ActiveEvidenceSlots != 1 {
		t.Fatalf("expected ActiveEvidenceSlots=1 while held, got %+v err=%v", snapBusy, err)
	}
	if _, err := a.RunImplementationEvidence("01ARZ3NDEKTSV4RRFFQ69G5FAV", "HEAD"); !errors.Is(err, appcore.ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected when evidence slots saturated, got %v", err)
	}
	slot.Release()

	snapReleased, err := a.AdmissionStatus()
	if err != nil || snapReleased.ActiveEvidenceSlots != 0 {
		t.Fatalf("expected ActiveEvidenceSlots=0 after Release, got %+v err=%v", snapReleased, err)
	}

	_ = a.RemoveSession(w1)
	_ = a.RemoveSession(w2)
	snapEmpty, err := a.AdmissionStatus()
	if err != nil || snapEmpty.ActiveByProvider["claude"] != 0 {
		t.Fatalf("expected 0 active claude sessions after RemoveSession, got %+v err=%v", snapEmpty, err)
	}
}

func TestAdmissionAppIntegrationBoundaries_D4(t *testing.T) {
	t.Run("create_rollback_releases_admission_slot", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		a.admission = appcore.NewAdmissionController(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
		})

		a.hookForceCommitCreateError = errors.New("injected commitCreate failure")
		if _, err := a.CreateSession("claude", "fail-commit"); err == nil {
			t.Fatal("expected CreateSession to fail on injected commitCreate error")
		}
		a.hookForceCommitCreateError = nil

		snap, err := a.AdmissionStatus()
		if err != nil || snap.ActiveByProvider["claude"] != 0 {
			t.Fatalf("failed CreateSession must release admission slot, got snap=%+v err=%v", snap, err)
		}

		// Subsequent CreateSession succeeds using the released slot.
		w, err := a.CreateSession("claude", "ok-after-rollback")
		if err != nil {
			t.Fatalf("CreateSession after rollback failed: %v", err)
		}
		_ = a.RemoveSession(w)
	})

	t.Run("context_log_and_idle_parking_bounds", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
		a.admission = appcore.NewAdmissionController(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               16,
			MaxLogBytes:                   20,
			Clock:                         func() time.Time { return now },
		})

		w1, err := a.CreateSession("claude", "s1")
		if err != nil {
			t.Fatalf("CreateSession s1: %v", err)
		}

		// Oversized prompt in StartSession and SendMessage must be rejected by CheckContextBytes.
		if err := a.StartSession(w1, strings.Repeat("x", 17), "", "", "", ""); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("StartSession oversized prompt must fail with ErrAdmissionRejected, got %v", err)
		}
		if err := a.SendMessage(w1, strings.Repeat("y", 17)); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("SendMessage oversized prompt must fail with ErrAdmissionRejected, got %v", err)
		}

		// Park s1 via idle timeout, then admit s2 using freed active slot.
		now = now.Add(6 * time.Minute)
		parked := a.admission.ParkIdle()
		if len(parked) != 1 || string(parked[0]) != w1 {
			t.Fatalf("expected [%s] parked, got %v", w1, parked)
		}
		w2, err := a.CreateSession("claude", "s2")
		if err != nil {
			t.Fatalf("CreateSession s2 while s1 parked: %v", err)
		}

		// Waking parked s1 via StartSession/SendMessage while active cap (1) is occupied by s2 must reject.
		if err := a.StartSession(w1, "hi", "", "", "", ""); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("StartSession on parked s1 at cap must reject, got %v", err)
		}
		if err := a.SendMessage(w1, "hi"); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("SendMessage on parked s1 at cap must reject, got %v", err)
		}

		// Release s2, then verify failed SendMessage (no active host) does NOT wake parked s1 or consume log budget,
		// and log-check rejection also leaves s1 parked.
		if err := a.RemoveSession(w2); err != nil {
			t.Fatalf("RemoveSession s2: %v", err)
		}
		if err := a.SendMessage(w1, strings.Repeat("b", 21)); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("oversized log SendMessage (21 > 20) must reject, got %v", err)
		}
		if st, ok := a.admission.SessionState(appcore.WSID(w1)); !ok || st != appcore.AdmissionSessionParked {
			t.Fatalf("log-check rejection must not wake parked s1, got state=%q ok=%v", st, ok)
		}
		for range 3 {
			err := a.SendMessage(w1, strings.Repeat("a", 12))
			if err == nil || errors.Is(err, appcore.ErrAdmissionRejected) {
				t.Fatalf("expected non-admission error (no active claude session), got %v", err)
			}
			if st, ok := a.admission.SessionState(appcore.WSID(w1)); !ok || st != appcore.AdmissionSessionParked {
				t.Fatalf("failed SendMessage without active host must not wake parked s1, got state=%q ok=%v", st, ok)
			}
			if used, _ := a.admission.SessionLogBytes(appcore.WSID(w1)); used != 0 {
				t.Fatalf("failed SendMessage must not consume log budget, got %d", used)
			}
		}
	})

	t.Run("run_evidence_slot_saturation_and_restore_admits", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		a.admission = appcore.NewAdmissionController(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 2,
			MaxConcurrentEvidenceRuns:     1,
		})

		slot, err := a.admission.AcquireEvidenceSlot()
		if err != nil {
			t.Fatalf("AcquireEvidenceSlot: %v", err)
		}
		if _, err := a.RunEvidence("G2-1", "P1", "T1", "HEAD", "expected_red", ""); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("RunEvidence must reject when evidence slots saturated, got %v", err)
		}
		slot.Release()

		// Create one session, reset manager/admission, and verify loadSessionRegistry admits restored session.
		a2, ui2 := newTestAppTaskRun(t)
		a2.admission = appcore.NewAdmissionController(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
		})
		w1, err := a2.CreateSession("claude", "persist-me")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		a2.admission = appcore.NewAdmissionController(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
		})
		a2.manager = appcore.New(appcore.Config{Sink: nullSink{}, Emit: ui2.emitEnv})
		if _, err := a2.loadSessionRegistry(); err != nil {
			t.Fatalf("loadSessionRegistry: %v", err)
		}
		snap, err := a2.AdmissionStatus()
		if err != nil || snap.ActiveByProvider["claude"] != 1 {
			t.Fatalf("loadSessionRegistry must admit restored session %s, got snap=%+v err=%v", w1, snap, err)
		}
		if _, err := a2.CreateSession("claude", "over-cap-after-restore"); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("expected ErrAdmissionRejected after restore filled cap 1, got %v", err)
		}
	})
}

func TestAdmissionFailedSendDoesNotWakeOrExhaustBudget_D4(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	now := time.Date(2026, 12, 6, 1, 0, 0, 0, time.UTC)
	a.configureAdmission(appcore.AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
		IdleTimeout:                   5 * time.Minute,
		MaxContextBytes:               64,
		MaxLogBytes:                   20,
		Clock:                         func() time.Time { return now },
	})

	w1, err := a.CreateSession("claude", "park-retry")
	if err != nil {
		t.Fatalf("CreateSession w1: %v", err)
	}
	now = now.Add(6 * time.Minute)
	if parked := a.admission.ParkIdle(); len(parked) != 1 || string(parked[0]) != w1 {
		t.Fatalf("expected [%s] parked, got %v", w1, parked)
	}

	// Failed StartSession (missing claude CLI binary) must roll back wake & budget across retries.
	for range 4 {
		err := a.StartSession(w1, strings.Repeat("p", 12), "", "", "", "")
		if err == nil || errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("expected non-admission start failure, got %v", err)
		}
		if st, _ := a.admission.SessionState(appcore.WSID(w1)); st != appcore.AdmissionSessionParked {
			t.Fatalf("failed StartSession must leave %s parked, got %q", w1, st)
		}
		if used, _ := a.admission.SessionLogBytes(appcore.WSID(w1)); used != 0 {
			t.Fatalf("failed StartSession must not consume log budget, got %d", used)
		}
	}

	// Concurrent StartSession race on parked w1 with missing CLI binary leaves admission clean.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = a.StartSession(w1, "hello", "", "", "", "")
		}()
	}
	wg.Wait()
	if st, _ := a.admission.SessionState(appcore.WSID(w1)); st != appcore.AdmissionSessionParked {
		t.Fatalf("concurrent failed StartSession must keep %s parked, got %q", w1, st)
	}
	if used, _ := a.admission.SessionLogBytes(appcore.WSID(w1)); used != 0 {
		t.Fatalf("concurrent failed StartSession must not consume log budget, got %d", used)
	}
}

func TestAdmissionStartSessionAndResumeTaskRunFullContextConsistency_D4(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	_, _, settingsJSON := setupTaskRunApprovedUpstream(t, a, "P1")
	writeMultiTurnClaude(t, a)

	res, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{
		PlanID: "P1",
		TaskID: "T1",
		Prompt: "ok",
	})
	if err != nil {
		t.Fatalf("StartTaskRunSession: %v", err)
	}
	t.Cleanup(func() { _ = a.EndSession(res.WSID) })
	waitTurnSettled(t, a, appcore.WSID(res.WSID))
	if err := a.EndSession(res.WSID); err != nil {
		t.Fatalf("EndSession: %v", err)
	}

	// Set MaxContextBytes larger than small prompt ("hi"=2), smaller than len(settingsJSON)+2.
	if len(settingsJSON) <= 10 {
		t.Fatalf("expected non-trivial settingsJSON, got %q", settingsJSON)
	}
	a.configureAdmission(appcore.AdmissionConfig{
		DefaultMaxSessionsPerProvider: 2,
		MaxContextBytes:               len(settingsJSON) - 1,
		MaxLogBytes:                   1024 * 1024,
	})
	if err := a.admission.AdmitSession(contract.ProviderClaude, appcore.WSID(res.WSID)); err != nil {
		t.Fatal(err)
	}

	if _, err := a.ResumeTaskRunSession(res.WSID, "hi", ""); !errors.Is(err, appcore.ErrAdmissionRejected) {
		t.Fatalf("ResumeTaskRunSession must reject full TaskRun context > MaxContextBytes, got %v", err)
	}
	if err := a.StartSession(res.WSID, "hi", "", "", "P1/T1", ""); !errors.Is(err, appcore.ErrAdmissionRejected) {
		t.Fatalf("StartSession must also reject full TaskRun context > MaxContextBytes, got %v", err)
	}
}

func TestAdmissionLoadSessionRegistryEnforcesCapAndCompensates_D4(t *testing.T) {
	t.Run("rejects_over_cap_without_untracked_sessions", func(t *testing.T) {
		a, ui := newTestAppTaskRun(t)
		enableAudit(t, a)
		if _, err := a.CreateSession("claude", "s1"); err != nil {
			t.Fatalf("CreateSession s1: %v", err)
		}
		if _, err := a.CreateSession("claude", "s2"); err != nil {
			t.Fatalf("CreateSession s2: %v", err)
		}

		// Simulate restart with cap=1 while registry holds 2 live claude sessions.
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
		})
		a.manager = appcore.New(appcore.Config{Sink: a.newAdmissionSink(nullSink{}), Emit: ui.emitEnv})
		a.wsReg = nil

		_, err := a.loadSessionRegistry()
		if !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("expected ErrAdmissionRejected when restoring 2 sessions at cap=1, got %v", err)
		}
		if got := a.manager.SlotCount(contract.ProviderClaude); got != 0 {
			t.Fatalf("Manager must have 0 restored slots on rejection (no untracked sessions), got %d", got)
		}
		snap, serr := a.AdmissionStatus()
		if serr != nil || snap.ActiveByProvider["claude"] != 0 {
			t.Fatalf("AdmissionController must have 0 tracked sessions on rejection, got snap=%+v err=%v", snap, serr)
		}
		rawAudit, rerr := os.ReadFile(filepath.Join(a.stateDir, "audit.jsonl"))
		if rerr != nil || !strings.Contains(string(rawAudit), "session_registry_admission_rejected") {
			t.Fatalf("expected session_registry_admission_rejected audit entry, err=%v audit=%s", rerr, rawAudit)
		}
	})

	t.Run("compensates_release_when_restore_dormant_fails", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		w1, err := a.CreateSession("claude", "s1")
		if err != nil {
			t.Fatalf("CreateSession s1: %v", err)
		}
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 2,
		})
		_ = a.manager.Close() // Force RestoreDormant to fail with ErrClosed.

		if _, err := a.loadSessionRegistry(); err == nil {
			t.Fatal("expected loadSessionRegistry to fail when manager is closed")
		}
		if _, tracked := a.admission.SessionState(appcore.WSID(w1)); tracked {
			t.Fatalf("failed RestoreDormant must compensate via ReleaseSession for %s", w1)
		}
	})
}

func TestAdmissionTaskRunRollbackPreservesTrackingOnRemoveFailure_D4(t *testing.T) {
	a, _ := newTestAppTaskRun(t)
	enableAudit(t, a)
	a.configureAdmission(appcore.AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
	})

	wsid, err := a.createSessionImpl(string(contract.ProviderClaude), "P1/T1")
	if err != nil {
		t.Fatalf("createSessionImpl: %v", err)
	}
	w := appcore.WSID(wsid)
	// Move slot out of idle so manager.RemoveSession fails with ErrSessionNotIdle.
	if _, err := a.manager.BeginNewSessionSubmit(w, "P1/T1"); err != nil {
		t.Fatalf("BeginNewSessionSubmit: %v", err)
	}

	rbErr := a.rollbackTaskRunWSID(w, "TR-ROLLBACK-1")
	if !errors.Is(rbErr, appcore.ErrSessionNotIdle) {
		t.Fatalf("expected ErrSessionNotIdle from rollbackTaskRunWSID, got %v", rbErr)
	}
	if _, tracked := a.admission.SessionState(w); !tracked {
		t.Fatalf("admission must retain tracking for %s when manager.RemoveSession fails", w)
	}
	if _, err := a.CreateSession("claude", "must-still-respect-cap"); !errors.Is(err, appcore.ErrAdmissionRejected) {
		t.Fatalf("retained slot must still count toward cap 1, got %v", err)
	}
	rawAudit, rerr := os.ReadFile(filepath.Join(a.stateDir, "audit.jsonl"))
	if rerr != nil || !strings.Contains(string(rawAudit), "taskrun_rollback_remove_failed") {
		t.Fatalf("expected taskrun_rollback_remove_failed audit entry, err=%v audit=%s", rerr, rawAudit)
	}
}

func TestAdmissionRealLogVolumeAndStartTaskRunInitialLogCheck_D4(t *testing.T) {
	t.Run("small_prompt_large_provider_output_blocks_next_turn", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		enableAudit(t, a)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 2,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024,
		})

		// Fake multi-turn Claude CLI that emits multiple large >1500 byte assistant messages.
		largeText := strings.Repeat("Z", 1600)
		bin := filepath.Join(a.toolsDir(), "claude-cli", "node_modules", ".bin", "claude")
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
echo '{"type":"system","subtype":"init","session_id":"sess-large-log"}'
for i in 1 2 3 4 5; do
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}'
done
echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
while IFS= read -r line; do
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}'
  echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
done
`, largeText)
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		w, err := a.CreateSession("claude", "large-log")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		t.Cleanup(func() { _ = a.EndSession(w) })

		if err := a.StartSession(w, "hi", "", "claude-large-log", "large-log", ""); err != nil {
			t.Fatalf("StartSession small prompt: %v", err)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		used, ok := a.admission.SessionLogBytes(appcore.WSID(w))
		if !ok || used > 1024 {
			t.Fatalf("expected bounded log bytes <= 1024, got used=%d ok=%v", used, ok)
		}
		if !a.admission.SessionLogExceeded(appcore.WSID(w)) {
			t.Fatal("expected SessionLogExceeded == true after oversized output")
		}
		recStat1, err := os.Stat(filepath.Join(a.stateDir, "recordings", "claude-large-log.ndjson"))
		if err != nil {
			t.Fatalf("stat recording: %v", err)
		}
		evStat1, err := os.Stat(filepath.Join(a.stateDir, "events.jsonl"))
		if err != nil {
			t.Fatalf("stat events.jsonl: %v", err)
		}
		if recStat1.Size() == 0 || evStat1.Size() == 0 {
			t.Fatalf("expected initial small output to be written before limit, got rec=%d events=%d",
				recStat1.Size(), evStat1.Size())
		}
		// events.jsonl may exceed MaxLogBytes by at most one small terminal state_change
		// envelope (~200 bytes) so replayindex closes the turn cleanly.
		if recStat1.Size() > 1024 || evStat1.Size() > 1024+512 {
			t.Fatalf("expected bounded recording (<=1024) and events sizes (<=1536), got rec=%d events=%d",
				recStat1.Size(), evStat1.Size())
		}

		// Emitting additional oversized events must NOT grow events.jsonl on disk.
		for range 5 {
			_ = a.manager.Emit(appcore.WSID(w), contract.Event{
				Provider: contract.ProviderClaude,
				Kind:     contract.KindMessage,
				Role:     "assistant",
				Text:     largeText,
				Raw:      []byte(`{"type":"assistant","text":"` + largeText + `"}`),
			})
		}
		evStat2, err := os.Stat(filepath.Join(a.stateDir, "events.jsonl"))
		if err != nil {
			t.Fatalf("stat events.jsonl after extra writes: %v", err)
		}
		if evStat2.Size() != evStat1.Size() {
			t.Fatalf("events.jsonl must stop growing once MaxLogBytes exceeded: before=%d after=%d",
				evStat1.Size(), evStat2.Size())
		}

		if err := a.SendMessage(w, "ok"); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("subsequent tiny turn must be rejected after log volume exceeded, got %v", err)
		}
		rawAudit, rerr := os.ReadFile(filepath.Join(a.stateDir, "audit.jsonl"))
		if rerr != nil || !strings.Contains(string(rawAudit), "admission_log_limit_exceeded") {
			t.Fatalf("expected admission_log_limit_exceeded audit entry, err=%v audit=%s", rerr, rawAudit)
		}
	})

	t.Run("wire_log_stops_growing_after_exceeding_max_log_bytes", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		enableAudit(t, a)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 2,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   512,
		})

		w, err := a.CreateSession("codex", "wire-bounded")
		if err != nil {
			t.Fatalf("CreateSession codex: %v", err)
		}
		gen, err := a.newWireGeneration()
		if err != nil {
			t.Fatalf("newWireGeneration: %v", err)
		}
		t.Cleanup(func() { _ = gen.Finalize(recorder.Meta{Provider: "codex"}) })

		a.mu.Lock()
		if a.codexThreadWSID == nil {
			a.codexThreadWSID = map[string]appcore.WSID{}
		}
		a.codexThreadWSID["thread-bounded"] = appcore.WSID(w)
		a.mu.Unlock()

		smallFrame := []byte(`{"method":"item/delta","params":{"threadId":"thread-bounded","text":"hi"}}`)
		if err := gen.Line(wirelog.DirServerToClient, smallFrame); err != nil {
			t.Fatalf("initial wire frame: %v", err)
		}
		wirePath := filepath.Join(a.wireLogDir(), gen.ID()+".jsonl")
		statBefore, err := os.Stat(wirePath)
		if err != nil {
			t.Fatalf("stat wire log: %v", err)
		}

		largeFrame := []byte(fmt.Sprintf(`{"method":"item/delta","params":{"threadId":"thread-bounded","text":"%s"}}`, strings.Repeat("W", 900)))
		for i := range 5 {
			if err := gen.Line(wirelog.DirServerToClient, largeFrame); err != nil {
				t.Fatalf("suppressed wire frame #%d returned error: %v", i, err)
			}
		}
		statAfter, err := os.Stat(wirePath)
		if err != nil {
			t.Fatalf("stat wire log after oversized frames: %v", err)
		}
		if statAfter.Size() != statBefore.Size() {
			t.Fatalf("wire log must stop growing after MaxLogBytes exceeded: before=%d after=%d",
				statBefore.Size(), statAfter.Size())
		}
		if !a.admission.SessionLogExceeded(appcore.WSID(w)) {
			t.Fatal("expected SessionLogExceeded == true for codex wire log")
		}
		rawAudit, rerr := os.ReadFile(filepath.Join(a.stateDir, "audit.jsonl"))
		if rerr != nil || !strings.Contains(string(rawAudit), "admission_log_limit_exceeded") {
			t.Fatalf("expected admission_log_limit_exceeded audit entry for wire log, err=%v audit=%s", rerr, rawAudit)
		}
	})

	t.Run("start_taskrun_session_enforces_initial_log_limit", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		_, _, _ = setupTaskRunApprovedUpstream(t, a, "P1")
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 2,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   10,
		})

		_, err := a.StartTaskRunSession(TaskRunCreateSpecDTO{
			PlanID: "P1",
			TaskID: "T1",
			Prompt: strings.Repeat("x", 20),
		})
		if !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("StartTaskRunSession must check initial log limit, got %v", err)
		}
		snap, serr := a.AdmissionStatus()
		if serr != nil || snap.ActiveByProvider["claude"] != 0 {
			t.Fatalf("rejected StartTaskRunSession must not leak session slot, got snap=%+v err=%v", snap, serr)
		}
	})
}

func TestAdmissionLifecycleSweepParkAndUsageWarnings_D4(t *testing.T) {
	a, ui := newTestAppTaskRun(t)
	enableAudit(t, a)
	writeMultiTurnClaude(t, a)

	now := time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC)
	a.configureAdmission(appcore.AdmissionConfig{
		DefaultMaxSessionsPerProvider: 2,
		IdleTimeout:                   5 * time.Minute,
		CPUWarnPercent:                80.0,
		RSSWarnBytes:                  512 * 1024 * 1024,
		MaxContextBytes:               64 * 1024,
		MaxLogBytes:                   1024 * 1024,
		Clock:                         func() time.Time { return now },
	})
	a.setUsageSampler(func() appcore.UsageReading {
		return appcore.UsageReading{
			CPUPercent: 25.0,
			CPUStatus:  appcore.MetricKnown,
			RSSBytes:   128 * 1024 * 1024,
			RSSStatus:  appcore.MetricKnown,
			Source:     "test_sampler",
		}
	})

	w, err := a.CreateSession("claude", "idle-park-live")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := a.StartSession(w, "hi", "", "", "idle-park-live", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(w))
	if a.hostFor(appcore.WSID(w)) == nil {
		t.Fatal("expected live host prior to idle parking")
	}

	// Advance deterministic clock past IdleTimeout and trigger AdmissionStatus sweep.
	now = now.Add(6 * time.Minute)
	snap, err := a.AdmissionStatus()
	if err != nil {
		t.Fatalf("AdmissionStatus: %v", err)
	}
	if snap.ParkedByProvider["claude"] != 1 || snap.ActiveByProvider["claude"] != 0 {
		t.Fatalf("expected 1 parked and 0 active claude session, got %+v", snap)
	}
	if a.hostFor(appcore.WSID(w)) != nil {
		t.Fatal("expected OnPark to suspend idle live host")
	}
	if parkedEvents := ui.find("admission:session-parked"); len(parkedEvents) != 1 {
		t.Fatalf("expected 1 admission:session-parked UI event, got %d", len(parkedEvents))
	}

	// Inject high CPU/RSS usage sample and verify watermark warnings & LastUsage reflection.
	a.setUsageSampler(func() appcore.UsageReading {
		return appcore.UsageReading{
			CPUPercent: 91.5,
			CPUStatus:  appcore.MetricKnown,
			RSSBytes:   700 * 1024 * 1024,
			RSSStatus:  appcore.MetricPartial,
			Source:     "test_sampler",
		}
	})
	snapWarn, err := a.AdmissionStatus()
	if err != nil {
		t.Fatalf("AdmissionStatus after high usage: %v", err)
	}
	if snapWarn.LastUsage == nil || len(snapWarn.LastUsage.Warnings) != 2 {
		t.Fatalf("expected 2 usage warnings in LastUsage, got %+v", snapWarn.LastUsage)
	}
	if warnEvents := ui.find("admission:usage-warning"); len(warnEvents) != 1 {
		t.Fatalf("expected 1 admission:usage-warning UI event, got %d", len(warnEvents))
	}
	rawAudit, rerr := os.ReadFile(filepath.Join(a.stateDir, "audit.jsonl"))
	if rerr != nil || !strings.Contains(string(rawAudit), "admission_session_parked") || !strings.Contains(string(rawAudit), "admission_usage_warning") {
		t.Fatalf("expected admission_session_parked and admission_usage_warning in audit.jsonl, err=%v audit=%s", rerr, rawAudit)
	}

	// Lifecycle-managed monitor starts and stops cleanly on shutdown without leaking goroutines.
	a.startAdmissionMonitor(5 * time.Millisecond)
	a.stopAdmissionMonitor()
}

func TestAdmissionIdleParkSafetyBusyFailureAndRace_D4(t *testing.T) {
	t.Run("long_busy_turn_retains_active_cap_then_parks_after_finish", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		now := time.Date(2026, 12, 6, 3, 0, 0, 0, time.UTC)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024 * 1024,
			Clock:                         func() time.Time { return now },
		})

		// Fake Claude CLI that emits init and waits on stdin until a line arrives before finishing turn 1.
		bin := filepath.Join(a.toolsDir(), "claude-cli", "node_modules", ".bin", "claude")
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			t.Fatal(err)
		}
		script := `#!/bin/sh
echo '{"type":"system","subtype":"init","session_id":"sess-busy-long"}'
while IFS= read -r line; do
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}'
  echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
done
`
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		w, err := a.CreateSession("claude", "long-busy")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		t.Cleanup(func() { _ = a.EndSession(w) })

		if err := a.StartSession(w, "slow turn", "", "", "long-busy", ""); err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		waitFor(t, "turn enters in-flight waiting state", func() bool {
			st, serr := a.manager.State(appcore.WSID(w))
			return serr == nil && st == contract.StateWaiting
		})

		// Advance clock well past IdleTimeout with no tracked log writes while turnInFlight == true.
		now = now.Add(10 * time.Minute)
		snapBusy, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("AdmissionStatus while busy: %v", err)
		}
		if snapBusy.ActiveByProvider["claude"] != 1 || snapBusy.ParkedByProvider["claude"] != 0 {
			t.Fatalf("busy turn must retain active slot and not park, got %+v", snapBusy)
		}
		if a.hostFor(appcore.WSID(w)) == nil {
			t.Fatal("busy session host must not be suspended")
		}
		if _, err := a.CreateSession("claude", "must-reject-while-busy"); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("expected ErrAdmissionRejected while busy session holds cap 1, got %v", err)
		}

		// Finish turn (send line directly to fake CLI stdin) and verify next sweep after idle timeout suspends cleanly.
		host := a.hostFor(appcore.WSID(w))
		if err := host.sess.Send("release"); err != nil {
			t.Fatalf("release busy CLI: %v", err)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		now = now.Add(6 * time.Minute)
		snapIdle, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("AdmissionStatus after turn settled: %v", err)
		}
		if snapIdle.ActiveByProvider["claude"] != 0 || snapIdle.ParkedByProvider["claude"] != 1 {
			t.Fatalf("settled idle session must park on retry sweep, got %+v", snapIdle)
		}
		if a.hostFor(appcore.WSID(w)) != nil {
			t.Fatal("expected settled idle host to be suspended")
		}
	})

	t.Run("suspend_failure_preserves_active_slot_then_retry_succeeds", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		enableAudit(t, a)
		writeMultiTurnClaude(t, a)

		now := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024 * 1024,
			Clock:                         func() time.Time { return now },
		})

		w, err := a.CreateSession("claude", "suspend-fail")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		t.Cleanup(func() { _ = a.EndSession(w) })

		if err := a.StartSession(w, "hi", "", "", "suspend-fail", ""); err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		a.hookBeforeIdleParkSuspend = func(wsid appcore.WSID) error {
			return errors.New("injected suspend failure")
		}
		now = now.Add(6 * time.Minute)
		snapFail, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("AdmissionStatus on failed suspend: %v", err)
		}
		if snapFail.ActiveByProvider["claude"] != 1 || snapFail.ParkedByProvider["claude"] != 0 {
			t.Fatalf("failed suspend must preserve active cap and not park, got %+v", snapFail)
		}
		if a.hostFor(appcore.WSID(w)) == nil {
			t.Fatal("failed suspend must keep live host")
		}
		if _, err := a.CreateSession("claude", "must-still-reject"); !errors.Is(err, appcore.ErrAdmissionRejected) {
			t.Fatalf("cap must remain occupied after failed suspend, got %v", err)
		}

		// Clear failure and retry sweep: now suspend succeeds and active cap is released.
		a.hookBeforeIdleParkSuspend = nil
		snapRetry, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("AdmissionStatus on retry suspend: %v", err)
		}
		if snapRetry.ActiveByProvider["claude"] != 0 || snapRetry.ParkedByProvider["claude"] != 1 {
			t.Fatalf("retry suspend must park session and release cap, got %+v", snapRetry)
		}
		if a.hostFor(appcore.WSID(w)) != nil {
			t.Fatal("retry suspend must tear down idle host")
		}
		if _, err := a.CreateSession("claude", "admitted-after-retry"); err != nil {
			t.Fatalf("CreateSession after successful retry park failed: %v", err)
		}
	})

	t.Run("new_submission_after_idle_check_before_suspend_lock_not_terminated", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		writeMultiTurnClaude(t, a)

		now := time.Date(2026, 12, 6, 5, 0, 0, 0, time.UTC)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 2,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024 * 1024,
			Clock:                         func() time.Time { return now },
		})

		w, err := a.CreateSession("claude", "race-send")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		t.Cleanup(func() { _ = a.EndSession(w) })

		if err := a.StartSession(w, "turn 1", "", "", "race-send", ""); err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		now = now.Add(6 * time.Minute)
		var injected atomic.Bool
		var sendErr error
		a.hookAfterIdleParkCheck = func(wsid appcore.WSID) {
			if injected.CompareAndSwap(false, true) {
				// Simulate a new turn being submitted after idle check and before suspend acquires Manager lock.
				sendErr = a.SendMessage(string(wsid), "turn 2 concurrent")
			}
		}

		snap, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("AdmissionStatus: %v", err)
		}
		if !injected.Load() {
			t.Fatal("expected hookAfterIdleParkCheck to fire")
		}
		if sendErr != nil {
			t.Fatalf("concurrent SendMessage failed: %v", sendErr)
		}
		if snap.ActiveByProvider["claude"] != 1 || snap.ParkedByProvider["claude"] != 0 {
			t.Fatalf("session with newly started turn must remain active, got %+v", snap)
		}
		if a.hostFor(appcore.WSID(w)) == nil {
			t.Fatal("newly started turn must NOT have its live host terminated")
		}
		waitTurnSettled(t, a, appcore.WSID(w))
	})

	t.Run("real_teardown_failure_unquiesced_retains_cap_and_retries_across_sweeps", func(t *testing.T) {
		a, ui := newTestAppTaskRun(t)
		enableAudit(t, a)
		timers := newFakeAfter()
		a.afterFn = timers.After

		releaseFile := filepath.Join(a.stateDir, "release-claude.flag")
		bin := filepath.Join(a.toolsDir(), "claude-cli", "node_modules", ".bin", "claude")
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
trap '' TERM
echo '{"type":"system","subtype":"init","session_id":"sess-unquiesced"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}'
echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
while [ ! -f %q ]; do
  sleep 0.02
done
`, releaseFile)
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		now := time.Date(2026, 12, 6, 6, 0, 0, 0, time.UTC)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024 * 1024,
			Clock:                         func() time.Time { return now },
		})

		w, err := a.CreateSession("claude", "unquiesced-teardown")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		t.Cleanup(func() {
			_ = os.WriteFile(releaseFile, []byte("1"), 0o644)
			timers.fireAll()
			_ = a.EndSession(w)
		})

		if err := a.StartSession(w, "hi", "", "", "unquiesced-teardown", ""); err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		var teardownAttempts atomic.Int32
		a.hookClaudeTeardownBarrier = func() {
			teardownAttempts.Add(1)
		}
		// Hold reaper so Sweep 3 itself exercises the retry teardown path once
		// the child process exits cleanly.
		reaperHold := make(chan struct{})
		a.hookClaudeReaperBeforeEndFlow = func() { <-reaperHold }
		t.Cleanup(func() { close(reaperHold) })

		now = now.Add(6 * time.Minute)

		// Sweep 1 & Sweep 2: both enter real CloseSequence after BeginIdleParkSession
		// and fail with unquiesced timeout (Exited=false).
		for sweep := 1; sweep <= 2; sweep++ {
			baseCreated := timers.totalCreated()
			snapCh := make(chan AdmissionSnapshotDTO, 1)
			errCh := make(chan error, 1)
			go func() {
				s, serr := a.AdmissionStatus()
				snapCh <- s
				errCh <- serr
			}()

			// Quiesce timer, then kill timer.
			waitFor(t, fmt.Sprintf("sweep %d quiesce timer", sweep), func() bool {
				return timers.totalCreated() >= baseCreated+1
			})
			timers.fireAll()
			waitFor(t, fmt.Sprintf("sweep %d kill timer", sweep), func() bool {
				return timers.totalCreated() >= baseCreated+2
			})
			timers.fireAll()

			snap := <-snapCh
			if serr := <-errCh; serr != nil {
				t.Fatalf("sweep %d AdmissionStatus: %v", sweep, serr)
			}
			if int(teardownAttempts.Load()) != sweep {
				t.Fatalf("sweep %d expected teardownAttempts=%d, got %d", sweep, sweep, teardownAttempts.Load())
			}
			if snap.ActiveByProvider["claude"] != 1 || snap.ParkedByProvider["claude"] != 0 {
				t.Fatalf("sweep %d unquiesced teardown must keep active cap, got %+v", sweep, snap)
			}
			if !a.manager.IsActive(appcore.WSID(w)) {
				t.Fatalf("sweep %d failed teardown must restore Manager to active phase", sweep)
			}
			if a.hostFor(appcore.WSID(w)) == nil {
				t.Fatalf("sweep %d unquiesced teardown must retain host for retry", sweep)
			}
			if _, cerr := a.CreateSession("claude", "blocked-during-unquiesced"); !errors.Is(cerr, appcore.ErrAdmissionRejected) {
				t.Fatalf("sweep %d cap must remain occupied, got %v", sweep, cerr)
			}
			if len(ui.find("session:done")) != 0 {
				t.Fatalf("sweep %d must not emit session:done on failed idle-park teardown", sweep)
			}
		}

		// Allow child process to exit so pumpDone closes, then Sweep 3 succeeds.
		if err := os.WriteFile(releaseFile, []byte("go"), 0o644); err != nil {
			t.Fatal(err)
		}
		host := a.hostFor(appcore.WSID(w))
		if host == nil {
			t.Fatal("expected live host before Sweep 3")
		}
		waitFor(t, "pumpDone closed after child release", func() bool {
			select {
			case <-host.pumpDone:
				return true
			default:
				return false
			}
		})

		snap3, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 3 AdmissionStatus: %v", err)
		}
		if int(teardownAttempts.Load()) != 3 {
			t.Fatalf("expected 3rd teardown attempt on Sweep 3, got %d", teardownAttempts.Load())
		}
		if snap3.ActiveByProvider["claude"] != 0 || snap3.ParkedByProvider["claude"] != 1 {
			t.Fatalf("sweep 3 must park session and release cap, got %+v", snap3)
		}
		if a.hostFor(appcore.WSID(w)) != nil {
			t.Fatal("sweep 3 must remove host once teardown confirms exit")
		}
		if a.manager.IsActive(appcore.WSID(w)) {
			t.Fatal("sweep 3 must finish Manager session to idle")
		}
		if _, err := a.CreateSession("claude", "admitted-after-sweep3"); err != nil {
			t.Fatalf("CreateSession after Sweep 3 park failed: %v", err)
		}
	})

	t.Run("residual_cleanup_target_retried_even_when_manager_reports_err_no_session", func(t *testing.T) {
		a, _ := newTestAppTaskRun(t)
		enableAudit(t, a)
		writeMultiTurnClaude(t, a)

		now := time.Date(2026, 12, 6, 7, 0, 0, 0, time.UTC)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024 * 1024,
			Clock:                         func() time.Time { return now },
		})

		w, err := a.CreateSession("claude", "residual-cleanup")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		t.Cleanup(func() { _ = a.EndSession(w) })

		if err := a.StartSession(w, "hi", "", "", "residual-cleanup", ""); err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		var calls atomic.Int32
		failTeardown := true
		a.hookIdleParkTeardown = func(wsid appcore.WSID, h *sessionHost) error {
			calls.Add(1)
			if failTeardown {
				return errors.New("injected inner teardown failure")
			}
			return nil
		}

		now = now.Add(6 * time.Minute)
		snap1, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 1 AdmissionStatus: %v", err)
		}
		if snap1.ActiveByProvider["claude"] != 1 || snap1.ParkedByProvider["claude"] != 0 {
			t.Fatalf("sweep 1 must retain cap on teardown failure, got %+v", snap1)
		}
		if calls.Load() != 1 {
			t.Fatalf("sweep 1 expected 1 teardown call, got %d", calls.Load())
		}

		// Force Manager slot to phaseIdle (ErrNoSession) while residual host/cleanup target remains.
		tok, err := a.manager.BeginEndSession(appcore.WSID(w))
		if err != nil {
			t.Fatalf("BeginEndSession: %v", err)
		}
		if err := a.manager.FinishEndSession(appcore.WSID(w), tok); err != nil {
			t.Fatalf("FinishEndSession: %v", err)
		}

		// Sweep 2 must NOT mistake ErrNoSession for parked; it must retry teardown and still retain cap.
		snap2, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 2 AdmissionStatus: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("sweep 2 must retry teardown despite ErrNoSession, got calls=%d", calls.Load())
		}
		if snap2.ActiveByProvider["claude"] != 1 || snap2.ParkedByProvider["claude"] != 0 {
			t.Fatalf("sweep 2 failed residual teardown must NOT release cap, got %+v", snap2)
		}

		// Sweep 3 succeeds once teardown clears, releasing cap and removing host.
		failTeardown = false
		snap3, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 3 AdmissionStatus: %v", err)
		}
		if calls.Load() != 3 {
			t.Fatalf("sweep 3 expected 3 teardown calls, got %d", calls.Load())
		}
		if snap3.ActiveByProvider["claude"] != 0 || snap3.ParkedByProvider["claude"] != 1 {
			t.Fatalf("sweep 3 must park once residual cleanup succeeds, got %+v", snap3)
		}
		if a.hostFor(appcore.WSID(w)) != nil {
			t.Fatal("sweep 3 must clear residual host")
		}
	})

	t.Run("exited_cleanup_incomplete_strict_idle_teardown_retains_cap_and_pending", func(t *testing.T) {
		a, ui := newTestAppTaskRun(t)
		enableAudit(t, a)
		writeMultiTurnClaude(t, a)

		now := time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024 * 1024,
			Clock:                         func() time.Time { return now },
		})

		w, err := a.CreateSession("claude", "cleanup-incomplete-strict")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		reaperHold := make(chan struct{})
		var releaseReaperOnce sync.Once
		releaseReaper := func() { releaseReaperOnce.Do(func() { close(reaperHold) }) }
		a.hookClaudeReaperBeforeEndFlow = func() { <-reaperHold }
		t.Cleanup(func() {
			releaseReaper()
			_ = a.EndSession(w)
		})

		if err := a.StartSession(w, "hi", "", "", "cleanup-incomplete-strict", ""); err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		var retryAllow atomic.Bool
		a.hookClaudeWaitExit = func(_ *sessionHost, ex ports.Exit) ports.Exit {
			if ex.Exited {
				ex.CleanupIncomplete = true
			}
			return ex
		}
		a.hookClaudeRetryCleanup = func(_ *sessionHost) bool {
			return retryAllow.Load()
		}

		// Sweep 1: Wait() returns Exited=true, CleanupIncomplete=true; strict idle
		// teardown must refuse to release active slot and must preserve pendingParkCleanup.
		now = now.Add(6 * time.Minute)
		snap1, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 1 AdmissionStatus: %v", err)
		}
		if snap1.ActiveByProvider["claude"] != 1 || snap1.ParkedByProvider["claude"] != 0 {
			t.Fatalf("CleanupIncomplete=true must NOT park or release active cap, got %+v", snap1)
		}
		if !a.manager.IsActive(appcore.WSID(w)) {
			t.Fatal("failed strict idle teardown must keep Manager active")
		}
		if a.hostFor(appcore.WSID(w)) == nil {
			t.Fatal("failed strict idle teardown must retain host")
		}
		if a.pendingParkCleanupFor(appcore.WSID(w)) == nil {
			t.Fatal("failed strict idle teardown must retain pendingParkCleanup")
		}
		if _, cerr := a.CreateSession("claude", "blocked-cleanup-incomplete"); !errors.Is(cerr, appcore.ErrAdmissionRejected) {
			t.Fatalf("expected ErrAdmissionRejected while CleanupIncomplete=true, got %v", cerr)
		}
		if len(ui.find("session:done")) != 0 {
			t.Fatalf("must not emit session:done when strict idle teardown rejects CleanupIncomplete, got %v", ui.find("session:done"))
		}

		// Sweep 2: once retry confirms cleanup complete, session parks and releases cap.
		retryAllow.Store(true)
		snap2, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 2 AdmissionStatus: %v", err)
		}
		if snap2.ActiveByProvider["claude"] != 0 || snap2.ParkedByProvider["claude"] != 1 {
			t.Fatalf("confirmed cleanup retry must park session and release cap, got %+v", snap2)
		}
		if a.pendingParkCleanupFor(appcore.WSID(w)) != nil {
			t.Fatal("confirmed cleanup retry must clear pendingParkCleanup")
		}
		if a.hostFor(appcore.WSID(w)) != nil {
			t.Fatal("confirmed cleanup retry must remove host")
		}
		if _, cerr := a.CreateSession("claude", "admitted-after-cleanup-confirm"); cerr != nil {
			t.Fatalf("CreateSession after confirmed cleanup failed: %v", cerr)
		}
	})

	t.Run("idle_teardown_failure_then_reaper_cleanup_incomplete_retains_pending_and_retries_across_sweeps", func(t *testing.T) {
		a, ui := newTestAppTaskRun(t)
		enableAudit(t, a)
		timers := newFakeAfter()
		a.afterFn = timers.After

		releaseFile := filepath.Join(a.stateDir, "release-claude-incomplete.flag")
		bin := filepath.Join(a.toolsDir(), "claude-cli", "node_modules", ".bin", "claude")
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
trap '' TERM
echo '{"type":"system","subtype":"init","session_id":"sess-reaper-incomplete"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}'
echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
while [ ! -f %q ]; do
  sleep 0.02
done
`, releaseFile)
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024 * 1024,
			Clock:                         func() time.Time { return now },
		})

		w, err := a.CreateSession("claude", "reaper-incomplete")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		t.Cleanup(func() {
			_ = os.WriteFile(releaseFile, []byte("cleanup"), 0o644)
			timers.fireAll()
			_ = a.EndSession(w)
		})

		if err := a.StartSession(w, "hi", "", "", "reaper-incomplete", ""); err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		var cleanupConfirmed atomic.Bool
		var retryAttempts atomic.Int32
		a.hookClaudeWaitExit = func(_ *sessionHost, ex ports.Exit) ports.Exit {
			if ex.Exited {
				ex.CleanupIncomplete = true
			}
			return ex
		}
		a.hookClaudeRetryCleanup = func(_ *sessionHost) bool {
			retryAttempts.Add(1)
			return cleanupConfirmed.Load()
		}

		now = now.Add(6 * time.Minute)

		// Sweep 1: idle teardown fails with Exited=false (unquiesced timeout).
		baseCreated := timers.totalCreated()
		snap1Ch := make(chan AdmissionSnapshotDTO, 1)
		err1Ch := make(chan error, 1)
		go func() {
			s, serr := a.AdmissionStatus()
			snap1Ch <- s
			err1Ch <- serr
		}()
		waitFor(t, "sweep 1 quiesce timer", func() bool { return timers.totalCreated() >= baseCreated+1 })
		timers.fireAll()
		waitFor(t, "sweep 1 kill timer", func() bool { return timers.totalCreated() >= baseCreated+2 })
		timers.fireAll()

		snap1 := <-snap1Ch
		if serr := <-err1Ch; serr != nil {
			t.Fatalf("sweep 1 AdmissionStatus: %v", serr)
		}
		if snap1.ActiveByProvider["claude"] != 1 || snap1.ParkedByProvider["claude"] != 0 {
			t.Fatalf("sweep 1 must retain active cap, got %+v", snap1)
		}
		if a.pendingParkCleanupFor(appcore.WSID(w)) == nil {
			t.Fatal("sweep 1 must retain pendingParkCleanup")
		}

		// Allow child process to exit so background reaper runs non-strict teardown
		// with Exited=true, CleanupIncomplete=true.
		if err := os.WriteFile(releaseFile, []byte("go"), 0o644); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "background reaper finishes Manager to idle with session:done", func() bool {
			return !a.manager.IsActive(appcore.WSID(w)) && len(ui.find("session:done")) == 1
		})
		donePayload, _ := ui.find("session:done")[0].data.(map[string]any)
		if donePayload["cleanupIncomplete"] != true {
			t.Fatalf("expected session:done cleanupIncomplete=true from reaper, got %+v", donePayload)
		}
		if a.hostFor(appcore.WSID(w)) != nil {
			t.Fatal("expected reaper to remove host from sessionHosts")
		}
		if a.pendingParkCleanupFor(appcore.WSID(w)) == nil {
			t.Fatal("reaper with CleanupIncomplete=true MUST NOT clear pendingParkCleanup")
		}

		// Sweep 2: Manager is now idle (ErrNoSession), but pendingParkCleanup must
		// prevent CommitPark and force cleanup retry (still incomplete).
		snap2, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 2 AdmissionStatus: %v", err)
		}
		if retryAttempts.Load() != 1 {
			t.Fatalf("sweep 2 must retry cleanup once, got %d", retryAttempts.Load())
		}
		if snap2.ActiveByProvider["claude"] != 1 || snap2.ParkedByProvider["claude"] != 0 {
			t.Fatalf("sweep 2 must NOT commit park while CleanupIncomplete=true, got %+v", snap2)
		}
		if a.pendingParkCleanupFor(appcore.WSID(w)) == nil {
			t.Fatal("sweep 2 must keep pendingParkCleanup while retry remains incomplete")
		}
		if _, cerr := a.CreateSession("claude", "blocked-after-reaper-incomplete"); !errors.Is(cerr, appcore.ErrAdmissionRejected) {
			t.Fatalf("cap must remain occupied after reaper CleanupIncomplete, got %v", cerr)
		}
		if got := len(ui.find("session:done")); got != 1 {
			t.Fatalf("sweep 2 must not emit duplicate session:done, got %d", got)
		}

		// Sweep 3: cleanup finally confirmed complete -> pendingParkCleanup cleared and cap released.
		cleanupConfirmed.Store(true)
		snap3, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 3 AdmissionStatus: %v", err)
		}
		if retryAttempts.Load() != 2 {
			t.Fatalf("sweep 3 must retry cleanup a 2nd time, got %d", retryAttempts.Load())
		}
		if snap3.ActiveByProvider["claude"] != 0 || snap3.ParkedByProvider["claude"] != 1 {
			t.Fatalf("sweep 3 must park and release cap once cleanup confirmed, got %+v", snap3)
		}
		if a.pendingParkCleanupFor(appcore.WSID(w)) != nil {
			t.Fatal("sweep 3 must clear pendingParkCleanup after confirmed cleanup")
		}
		if got := len(ui.find("session:done")); got != 1 {
			t.Fatalf("sweep 3 must not emit duplicate session:done, got %d", got)
		}
		if _, cerr := a.CreateSession("claude", "admitted-after-confirmed-cleanup"); cerr != nil {
			t.Fatalf("CreateSession after confirmed cleanup failed: %v", cerr)
		}
	})

	t.Run("multi_generation_pending_cleanup_preserves_older_host_across_sweeps", func(t *testing.T) {
		a, ui := newTestAppTaskRun(t)
		enableAudit(t, a)

		releaseA := filepath.Join(a.stateDir, "release-host-a.flag")
		bin := filepath.Join(a.toolsDir(), "claude-cli", "node_modules", ".bin", "claude")
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			t.Fatal(err)
		}
		scriptA := fmt.Sprintf(`#!/bin/sh
echo '{"type":"system","subtype":"init","session_id":"sess-gen-a"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"ok-a"}]}}'
echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
while [ ! -f %q ]; do
  sleep 0.02
done
`, releaseA)
		if err := os.WriteFile(bin, []byte(scriptA), 0o755); err != nil {
			t.Fatal(err)
		}

		now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
		a.configureAdmission(appcore.AdmissionConfig{
			DefaultMaxSessionsPerProvider: 1,
			IdleTimeout:                   5 * time.Minute,
			MaxContextBytes:               64 * 1024,
			MaxLogBytes:                   1024 * 1024,
			Clock:                         func() time.Time { return now },
		})

		w, err := a.CreateSession("claude", "multi-gen-pending")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		t.Cleanup(func() {
			_ = os.WriteFile(releaseA, []byte("cleanup"), 0o644)
			_ = a.EndSession(w)
		})

		var mu sync.Mutex
		confirmed := map[*sessionHost]bool{}
		a.hookClaudeWaitExit = func(_ *sessionHost, ex ports.Exit) ports.Exit {
			if ex.Exited {
				ex.CleanupIncomplete = true
			}
			return ex
		}
		a.hookClaudeRetryCleanup = func(h *sessionHost) bool {
			mu.Lock()
			defer mu.Unlock()
			return confirmed[h]
		}

		if err := a.StartSession(w, "hi-a", "", "", "multi-gen-pending", ""); err != nil {
			t.Fatalf("StartSession host A: %v", err)
		}
		hostA := a.hostFor(appcore.WSID(w))
		if hostA == nil {
			t.Fatal("expected host A to be published")
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		// Let host A exit naturally so background reaper runs with CleanupIncomplete=true.
		if err := os.WriteFile(releaseA, []byte("go"), 0o644); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "host A reaper finishes Manager to idle with pending A", func() bool {
			return !a.manager.IsActive(appcore.WSID(w)) &&
				a.hostFor(appcore.WSID(w)) == nil &&
				len(ui.find("session:done")) == 1
		})
		if rem := a.pendingParkCleanupFor(appcore.WSID(w)); len(rem) != 1 || rem[0] != hostA {
			t.Fatalf("expected [hostA] in pendingParkCleanup after reaper A, got %v", rem)
		}

		// Start host B on the same WSID while host A cleanup is still pending.
		writeMultiTurnClaude(t, a)
		reaperBHold := make(chan struct{})
		var releaseBOnce sync.Once
		releaseReaperB := func() { releaseBOnce.Do(func() { close(reaperBHold) }) }
		a.hookClaudeReaperBeforeEndFlow = func() { <-reaperBHold }
		t.Cleanup(releaseReaperB)

		if err := a.StartSession(w, "hi-b", "", "", "multi-gen-pending", ""); err != nil {
			t.Fatalf("StartSession host B: %v", err)
		}
		hostB := a.hostFor(appcore.WSID(w))
		if hostB == nil || hostB == hostA {
			t.Fatalf("expected distinct host B, got %v", hostB)
		}
		waitTurnSettled(t, a, appcore.WSID(w))

		// Sweep 1: host B strict idle teardown fails with CleanupIncomplete=true;
		// host B must be appended without overwriting host A.
		now = now.Add(6 * time.Minute)
		snap1, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 1 AdmissionStatus: %v", err)
		}
		if snap1.ActiveByProvider["claude"] != 1 || snap1.ParkedByProvider["claude"] != 0 {
			t.Fatalf("sweep 1 must retain active cap, got %+v", snap1)
		}
		rem1 := a.pendingParkCleanupFor(appcore.WSID(w))
		if len(rem1) != 2 || rem1[0] != hostA || rem1[1] != hostB {
			t.Fatalf("sweep 1 must preserve [hostA, hostB], got %v", rem1)
		}

		// Allow host B's reaper to run as well so both A and B sit in pendingParkCleanup.
		releaseReaperB()
		waitFor(t, "host B reaper finishes Manager to idle", func() bool {
			return !a.manager.IsActive(appcore.WSID(w)) &&
				a.hostFor(appcore.WSID(w)) == nil &&
				len(ui.find("session:done")) == 2
		})
		if remAfterReaperB := a.pendingParkCleanupFor(appcore.WSID(w)); len(remAfterReaperB) != 2 {
			t.Fatalf("reaper B must deduplicate and preserve both hosts, got %v", remAfterReaperB)
		}

		// Confirm ONLY host B release, keep host A unconfirmed -> Sweep 2 must remove B,
		// retain A in pendingParkCleanup, keep active cap occupied, and NOT park.
		mu.Lock()
		confirmed[hostB] = true
		mu.Unlock()
		snap2, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 2 AdmissionStatus: %v", err)
		}
		if snap2.ActiveByProvider["claude"] != 1 || snap2.ParkedByProvider["claude"] != 0 {
			t.Fatalf("sweep 2 must NOT release cap or park while host A remains unconfirmed, got %+v", snap2)
		}
		rem2 := a.pendingParkCleanupFor(appcore.WSID(w))
		if len(rem2) != 1 || rem2[0] != hostA {
			t.Fatalf("sweep 2 must clear only hostB and retain [hostA], got %v", rem2)
		}
		if _, cerr := a.CreateSession("claude", "blocked-by-pending-a"); !errors.Is(cerr, appcore.ErrAdmissionRejected) {
			t.Fatalf("expected ErrAdmissionRejected while hostA remains pending, got %v", cerr)
		}

		// Confirm host A release -> Sweep 3 must clear pending and park session, releasing cap.
		mu.Lock()
		confirmed[hostA] = true
		mu.Unlock()
		snap3, err := a.AdmissionStatus()
		if err != nil {
			t.Fatalf("sweep 3 AdmissionStatus: %v", err)
		}
		if snap3.ActiveByProvider["claude"] != 0 || snap3.ParkedByProvider["claude"] != 1 {
			t.Fatalf("sweep 3 must park and release cap once both hosts confirmed, got %+v", snap3)
		}
		if rem3 := a.pendingParkCleanupFor(appcore.WSID(w)); rem3 != nil {
			t.Fatalf("sweep 3 must clear all pendingParkCleanup, got %v", rem3)
		}
		if _, cerr := a.CreateSession("claude", "admitted-after-a-and-b-confirmed"); cerr != nil {
			t.Fatalf("CreateSession after both hosts confirmed failed: %v", cerr)
		}
	})
}

func TestAdmissionRemoveSessionRetainsCapAndPendingUntilCleanupConfirmed_D4(t *testing.T) {
	a, ui := newTestAppTaskRun(t)
	enableAudit(t, a)

	releaseFile := filepath.Join(a.stateDir, "release-remove-pending.flag")
	bin := filepath.Join(a.toolsDir(), "claude-cli", "node_modules", ".bin", "claude")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
echo '{"type":"system","subtype":"init","session_id":"sess-remove-pending"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}'
echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
while [ ! -f %q ]; do
  sleep 0.02
done
`, releaseFile)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	a.configureAdmission(appcore.AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
		IdleTimeout:                   5 * time.Minute,
		MaxContextBytes:               64 * 1024,
		MaxLogBytes:                   1024 * 1024,
	})

	w, err := a.CreateSession("claude", "remove-pending-cleanup")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("cleanup"), 0o644)
		_ = a.EndSession(w)
	})

	var cleanupConfirmed atomic.Bool
	a.hookClaudeWaitExit = func(_ *sessionHost, ex ports.Exit) ports.Exit {
		if ex.Exited {
			ex.CleanupIncomplete = true
		}
		return ex
	}
	a.hookClaudeRetryCleanup = func(_ *sessionHost) bool {
		return cleanupConfirmed.Load()
	}

	if err := a.StartSession(w, "hi", "", "", "remove-pending-cleanup", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	waitTurnSettled(t, a, appcore.WSID(w))

	// Let child exit so background reaper finishes Manager to idle while leaving pendingParkCleanup.
	if err := os.WriteFile(releaseFile, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "reaper finishes Manager to idle with pendingParkCleanup", func() bool {
		return !a.manager.IsActive(appcore.WSID(w)) &&
			a.hostFor(appcore.WSID(w)) == nil &&
			len(ui.find("session:done")) == 1
	})
	if rem := a.pendingParkCleanupFor(appcore.WSID(w)); len(rem) != 1 {
		t.Fatalf("expected 1 pendingParkCleanup host after reaper, got %v", rem)
	}

	// RemoveSession must fail while residual cleanup target remains unconfirmed,
	// retaining admission cap, Manager slot, and pendingParkCleanup tracking.
	if rerr := a.RemoveSession(w); rerr == nil {
		t.Fatal("RemoveSession must fail when residual cleanup target is unconfirmed")
	}
	if rem := a.pendingParkCleanupFor(appcore.WSID(w)); len(rem) != 1 {
		t.Fatalf("failed RemoveSession must retain pendingParkCleanup, got %v", rem)
	}
	if _, ok := a.manager.ProviderOf(appcore.WSID(w)); !ok {
		t.Fatal("failed RemoveSession must retain Manager slot")
	}
	snap1, err := a.AdmissionStatus()
	if err != nil {
		t.Fatalf("AdmissionStatus after blocked RemoveSession: %v", err)
	}
	if snap1.ActiveByProvider["claude"] != 1 || snap1.ParkedByProvider["claude"] != 0 {
		t.Fatalf("blocked RemoveSession must preserve active admission cap, got %+v", snap1)
	}
	if _, cerr := a.CreateSession("claude", "blocked-after-failed-remove"); !errors.Is(cerr, appcore.ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected while pending cleanup blocks RemoveSession, got %v", cerr)
	}

	// Once residual target confirms release, retrying RemoveSession succeeds and frees cap.
	cleanupConfirmed.Store(true)
	if rerr := a.RemoveSession(w); rerr != nil {
		t.Fatalf("RemoveSession retry after confirmed cleanup: %v", rerr)
	}
	if rem := a.pendingParkCleanupFor(appcore.WSID(w)); rem != nil {
		t.Fatalf("successful RemoveSession must clear pendingParkCleanup, got %v", rem)
	}
	if _, ok := a.manager.ProviderOf(appcore.WSID(w)); ok {
		t.Fatal("successful RemoveSession must remove Manager slot")
	}
	snap2, err := a.AdmissionStatus()
	if err != nil {
		t.Fatalf("AdmissionStatus after successful RemoveSession: %v", err)
	}
	if snap2.ActiveByProvider["claude"] != 0 || snap2.ParkedByProvider["claude"] != 0 {
		t.Fatalf("successful RemoveSession must release admission cap, got %+v", snap2)
	}
	if _, cerr := a.CreateSession("claude", "admitted-after-remove-confirm"); cerr != nil {
		t.Fatalf("CreateSession after confirmed RemoveSession failed: %v", cerr)
	}
}

func TestAdmissionLogTerminalStateRestart_D4(t *testing.T) {
	ws := t.TempDir()
	// Keep stateDir path short for macOS Unix socket sun_path (<= 104 bytes).
	stateDir, err := os.MkdirTemp("", "adm-term-*")
	if err != nil {
		t.Fatalf("MkdirTemp stateDir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	a1, _ := newTestAppIn(t, ws, stateDir)
	enableAudit(t, a1)
	if _, err := a1.loadSessionRegistry(); err != nil {
		t.Fatalf("a1 loadSessionRegistry: %v", err)
	}
	a1.configureAdmission(appcore.AdmissionConfig{
		DefaultMaxSessionsPerProvider: 2,
		MaxContextBytes:               64 * 1024,
		MaxLogBytes:                   512,
	})

	largeText := strings.Repeat("L", 1400)
	bin := filepath.Join(a1.toolsDir(), "claude-cli", "node_modules", ".bin", "claude")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
echo '{"type":"system","subtype":"init","session_id":"sess-terminal-restart"}'
for i in 1 2 3 4 5; do
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}'
done
echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
while IFS= read -r line; do
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}'
  echo '{"type":"result","subtype":"success","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":1}}'
done
`, largeText)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	w, err := a1.CreateSession("claude", "log-terminal-restart")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := a1.StartSession(w, "hello bounded", "", "claude-terminal-restart", "log-terminal-restart", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	waitTurnSettled(t, a1, appcore.WSID(w))

	if !a1.admission.SessionLogExceeded(appcore.WSID(w)) {
		t.Fatal("expected SessionLogExceeded == true")
	}
	evStat1, err := os.Stat(filepath.Join(stateDir, "events.jsonl"))
	if err != nil {
		t.Fatalf("stat events.jsonl: %v", err)
	}

	// Emitting further high-frequency non-terminal events must remain suppressed and bounded.
	for range 10 {
		_ = a1.manager.Emit(appcore.WSID(w), contract.Event{
			Provider: contract.ProviderClaude,
			Kind:     contract.KindDelta,
			Role:     "assistant",
			Text:     largeText,
			Raw:      []byte(`{"type":"delta","text":"` + largeText + `"}`),
		})
	}
	evStat2, err := os.Stat(filepath.Join(stateDir, "events.jsonl"))
	if err != nil {
		t.Fatalf("stat events.jsonl after extra deltas: %v", err)
	}
	if evStat2.Size() != evStat1.Size() {
		t.Fatalf("non-terminal events after MaxLogBytes exceeded must not grow events.jsonl: before=%d after=%d",
			evStat1.Size(), evStat2.Size())
	}

	// Verify canonical user message and terminal state_change=done were persisted.
	evs1 := readEvents(t, stateDir)
	hasUser := false
	hasDone := false
	for _, ev := range evs1 {
		if ev.WorkspaceSessionID != w {
			continue
		}
		if ev.Kind == string(contract.KindMessage) && ev.Role == "user" {
			hasUser = true
		}
		if ev.Kind == string(contract.KindStateChange) && ev.State == string(contract.StateDone) {
			hasDone = true
		}
	}
	if !hasUser || !hasDone {
		t.Fatalf("events.jsonl must persist user message (%v) and terminal state_change=done (%v): %+v",
			hasUser, hasDone, evs1)
	}

	// Flush replay index and verify no open turn remains.
	if err := a1.replayIndex.Flush(); err != nil {
		t.Fatalf("replayIndex.Flush: %v", err)
	}
	if start, open := a1.replayIndex.OpenTurnStart(w); open {
		t.Fatalf("replayIndex must not leave an open turn after terminal state_change=done (start=%d)", start)
	}
	turns1, _, err := a1.replayIndex.TurnsBefore(w, "", 20)
	if err != nil || len(turns1) != 1 {
		t.Fatalf("expected 1 completed turn in replayIndex, got len=%d err=%v", len(turns1), err)
	}

	// Shutdown App 1 cleanly before simulated restart.
	a1.shutdown(context.Background())

	// Simulated restart #1 (using persisted replay-index): must NOT mark turn interrupted/failed.
	a2, _ := newTestAppIn(t, ws, stateDir)
	if _, err := a2.restoreSessions(); err != nil {
		t.Fatalf("a2 restoreSessions: %v", err)
	}
	if start, open := a2.replayIndex.OpenTurnStart(w); open {
		t.Fatalf("a2 replayIndex must have no open turn after restore (start=%d)", start)
	}
	turns2, _, err := a2.replayIndex.TurnsBefore(w, "", 20)
	if err != nil || len(turns2) != 1 {
		t.Fatalf("a2 expected 1 completed turn, got len=%d err=%v", len(turns2), err)
	}
	loaded2, err := a2.LoadTurnsBefore(w, "", 20)
	if err != nil {
		t.Fatalf("a2 LoadTurnsBefore: %v", err)
	}
	foundDone := false
	for _, ev := range loaded2 {
		if ev.Kind == string(contract.KindStreamError) ||
			(ev.Kind == string(contract.KindStateChange) && ev.State == string(contract.StateFailed)) {
			t.Fatalf("restart must not misclassify completed turn as interrupted/failed: %+v", ev)
		}
		if ev.Kind == string(contract.KindStateChange) && ev.State == string(contract.StateDone) {
			foundDone = true
		}
	}
	if !foundDone {
		t.Fatalf("restarted turn history must preserve terminal state_change=done: %+v", loaded2)
	}
	a2.shutdown(context.Background())

	// Simulated restart #2 after replay-index loss (full rebuild from events.jsonl).
	if err := os.RemoveAll(filepath.Join(stateDir, "replay-index")); err != nil {
		t.Fatalf("remove replay-index: %v", err)
	}
	a3, _ := newTestAppIn(t, ws, stateDir)
	if _, err := a3.restoreSessions(); err != nil {
		t.Fatalf("a3 restoreSessions after index loss: %v", err)
	}
	if start, open := a3.replayIndex.OpenTurnStart(w); open {
		t.Fatalf("rebuilt replayIndex must have no open turn (start=%d)", start)
	}
	turns3, _, err := a3.replayIndex.TurnsBefore(w, "", 20)
	if err != nil || len(turns3) != 1 {
		t.Fatalf("rebuilt replayIndex expected 1 completed turn, got len=%d err=%v", len(turns3), err)
	}
	for _, ev := range readEvents(t, stateDir) {
		if ev.WorkspaceSessionID == w &&
			(ev.Kind == string(contract.KindStreamError) ||
				(ev.Kind == string(contract.KindStateChange) && ev.State == string(contract.StateFailed))) {
			t.Fatalf("events.jsonl must not contain restart-repair failure after rebuild: %+v", ev)
		}
	}
	a3.shutdown(context.Background())
}
