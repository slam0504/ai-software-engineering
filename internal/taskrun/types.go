// Package taskrun implements the immutable TaskRun snapshot domain, its
// separate append-only durable journal, approved-context commit-tree loading,
// STALE detection & cause-owner freeze protocol, and the 8-row crash-split
// repair matrix (B5 spec §§2–4).
package taskrun

import (
	"errors"
	"fmt"

	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/plan"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

// State represents the TaskRun lifecycle state machine (B5 §3.4):
//
//	created -> (bound | aborted)
//	bound   -> (stale | completed | abandoned)
type State string

const (
	StateCreated   State = "created"
	StateBound     State = "bound"
	StateAborted   State = "aborted"
	StateStale     State = "stale"
	StateCompleted State = "completed"
	StateAbandoned State = "abandoned"
)

// IsTerminal reports whether s is a terminal TaskRun state.
func (s State) IsTerminal() bool {
	switch s {
	case StateAborted, StateStale, StateCompleted, StateAbandoned:
		return true
	default:
		return false
	}
}

// Journal operation types persisted in the separate TaskRun JSONL store.
const (
	OpCreated   = "taskrun_created"
	OpBound     = "taskrun_bound"
	OpAborted   = "taskrun_aborted"
	OpStale     = "taskrun_stale"
	OpCompleted = "taskrun_completed"
	OpAbandoned = "taskrun_abandoned"
)

// CauseOwner identifies the durable-write owner for a STALE condition (B5 §4.2(1)(c)).
type CauseOwner string

const (
	CauseOwnerGatePolicy   CauseOwner = "gate_policy"
	CauseOwnerTaskRunLocal CauseOwner = "taskrun_local"
	CauseOwnerBoth         CauseOwner = "both"
)

var (
	ErrJournalDegraded        = errors.New("taskrun: journal degraded")
	ErrNotFound               = errors.New("taskrun: not found")
	ErrInvalidTransition      = errors.New("taskrun: invalid state transition")
	ErrPendingCompleted       = errors.New("taskrun: blocked while pending-completed is active")
	ErrSnapshotDigestMismatch = errors.New("taskrun: snapshot_digest mismatch")
	ErrPreconditionFailed     = errors.New("taskrun: creation precondition failed")
	ErrAlreadyBound           = errors.New("taskrun: wsid or task_run_id already bound")
	ErrCorruptJournal         = errors.New("taskrun: corrupt journal record")
	ErrTaskRunStale           = errors.New("taskrun: task run is stale")
	ErrSessionTombstoned      = errors.New("taskrun: session entry is tombstoned")
)

// ApprovalRef anchors an upstream gate approval by both ID and canonical RecordDigest.
type ApprovalRef struct {
	ApprovalID   string `json:"approval_id"`
	RecordDigest string `json:"record_digest"`
}

// EvidenceRef anchors a TCA evidence run by both ID and canonical EvidenceRunDigest.
type EvidenceRef struct {
	EvidenceID        string `json:"evidence_id"`
	EvidenceRunDigest string `json:"evidence_run_digest"`
}

// TaskRunPayloadV1 is the canonical preimage of snapshot_digest (B5 §§2.1, 2.3).
// Field declaration order and nested key order are frozen literally by B5 §2.3:
//
//	schema_version, task_run_id, plan_id, task_id,
//	gate1_approval{approval_id, record_digest},
//	gate2_approval{approval_id, record_digest},
//	selected_risk_tier, permission_manifest_digest,
//	tca_approval{approval_id, record_digest},
//	expected_red_evidence{evidence_id, evidence_run_digest},
//	negative_control_evidence{evidence_id, evidence_run_digest},
//	oracle_surface_digest, test_commit, implementation_base_commit, created_at
type TaskRunPayloadV1 struct {
	SchemaVersion            int         `json:"schema_version"`
	TaskRunID                string      `json:"task_run_id"`
	PlanID                   string      `json:"plan_id"`
	TaskID                   string      `json:"task_id"`
	Gate1Approval            ApprovalRef `json:"gate1_approval"`
	Gate2Approval            ApprovalRef `json:"gate2_approval"`
	SelectedRiskTier         string      `json:"selected_risk_tier"`
	PermissionManifestDigest string      `json:"permission_manifest_digest"`
	TCAApproval              ApprovalRef `json:"tca_approval"`
	ExpectedRedEvidence      EvidenceRef `json:"expected_red_evidence"`
	NegativeControlEvidence  EvidenceRef `json:"negative_control_evidence"`
	OracleSurfaceDigest      string      `json:"oracle_surface_digest"`
	TestCommit               string      `json:"test_commit"`
	ImplementationBaseCommit string      `json:"implementation_base_commit"`
	CreatedAt                string      `json:"created_at"`
}

// Snapshot is an immutable TaskRun snapshot including its content-addressed digest.
type Snapshot struct {
	TaskRunPayloadV1
	SnapshotDigest string `json:"snapshot_digest"`
}

// JournalOp is a single append-only record in the separate TaskRun journal.
type JournalOp struct {
	Type            string     `json:"_type"`
	SchemaVersion   int        `json:"schema_version"`
	TaskRunID       string     `json:"task_run_id"`
	At              string     `json:"at"`
	Snapshot        *Snapshot  `json:"snapshot,omitempty"`
	WSID            string     `json:"wsid,omitempty"`
	Reason          string     `json:"reason,omitempty"`
	Cause           string     `json:"cause,omitempty"`
	CauseOwner      CauseOwner `json:"cause_owner,omitempty"`
	Gate3ApprovalID string     `json:"gate3_approval_id,omitempty"`
}

// Entry is the projected state of a TaskRun from the TaskRun journal
// (optionally overlaid with Gate 3 dominance).
type Entry struct {
	TaskRunID            string
	State                State
	Snapshot             Snapshot
	WSID                 string
	HadBound             bool
	CreatedAt            string
	BoundAt              string
	TerminalAt           string
	TerminalReason       string
	StaleCause           string
	CauseOwner           CauseOwner
	Gate3ApprovalID      string
	NeedsCompletedAppend bool
}

// CorruptionAudit captures an invariant violation detected during projection
// or repair (B5 §§3.2(3), 3.4).
type CorruptionAudit struct {
	Kind      string `json:"kind"`
	TaskRunID string `json:"task_run_id,omitempty"`
	WSID      string `json:"wsid,omitempty"`
	Detail    string `json:"detail"`
}

// GateStore is the narrow port to gate.Service needed by TaskRun creation,
// currentness checks, STALE cause-owner routing, and repair.
type GateStore interface {
	List() ([]gate.GateEntry, error)
	ListDetectOnly() ([]gate.GateEntry, error)
	Lookup(approvalID string) (*gate.ApprovalRecord, gate.State, error)
	Reconcile() error
}

// EvidenceReader reads TCA evidence runs (with CAS re-verification).
type EvidenceReader interface {
	Get(evidenceID string) (evidence.EvidenceRun, error)
}

// ContextLoader reads committed plans and risk policies at a commit OID.
type ContextLoader interface {
	LoadAt(commitOID, planID string) (plan.Plan, plan.RiskPolicy, error)
}

// GitRunner executes git commands inside the workspace repository.
type GitRunner interface {
	Git(args ...string) ([]byte, error)
}

// SessionBindingStore abstracts wsregistry.Store's TaskRun binding cache.
type SessionBindingStore interface {
	Get(wsid string) (wsregistry.Entry, bool)
	Live() []wsregistry.Entry
	SetTaskRunBinding(wsid, taskRunID, snapshotDigest string) error
	ClearTaskRunBinding(wsid string) error
}

type wsRegistryAdapter struct {
	store *wsregistry.Store
}

// NewWSRegistryAdapter adapts *wsregistry.Store to SessionBindingStore without
// modifying internal/wsregistry.
func NewWSRegistryAdapter(store *wsregistry.Store) SessionBindingStore {
	if store == nil {
		return nil
	}
	return wsRegistryAdapter{store: store}
}

func (a wsRegistryAdapter) Get(wsid string) (wsregistry.Entry, bool) {
	return a.store.Get(wsid)
}

func (a wsRegistryAdapter) Live() []wsregistry.Entry {
	return a.store.Live()
}

func (a wsRegistryAdapter) SetTaskRunBinding(wsid, taskRunID, snapshotDigest string) error {
	return a.store.SetTaskRunBinding(wsid, taskRunID, snapshotDigest)
}

func (a wsRegistryAdapter) ClearTaskRunBinding(wsid string) error {
	e, ok := a.store.Get(wsid)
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
	return a.store.Put(e)
}
