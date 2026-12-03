package taskrun

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

// CopiedFields allows a caller (such as UI/session-start request) to pass
// expected snapshot values so CreateTaskRun fails loud if they disagree with
// authoritative upstream gate/evidence records (B5 §2.1).
type CopiedFields struct {
	SelectedRiskTier         string
	PermissionManifestDigest string
	ExpectedRed              *EvidenceRef
	NegativeControl          *EvidenceRef
	OracleSurfaceDigest      string
	TestCommit               string
}

// CreateSpec specifies the plan/task and optional explicit upstream approval
// IDs for creating a new TaskRun snapshot (B5 §§2.1–2.2).
type CreateSpec struct {
	PlanID          string
	TaskID          string
	Gate1ApprovalID string
	Gate2ApprovalID string
	TCAApprovalID   string
	Expected        *CopiedFields
}

// ResumeResolution describes the authoritative resume outcome for a WSID
// under B5 §3.5.
type ResumeResolution struct {
	TaskRunID  string
	Snapshot   Snapshot
	State      State
	Backfilled bool
}

// ServiceDeps wires the TaskRun domain service to its storage and runtime
// collaborators without introducing app-layer imports.
type ServiceDeps struct {
	Journal       *Journal
	Gates         GateStore
	Evidence      EvidenceReader
	Loader        ContextLoader
	Git           GitRunner
	Registry      SessionBindingStore
	ULID          func() string
	Now           func() string
	FreezeSession func(wsid, reason string) error
	DriveRemove   func(wsid string) error
	IsLiveSession func(wsid string) bool
	Audit         func(kind string, payload map[string]any)
}

// Service owns TaskRun lifecycle orchestration: creation preconditions,
// two-phase workflowMu binding, commit-tree context loading, STALE detection &
// cause-owner freeze protocol, pending-completed dominance, crash-split repair,
// and RemoveSession abandoned transitions.
//
// Concurrency invariant: mutating methods and workflow transitions are
// serialized under the caller's workflowMu (B5 §3.2(0)).
type Service struct {
	j                *Journal
	gates            GateStore
	ev               EvidenceReader
	loader           ContextLoader
	git              GitRunner
	reg              SessionBindingStore
	ulid             func() string
	now              func() string
	freezeSession    func(wsid, reason string) error
	driveRemove      func(wsid string) error
	isLiveSession    func(wsid string) bool
	audit            func(kind string, payload map[string]any)
	stateMu          sync.RWMutex
	latched          map[string]bool
	pendingCompleted map[string]bool
}

// NewService constructs a TaskRun Service from deps.
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.Journal == nil {
		return nil, errors.New("taskrun: Journal is required")
	}
	if deps.ULID == nil || deps.Now == nil {
		return nil, errors.New("taskrun: ULID and Now callbacks are required")
	}
	return &Service{
		j:                deps.Journal,
		gates:            deps.Gates,
		ev:               deps.Evidence,
		loader:           deps.Loader,
		git:              deps.Git,
		reg:              deps.Registry,
		ulid:             deps.ULID,
		now:              deps.Now,
		freezeSession:    deps.FreezeSession,
		driveRemove:      deps.DriveRemove,
		isLiveSession:    deps.IsLiveSession,
		audit:            deps.Audit,
		latched:          map[string]bool{},
		pendingCompleted: map[string]bool{},
	}, nil
}

// BeginCreateTaskRun executes Critical Section A (B5 §3.2(1)(i)):
// verifies all B5 §2.2 preconditions under workflowMu, checks copied-field
// agreement with authoritative upstream records, computes snapshot_digest, and
// durably appends taskrun_created.
func (s *Service) BeginCreateTaskRun(spec CreateSpec) (Snapshot, error) {
	if s.gates == nil || s.ev == nil || s.git == nil {
		return Snapshot{}, errors.New("taskrun: BeginCreateTaskRun requires Gates, Evidence, and Git")
	}
	if spec.PlanID == "" || spec.TaskID == "" {
		return Snapshot{}, fmt.Errorf("%w: plan_id and task_id are required", ErrPreconditionFailed)
	}

	// Converge any prior crash splits / latches before creating a new TaskRun.
	if _, err := s.runtimeRepairLocked(); err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: runtime repair before create: %w", err)
	}

	// B5 §2.2: verify upstream currentness via gate.Service.List() inside CS-A.
	entries, err := s.gates.List()
	if err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: list gates: %w", err)
	}

	g1Entry, err := resolveUniqueActiveGate(entries, "gate1", "", spec.Gate1ApprovalID)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: gate1: %v", ErrPreconditionFailed, err)
	}
	g2Entry, err := resolveUniqueActiveGate(entries, "gate2", "plan:"+spec.PlanID, spec.Gate2ApprovalID)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: gate2: %v", ErrPreconditionFailed, err)
	}
	tcaSubject := "task:" + spec.PlanID + "/" + spec.TaskID
	tcaEntry, err := resolveUniqueActiveGate(entries, "test_contract_approval", tcaSubject, spec.TCAApprovalID)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: test_contract_approval: %v", ErrPreconditionFailed, err)
	}

	g1Rec, g1State, err := s.gates.Lookup(g1Entry.ApprovalID)
	if err != nil || g1State != gate.Active || g1Rec == nil {
		return Snapshot{}, fmt.Errorf("%w: gate1 %s not active (err=%v, state=%s)", ErrPreconditionFailed, g1Entry.ApprovalID, err, g1State)
	}
	g1Digest, err := gate.RecordDigest(*g1Rec)
	if err != nil {
		return Snapshot{}, err
	}

	g2Rec, g2State, err := s.gates.Lookup(g2Entry.ApprovalID)
	if err != nil || g2State != gate.Active || g2Rec == nil {
		return Snapshot{}, fmt.Errorf("%w: gate2 %s not active (err=%v, state=%s)", ErrPreconditionFailed, g2Entry.ApprovalID, err, g2State)
	}
	g2Digest, err := gate.RecordDigest(*g2Rec)
	if err != nil {
		return Snapshot{}, err
	}

	tcaRec, tcaState, err := s.gates.Lookup(tcaEntry.ApprovalID)
	if err != nil || tcaState != gate.Active || tcaRec == nil {
		return Snapshot{}, fmt.Errorf("%w: tca %s not active (err=%v, state=%s)", ErrPreconditionFailed, tcaEntry.ApprovalID, err, tcaState)
	}
	tcaDigest, err := gate.RecordDigest(*tcaRec)
	if err != nil {
		return Snapshot{}, err
	}

	// B5 §2.2(2): TCA's gate2_approval binding must match bound gate2 approval ID & digest.
	tcaGate2B, ok := findBinding(tcaRec.Bindings, "gate2_approval", "")
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: tca %s missing gate2_approval binding", ErrPreconditionFailed, tcaEntry.ApprovalID)
	}
	if tcaGate2B.Ref != "approval:"+g2Entry.ApprovalID || tcaGate2B.Digest != g2Digest {
		return Snapshot{}, fmt.Errorf("%w: tca %s gate2_approval (%s, %s) does not match gate2 (%s, %s)",
			ErrPreconditionFailed, tcaEntry.ApprovalID, tcaGate2B.Ref, tcaGate2B.Digest, g2Entry.ApprovalID, g2Digest)
	}

	// Authoritative copied fields from gate2 and TCA records.
	selectedTier, ok := selectedRiskTierFromRecord(g2Rec, spec.TaskID)
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: gate2 %s missing risk decision for task %q", ErrPreconditionFailed, g2Entry.ApprovalID, spec.TaskID)
	}
	permDigest := bindingDigest(g2Rec.Bindings, "permission_manifest", "")
	if permDigest == "" {
		return Snapshot{}, fmt.Errorf("%w: gate2 %s missing permission_manifest binding", ErrPreconditionFailed, g2Entry.ApprovalID)
	}

	redB, ok := findBinding(tcaRec.Bindings, "evidence_run", "expected_red")
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: tca %s missing expected_red evidence binding", ErrPreconditionFailed, tcaEntry.ApprovalID)
	}
	negB, ok := findBinding(tcaRec.Bindings, "evidence_run", "negative_control")
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: tca %s missing negative_control evidence binding", ErrPreconditionFailed, tcaEntry.ApprovalID)
	}
	redRun, err := s.ev.Get(redB.Ref)
	if err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: load expected_red evidence %s: %w", redB.Ref, err)
	}
	redDigest, err := evidence.EvidenceRunDigest(redRun)
	if err != nil {
		return Snapshot{}, err
	}
	if redDigest != redB.Digest {
		return Snapshot{}, fmt.Errorf("%w: expected_red evidence %s digest mismatch", ErrPreconditionFailed, redB.Ref)
	}
	negRun, err := s.ev.Get(negB.Ref)
	if err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: load negative_control evidence %s: %w", negB.Ref, err)
	}
	negDigest, err := evidence.EvidenceRunDigest(negRun)
	if err != nil {
		return Snapshot{}, err
	}
	if negDigest != negB.Digest {
		return Snapshot{}, fmt.Errorf("%w: negative_control evidence %s digest mismatch", ErrPreconditionFailed, negB.Ref)
	}

	oracleB, ok := findBinding(tcaRec.Bindings, "oracle_surface", "")
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: tca %s missing oracle_surface binding", ErrPreconditionFailed, tcaEntry.ApprovalID)
	}
	if redRun.TestCommit == "" || redRun.TestCommit != negRun.TestCommit || oracleB.Ref != redRun.TestCommit {
		return Snapshot{}, fmt.Errorf("%w: tca evidence test_commit mismatch (red=%q neg=%q oracle_ref=%q)",
			ErrPreconditionFailed, redRun.TestCommit, negRun.TestCommit, oracleB.Ref)
	}
	testCommit := redRun.TestCommit

	if err := verifyCopiedFields(spec.Expected, selectedTier, permDigest,
		EvidenceRef{EvidenceID: redB.Ref, EvidenceRunDigest: redB.Digest},
		EvidenceRef{EvidenceID: negB.Ref, EvidenceRunDigest: negB.Digest},
		oracleB.Digest, testCommit); err != nil {
		return Snapshot{}, err
	}

	// B5 §2.2(4): clean worktree (fail closed on git errors).
	// Ignore runtime state under .workbench/ (mirroring app.go nonPlanDirtyPaths).
	statusOut, err := s.git.Git("status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: cannot verify worktree cleanliness: %w", err)
	}
	if hasDirtyNonWorkbenchPath(string(statusOut)) {
		return Snapshot{}, fmt.Errorf("%w: worktree is not clean", ErrPreconditionFailed)
	}

	// Resolve HEAD -> implementation_base_commit and verify test_commit exists.
	implBaseOut, err := s.git.Git("rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: cannot resolve HEAD commit: %w", err)
	}
	implBaseCommit := strings.TrimSpace(string(implBaseOut))

	if _, err := s.git.Git("rev-parse", "--verify", "--quiet", testCommit+"^{commit}"); err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: cannot resolve test_commit %s: %w", testCommit, err)
	}

	// B5 §2.2(3): test_commit must be ancestor of implementation_base_commit
	// AND git diff test_commit..implementation_base_commit tree diff must be empty.
	if _, err := s.git.Git("merge-base", "--is-ancestor", testCommit, implBaseCommit); err != nil {
		var ec exitCoder
		if errors.As(err, &ec) && ec.ExitCode() == 1 {
			return Snapshot{}, fmt.Errorf("%w: test_commit %s is not an ancestor of implementation_base_commit %s",
				ErrPreconditionFailed, testCommit, implBaseCommit)
		}
		return Snapshot{}, fmt.Errorf("taskrun: cannot verify test_commit ancestry: %w", err)
	}
	if _, err := s.git.Git("diff", "--quiet", testCommit+".."+implBaseCommit); err != nil {
		var ec exitCoder
		if errors.As(err, &ec) && ec.ExitCode() == 1 {
			return Snapshot{}, fmt.Errorf("%w: git diff %s..%s tree diff is non-empty",
				ErrPreconditionFailed, testCommit, implBaseCommit)
		}
		return Snapshot{}, fmt.Errorf("taskrun: cannot verify empty tree diff %s..%s: %w", testCommit, implBaseCommit, err)
	}

	now := s.now()
	payload := TaskRunPayloadV1{
		SchemaVersion:            1,
		TaskRunID:                s.ulid(),
		PlanID:                   spec.PlanID,
		TaskID:                   spec.TaskID,
		Gate1Approval:            ApprovalRef{ApprovalID: g1Entry.ApprovalID, RecordDigest: g1Digest},
		Gate2Approval:            ApprovalRef{ApprovalID: g2Entry.ApprovalID, RecordDigest: g2Digest},
		SelectedRiskTier:         selectedTier,
		PermissionManifestDigest: permDigest,
		TCAApproval:              ApprovalRef{ApprovalID: tcaEntry.ApprovalID, RecordDigest: tcaDigest},
		ExpectedRedEvidence:      EvidenceRef{EvidenceID: redB.Ref, EvidenceRunDigest: redB.Digest},
		NegativeControlEvidence:  EvidenceRef{EvidenceID: negB.Ref, EvidenceRunDigest: negB.Digest},
		OracleSurfaceDigest:      oracleB.Digest,
		TestCommit:               testCommit,
		ImplementationBaseCommit: implBaseCommit,
		CreatedAt:                now,
	}
	snap, err := BuildSnapshot(payload)
	if err != nil {
		return Snapshot{}, err
	}
	if err := s.j.AppendCreated(snap, now); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// BindTaskRun executes Critical Section B (B5 §3.2(1)(iii)) under workflowMu:
// runs runtime repair, re-verifies upstream gate currentness (B5 §2.2 items 1–2),
// verifies 1:1 WSID cardinality and non-tombstoned status, and durably appends
// taskrun_bound{wsid}.
func (s *Service) BindTaskRun(taskRunID, wsid string) (Snapshot, error) {
	if taskRunID == "" || wsid == "" {
		return Snapshot{}, errors.New("taskrun: task_run_id and wsid are required")
	}
	if s.gates == nil {
		return Snapshot{}, errors.New("taskrun: BindTaskRun requires Gates")
	}
	if _, err := s.runtimeRepairLocked(); err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: runtime repair before bind: %w", err)
	}

	entry, err := s.Lookup(taskRunID)
	if err != nil {
		return Snapshot{}, err
	}
	if entry.State != StateCreated {
		return Snapshot{}, fmt.Errorf("%w: TaskRun %s is in state %s, want created", ErrInvalidTransition, taskRunID, entry.State)
	}
	if s.reg != nil {
		if regEntry, exists := s.reg.Get(wsid); exists {
			if regEntry.RemovedAt != "" {
				return Snapshot{}, fmt.Errorf("%w: %s", ErrSessionTombstoned, wsid)
			}
			if regEntry.TaskRunID != "" && regEntry.TaskRunID != taskRunID {
				return Snapshot{}, fmt.Errorf("%w: wsid %s already bound to %s", ErrAlreadyBound, wsid, regEntry.TaskRunID)
			}
		}
	}

	// Re-verify §2.2 items 1–2 currentness atomically inside CS-B.
	gateEntries, err := s.gates.List()
	if err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: list gates in CS-B: %w", err)
	}
	if err := s.verifyUpstreamCurrentForSnapshot(entry.Snapshot, gateEntries); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %v", ErrPreconditionFailed, err)
	}

	if err := s.j.AppendBound(taskRunID, wsid, s.now()); err != nil {
		return Snapshot{}, err
	}
	return entry.Snapshot, nil
}

// AbortCreatedTaskRun transitions a created (not yet bound) TaskRun to
// aborted when outside-lock session resource allocation fails before CS-B.
func (s *Service) AbortCreatedTaskRun(taskRunID, reason string) error {
	if taskRunID == "" {
		return errors.New("taskrun: task_run_id is required")
	}
	entry, err := s.Lookup(taskRunID)
	if err != nil {
		return err
	}
	if entry.State != StateCreated {
		return fmt.Errorf("%w: cannot abort TaskRun %s in state %s", ErrInvalidTransition, taskRunID, entry.State)
	}
	return s.j.AppendAborted(taskRunID, reason, s.now())
}

// CommitEntryBinding writes {task_run_id, snapshot_digest} to the derived
// wsregistry cache (B5 §3.2(1)(iv), outside lock via SetTaskRunBinding).
func (s *Service) CommitEntryBinding(taskRunID string) error {
	if s.reg == nil {
		return errors.New("taskrun: Registry is not configured")
	}
	entry, err := s.Lookup(taskRunID)
	if err != nil {
		return err
	}
	if !entry.HadBound || entry.WSID == "" {
		return fmt.Errorf("%w: TaskRun %s is not bound to a wsid (state=%s)", ErrInvalidTransition, taskRunID, entry.State)
	}
	return s.reg.SetTaskRunBinding(entry.WSID, entry.TaskRunID, entry.Snapshot.SnapshotDigest)
}

// LoadApprovedContext verifies the TaskRun is bound and not terminal/stale,
// recomputes snapshot_digest fail-closed, and loads approved context exclusively
// from gate2's base_commit tree (B5 §3.3).
func (s *Service) LoadApprovedContext(taskRunID string) (ApprovedContext, error) {
	entry, err := s.Lookup(taskRunID)
	if err != nil {
		return ApprovedContext{}, err
	}
	if err := validateSnapshot(entry.Snapshot); err != nil {
		return ApprovedContext{}, err
	}
	if entry.State == StateStale || s.IsLatched(taskRunID) {
		return ApprovedContext{}, fmt.Errorf("%w: %s", ErrTaskRunStale, taskRunID)
	}
	if entry.State != StateBound {
		return ApprovedContext{}, fmt.Errorf("%w: TaskRun %s in state %s cannot load active context", ErrInvalidTransition, taskRunID, entry.State)
	}
	return LoadApprovedContext(entry.Snapshot, s.gates, s.loader, s.git)
}

// ValidateResume resolves resume-to-original binding for wsid under B5 §3.5:
//   - Tombstoned wsregistry entries NEVER resume.
//   - TaskRun journal is authoritative: if Entry exists without binding fields
//     or Entry is missing (non-tombstoned), backfills Entry when present.
//   - If Entry has a different TaskRunID or mismatched SnapshotDigest, fails loud.
//   - Returns ErrTaskRunStale when the bound TaskRun is stale (caller enforces
//     frozen semantics).
func (s *Service) ValidateResume(wsid string) (ResumeResolution, error) {
	if wsid == "" {
		return ResumeResolution{}, errors.New("taskrun: wsid is required")
	}
	var hasEntry bool
	var regEntry wsregistry.Entry
	if s.reg != nil {
		regEntry, hasEntry = s.reg.Get(wsid)
		if hasEntry && regEntry.RemovedAt != "" {
			return ResumeResolution{}, fmt.Errorf("%w: %s", ErrSessionTombstoned, wsid)
		}
		if hasEntry && (regEntry.TaskRunID == "") != (regEntry.SnapshotDigest == "") {
			s.emitCorruption("wsregistry_partial_binding", regEntry.TaskRunID, wsid, "partial task_run_id/snapshot_digest on resume")
			return ResumeResolution{}, fmt.Errorf("%w: wsregistry entry %s has partial binding fields", ErrSnapshotDigestMismatch, wsid)
		}
	}

	entry, found, err := s.LookupByWSID(wsid)
	if err != nil {
		return ResumeResolution{}, err
	}
	if !found {
		if hasEntry && regEntry.TaskRunID != "" {
			s.emitCorruption("wsregistry_binding_without_journal", regEntry.TaskRunID, wsid, "entry carries binding without journal bound")
			return ResumeResolution{}, fmt.Errorf("%w: entry %s references unknown TaskRun %s", ErrNotFound, wsid, regEntry.TaskRunID)
		}
		return ResumeResolution{}, fmt.Errorf("%w: no TaskRun bound to wsid %s", ErrNotFound, wsid)
	}
	if err := validateSnapshot(entry.Snapshot); err != nil {
		return ResumeResolution{}, err
	}
	if hasEntry && regEntry.TaskRunID != "" {
		if regEntry.TaskRunID != entry.TaskRunID {
			s.emitCorruption("wsregistry_taskrun_id_mismatch", entry.TaskRunID, wsid,
				fmt.Sprintf("entry=%s journal=%s", regEntry.TaskRunID, entry.TaskRunID))
			return ResumeResolution{}, fmt.Errorf("%w: entry bound to %s, journal bound to %s (rebinding forbidden)", ErrAlreadyBound, regEntry.TaskRunID, entry.TaskRunID)
		}
		if regEntry.SnapshotDigest != entry.Snapshot.SnapshotDigest {
			s.emitCorruption("wsregistry_snapshot_digest_mismatch", entry.TaskRunID, wsid,
				fmt.Sprintf("entry=%s journal=%s", regEntry.SnapshotDigest, entry.Snapshot.SnapshotDigest))
			return ResumeResolution{}, fmt.Errorf("%w: entry digest %s != journal digest %s",
				ErrSnapshotDigestMismatch, regEntry.SnapshotDigest, entry.Snapshot.SnapshotDigest)
		}
	}
	if entry.State == StateAbandoned {
		return ResumeResolution{}, fmt.Errorf("%w: %s (abandoned)", ErrSessionTombstoned, entry.TaskRunID)
	}
	if entry.State == StateAborted || entry.State == StateCompleted {
		return ResumeResolution{}, fmt.Errorf("%w: TaskRun %s in terminal state %s", ErrInvalidTransition, entry.TaskRunID, entry.State)
	}

	backfilled := false
	if s.reg != nil && hasEntry && regEntry.TaskRunID == "" {
		if err := s.reg.SetTaskRunBinding(wsid, entry.TaskRunID, entry.Snapshot.SnapshotDigest); err != nil {
			return ResumeResolution{}, err
		}
		backfilled = true
	}

	if entry.State == StateStale || s.IsLatched(entry.TaskRunID) {
		return ResumeResolution{
			TaskRunID:  entry.TaskRunID,
			Snapshot:   entry.Snapshot,
			State:      StateStale,
			Backfilled: backfilled,
		}, fmt.Errorf("%w: %s", ErrTaskRunStale, entry.TaskRunID)
	}

	return ResumeResolution{
		TaskRunID:  entry.TaskRunID,
		Snapshot:   entry.Snapshot,
		State:      entry.State,
		Backfilled: backfilled,
	}, nil
}

// MarkPendingCompleted sets the per-TaskRun pending-completed flag under
// workflowMu BEFORE CommitDecision is attempted (B5 §3.4).
func (s *Service) MarkPendingCompleted(taskRunID string) error {
	if taskRunID == "" {
		return errors.New("taskrun: task_run_id is required")
	}
	entry, err := s.Lookup(taskRunID)
	if err != nil {
		return err
	}
	if entry.State != StateBound {
		return fmt.Errorf("%w: cannot mark pending-completed for TaskRun %s in state %s", ErrInvalidTransition, taskRunID, entry.State)
	}
	s.setPendingCompleted(taskRunID)
	return nil
}

// CompleteTaskRun appends taskrun_completed and clears pending-completed in
// the same workflowMu critical section after CommitDecision succeeds (B5 §3.4(a)).
func (s *Service) CompleteTaskRun(taskRunID, gate3ApprovalID string) error {
	if taskRunID == "" {
		return errors.New("taskrun: task_run_id is required")
	}
	if err := s.j.AppendCompleted(taskRunID, gate3ApprovalID, s.now()); err != nil {
		return err
	}
	s.clearPendingCompleted(taskRunID)
	return nil
}

// AbandonOnRemove implements the RemoveSession TaskRun hook inside workflowMu
// BEFORE deny_approvals (B5 §3.6):
//   - If wsid has no TaskRun or its TaskRun is already terminal -> no-op (nil).
//   - If pending-completed is set -> blocks removal with ErrPendingCompleted.
//   - If bound -> durably appends taskrun_abandoned.
func (s *Service) AbandonOnRemove(wsid, reason string) error {
	if wsid == "" {
		return errors.New("taskrun: wsid is required")
	}
	entry, found, err := s.LookupByWSID(wsid)
	if err != nil {
		return err
	}
	if !found || entry.State.IsTerminal() {
		return nil
	}
	if s.IsPendingCompleted(entry.TaskRunID) {
		return fmt.Errorf("%w: cannot abandon TaskRun %s while Gate 3 completion is pending", ErrPendingCompleted, entry.TaskRunID)
	}
	if entry.State != StateBound {
		return nil
	}
	if reason == "" {
		reason = "user_removed"
	}
	return s.j.AppendAbandoned(entry.TaskRunID, reason, s.now())
}

// Lookup returns the projected Entry for taskRunID (incorporating Gate 3
// approved dominance when Gates is configured).
func (s *Service) Lookup(taskRunID string) (Entry, error) {
	entries, err := s.List()
	if err != nil {
		return Entry{}, err
	}
	for _, e := range entries {
		if e.TaskRunID == taskRunID {
			return e, nil
		}
	}
	return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, taskRunID)
}

// LookupByWSID returns the TaskRun bound to wsid (if any).
func (s *Service) LookupByWSID(wsid string) (Entry, bool, error) {
	entries, err := s.List()
	if err != nil {
		return Entry{}, false, err
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].WSID == wsid {
			return entries[i], true, nil
		}
	}
	return Entry{}, false, nil
}

// List projects the TaskRun journal using detect-only gate reads for Gate 3
// approved dominance (safe for both readers and writers).
func (s *Service) List() ([]Entry, error) {
	gate3Approved, _ := s.gate3ApprovedMapDetectOnly()
	entries, audits, err := Project(s.j.Ops(), gate3Approved)
	if err != nil {
		return nil, err
	}
	for _, a := range audits {
		s.emitCorruption(a.Kind, a.TaskRunID, a.WSID, a.Detail)
	}
	return entries, nil
}

// IsLatched reports whether the runtime freeze latch has been set for taskRunID.
func (s *Service) IsLatched(taskRunID string) bool {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.latched[taskRunID]
}

// IsPendingCompleted reports whether pending-completed is currently active for taskRunID.
func (s *Service) IsPendingCompleted(taskRunID string) bool {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.pendingCompleted[taskRunID]
}

func (s *Service) setLatched(taskRunID string) bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.latched[taskRunID] {
		return false
	}
	s.latched[taskRunID] = true
	return true
}

func (s *Service) setPendingCompleted(taskRunID string) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.pendingCompleted[taskRunID] = true
}

func (s *Service) clearPendingCompleted(taskRunID string) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	delete(s.pendingCompleted, taskRunID)
}

func (s *Service) pendingCompletedSnapshot() []string {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	if len(s.pendingCompleted) == 0 {
		return nil
	}
	ids := make([]string, 0, len(s.pendingCompleted))
	for id := range s.pendingCompleted {
		ids = append(ids, id)
	}
	return ids
}

func (s *Service) gate3ApprovedMapDetectOnly() (map[string]string, error) {
	if s.gates == nil {
		return nil, nil
	}
	entries, err := s.gates.ListDetectOnly()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.Record == nil || e.Record.Gate != "gate3_promotion" || e.Record.Decision != "approved" {
			continue
		}
		if id, ok := strings.CutPrefix(e.Record.Subject, "taskrun:"); ok && id != "" {
			out[id] = e.ApprovalID
		}
	}
	return out, nil
}

func (s *Service) verifyUpstreamCurrentForSnapshot(snap Snapshot, gateEntries []gate.GateEntry) error {
	for _, item := range []struct {
		name string
		ref  ApprovalRef
	}{
		{"gate1", snap.Gate1Approval},
		{"gate2", snap.Gate2Approval},
		{"test_contract_approval", snap.TCAApproval},
	} {
		e := findGateEntry(gateEntries, item.ref.ApprovalID)
		if e == nil || e.State != gate.Active {
			st := "missing"
			if e != nil {
				st = string(e.State)
			}
			return fmt.Errorf("%s %s is not active (state=%s)", item.name, item.ref.ApprovalID, st)
		}
		rec, st, err := s.gates.Lookup(item.ref.ApprovalID)
		if err != nil || st != gate.Active || rec == nil {
			return fmt.Errorf("%s %s lookup failed or not active (state=%s, err=%v)", item.name, item.ref.ApprovalID, st, err)
		}
		d, err := gate.RecordDigest(*rec)
		if err != nil {
			return err
		}
		if d != item.ref.RecordDigest {
			return fmt.Errorf("%s %s record_digest changed", item.name, item.ref.ApprovalID)
		}
		if item.name == "test_contract_approval" {
			g2B, ok := findBinding(rec.Bindings, "gate2_approval", "")
			if !ok || g2B.Ref != "approval:"+snap.Gate2Approval.ApprovalID || g2B.Digest != snap.Gate2Approval.RecordDigest {
				return fmt.Errorf("tca %s gate2_approval binding no longer matches %s", item.ref.ApprovalID, snap.Gate2Approval.ApprovalID)
			}
		}
	}
	return nil
}

func (s *Service) emitCorruption(kind, taskRunID, wsid, detail string) {
	if s.audit == nil {
		return
	}
	s.audit("taskrun_corruption", map[string]any{
		"kind":        kind,
		"task_run_id": taskRunID,
		"wsid":        wsid,
		"detail":      detail,
	})
}

func resolveUniqueActiveGate(entries []gate.GateEntry, gateName, subject, explicitID string) (gate.GateEntry, error) {
	if explicitID != "" {
		for _, e := range entries {
			if e.ApprovalID == explicitID {
				if e.Request != nil && e.Request.Gate != gateName {
					return gate.GateEntry{}, fmt.Errorf("approval %s is gate %q, want %q", explicitID, e.Request.Gate, gateName)
				}
				if e.Record != nil && e.Record.Gate != gateName {
					return gate.GateEntry{}, fmt.Errorf("approval %s is gate %q, want %q", explicitID, e.Record.Gate, gateName)
				}
				if subject != "" {
					actualSubj := ""
					if e.Record != nil {
						actualSubj = e.Record.Subject
					} else if e.Request != nil {
						actualSubj = e.Request.Subject
					}
					if actualSubj != subject {
						return gate.GateEntry{}, fmt.Errorf("approval %s subject %q != %q", explicitID, actualSubj, subject)
					}
				}
				if e.State != gate.Active {
					return gate.GateEntry{}, fmt.Errorf("approval %s is in state %s (not active)", explicitID, e.State)
				}
				return e, nil
			}
		}
		return gate.GateEntry{}, fmt.Errorf("approval %s not found", explicitID)
	}

	var matches []gate.GateEntry
	for _, e := range entries {
		if e.State != gate.Active {
			continue
		}
		g, subj := entryGateSubject(e)
		if g != gateName {
			continue
		}
		if subject != "" && subj != subject {
			continue
		}
		matches = append(matches, e)
	}
	if len(matches) == 0 {
		return gate.GateEntry{}, fmt.Errorf("no active approval found (subject=%q)", subject)
	}
	if len(matches) > 1 {
		return gate.GateEntry{}, fmt.Errorf("multiple active approvals found (%d)", len(matches))
	}
	return matches[0], nil
}

func entryGateSubject(e gate.GateEntry) (string, string) {
	if e.Record != nil {
		return e.Record.Gate, e.Record.Subject
	}
	if e.Request != nil {
		return e.Request.Gate, e.Request.Subject
	}
	return "", ""
}

func findGateEntry(entries []gate.GateEntry, id string) *gate.GateEntry {
	for i := range entries {
		if entries[i].ApprovalID == id {
			return &entries[i]
		}
	}
	return nil
}

func selectedRiskTierFromRecord(rec *gate.ApprovalRecord, taskID string) (string, bool) {
	if rec == nil || rec.Metadata == nil {
		return "", false
	}
	for _, rd := range rec.Metadata.RiskDecisions {
		if rd.TaskID == taskID {
			return rd.SelectedRiskTier, rd.SelectedRiskTier != ""
		}
	}
	return "", false
}

func verifyCopiedFields(
	exp *CopiedFields,
	selectedTier, permDigest string,
	redRef, negRef EvidenceRef,
	oracleDigest, testCommit string,
) error {
	if exp == nil {
		return nil
	}
	if exp.SelectedRiskTier != "" && exp.SelectedRiskTier != selectedTier {
		return fmt.Errorf("%w: copied selected_risk_tier %q disagrees with gate2 %q", ErrPreconditionFailed, exp.SelectedRiskTier, selectedTier)
	}
	if exp.PermissionManifestDigest != "" && exp.PermissionManifestDigest != permDigest {
		return fmt.Errorf("%w: copied permission_manifest_digest %q disagrees with gate2 %q", ErrPreconditionFailed, exp.PermissionManifestDigest, permDigest)
	}
	if exp.ExpectedRed != nil && *exp.ExpectedRed != redRef {
		return fmt.Errorf("%w: copied expected_red_evidence %+v disagrees with tca %+v", ErrPreconditionFailed, *exp.ExpectedRed, redRef)
	}
	if exp.NegativeControl != nil && *exp.NegativeControl != negRef {
		return fmt.Errorf("%w: copied negative_control_evidence %+v disagrees with tca %+v", ErrPreconditionFailed, *exp.NegativeControl, negRef)
	}
	if exp.OracleSurfaceDigest != "" && exp.OracleSurfaceDigest != oracleDigest {
		return fmt.Errorf("%w: copied oracle_surface_digest %q disagrees with tca %q", ErrPreconditionFailed, exp.OracleSurfaceDigest, oracleDigest)
	}
	if exp.TestCommit != "" && exp.TestCommit != testCommit {
		return fmt.Errorf("%w: copied test_commit %q disagrees with tca %q", ErrPreconditionFailed, exp.TestCommit, testCommit)
	}
	return nil
}

// hasDirtyNonWorkbenchPath reports whether `git status --porcelain` output
// contains any dirty path outside `.workbench/` (workbench runtime state).
func hasDirtyNonWorkbenchPath(porcelain string) bool {
	for _, line := range strings.Split(porcelain, "\n") {
		if len(line) < 4 {
			continue
		}
		rest := line[3:]
		if idx := strings.Index(rest, " -> "); idx >= 0 {
			rest = rest[idx+4:]
		}
		p := strings.Trim(rest, "\"")
		if p == "" || p == ".workbench" || strings.HasPrefix(p, ".workbench/") {
			continue
		}
		return true
	}
	return false
}
