package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/audit"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/forge"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/gatepolicy"
	"github.com/slam0504/sdlc-workbench/internal/taskrun"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

// ---- Exported DTOs (Wails v2 JSON-friendly bindings) ----

type TaskRunCreateSpecDTO struct {
	PlanID                   string `json:"plan_id"`
	TaskID                   string `json:"task_id"`
	Gate1ApprovalID          string `json:"gate1_approval_id,omitempty"`
	Gate2ApprovalID          string `json:"gate2_approval_id,omitempty"`
	TCAApprovalID            string `json:"tca_approval_id,omitempty"`
	SelectedRiskTier         string `json:"selected_risk_tier,omitempty"`
	PermissionManifestDigest string `json:"permission_manifest_digest,omitempty"`
	ExpectedRedID            string `json:"expected_red_id,omitempty"`
	ExpectedRedDigest        string `json:"expected_red_digest,omitempty"`
	NegativeControlID        string `json:"negative_control_id,omitempty"`
	NegativeControlDigest    string `json:"negative_control_digest,omitempty"`
	OracleSurfaceDigest      string `json:"oracle_surface_digest,omitempty"`
	TestCommit               string `json:"test_commit,omitempty"`
	Prompt                   string `json:"prompt,omitempty"`
	RecordCase               string `json:"record_case,omitempty"`
}

type TaskRunStartResultDTO struct {
	TaskRunID      string `json:"task_run_id"`
	SnapshotDigest string `json:"snapshot_digest"`
	WSID           string `json:"wsid"`
	PlanID         string `json:"plan_id"`
	TaskID         string `json:"task_id"`
}

type TaskRunSummaryDTO struct {
	TaskRunID                string `json:"task_run_id"`
	State                    string `json:"state"`
	PlanID                   string `json:"plan_id"`
	TaskID                   string `json:"task_id"`
	WSID                     string `json:"wsid,omitempty"`
	SnapshotDigest           string `json:"snapshot_digest"`
	SelectedRiskTier         string `json:"selected_risk_tier"`
	PermissionManifestDigest string `json:"permission_manifest_digest"`
	OracleSurfaceDigest      string `json:"oracle_surface_digest"`
	TestCommit               string `json:"test_commit"`
	ImplementationBaseCommit string `json:"implementation_base_commit"`
	Gate1ApprovalID          string `json:"gate1_approval_id"`
	Gate2ApprovalID          string `json:"gate2_approval_id"`
	TCAApprovalID            string `json:"tca_approval_id"`
	Gate3ApprovalID          string `json:"gate3_approval_id,omitempty"`
	CreatedAt                string `json:"created_at"`
	BoundAt                  string `json:"bound_at,omitempty"`
	TerminalAt               string `json:"terminal_at,omitempty"`
	TerminalReason           string `json:"terminal_reason,omitempty"`
	StaleCause               string `json:"stale_cause,omitempty"`
	Latched                  bool   `json:"latched,omitempty"`
	PendingCompleted         bool   `json:"pending_completed,omitempty"`
}

type TaskRunStaleResultDTO struct {
	TaskRunID       string `json:"task_run_id"`
	WSID            string `json:"wsid,omitempty"`
	Cause           string `json:"cause"`
	Owner           string `json:"owner"`
	RuntimeFrozen   bool   `json:"runtime_frozen"`
	GateReconciled  bool   `json:"gate_reconciled"`
	TaskRunAppended bool   `json:"task_run_appended"`
}

type ImplementationEvidenceDTO struct {
	SchemaVersion int      `json:"schema_version"`
	EvidenceID    string   `json:"evidence_id"`
	TaskRunID     string   `json:"task_run_id"`
	Kind          string   `json:"kind"`
	PlanCommit    string   `json:"plan_commit"`
	BaseCommit    string   `json:"base_commit"`
	HeadCommit    string   `json:"head_commit"`
	Executable    string   `json:"executable"`
	Argv          []string `json:"argv"`
	CWD           string   `json:"cwd"`
	ExitCode      int      `json:"exit_code"`
	StdoutDigest  string   `json:"stdout_digest"`
	StderrDigest  string   `json:"stderr_digest"`
	StartedAt     string   `json:"started_at"`
	FinishedAt    string   `json:"finished_at"`
	Result        string   `json:"result"`
}

type Gate3PRInputDTO struct {
	TaskRunID  string `json:"task_run_id"`
	Owner      string `json:"owner,omitempty"`
	Repo       string `json:"repo,omitempty"`
	HeadBranch string `json:"head_branch"`
	BaseBranch string `json:"base_branch"`
	Title      string `json:"title,omitempty"`
	Body       string `json:"body,omitempty"`
}

type Gate3PRResultDTO struct {
	Owner    string `json:"owner"`
	Repo     string `json:"repo"`
	PRNumber int    `json:"pr_number"`
	HeadOID  string `json:"head_oid"`
	BaseOID  string `json:"base_oid"`
	State    string `json:"state"`
}

type Gate3CheckItemDTO struct {
	Context    string `json:"context"`
	RunName    string `json:"run_name,omitempty"`
	RunID      int64  `json:"run_id,omitempty"`
	HeadSHA    string `json:"head_sha,omitempty"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
}

type Gate3ReviewItemDTO struct {
	ReviewerLogin   string `json:"reviewer_login"`
	Permission      string `json:"permission"`
	ReviewID        int64  `json:"review_id"`
	State           string `json:"state"`
	ReviewedHeadSHA string `json:"reviewed_head_sha"`
	SubmittedAt     string `json:"submitted_at"`
}

type Gate3PreviewDTO struct {
	TaskRunID                string                      `json:"task_run_id"`
	Owner                    string                      `json:"owner"`
	Repo                     string                      `json:"repo"`
	PRNumber                 int                         `json:"pr_number"`
	PRState                  string                      `json:"pr_state"`
	PromotionHead            string                      `json:"promotion_head"`
	MainBase                 string                      `json:"main_base"`
	OracleSurfaceDigest      string                      `json:"oracle_surface_digest"`
	RequiredCheckDigest      string                      `json:"required_check_digest,omitempty"`
	ProvenanceDigest         string                      `json:"provenance_digest,omitempty"`
	Ready                    bool                        `json:"ready"`
	Issues                   []string                    `json:"issues,omitempty"`
	Checks                   []Gate3CheckItemDTO         `json:"checks,omitempty"`
	Reviews                  []Gate3ReviewItemDTO        `json:"reviews,omitempty"`
	Evidence                 []ImplementationEvidenceDTO `json:"evidence,omitempty"`
	RequiredCheckManifestErr string                      `json:"required_check_manifest_err,omitempty"`
	ProvenanceErr            string                      `json:"provenance_err,omitempty"`
}

type Gate3SubmitInputDTO struct {
	TaskRunID string `json:"task_run_id"`
	PRNumber  int    `json:"pr_number"`
	Owner     string `json:"owner,omitempty"`
	Repo      string `json:"repo,omitempty"`
}

type AuditVerifyResultDTO struct {
	Valid            bool   `json:"valid"`
	TotalLines       int    `json:"total_lines"`
	LegacyLines      int    `json:"legacy_lines"`
	ChainedLines     int    `json:"chained_lines"`
	FirstChainedLine int    `json:"first_chained_line"`
	LastSeq          uint64 `json:"last_seq"`
	LastHash         string `json:"last_hash"`
	Error            string `json:"error,omitempty"`
}

type AdmissionUsageWarningDTO struct {
	Metric    string  `json:"metric"`
	Status    string  `json:"status"`
	Current   float64 `json:"current"`
	Threshold float64 `json:"threshold"`
	Message   string  `json:"message"`
}

type AdmissionUsageDTO struct {
	CPUPercent     float64                    `json:"cpu_percent"`
	CPUStatus      string                     `json:"cpu_status"`
	RSSBytes       uint64                     `json:"rss_bytes"`
	RSSStatus      string                     `json:"rss_status"`
	Source         string                     `json:"source,omitempty"`
	Warnings       []AdmissionUsageWarningDTO `json:"warnings,omitempty"`
	UnknownMetrics []string                   `json:"unknown_metrics,omitempty"`
	PartialMetrics []string                   `json:"partial_metrics,omitempty"`
	EvaluatedAt    string                     `json:"evaluated_at,omitempty"`
}

type AdmissionSnapshotDTO struct {
	ActiveByProvider    map[string]int     `json:"active_by_provider"`
	ParkedByProvider    map[string]int     `json:"parked_by_provider"`
	ActiveEvidenceSlots int                `json:"active_evidence_slots"`
	LastUsage           *AdmissionUsageDTO `json:"last_usage,omitempty"`
}

// ---- Exported Wails Thin Wrappers (strict 3-statement AST contract) ----

func (a *App) StartTaskRunSession(spec TaskRunCreateSpecDTO) (TaskRunStartResultDTO, error) {
	if err := a.beginTxn(); err != nil {
		return TaskRunStartResultDTO{}, err
	}
	defer a.endTxn()
	return a.startTaskRunSession(spec)
}

func (a *App) ResumeTaskRunSession(wsid, prompt, recordCase string) (TaskRunStartResultDTO, error) {
	if err := a.beginTxn(); err != nil {
		return TaskRunStartResultDTO{}, err
	}
	defer a.endTxn()
	return a.resumeTaskRunSession(wsid, prompt, recordCase)
}

func (a *App) ListTaskRuns() ([]TaskRunSummaryDTO, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.listTaskRuns()
}

func (a *App) GetTaskRun(taskRunID string) (TaskRunSummaryDTO, error) {
	if err := a.beginTxn(); err != nil {
		return TaskRunSummaryDTO{}, err
	}
	defer a.endTxn()
	return a.getTaskRun(taskRunID)
}

func (a *App) DetectTaskRunStale() ([]TaskRunStaleResultDTO, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.detectTaskRunStale()
}

func (a *App) RunImplementationEvidence(taskRunID, headRef string) (ImplementationEvidenceDTO, error) {
	if err := a.beginTxn(); err != nil {
		return ImplementationEvidenceDTO{}, err
	}
	defer a.endTxn()
	return a.runImplementationEvidence(taskRunID, headRef)
}

func (a *App) ListImplementationEvidence(taskRunID string) ([]ImplementationEvidenceDTO, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.listImplementationEvidence(taskRunID)
}

func (a *App) EnsureTaskRunPullRequest(input Gate3PRInputDTO) (Gate3PRResultDTO, error) {
	if err := a.beginTxn(); err != nil {
		return Gate3PRResultDTO{}, err
	}
	defer a.endTxn()
	return a.ensureTaskRunPullRequest(input)
}

func (a *App) GetGate3Preview(taskRunID string, prNumber int, owner, repoName string) (Gate3PreviewDTO, error) {
	if err := a.beginTxn(); err != nil {
		return Gate3PreviewDTO{}, err
	}
	defer a.endTxn()
	return a.getGate3Preview(taskRunID, prNumber, owner, repoName)
}

func (a *App) SubmitGate3(input Gate3SubmitInputDTO) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.submitGate3(input)
}

func (a *App) VerifyAuditLog() (AuditVerifyResultDTO, error) {
	if err := a.beginTxn(); err != nil {
		return AuditVerifyResultDTO{}, err
	}
	defer a.endTxn()
	return a.verifyAuditLog()
}

func (a *App) AdmissionStatus() (AdmissionSnapshotDTO, error) {
	if err := a.beginTxn(); err != nil {
		return AdmissionSnapshotDTO{}, err
	}
	defer a.endTxn()
	return a.admissionStatus()
}

// ---- TaskRun Store / Repair / Adapters ----

type appTaskRunRegistry struct{ a *App }

func (r appTaskRunRegistry) Get(wsid string) (wsregistry.Entry, bool) {
	if r.a.wsReg == nil {
		return wsregistry.Entry{}, false
	}
	return r.a.wsReg.Get(wsid)
}

func (r appTaskRunRegistry) Live() []wsregistry.Entry {
	if r.a.wsReg == nil {
		return nil
	}
	return r.a.wsReg.Live()
}

func (r appTaskRunRegistry) SetTaskRunBinding(wsid, taskRunID, snapshotDigest string) error {
	if r.a.wsReg == nil {
		return errNoSessionRegistry
	}
	type binder interface {
		SetTaskRunBinding(wsid, taskRunID, snapshotDigest string) error
	}
	b, ok := r.a.wsReg.(binder)
	if !ok {
		return errors.New("app: session registry does not implement SetTaskRunBinding")
	}
	return b.SetTaskRunBinding(wsid, taskRunID, snapshotDigest)
}

func (r appTaskRunRegistry) ClearTaskRunBinding(wsid string) error {
	if r.a.wsReg == nil {
		return errNoSessionRegistry
	}
	e, ok := r.a.wsReg.Get(wsid)
	if !ok {
		return fmt.Errorf("%w: %q", wsregistry.ErrEntryNotFound, wsid)
	}
	if e.RemovedAt != "" {
		return fmt.Errorf("%w: %q", wsregistry.ErrTombstoned, wsid)
	}
	if e.TaskRunID == "" && e.SnapshotDigest == "" {
		return nil
	}
	e.TaskRunID = ""
	e.SnapshotDigest = ""
	return r.a.wsReg.Put(e)
}

func (a *App) rollbackTaskRunWSID(w appcore.WSID, taskRunID string) error {
	wsid := string(w)
	var delErr error
	if a.wsReg != nil {
		delErr = a.noteRegistryUncertainErr("taskrun_rollback_wsid", wsid, a.wsReg.DeleteUncommitted(wsid))
	}
	var remErr error
	if a.manager != nil {
		remErr = a.manager.RemoveSession(w)
	}
	if remErr == nil {
		a.ensureAdmission().ReleaseSession(w)
	} else {
		a.audit("taskrun_rollback_remove_failed", map[string]any{
			"wsid":        wsid,
			"task_run_id": taskRunID,
			"error":       remErr.Error(),
		})
	}
	return errors.Join(delErr, remErr)
}

func (a *App) hasTaskRunStore() bool {
	if a.taskRunSvc != nil {
		return true
	}
	if a.stateDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(a.stateDir, "taskruns.jsonl"))
	return err == nil
}

func (a *App) ensureTaskRun() (*taskrun.Service, error) {
	if err := a.stateBlockedErr(); err != nil {
		return nil, err
	}
	a.taskRunOnce.Do(func() {
		gateSvc, err := a.ensureGate()
		if err != nil {
			a.taskRunInitErr = err
			return
		}
		if err := os.MkdirAll(a.stateDir, 0o755); err != nil {
			a.taskRunInitErr = err
			return
		}
		j, jerr := taskrun.OpenJournal(filepath.Join(a.stateDir, "taskruns.jsonl"))
		if jerr != nil {
			a.taskRunInitErr = jerr
			return
		}
		svc, serr := taskrun.NewService(taskrun.ServiceDeps{
			Journal:  j,
			Gates:    gateSvc,
			Evidence: appEvidenceStore{a: a},
			Loader:   a.planLoader,
			Git:      a.planGit,
			Registry: appTaskRunRegistry{a: a},
			ULID:     func() string { return contract.NewULID(time.Now()) },
			Now:      func() string { return time.Now().UTC().Format(time.RFC3339Nano) },
			FreezeSession: func(wsid, reason string) error {
				return a.freezeSessionForTaskRun(appcore.WSID(wsid), reason)
			},
			DriveRemove: func(wsid string) error {
				return a.driveRemoveForTaskRunRepair(wsid)
			},
			IsLiveSession: func(wsid string) bool {
				return a.hostFor(appcore.WSID(wsid)) != nil
			},
			Audit: func(kind string, payload map[string]any) {
				a.audit(kind, payload)
			},
		})
		if serr != nil {
			_ = j.Close()
			a.taskRunInitErr = serr
			return
		}
		a.taskRunJournal = j
		a.taskRunSvc = svc
	})
	return a.taskRunSvc, a.taskRunInitErr
}

func (a *App) closeTaskRunJournal() {
	if a.taskRunJournal == nil {
		return
	}
	if err := a.taskRunJournal.Close(); err != nil {
		a.audit("taskrun_journal_close_error", map[string]any{"error": err.Error()})
	}
}

func (a *App) freezeSessionForTaskRun(w appcore.WSID, reason string) error {
	if a.manager == nil {
		return nil
	}
	err := a.freezeImplementationSession(w, reason)
	if errors.Is(err, appcore.ErrSessionNotFound) {
		return nil
	}
	return err
}

// driveRemoveForTaskRunRepair completes an interrupted RemoveSession (Row 4)
// without re-acquiring workflowMu (caller already holds workflowMu).
func (a *App) driveRemoveForTaskRunRepair(wsid string) error {
	if a.wsReg == nil {
		return errNoSessionRegistry
	}
	w := appcore.WSID(wsid)
	if a.registryUncertain() {
		return errRegistryUncertain
	}
	var denyErr, tearErr, cleanupErr error
	if a.manager != nil {
		if p, ok := a.manager.ProviderOf(w); ok {
			denyErr = a.denyApprovalsForRemove(w)
			tearErr = a.endSessionFlowForWSID(w, p)
		}
	}
	cleanupErr = a.cleanupRemovedFiles(w)
	if err := errors.Join(denyErr, tearErr, cleanupErr); err != nil {
		return err
	}
	if regEntry, ok := a.wsReg.Get(wsid); ok && regEntry.RemovedAt == "" {
		if err := a.noteRegistryUncertainErr("tombstone_persist", wsid, a.wsReg.Remove(wsid, "taskrun_abandoned_repair")); err != nil {
			return err
		}
	}
	if a.manager != nil {
		if _, ok := a.manager.ProviderOf(w); ok {
			if err := a.manager.RemoveSession(w); err != nil {
				return err
			}
			a.ensureAdmission().ReleaseSession(w)
		}
	}
	return nil
}

func (a *App) ensureTaskRunRepairedLocked(trSvc *taskrun.Service) (taskrun.RepairReport, error) {
	if !a.taskRunStartupRepaired {
		rep, err := trSvc.StartupRepair()
		if err == nil {
			a.taskRunStartupRepaired = true
		}
		if entries, lerr := trSvc.List(); lerr == nil {
			for _, e := range entries {
				if (e.State == taskrun.StateStale || trSvc.IsLatched(e.TaskRunID)) && e.WSID != "" {
					cause := e.StaleCause
					if cause == "" {
						cause = "taskrun stale"
					}
					_ = a.freezeSessionForTaskRun(appcore.WSID(e.WSID), cause)
				}
			}
		}
		return rep, err
	}
	return trSvc.RuntimeRepair()
}

func (a *App) startupRepairTaskRuns() {
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		a.audit("taskrun_startup_init_error", map[string]any{"error": err.Error()})
		a.noteStartupWarning("TaskRun journal init failed: " + err.Error())
		return
	}
	a.workflowMu.Lock()
	rep, rerr := a.ensureTaskRunRepairedLocked(trSvc)
	a.workflowMu.Unlock()
	if rerr != nil {
		a.audit("taskrun_startup_repair_error", map[string]any{"error": rerr.Error()})
		a.noteStartupWarning("TaskRun startup repair error: " + rerr.Error())
	}
	if len(rep.AbortedCreated) > 0 || len(rep.BackfilledEntries) > 0 ||
		len(rep.AbandonedTombstoned) > 0 || len(rep.RedrivenRemovals) > 0 ||
		len(rep.CompletedAppended) > 0 || len(rep.ClearedEntryWSIDs) > 0 ||
		len(rep.LatchedTaskRuns) > 0 || len(rep.Corruptions) > 0 {
		a.audit("taskrun_startup_repair", map[string]any{
			"aborted":    rep.AbortedCreated,
			"backfilled": rep.BackfilledEntries,
			"abandoned":  rep.AbandonedTombstoned,
			"redriven":   rep.RedrivenRemovals,
			"completed":  rep.CompletedAppended,
			"cleared":    rep.ClearedEntryWSIDs,
			"latched":    rep.LatchedTaskRuns,
			"corrupt":    len(rep.Corruptions),
		})
	}
}

func (a *App) reconcileTaskRunLocked() error {
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return err
	}
	if _, rerr := a.ensureTaskRunRepairedLocked(trSvc); rerr != nil {
		return rerr
	}
	_, serr := trSvc.DetectAndFreezeStale()
	return serr
}

func (a *App) abandonTaskRunOnRemove(wsid string) error {
	if !a.hasTaskRunStore() {
		return nil
	}
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return err
	}
	a.workflowMu.Lock()
	defer a.workflowMu.Unlock()
	if !a.taskRunStartupRepaired {
		if _, rerr := a.ensureTaskRunRepairedLocked(trSvc); rerr != nil {
			return rerr
		}
	}
	return trSvc.AbandonOnRemove(wsid, "user_removed")
}

// ---- StartTaskRunSession & ResumeTaskRunSession ----

func (a *App) startTaskRunSession(spec TaskRunCreateSpecDTO) (TaskRunStartResultDTO, error) {
	if a.wsReg == nil {
		return TaskRunStartResultDTO{}, errNoSessionRegistry
	}
	if a.registryUncertain() {
		return TaskRunStartResultDTO{}, errRegistryUncertain
	}
	if a.createDegraded(contract.ProviderClaude) {
		return TaskRunStartResultDTO{}, errCreateDegraded
	}
	if a.registry == nil {
		return TaskRunStartResultDTO{}, fmt.Errorf("session registry unavailable (startup error: %s)", a.startupErrText())
	}
	if a.evidenceJournal == nil {
		return TaskRunStartResultDTO{}, errors.New("evidence: not initialized")
	}
	if err := a.requireWorkspaceConfirmed("start_taskrun_session", string(contract.ProviderClaude), ""); err != nil {
		return TaskRunStartResultDTO{}, err
	}
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return TaskRunStartResultDTO{}, err
	}

	createSpec := taskrun.CreateSpec{
		PlanID:          spec.PlanID,
		TaskID:          spec.TaskID,
		Gate1ApprovalID: spec.Gate1ApprovalID,
		Gate2ApprovalID: spec.Gate2ApprovalID,
		TCAApprovalID:   spec.TCAApprovalID,
	}
	if spec.SelectedRiskTier != "" || spec.PermissionManifestDigest != "" ||
		spec.ExpectedRedID != "" || spec.ExpectedRedDigest != "" ||
		spec.NegativeControlID != "" || spec.NegativeControlDigest != "" ||
		spec.OracleSurfaceDigest != "" || spec.TestCommit != "" {
		exp := &taskrun.CopiedFields{
			SelectedRiskTier:         spec.SelectedRiskTier,
			PermissionManifestDigest: spec.PermissionManifestDigest,
			OracleSurfaceDigest:      spec.OracleSurfaceDigest,
			TestCommit:               spec.TestCommit,
		}
		if spec.ExpectedRedID != "" || spec.ExpectedRedDigest != "" {
			exp.ExpectedRed = &taskrun.EvidenceRef{
				EvidenceID:        spec.ExpectedRedID,
				EvidenceRunDigest: spec.ExpectedRedDigest,
			}
		}
		if spec.NegativeControlID != "" || spec.NegativeControlDigest != "" {
			exp.NegativeControl = &taskrun.EvidenceRef{
				EvidenceID:        spec.NegativeControlID,
				EvidenceRunDigest: spec.NegativeControlDigest,
			}
		}
		createSpec.Expected = exp
	}

	// CS-A (workflowMu): verify B5 §2.2 preconditions & durably append taskrun_created.
	a.workflowMu.Lock()
	if _, rerr := a.ensureTaskRunRepairedLocked(trSvc); rerr != nil {
		a.workflowMu.Unlock()
		return TaskRunStartResultDTO{}, rerr
	}
	snap, err := trSvc.BeginCreateTaskRun(createSpec)
	a.workflowMu.Unlock()
	if err != nil {
		return TaskRunStartResultDTO{}, err
	}

	abortCreated := func(reason string) {
		a.workflowMu.Lock()
		_ = trSvc.AbortCreatedTaskRun(snap.TaskRunID, reason)
		a.workflowMu.Unlock()
	}

	// Outside lock: load approved context exclusively from gate2 base_commit tree
	// & parse permission_schema: 1 -> deterministic SettingsJSON.
	approvedCtx, err := taskrun.LoadApprovedContext(snap, a.gateSvc, a.planLoader, a.planGit)
	if err != nil {
		abortCreated(err.Error())
		return TaskRunStartResultDTO{}, err
	}
	prompt := spec.Prompt
	if strings.TrimSpace(prompt) == "" {
		prompt = fmt.Sprintf("Implement task %s/%s under TaskRun %s.", snap.PlanID, snap.TaskID, snap.TaskRunID)
	}
	contextBytes := len(approvedCtx.SettingsJSON) + len(prompt)
	promptLogBytes := int64(len(prompt))
	adm := a.ensureAdmission()
	if err := adm.CheckContextBytes(contextBytes); err != nil {
		abortCreated(err.Error())
		return TaskRunStartResultDTO{}, err
	}
	if err := adm.CheckLogBytes(promptLogBytes); err != nil {
		abortCreated(err.Error())
		return TaskRunStartResultDTO{}, err
	}

	// Outside lock: allocate session WSID + broker/socket/MCP config with TASK_RUN_ID.
	wsid, err := a.createSessionImpl(string(contract.ProviderClaude), snap.PlanID+"/"+snap.TaskID)
	if err != nil {
		abortCreated(err.Error())
		return TaskRunStartResultDTO{}, err
	}
	w := appcore.WSID(wsid)

	pre, err := a.allocateClaudeResources(w, snap.TaskRunID)
	if err != nil {
		rbErr := a.rollbackTaskRunWSID(w, snap.TaskRunID)
		abortCreated(err.Error())
		return TaskRunStartResultDTO{}, errors.Join(err, rbErr)
	}

	// CS-B (workflowMu): re-verify currentness + durably append taskrun_bound{wsid}.
	a.workflowMu.Lock()
	_, err = trSvc.BindTaskRun(snap.TaskRunID, wsid)
	a.workflowMu.Unlock()
	if err != nil {
		pre.cleanup(a)
		rbErr := a.rollbackTaskRunWSID(w, snap.TaskRunID)
		abortCreated(err.Error())
		return TaskRunStartResultDTO{}, errors.Join(err, rbErr)
	}

	// Outside lock: claude.Start -> publish host -> CommitEntryBinding.
	// On claude.Start failure, TaskRun stays "bound" for §3.5 resume-to-original (NOT aborted).
	subID, err := a.manager.BeginNewSessionSubmit(w, snap.PlanID+"/"+snap.TaskID)
	if err != nil {
		pre.cleanup(a)
		return TaskRunStartResultDTO{}, err
	}
	ticket, err := a.beginPromptTurn(w, contextBytes, promptLogBytes)
	if err != nil {
		_ = a.manager.RejectSubmit(w, subID)
		pre.cleanup(a)
		return TaskRunStartResultDTO{}, err
	}
	defer ticket.Rollback()

	commit, serr := a.startClaudeWithOptions(w, prompt, "", spec.RecordCase, approvedCtx.SettingsJSON, snap.TaskRunID, pre)
	if serr != nil {
		_ = a.manager.RejectSubmit(w, subID)
		return TaskRunStartResultDTO{}, serr
	}
	host := a.hostFor(w)
	aerr := a.manager.AcceptSubmit(w, subID, "", prompt)
	commit(aerr == nil)
	if aerr != nil {
		return TaskRunStartResultDTO{}, aerr
	}
	ticket.Commit()
	a.commitSessionIdentity(w, contract.ProviderClaude, a.hostSessionID(host), snap.PlanID+"/"+snap.TaskID)
	if berr := trSvc.CommitEntryBinding(snap.TaskRunID); berr != nil {
		a.noteRegistryWriteResult(w, contract.ProviderClaude, "commit_taskrun_binding", berr)
	}
	a.audit("taskrun_session_started", map[string]any{
		"task_run_id":     snap.TaskRunID,
		"snapshot_digest": snap.SnapshotDigest,
		"wsid":            wsid,
		"plan_id":         snap.PlanID,
		"task_id":         snap.TaskID,
	})
	return TaskRunStartResultDTO{
		TaskRunID:      snap.TaskRunID,
		SnapshotDigest: snap.SnapshotDigest,
		WSID:           wsid,
		PlanID:         snap.PlanID,
		TaskID:         snap.TaskID,
	}, nil
}

// prepareTaskRunResumeContext checks whether wsid is bound to a TaskRun (in
// either TaskRun journal or wsregistry Entry) and enforces B5 §3.5
// ValidateResume + LoadApprovedContext. Returns (ctx, trID, true, nil) when
// wsid is a valid resumable TaskRun session; (zero, "", false, nil) when wsid
// is a casual non-TaskRun session; or an error when resume must fail closed.
func (a *App) prepareTaskRunResumeContext(wsid string, prov contract.Provider) (taskrun.ApprovedContext, string, bool, error) {
	var hasRegTaskRunFields bool
	if a.wsReg != nil {
		if regEntry, ok := a.wsReg.Get(wsid); ok {
			if regEntry.TaskRunID != "" || regEntry.SnapshotDigest != "" {
				hasRegTaskRunFields = true
			}
		}
	}
	if !a.hasTaskRunStore() && !hasRegTaskRunFields {
		return taskrun.ApprovedContext{}, "", false, nil
	}
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return taskrun.ApprovedContext{}, "", false, err
	}
	a.workflowMu.Lock()
	if _, rerr := a.ensureTaskRunRepairedLocked(trSvc); rerr != nil {
		a.workflowMu.Unlock()
		return taskrun.ApprovedContext{}, "", false, rerr
	}
	res, verr := trSvc.ValidateResume(wsid)
	a.workflowMu.Unlock()
	if verr != nil {
		if errors.Is(verr, taskrun.ErrNotFound) && !hasRegTaskRunFields {
			return taskrun.ApprovedContext{}, "", false, nil
		}
		return taskrun.ApprovedContext{}, "", false, verr
	}
	if prov != contract.ProviderClaude {
		return taskrun.ApprovedContext{}, "", false, fmt.Errorf("taskrun: resume only supported on claude provider, got %s", prov)
	}
	approvedCtx, cerr := taskrun.LoadApprovedContext(res.Snapshot, a.gateSvc, a.planLoader, a.planGit)
	if cerr != nil {
		return taskrun.ApprovedContext{}, "", false, cerr
	}
	return approvedCtx, res.TaskRunID, true, nil
}

func (a *App) resumeTaskRunSession(wsid, prompt, recordCase string) (TaskRunStartResultDTO, error) {
	if wsid == "" {
		return TaskRunStartResultDTO{}, errors.New("taskrun: wsid is required")
	}
	w, prov, err := a.resolveWSID("resume taskrun session", wsid)
	if err != nil {
		if a.wsReg != nil {
			if regEntry, ok := a.wsReg.Get(wsid); ok && regEntry.RemovedAt != "" {
				return TaskRunStartResultDTO{}, fmt.Errorf("%w: %s", taskrun.ErrSessionTombstoned, wsid)
			}
		}
		return TaskRunStartResultDTO{}, err
	}
	if a.registryUncertain() {
		return TaskRunStartResultDTO{}, errRegistryUncertain
	}
	if err := a.requireWorkspaceConfirmed("resume_taskrun_session", string(prov), wsid); err != nil {
		return TaskRunStartResultDTO{}, err
	}
	approvedCtx, trID, isTaskRun, err := a.prepareTaskRunResumeContext(wsid, prov)
	if err != nil {
		return TaskRunStartResultDTO{}, err
	}
	if !isTaskRun {
		return TaskRunStartResultDTO{}, fmt.Errorf("%w: no TaskRun bound to wsid %s", taskrun.ErrNotFound, wsid)
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = fmt.Sprintf("Resume task %s/%s under TaskRun %s.", approvedCtx.Snapshot.PlanID, approvedCtx.Snapshot.TaskID, trID)
	}
	contextBytes := len(approvedCtx.SettingsJSON) + len(prompt)
	promptLogBytes := int64(len(prompt))
	if err := a.checkPromptTurn(w, contextBytes, promptLogBytes); err != nil {
		return TaskRunStartResultDTO{}, err
	}
	resume := a.registryResume(w)
	taskLabel := approvedCtx.Snapshot.PlanID + "/" + approvedCtx.Snapshot.TaskID
	subID, err := a.manager.BeginNewSessionSubmit(w, taskLabel)
	if err != nil {
		return TaskRunStartResultDTO{}, err
	}
	ticket, err := a.beginPromptTurn(w, contextBytes, promptLogBytes)
	if err != nil {
		_ = a.manager.RejectSubmit(w, subID)
		return TaskRunStartResultDTO{}, err
	}
	defer ticket.Rollback()
	commit, serr := a.startClaudeWithOptions(w, prompt, resume, recordCase, approvedCtx.SettingsJSON, trID, nil)
	if serr != nil {
		_ = a.manager.RejectSubmit(w, subID)
		return TaskRunStartResultDTO{}, serr
	}
	host := a.hostFor(w)
	aerr := a.manager.AcceptSubmit(w, subID, "", prompt)
	commit(aerr == nil)
	if aerr != nil {
		return TaskRunStartResultDTO{}, aerr
	}
	ticket.Commit()
	a.commitSessionIdentity(w, contract.ProviderClaude, a.hostSessionID(host), taskLabel)
	if berr := a.taskRunSvc.CommitEntryBinding(trID); berr != nil {
		a.noteRegistryWriteResult(w, contract.ProviderClaude, "commit_taskrun_binding", berr)
	}
	return TaskRunStartResultDTO{
		TaskRunID:      trID,
		SnapshotDigest: approvedCtx.Snapshot.SnapshotDigest,
		WSID:           wsid,
		PlanID:         approvedCtx.Snapshot.PlanID,
		TaskID:         approvedCtx.Snapshot.TaskID,
	}, nil
}

// ---- TaskRun Query & STALE Bindings ----

func toTaskRunSummaryDTO(trSvc *taskrun.Service, e taskrun.Entry) TaskRunSummaryDTO {
	latched := false
	pendingComp := false
	if trSvc != nil {
		latched = trSvc.IsLatched(e.TaskRunID)
		pendingComp = trSvc.IsPendingCompleted(e.TaskRunID)
	}
	return TaskRunSummaryDTO{
		TaskRunID:                e.TaskRunID,
		State:                    string(e.State),
		PlanID:                   e.Snapshot.PlanID,
		TaskID:                   e.Snapshot.TaskID,
		WSID:                     e.WSID,
		SnapshotDigest:           e.Snapshot.SnapshotDigest,
		SelectedRiskTier:         e.Snapshot.SelectedRiskTier,
		PermissionManifestDigest: e.Snapshot.PermissionManifestDigest,
		OracleSurfaceDigest:      e.Snapshot.OracleSurfaceDigest,
		TestCommit:               e.Snapshot.TestCommit,
		ImplementationBaseCommit: e.Snapshot.ImplementationBaseCommit,
		Gate1ApprovalID:          e.Snapshot.Gate1Approval.ApprovalID,
		Gate2ApprovalID:          e.Snapshot.Gate2Approval.ApprovalID,
		TCAApprovalID:            e.Snapshot.TCAApproval.ApprovalID,
		Gate3ApprovalID:          e.Gate3ApprovalID,
		CreatedAt:                e.CreatedAt,
		BoundAt:                  e.BoundAt,
		TerminalAt:               e.TerminalAt,
		TerminalReason:           e.TerminalReason,
		StaleCause:               e.StaleCause,
		Latched:                  latched,
		PendingCompleted:         pendingComp,
	}
}

func (a *App) listTaskRuns() ([]TaskRunSummaryDTO, error) {
	if !a.hasTaskRunStore() {
		return []TaskRunSummaryDTO{}, nil
	}
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return nil, err
	}
	entries, err := trSvc.List()
	if err != nil {
		return nil, err
	}
	out := make([]TaskRunSummaryDTO, 0, len(entries))
	for _, e := range entries {
		out = append(out, toTaskRunSummaryDTO(trSvc, e))
	}
	return out, nil
}

func (a *App) getTaskRun(taskRunID string) (TaskRunSummaryDTO, error) {
	if taskRunID == "" {
		return TaskRunSummaryDTO{}, errors.New("taskrun: task_run_id is required")
	}
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return TaskRunSummaryDTO{}, err
	}
	e, err := trSvc.Lookup(taskRunID)
	if err != nil {
		return TaskRunSummaryDTO{}, err
	}
	return toTaskRunSummaryDTO(trSvc, e), nil
}

func (a *App) detectTaskRunStale() ([]TaskRunStaleResultDTO, error) {
	if !a.hasTaskRunStore() {
		return []TaskRunStaleResultDTO{}, nil
	}
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return nil, err
	}
	a.workflowMu.Lock()
	defer a.workflowMu.Unlock()
	if _, rerr := a.ensureTaskRunRepairedLocked(trSvc); rerr != nil {
		return nil, rerr
	}
	res, err := trSvc.DetectAndFreezeStale()
	out := make([]TaskRunStaleResultDTO, 0, len(res))
	for _, r := range res {
		out = append(out, TaskRunStaleResultDTO{
			TaskRunID:       r.TaskRunID,
			WSID:            r.WSID,
			Cause:           r.Cause,
			Owner:           string(r.Owner),
			RuntimeFrozen:   r.RuntimeFrozen,
			GateReconciled:  r.GateReconciled,
			TaskRunAppended: r.TaskRunAppended,
		})
	}
	return out, err
}

// ---- Implementation Evidence ----

func toImplementationEvidenceDTO(ev evidence.ImplementationEvidence) ImplementationEvidenceDTO {
	return ImplementationEvidenceDTO{
		SchemaVersion: ev.SchemaVersion,
		EvidenceID:    ev.EvidenceID,
		TaskRunID:     ev.TaskRunID,
		Kind:          ev.Kind,
		PlanCommit:    ev.PlanCommit,
		BaseCommit:    ev.BaseCommit,
		HeadCommit:    ev.HeadCommit,
		Executable:    ev.Command.Executable,
		Argv:          slices.Clone(ev.Command.Argv),
		CWD:           ev.CWD,
		ExitCode:      ev.ExitCode,
		StdoutDigest:  ev.StdoutDigest,
		StderrDigest:  ev.StderrDigest,
		StartedAt:     ev.StartedAt,
		FinishedAt:    ev.FinishedAt,
		Result:        ev.Result,
	}
}

func (a *App) runImplementationEvidence(taskRunID, headRef string) (ImplementationEvidenceDTO, error) {
	if taskRunID == "" || headRef == "" {
		return ImplementationEvidenceDTO{}, errors.New("evidence: task_run_id and head_ref are required")
	}
	if a.evidenceJournal == nil {
		return ImplementationEvidenceDTO{}, errors.New("evidence: not initialized")
	}
	slotTok, aerr := a.ensureAdmission().AcquireEvidenceSlot()
	if aerr != nil {
		return ImplementationEvidenceDTO{}, aerr
	}
	defer slotTok.Release()

	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return ImplementationEvidenceDTO{}, err
	}

	a.workflowMu.Lock()
	if _, rerr := a.ensureTaskRunRepairedLocked(trSvc); rerr != nil {
		a.workflowMu.Unlock()
		return ImplementationEvidenceDTO{}, rerr
	}
	if _, serr := trSvc.DetectAndFreezeStale(); serr != nil {
		a.workflowMu.Unlock()
		return ImplementationEvidenceDTO{}, serr
	}
	entry, err := trSvc.Lookup(taskRunID)
	if err != nil {
		a.workflowMu.Unlock()
		return ImplementationEvidenceDTO{}, err
	}
	if entry.State == taskrun.StateStale || trSvc.IsLatched(taskRunID) {
		a.workflowMu.Unlock()
		return ImplementationEvidenceDTO{}, fmt.Errorf("%w: %s", taskrun.ErrTaskRunStale, taskRunID)
	}
	if entry.State != taskrun.StateBound {
		a.workflowMu.Unlock()
		return ImplementationEvidenceDTO{}, fmt.Errorf("%w: TaskRun %s in state %s cannot run implementation evidence", taskrun.ErrInvalidTransition, taskRunID, entry.State)
	}
	gate2Rec, gate2State, gerr := a.gateSvc.Lookup(entry.Snapshot.Gate2Approval.ApprovalID)
	if gerr != nil || gate2State != gate.Active || gate2Rec == nil {
		a.workflowMu.Unlock()
		return ImplementationEvidenceDTO{}, fmt.Errorf("evidence: gate2 %s is not active (state=%s, err=%v)", entry.Snapshot.Gate2Approval.ApprovalID, gate2State, gerr)
	}
	planCommit := gitOIDFromDigest(bindingDigest(gate2Rec.Bindings, "base_commit"))
	if planCommit == "" {
		a.workflowMu.Unlock()
		return ImplementationEvidenceDTO{}, fmt.Errorf("evidence: gate2 %s missing base_commit binding", entry.Snapshot.Gate2Approval.ApprovalID)
	}
	planID := entry.Snapshot.PlanID
	taskID := entry.Snapshot.TaskID
	baseCommit := entry.Snapshot.ImplementationBaseCommit
	a.workflowMu.Unlock()

	if a.phaseNow() == phaseShuttingDown {
		return ImplementationEvidenceDTO{}, errors.New("app shutting down")
	}

	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()

	if a.manager != nil {
		a.manager.EmitWorkspace("implementation_evidence", nil, map[string]any{
			"phase": "started", "task_run_id": taskRunID,
			"plan_id": planID, "task_id": taskID, "head_ref": headRef,
		})
	}

	var evidenceID string
	ulidFn := func() string {
		id := contract.NewULID(time.Now())
		a.evidenceMu.Lock()
		a.evidenceActive[id] = cancel
		a.evidenceMu.Unlock()
		evidenceID = id
		if a.phaseNow() == phaseShuttingDown {
			cancel()
		}
		return id
	}
	nowFn := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	ld := evidence.PlanContextLoader(a.planLoader)
	if a.evidenceContextLoaderOverride != nil {
		ld = a.evidenceContextLoaderOverride
	}
	ev, runErr := evidence.RunImplementationEvidence(
		ctx, a.workspaceDir, a.evidenceCASDir, a.evidenceRegistryPath,
		ld, evidence.ImplRunSpec{
			TaskRunID:  taskRunID,
			PlanID:     planID,
			TaskID:     taskID,
			PlanCommit: planCommit,
			BaseCommit: baseCommit,
			HeadRef:    headRef,
		}, ulidFn, nowFn,
	)
	if runErr == nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			runErr = fmt.Errorf("evidence: impl run canceled: %w", ctxErr)
		}
	}

	a.evidenceMu.Lock()
	if evidenceID != "" {
		delete(a.evidenceActive, evidenceID)
	}
	var appendErr error
	if runErr == nil {
		appendErr = a.evidenceJournal.AppendImplementationEvidence(ev)
	}
	a.evidenceMu.Unlock()

	finalErr := runErr
	if finalErr == nil {
		finalErr = appendErr
	}
	if a.manager != nil {
		payload := map[string]any{
			"phase": "finished", "evidence_id": evidenceID, "task_run_id": taskRunID,
			"plan_id": planID, "task_id": taskID,
		}
		if finalErr != nil {
			payload["error"] = finalErr.Error()
		} else {
			payload["result"] = ev.Result
			payload["head_commit"] = ev.HeadCommit
		}
		a.manager.EmitWorkspace("implementation_evidence", nil, payload)
	}
	if finalErr != nil {
		return ImplementationEvidenceDTO{}, finalErr
	}
	return toImplementationEvidenceDTO(ev), nil
}

func (a *App) listImplementationEvidence(taskRunID string) ([]ImplementationEvidenceDTO, error) {
	if taskRunID == "" {
		return nil, errors.New("evidence: task_run_id is required")
	}
	if a.evidenceJournal == nil {
		return nil, errors.New("evidence: not initialized")
	}
	evs := a.evidenceJournal.ListImplementationEvidenceByTaskRun(taskRunID)
	out := make([]ImplementationEvidenceDTO, 0, len(evs))
	for _, ev := range evs {
		out = append(out, toImplementationEvidenceDTO(ev))
	}
	return out, nil
}

// ---- Forge & Gate 3 Wiring (C1b + rev7 Full-Review Re-Read) ----

type reviewEvidenceProvenanceManifest struct {
	ManifestSchema int                                  `json:"manifest_schema"`
	Reviews        []gatepolicy.ReviewEntry             `json:"reviews"`
	Evidence       []evidence.ImplementationEvidenceRef `json:"evidence"`
}

type gate3VerifyContext struct {
	TaskRunID           string
	Repo                forge.RepoID
	PR                  forge.PRRef
	OracleSurfaceDigest string
}

func (a *App) resolveForgeClient() (forge.Forge, error) {
	if a.forgeOverride != nil {
		return a.forgeOverride, nil
	}
	token := strings.TrimSpace(a.forgeTokenOverride)
	for _, key := range []string{"WORKBENCH_GITHUB_TOKEN", "GITHUB_TOKEN", "GH_TOKEN"} {
		if token != "" {
			break
		}
		token = strings.TrimSpace(os.Getenv(key))
	}
	if token == "" {
		return nil, errors.New("forge: github token not configured (set WORKBENCH_GITHUB_TOKEN or GITHUB_TOKEN)")
	}
	baseURL := strings.TrimSpace(a.forgeBaseURLOverride)
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("WORKBENCH_GITHUB_API_URL"))
	}
	if baseURL == "" {
		baseURL = forge.DefaultGitHubBaseURL
	}
	return forge.NewGitHubForge(forge.GitHubConfig{
		BaseURL: baseURL,
		TokenProvider: func(context.Context) (string, error) {
			return token, nil
		},
	})
}

func (a *App) resolveForgeRepo(explicitOwner, explicitRepo string) (forge.RepoID, error) {
	if strings.TrimSpace(explicitOwner) != "" && strings.TrimSpace(explicitRepo) != "" {
		return forge.RepoID{Owner: strings.TrimSpace(explicitOwner), Repo: strings.TrimSpace(explicitRepo)}, nil
	}
	if a.forgeRepoOverride != nil {
		return *a.forgeRepoOverride, nil
	}
	if o, r := strings.TrimSpace(os.Getenv("WORKBENCH_GITHUB_OWNER")), strings.TrimSpace(os.Getenv("WORKBENCH_GITHUB_REPO")); o != "" && r != "" {
		return forge.RepoID{Owner: o, Repo: r}, nil
	}
	if ghRepo := strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")); ghRepo != "" {
		if o, r, ok := strings.Cut(ghRepo, "/"); ok && o != "" && r != "" {
			return forge.RepoID{Owner: o, Repo: r}, nil
		}
	}
	if a.planGit.root != "" {
		if out, err := a.planGit.Git("remote", "get-url", "origin"); err == nil {
			if repo, ok := parseGitHubRemoteURL(strings.TrimSpace(string(out))); ok {
				return repo, nil
			}
		}
	}
	return forge.RepoID{}, errors.New("forge: repository owner/repo not configured and could not be derived from origin remote")
}

func parseGitHubRemoteURL(raw string) (forge.RepoID, bool) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimSuffix(raw, ".git")
	var pathPart string
	switch {
	case strings.HasPrefix(raw, "https://github.com/"):
		pathPart = strings.TrimPrefix(raw, "https://github.com/")
	case strings.HasPrefix(raw, "http://github.com/"):
		pathPart = strings.TrimPrefix(raw, "http://github.com/")
	case strings.HasPrefix(raw, "git@github.com:"):
		pathPart = strings.TrimPrefix(raw, "git@github.com:")
	case strings.HasPrefix(raw, "ssh://git@github.com/"):
		pathPart = strings.TrimPrefix(raw, "ssh://git@github.com/")
	default:
		return forge.RepoID{}, false
	}
	parts := strings.Split(strings.Trim(pathPart, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return forge.RepoID{}, false
	}
	return forge.RepoID{Owner: parts[0], Repo: parts[1]}, true
}

func normalizeBranchRef(branch string) forge.BranchRef {
	branch = strings.TrimSpace(branch)
	if branch == "" || strings.HasPrefix(branch, "refs/heads/") {
		return forge.BranchRef(branch)
	}
	return forge.BranchRef("refs/heads/" + branch)
}

func gitOIDBindingDigest(oid string) string {
	oid = strings.TrimSpace(oid)
	if strings.HasPrefix(oid, "git:") {
		return oid
	}
	if len(oid) == 64 {
		return "git:sha256:" + oid
	}
	return "git:sha1:" + oid
}

func parsePRRefToken(ref string) (forge.RepoID, forge.PRRef, bool) {
	// Accepts "owner/repo#123" or "pr:123"
	if ownerRepo, numStr, ok := strings.Cut(ref, "#"); ok {
		if owner, repo, ok2 := strings.Cut(ownerRepo, "/"); ok2 && owner != "" && repo != "" {
			if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
				return forge.RepoID{Owner: owner, Repo: repo}, forge.PRRef{Number: n}, true
			}
		}
	}
	if numStr, ok := strings.CutPrefix(ref, "pr:"); ok {
		if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
			return forge.RepoID{}, forge.PRRef{Number: n}, true
		}
	}
	return forge.RepoID{}, forge.PRRef{}, false
}

func (a *App) prepareGate3VerifyContext(approvalID string) *gate3VerifyContext {
	if a.gateJournal == nil {
		return nil
	}
	entries, err := gate.Project(a.gateJournal.Ops())
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if e.ApprovalID != approvalID || e.Request == nil || e.Request.Gate != "gate3_promotion" {
			continue
		}
		return a.contextFromGate3Bindings(e.Request.Bindings)
	}
	return nil
}

func (a *App) contextFromGate3Bindings(bs []gate.Binding) *gate3VerifyContext {
	ctx := &gate3VerifyContext{}
	for _, b := range bs {
		switch b.Kind {
		case "task_run":
			ctx.TaskRunID = strings.TrimPrefix(b.Ref, "taskrun:")
		case "oracle_surface":
			ctx.OracleSurfaceDigest = b.Digest
		case "required_check_manifest", "main_base", "promotion_head", "review_evidence_provenance":
			repo, pr, ok := parsePRRefToken(b.Ref)
			if ok {
				if pr.Number > 0 && ctx.PR.Number == 0 {
					ctx.PR = pr
				}
				if repo.Owner != "" && repo.Repo != "" && ctx.Repo.Owner == "" {
					ctx.Repo = repo
				}
			}
		}
	}
	if ctx.Repo.Owner == "" {
		if r, err := a.resolveForgeRepo("", ""); err == nil {
			ctx.Repo = r
		}
	}
	return ctx
}

func (a *App) findPendingGate3ContextFallback(taskRunID, promotionHead string) (*gate3VerifyContext, error) {
	if a.activeGate3Ctx != nil {
		return a.activeGate3Ctx, nil
	}
	if a.gateJournal == nil {
		return nil, errors.New("gate3: gate journal unavailable")
	}
	entries, err := gate.Project(a.gateJournal.Ops())
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.State != gate.Pending || e.Request == nil || e.Request.Gate != "gate3_promotion" {
			continue
		}
		if taskRunID != "" && e.Request.Subject == "taskrun:"+taskRunID {
			return a.contextFromGate3Bindings(e.Request.Bindings), nil
		}
		if promotionHead != "" && bindingDigest(e.Request.Bindings, "promotion_head") == promotionHead {
			return a.contextFromGate3Bindings(e.Request.Bindings), nil
		}
	}
	return nil, fmt.Errorf("%w: pending gate3 context not found", gatepolicy.ErrGate3Mismatch)
}

func (a *App) gate3Deps() gatepolicy.Gate3Deps {
	return gatepolicy.Gate3Deps{
		OnTaskRunStale: func(taskRunID, snapshotDigest string) (bool, string, error) {
			if !a.hasTaskRunStore() {
				return false, "", nil
			}
			trSvc, err := a.ensureTaskRun()
			if err != nil {
				return false, "", err
			}
			return trSvc.CheckTaskRunStale(taskRunID, snapshotDigest)
		},
		VerifyTaskRun: func(taskRunID, snapshotDigest string) error {
			trSvc, err := a.ensureTaskRun()
			if err != nil {
				return err
			}
			stale, cause, serr := trSvc.CheckTaskRunStale(taskRunID, snapshotDigest)
			if serr != nil {
				return serr // transient
			}
			if stale {
				return fmt.Errorf("%w: %s", gatepolicy.ErrGate3Mismatch, cause)
			}
			entries, _, perr := taskrun.Project(a.taskRunJournal.Ops(), nil)
			if perr != nil {
				return perr
			}
			var found *taskrun.Entry
			for i := range entries {
				if entries[i].TaskRunID == taskRunID {
					found = &entries[i]
					break
				}
			}
			if found == nil {
				return fmt.Errorf("%w: taskrun %s not found", gatepolicy.ErrGate3Mismatch, taskRunID)
			}
			if found.State != taskrun.StateBound {
				return fmt.Errorf("%w: taskrun %s is in state %s (want bound)", gatepolicy.ErrGate3Mismatch, taskRunID, found.State)
			}
			if a.activeGate3Ctx != nil && a.activeGate3Ctx.OracleSurfaceDigest != "" &&
				a.activeGate3Ctx.OracleSurfaceDigest != found.Snapshot.OracleSurfaceDigest {
				return fmt.Errorf("%w: oracle_surface digest %s != snapshot %s",
					gatepolicy.ErrGate3Mismatch, a.activeGate3Ctx.OracleSurfaceDigest, found.Snapshot.OracleSurfaceDigest)
			}
			return nil
		},
		VerifyForge: func(promotionHead, mainBase, requiredCheckDigest string) error {
			g3Ctx, err := a.findPendingGate3ContextFallback("", promotionHead)
			if err != nil {
				return err
			}
			if g3Ctx.PR.Number <= 0 || g3Ctx.Repo.Owner == "" || g3Ctx.Repo.Repo == "" {
				return fmt.Errorf("%w: missing PR/repo binding", gatepolicy.ErrGate3Mismatch)
			}
			f, err := a.resolveForgeClient()
			if err != nil {
				return err // transient/unconfigured
			}
			ctx, cancel := context.WithTimeout(a.procRoot(), 30*time.Second)
			defer cancel()

			headOID := gitOIDFromDigest(promotionHead)
			baseOID := gitOIDFromDigest(mainBase)

			prState, err := f.GetPullRequest(ctx, g3Ctx.Repo, g3Ctx.PR)
			if err != nil {
				return err // transient
			}
			if prState.State != "open" {
				return fmt.Errorf("%w: pull request #%d state is %q (want open)", gatepolicy.ErrGate3Mismatch, g3Ctx.PR.Number, prState.State)
			}
			if string(prState.HeadOID) != headOID {
				return fmt.Errorf("%w: PR head %s != promotion_head %s", gatepolicy.ErrGate3Mismatch, prState.HeadOID, headOID)
			}
			if string(prState.BaseOID) != baseOID {
				return fmt.Errorf("%w: PR base %s != main_base %s", gatepolicy.ErrGate3Mismatch, prState.BaseOID, baseOID)
			}

			// Verify promotion_head is a descendant of main_base (B5 §5.3(4)).
			if _, aerr := a.planGit.Git("merge-base", "--is-ancestor", baseOID, headOID); aerr != nil {
				var ec interface{ ExitCode() int }
				if errors.As(aerr, &ec) && ec.ExitCode() == 1 {
					return fmt.Errorf("%w: promotion_head %s is not a descendant of main_base %s", gatepolicy.ErrGate3Mismatch, headOID, baseOID)
				}
				return fmt.Errorf("gate3: verify base ancestry %s..%s: %w", baseOID, headOID, aerr)
			}

			rc, err := f.GetRequiredChecks(ctx, g3Ctx.Repo, g3Ctx.PR, forge.OID(headOID))
			if err != nil {
				return err // transient
			}
			manifest, err := gatepolicy.BuildRequiredCheckManifest(rc, forge.OID(headOID))
			if err != nil {
				return fmt.Errorf("%w: %v", gatepolicy.ErrGate3Mismatch, err)
			}
			if err := gatepolicy.VerifyRequiredCheckManifest(manifest, forge.OID(headOID)); err != nil {
				return fmt.Errorf("%w: %v", gatepolicy.ErrGate3Mismatch, err)
			}
			digest, err := gatepolicy.ManifestDigest(manifest)
			if err != nil {
				return err
			}
			if digest != requiredCheckDigest {
				return fmt.Errorf("%w: required_check_manifest digest %s != binding %s", gatepolicy.ErrGate3Mismatch, digest, requiredCheckDigest)
			}
			return nil
		},
		VerifyProvenance: func(taskRunID, provenanceDigest, promotionHead string) error {
			g3Ctx, err := a.findPendingGate3ContextFallback(taskRunID, promotionHead)
			if err != nil {
				return err
			}
			if g3Ctx.PR.Number <= 0 || g3Ctx.Repo.Owner == "" || g3Ctx.Repo.Repo == "" {
				return fmt.Errorf("%w: missing PR/repo binding", gatepolicy.ErrGate3Mismatch)
			}
			if a.evidenceJournal == nil {
				return errors.New("gate3: evidence journal not initialized")
			}
			f, err := a.resolveForgeClient()
			if err != nil {
				return err // transient
			}
			ctx, cancel := context.WithTimeout(a.procRoot(), 30*time.Second)
			defer cancel()

			headOID := gitOIDFromDigest(promotionHead)

			// rev7 anti-drop: ALWAYS re-read complete review set and query collaborator
			// permissions for every eligible/deciding reviewer.
			reviewEntries, err := a.readAndVerifyForgeReviews(ctx, f, g3Ctx.Repo, g3Ctx.PR, forge.OID(headOID))
			if err != nil {
				return err
			}

			// Rebuild complete implementation_evidence set and verify CAS + reloaded TestContract.Command.
			evRefs, err := a.verifyTaskRunEvidenceForGate3(taskRunID, headOID)
			if err != nil {
				return err
			}

			manifest := reviewEvidenceProvenanceManifest{
				ManifestSchema: 1,
				Reviews:        reviewEntries,
				Evidence:       evRefs,
			}
			digest, err := gatepolicy.ManifestDigest(manifest)
			if err != nil {
				return err
			}
			if digest != provenanceDigest {
				return fmt.Errorf("%w: review_evidence_provenance digest %s != binding %s", gatepolicy.ErrGate3Mismatch, digest, provenanceDigest)
			}
			return nil
		},
	}
}

// readAndVerifyForgeReviews implements the C1 rev7 anti-drop contract:
// re-reads the complete PR review set via GetReviews, fetches collaborator
// permissions fail-closed via GetCollaboratorPermission, builds the canonical
// ReviewSection, and verifies zero eligible CHANGES_REQUESTED + >=1 APPROVED@head.
func (a *App) readAndVerifyForgeReviews(
	ctx context.Context,
	f forge.Forge,
	repo forge.RepoID,
	pr forge.PRRef,
	head forge.OID,
) ([]gatepolicy.ReviewEntry, error) {
	reviews, err := f.GetReviews(ctx, repo, pr)
	if err != nil {
		return nil, err // transient
	}
	perms := map[string]forge.Permission{}
	for _, r := range reviews {
		switch r.State {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			if _, ok := perms[r.ReviewerLogin]; ok {
				continue
			}
			p, perr := f.GetCollaboratorPermission(ctx, repo, r.ReviewerLogin)
			if perr != nil {
				return nil, perr // fail closed (transient), never coerce to PermissionNone
			}
			perms[r.ReviewerLogin] = p
		}
	}
	entries, err := gatepolicy.BuildReviewSection(reviews, perms)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", gatepolicy.ErrGate3Mismatch, err)
	}
	if err := gatepolicy.VerifyReviewSection(entries, head); err != nil {
		return nil, fmt.Errorf("%w: %v", gatepolicy.ErrGate3Mismatch, err)
	}
	return entries, nil
}

func (a *App) verifyTaskRunEvidenceForGate3(taskRunID, headOID string) ([]evidence.ImplementationEvidenceRef, error) {
	if a.taskRunJournal == nil {
		return nil, errors.New("gate3: taskrun journal not initialized")
	}
	entries, _, err := taskrun.Project(a.taskRunJournal.Ops(), nil)
	if err != nil {
		return nil, err
	}
	var trEntry *taskrun.Entry
	for i := range entries {
		if entries[i].TaskRunID == taskRunID {
			trEntry = &entries[i]
			break
		}
	}
	if trEntry == nil {
		return nil, fmt.Errorf("%w: taskrun %s not found", gatepolicy.ErrGate3Mismatch, taskRunID)
	}
	gate2Rec, gate2State, err := a.gateSvc.Lookup(trEntry.Snapshot.Gate2Approval.ApprovalID)
	if err != nil {
		return nil, err
	}
	if gate2State != gate.Active || gate2Rec == nil {
		return nil, fmt.Errorf("%w: gate2 %s not active (state=%s)", gatepolicy.ErrGate3Mismatch, trEntry.Snapshot.Gate2Approval.ApprovalID, gate2State)
	}
	planCommit := gitOIDFromDigest(bindingDigest(gate2Rec.Bindings, "base_commit"))
	if planCommit == "" {
		return nil, fmt.Errorf("%w: gate2 %s missing base_commit", gatepolicy.ErrGate3Mismatch, trEntry.Snapshot.Gate2Approval.ApprovalID)
	}

	evs := a.evidenceJournal.ListImplementationEvidenceByTaskRun(taskRunID)
	if err := evidence.VerifyImplementationEvidenceSet(
		a.evidenceCASDir, a.planLoader,
		taskRunID, trEntry.Snapshot.PlanID, trEntry.Snapshot.TaskID,
		planCommit, trEntry.Snapshot.ImplementationBaseCommit, headOID, evs,
	); err != nil {
		return nil, fmt.Errorf("%w: %v", gatepolicy.ErrGate3Mismatch, err)
	}
	return a.evidenceJournal.RebuildImplementationEvidenceSet(taskRunID)
}

func (a *App) ensureTaskRunPullRequest(input Gate3PRInputDTO) (Gate3PRResultDTO, error) {
	if input.TaskRunID == "" || input.HeadBranch == "" || input.BaseBranch == "" {
		return Gate3PRResultDTO{}, errors.New("gate3: task_run_id, head_branch, and base_branch are required")
	}
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return Gate3PRResultDTO{}, err
	}
	entry, err := trSvc.Lookup(input.TaskRunID)
	if err != nil {
		return Gate3PRResultDTO{}, err
	}
	if entry.State == taskrun.StateStale || trSvc.IsLatched(input.TaskRunID) {
		return Gate3PRResultDTO{}, fmt.Errorf("%w: %s", taskrun.ErrTaskRunStale, input.TaskRunID)
	}
	if entry.State != taskrun.StateBound {
		return Gate3PRResultDTO{}, fmt.Errorf("%w: TaskRun %s in state %s cannot ensure PR", taskrun.ErrInvalidTransition, input.TaskRunID, entry.State)
	}
	repo, err := a.resolveForgeRepo(input.Owner, input.Repo)
	if err != nil {
		return Gate3PRResultDTO{}, err
	}
	f, err := a.resolveForgeClient()
	if err != nil {
		return Gate3PRResultDTO{}, err
	}
	title := strings.TrimSpace(input.Title)
	if title == "" {
		title = fmt.Sprintf("[%s/%s] TaskRun %s", entry.Snapshot.PlanID, entry.Snapshot.TaskID, input.TaskRunID)
	}
	ctx, cancel := context.WithTimeout(a.procRoot(), 30*time.Second)
	defer cancel()

	prRef, err := f.EnsurePullRequest(
		ctx, repo,
		normalizeBranchRef(input.HeadBranch), normalizeBranchRef(input.BaseBranch),
		input.TaskRunID, forge.PRMeta{Title: title, Body: input.Body},
	)
	if err != nil {
		return Gate3PRResultDTO{}, err
	}
	prState, err := f.GetPullRequest(ctx, repo, prRef)
	if err != nil {
		return Gate3PRResultDTO{}, err
	}
	return Gate3PRResultDTO{
		Owner:    repo.Owner,
		Repo:     repo.Repo,
		PRNumber: prRef.Number,
		HeadOID:  string(prState.HeadOID),
		BaseOID:  string(prState.BaseOID),
		State:    prState.State,
	}, nil
}

func (a *App) buildGate3Preview(taskRunID string, prNumber int, owner, repoName string) (Gate3PreviewDTO, []gate.Binding, error) {
	if taskRunID == "" || prNumber <= 0 {
		return Gate3PreviewDTO{}, nil, errors.New("gate3: task_run_id and positive pr_number are required")
	}
	trSvc, err := a.ensureTaskRun()
	if err != nil {
		return Gate3PreviewDTO{}, nil, err
	}
	entry, err := trSvc.Lookup(taskRunID)
	if err != nil {
		return Gate3PreviewDTO{}, nil, err
	}
	repo, err := a.resolveForgeRepo(owner, repoName)
	if err != nil {
		return Gate3PreviewDTO{}, nil, err
	}
	f, err := a.resolveForgeClient()
	if err != nil {
		return Gate3PreviewDTO{}, nil, err
	}
	ctx, cancel := context.WithTimeout(a.procRoot(), 30*time.Second)
	defer cancel()

	prRef := forge.PRRef{Number: prNumber}
	prState, err := f.GetPullRequest(ctx, repo, prRef)
	if err != nil {
		return Gate3PreviewDTO{}, nil, err
	}

	preview := Gate3PreviewDTO{
		TaskRunID:           taskRunID,
		Owner:               repo.Owner,
		Repo:                repo.Repo,
		PRNumber:            prNumber,
		PRState:             prState.State,
		PromotionHead:       string(prState.HeadOID),
		MainBase:            string(prState.BaseOID),
		OracleSurfaceDigest: entry.Snapshot.OracleSurfaceDigest,
		Ready:               true,
	}

	addIssue := func(msg string) {
		preview.Ready = false
		preview.Issues = append(preview.Issues, msg)
	}

	if entry.State == taskrun.StateStale || trSvc.IsLatched(taskRunID) {
		addIssue("taskrun is stale")
	} else if entry.State != taskrun.StateBound {
		addIssue("taskrun state is " + string(entry.State) + " (want bound)")
	} else if stale, cause, serr := trSvc.CheckTaskRunStale(taskRunID, entry.Snapshot.SnapshotDigest); serr != nil {
		return Gate3PreviewDTO{}, nil, serr
	} else if stale {
		addIssue("taskrun stale: " + cause)
	}

	if prState.State != "open" {
		addIssue(fmt.Sprintf("pull request #%d is %s (want open)", prNumber, prState.State))
	}
	if _, aerr := a.planGit.Git("merge-base", "--is-ancestor", string(prState.BaseOID), string(prState.HeadOID)); aerr != nil {
		addIssue("promotion_head is not a descendant of main_base")
	}

	// Required checks manifest (B5 §5.1(5)).
	rc, err := f.GetRequiredChecks(ctx, repo, prRef, prState.HeadOID)
	if err != nil {
		return Gate3PreviewDTO{}, nil, err
	}
	for _, cr := range rc.Runs {
		preview.Checks = append(preview.Checks, Gate3CheckItemDTO{
			Context:    cr.Name,
			RunName:    cr.Name,
			RunID:      cr.RunID,
			HeadSHA:    string(cr.HeadOID),
			Status:     cr.Status,
			Conclusion: cr.Conclusion,
		})
	}
	var checkDigest string
	checkManifest, err := gatepolicy.BuildRequiredCheckManifest(rc, prState.HeadOID)
	if err != nil {
		preview.RequiredCheckManifestErr = err.Error()
		addIssue("required checks: " + err.Error())
	} else {
		if verr := gatepolicy.VerifyRequiredCheckManifest(checkManifest, prState.HeadOID); verr != nil {
			preview.RequiredCheckManifestErr = verr.Error()
			addIssue("required checks: " + verr.Error())
		}
		if d, derr := gatepolicy.ManifestDigest(checkManifest); derr != nil {
			return Gate3PreviewDTO{}, nil, derr
		} else {
			checkDigest = d
			preview.RequiredCheckDigest = d
		}
	}

	// Reviews (B5 §5.1(6) + rev7 complete re-read + eligibility).
	reviews, err := f.GetReviews(ctx, repo, prRef)
	if err != nil {
		return Gate3PreviewDTO{}, nil, err
	}
	perms := map[string]forge.Permission{}
	for _, r := range reviews {
		switch r.State {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			if _, ok := perms[r.ReviewerLogin]; ok {
				continue
			}
			p, perr := f.GetCollaboratorPermission(ctx, repo, r.ReviewerLogin)
			if perr != nil {
				return Gate3PreviewDTO{}, nil, perr
			}
			perms[r.ReviewerLogin] = p
		}
	}
	reviewSection, err := gatepolicy.BuildReviewSection(reviews, perms)
	if err != nil {
		preview.ProvenanceErr = err.Error()
		addIssue("reviews: " + err.Error())
	} else {
		for _, re := range reviewSection {
			preview.Reviews = append(preview.Reviews, Gate3ReviewItemDTO{
				ReviewerLogin:   re.ReviewerLogin,
				Permission:      re.Permission,
				ReviewID:        re.ReviewID,
				State:           re.State,
				ReviewedHeadSHA: re.ReviewedHeadSHA,
				SubmittedAt:     re.SubmittedAt,
			})
		}
		if verr := gatepolicy.VerifyReviewSection(reviewSection, prState.HeadOID); verr != nil {
			preview.ProvenanceErr = verr.Error()
			addIssue("reviews: " + verr.Error())
		}
	}

	// Implementation evidence (B5 §5.1(6)).
	var evRefs []evidence.ImplementationEvidenceRef
	if a.evidenceJournal == nil {
		addIssue("evidence journal not initialized")
	} else {
		evs := a.evidenceJournal.ListImplementationEvidenceByTaskRun(taskRunID)
		for _, ev := range evs {
			preview.Evidence = append(preview.Evidence, toImplementationEvidenceDTO(ev))
		}
		if refs, verr := a.verifyTaskRunEvidenceForGate3(taskRunID, string(prState.HeadOID)); verr != nil {
			if preview.ProvenanceErr != "" {
				preview.ProvenanceErr += "; " + verr.Error()
			} else {
				preview.ProvenanceErr = verr.Error()
			}
			addIssue("evidence: " + verr.Error())
		} else {
			evRefs = refs
		}
	}

	var provenanceDigest string
	if preview.ProvenanceErr == "" && reviewSection != nil && evRefs != nil {
		d, derr := gatepolicy.ManifestDigest(reviewEvidenceProvenanceManifest{
			ManifestSchema: 1,
			Reviews:        reviewSection,
			Evidence:       evRefs,
		})
		if derr != nil {
			return Gate3PreviewDTO{}, nil, derr
		}
		provenanceDigest = d
		preview.ProvenanceDigest = d
	}

	if !preview.Ready {
		return preview, nil, nil
	}

	repoPRRef := fmt.Sprintf("%s/%s#%d", repo.Owner, repo.Repo, prNumber)
	prOnlyRef := fmt.Sprintf("pr:%d", prNumber)
	bindings := []gate.Binding{
		{Kind: "task_run", Ref: "taskrun:" + taskRunID, Digest: entry.Snapshot.SnapshotDigest},
		{Kind: "promotion_head", Ref: prOnlyRef, Digest: gitOIDBindingDigest(string(prState.HeadOID))},
		{Kind: "main_base", Ref: repoPRRef, Digest: gitOIDBindingDigest(string(prState.BaseOID))},
		{Kind: "oracle_surface", Ref: entry.Snapshot.TestCommit, Digest: entry.Snapshot.OracleSurfaceDigest},
		{Kind: "required_check_manifest", Ref: repoPRRef, Digest: checkDigest},
		{Kind: "review_evidence_provenance", Ref: prOnlyRef, Digest: provenanceDigest},
	}
	return preview, bindings, nil
}

func (a *App) getGate3Preview(taskRunID string, prNumber int, owner, repoName string) (Gate3PreviewDTO, error) {
	preview, _, err := a.buildGate3Preview(taskRunID, prNumber, owner, repoName)
	return preview, err
}

func (a *App) submitGate3(input Gate3SubmitInputDTO) (string, error) {
	svc, err := a.ensureGate()
	if err != nil {
		return "", err
	}
	preview, bindings, err := a.buildGate3Preview(input.TaskRunID, input.PRNumber, input.Owner, input.Repo)
	if err != nil {
		return "", err
	}
	if !preview.Ready {
		return "", fmt.Errorf("gate3: submission rejected: %s", strings.Join(preview.Issues, "; "))
	}
	return a.submitGateRequest(svc, "gate3_promotion", "taskrun:"+input.TaskRunID, bindings)
}

// ---- D2a Audit Verification & D4 Admission Status ----

func (a *App) verifyAuditLog() (AuditVerifyResultDTO, error) {
	if a.stateDir == "" {
		return AuditVerifyResultDTO{}, errors.New("audit: state directory not configured")
	}
	auditPath := filepath.Join(a.stateDir, "audit.jsonl")
	a.auditMu.Lock()
	res, err := audit.VerifyFile(auditPath)
	a.auditMu.Unlock()
	dto := AuditVerifyResultDTO{
		Valid:            res.Valid,
		TotalLines:       res.TotalLines,
		LegacyLines:      res.LegacyLines,
		ChainedLines:     res.ChainedLines,
		FirstChainedLine: res.FirstChainedLine,
		LastSeq:          res.LastSeq,
		LastHash:         res.LastHash,
	}
	if err != nil {
		dto.Error = err.Error()
		return dto, err
	}
	return dto, nil
}

func (a *App) admissionStatus() (AdmissionSnapshotDTO, error) {
	a.sweepAdmission()
	snap := a.ensureAdmission().Snapshot()
	active := make(map[string]int, len(snap.ActiveByProvider))
	for p, n := range snap.ActiveByProvider {
		active[string(p)] = n
	}
	parked := make(map[string]int, len(snap.ParkedByProvider))
	for p, n := range snap.ParkedByProvider {
		parked[string(p)] = n
	}
	dto := AdmissionSnapshotDTO{
		ActiveByProvider:    active,
		ParkedByProvider:    parked,
		ActiveEvidenceSlots: snap.ActiveEvidenceSlots,
	}
	if snap.LastUsage != nil {
		warnings := make([]AdmissionUsageWarningDTO, 0, len(snap.LastUsage.Warnings))
		for _, w := range snap.LastUsage.Warnings {
			warnings = append(warnings, AdmissionUsageWarningDTO{
				Metric:    w.Metric,
				Status:    string(w.Status),
				Current:   w.Current,
				Threshold: w.Threshold,
				Message:   w.Message,
			})
		}
		dto.LastUsage = &AdmissionUsageDTO{
			CPUPercent:     snap.LastUsage.Reading.CPUPercent,
			CPUStatus:      string(snap.LastUsage.Reading.CPUStatus),
			RSSBytes:       snap.LastUsage.Reading.RSSBytes,
			RSSStatus:      string(snap.LastUsage.Reading.RSSStatus),
			Source:         snap.LastUsage.Reading.Source,
			Warnings:       warnings,
			UnknownMetrics: slices.Clone(snap.LastUsage.UnknownMetrics),
			PartialMetrics: slices.Clone(snap.LastUsage.PartialMetrics),
			EvaluatedAt:    snap.LastUsage.EvaluatedAt.UTC().Format(time.RFC3339Nano),
		}
	}
	return dto, nil
}
