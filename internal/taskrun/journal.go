package taskrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/slam0504/sdlc-workbench/internal/journal"
)

// Journal is the TaskRun domain's dedicated append-only JSONL store, kept
// strictly separate from gate.jsonl and evidence.jsonl (B5 §3.2(0)).
type Journal struct {
	mu  sync.Mutex
	j   *journal.Journal
	ops []JournalOp
}

// OpenJournal opens (or creates) the TaskRun journal at path, strictly decoding
// every replayed line (rejecting unknown fields, schema_version != 1, unknown
// op types, and snapshot_digest mismatches).
func OpenJournal(path string) (*Journal, error) {
	j, err := journal.Open(path)
	if err != nil {
		return nil, err
	}
	lines := j.Lines()
	ops := make([]JournalOp, 0, len(lines))
	for i, ln := range lines {
		op, derr := decodeJournalOpStrict(ln)
		if derr != nil {
			_ = j.Close()
			return nil, fmt.Errorf("%w: line %d: %v", ErrCorruptJournal, i+1, derr)
		}
		ops = append(ops, op)
	}
	if _, _, perr := projectOps(ops, nil); perr != nil {
		_ = j.Close()
		return nil, fmt.Errorf("%w: replay projection: %v", ErrCorruptJournal, perr)
	}
	return &Journal{j: j, ops: ops}, nil
}

func decodeJournalOpStrict(ln []byte) (JournalOp, error) {
	dec := json.NewDecoder(bytes.NewReader(ln))
	dec.DisallowUnknownFields()
	var op JournalOp
	if err := dec.Decode(&op); err != nil {
		return JournalOp{}, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return JournalOp{}, errors.New("trailing JSON data")
	}
	if err := validateJournalOp(op); err != nil {
		return JournalOp{}, err
	}
	return op, nil
}

func validateJournalOp(op JournalOp) error {
	if op.SchemaVersion != 1 {
		return fmt.Errorf("schema_version must be 1, got %d", op.SchemaVersion)
	}
	if op.TaskRunID == "" {
		return errors.New("task_run_id is required")
	}
	if op.At == "" {
		return errors.New("at is required")
	}
	switch op.Type {
	case OpCreated:
		if op.Snapshot == nil {
			return errors.New("taskrun_created requires snapshot")
		}
		if op.Snapshot.TaskRunID != op.TaskRunID {
			return fmt.Errorf("taskrun_created snapshot task_run_id %q != op task_run_id %q", op.Snapshot.TaskRunID, op.TaskRunID)
		}
		if err := validateSnapshot(*op.Snapshot); err != nil {
			return err
		}
	case OpBound:
		if op.WSID == "" {
			return errors.New("taskrun_bound requires wsid")
		}
	case OpAborted:
	case OpStale:
		if op.Cause == "" {
			return errors.New("taskrun_stale requires cause")
		}
		switch op.CauseOwner {
		case "", CauseOwnerGatePolicy, CauseOwnerTaskRunLocal, CauseOwnerBoth:
		default:
			return fmt.Errorf("taskrun_stale unknown cause_owner %q", op.CauseOwner)
		}
	case OpCompleted:
	case OpAbandoned:
	default:
		return fmt.Errorf("unknown op _type %q", op.Type)
	}
	return nil
}

// Ops returns a copy of all durable journal ops in append order.
func (j *Journal) Ops() []JournalOp {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]JournalOp, len(j.ops))
	copy(out, j.ops)
	return out
}

// Degraded reports whether a previous Append failed.
func (j *Journal) Degraded() bool { return j.j.Degraded() }

// Close closes the underlying file handle.
func (j *Journal) Close() error { return j.j.Close() }

// AppendCreated durably appends a taskrun_created op.
func (j *Journal) AppendCreated(snap Snapshot, at string) error {
	return j.appendOp(JournalOp{
		Type:          OpCreated,
		SchemaVersion: 1,
		TaskRunID:     snap.TaskRunID,
		At:            at,
		Snapshot:      &snap,
	})
}

// AppendBound durably appends a taskrun_bound op.
func (j *Journal) AppendBound(taskRunID, wsid, at string) error {
	return j.appendOp(JournalOp{
		Type:          OpBound,
		SchemaVersion: 1,
		TaskRunID:     taskRunID,
		At:            at,
		WSID:          wsid,
	})
}

// AppendAborted durably appends a taskrun_aborted op (only valid from created).
func (j *Journal) AppendAborted(taskRunID, reason, at string) error {
	return j.appendOp(JournalOp{
		Type:          OpAborted,
		SchemaVersion: 1,
		TaskRunID:     taskRunID,
		At:            at,
		Reason:        reason,
	})
}

// AppendStale durably appends a taskrun_stale op (only valid from bound).
func (j *Journal) AppendStale(taskRunID, cause string, owner CauseOwner, at string) error {
	return j.appendOp(JournalOp{
		Type:          OpStale,
		SchemaVersion: 1,
		TaskRunID:     taskRunID,
		At:            at,
		Cause:         cause,
		CauseOwner:    owner,
	})
}

// AppendCompleted durably appends a taskrun_completed op.
func (j *Journal) AppendCompleted(taskRunID, gate3ApprovalID, at string) error {
	return j.appendOp(JournalOp{
		Type:            OpCompleted,
		SchemaVersion:   1,
		TaskRunID:       taskRunID,
		At:              at,
		Gate3ApprovalID: gate3ApprovalID,
	})
}

// AppendAbandoned durably appends a taskrun_abandoned op (only valid from bound).
func (j *Journal) AppendAbandoned(taskRunID, reason, at string) error {
	return j.appendOp(JournalOp{
		Type:          OpAbandoned,
		SchemaVersion: 1,
		TaskRunID:     taskRunID,
		At:            at,
		Reason:        reason,
	})
}

func (j *Journal) appendOp(op JournalOp) error {
	if err := validateJournalOp(op); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.j.Degraded() {
		return ErrJournalDegraded
	}
	nextOps := make([]JournalOp, len(j.ops)+1)
	copy(nextOps, j.ops)
	nextOps[len(j.ops)] = op
	if _, _, err := projectOps(nextOps, nil); err != nil {
		return err
	}
	line, err := json.Marshal(op)
	if err != nil {
		return err
	}
	if err := j.j.Append(line); err != nil {
		return err
	}
	j.ops = append(j.ops, op)
	return nil
}

// Project computes the deterministic TaskRun projection from journal ops,
// applying B5 §3.4 completed dominance whenever gate3Approved (keyed by
// task_run_id -> gate3 approval_id) is provided.
func Project(ops []JournalOp, gate3Approved map[string]string) ([]Entry, []CorruptionAudit, error) {
	return projectOps(ops, gate3Approved)
}

func projectOps(ops []JournalOp, gate3Approved map[string]string) ([]Entry, []CorruptionAudit, error) {
	var order []string
	idx := map[string]*Entry{}
	boundWSID := map[string]string{} // wsid -> taskRunID (1:1 cardinality across active/bound)
	var audits []CorruptionAudit

	for _, op := range ops {
		switch op.Type {
		case OpCreated:
			if _, exists := idx[op.TaskRunID]; exists {
				return nil, nil, fmt.Errorf("%w: duplicate taskrun_created for %s", ErrInvalidTransition, op.TaskRunID)
			}
			snap := *op.Snapshot
			idx[op.TaskRunID] = &Entry{
				TaskRunID: op.TaskRunID,
				State:     StateCreated,
				Snapshot:  snap,
				CreatedAt: op.At,
			}
			order = append(order, op.TaskRunID)

		case OpBound:
			e, ok := idx[op.TaskRunID]
			if !ok {
				return nil, nil, fmt.Errorf("%w: taskrun_bound for unknown %s", ErrInvalidTransition, op.TaskRunID)
			}
			if e.State != StateCreated {
				return nil, nil, fmt.Errorf("%w: taskrun_bound requires state created, got %s for %s", ErrInvalidTransition, e.State, op.TaskRunID)
			}
			if prevTR, taken := boundWSID[op.WSID]; taken && prevTR != op.TaskRunID {
				return nil, nil, fmt.Errorf("%w: wsid %s already bound to %s", ErrAlreadyBound, op.WSID, prevTR)
			}
			boundWSID[op.WSID] = op.TaskRunID
			e.State = StateBound
			e.WSID = op.WSID
			e.HadBound = true
			e.BoundAt = op.At

		case OpAborted:
			e, ok := idx[op.TaskRunID]
			if !ok {
				return nil, nil, fmt.Errorf("%w: taskrun_aborted for unknown %s", ErrInvalidTransition, op.TaskRunID)
			}
			if e.State != StateCreated {
				return nil, nil, fmt.Errorf("%w: taskrun_aborted only valid from created, got %s for %s", ErrInvalidTransition, e.State, op.TaskRunID)
			}
			e.State = StateAborted
			e.TerminalAt = op.At
			e.TerminalReason = op.Reason

		case OpStale:
			e, ok := idx[op.TaskRunID]
			if !ok {
				return nil, nil, fmt.Errorf("%w: taskrun_stale for unknown %s", ErrInvalidTransition, op.TaskRunID)
			}
			if e.State == StateCompleted {
				// Completed dominance (B5 §3.4): ignore residual conflicting op + audit.
				audits = append(audits, CorruptionAudit{
					Kind:      "conflicting_terminal_op_after_completed",
					TaskRunID: op.TaskRunID,
					WSID:      e.WSID,
					Detail:    "ignored taskrun_stale after completed",
				})
				continue
			}
			if e.State != StateBound {
				return nil, nil, fmt.Errorf("%w: taskrun_stale requires bound, got %s for %s", ErrInvalidTransition, e.State, op.TaskRunID)
			}
			e.State = StateStale
			e.TerminalAt = op.At
			e.StaleCause = op.Cause
			e.CauseOwner = op.CauseOwner
			e.TerminalReason = op.Cause

		case OpAbandoned:
			e, ok := idx[op.TaskRunID]
			if !ok {
				return nil, nil, fmt.Errorf("%w: taskrun_abandoned for unknown %s", ErrInvalidTransition, op.TaskRunID)
			}
			if e.State == StateCompleted {
				// Completed dominance (B5 §3.4): ignore residual conflicting op + audit.
				audits = append(audits, CorruptionAudit{
					Kind:      "conflicting_terminal_op_after_completed",
					TaskRunID: op.TaskRunID,
					WSID:      e.WSID,
					Detail:    "ignored taskrun_abandoned after completed",
				})
				continue
			}
			if e.State != StateBound {
				return nil, nil, fmt.Errorf("%w: taskrun_abandoned requires bound, got %s for %s", ErrInvalidTransition, e.State, op.TaskRunID)
			}
			e.State = StateAbandoned
			e.TerminalAt = op.At
			e.TerminalReason = op.Reason

		case OpCompleted:
			e, ok := idx[op.TaskRunID]
			if !ok {
				return nil, nil, fmt.Errorf("%w: taskrun_completed for unknown %s", ErrInvalidTransition, op.TaskRunID)
			}
			switch e.State {
			case StateBound:
				e.State = StateCompleted
				e.TerminalAt = op.At
				e.TerminalReason = op.Reason
				e.Gate3ApprovalID = op.Gate3ApprovalID
			case StateStale, StateAbandoned:
				g3ID := op.Gate3ApprovalID
				if g3ID == "" && gate3Approved != nil {
					g3ID = gate3Approved[op.TaskRunID]
				}
				if g3ID != "" {
					audits = append(audits, CorruptionAudit{
						Kind:      "completed_dominance_over_terminal",
						TaskRunID: op.TaskRunID,
						WSID:      e.WSID,
						Detail:    fmt.Sprintf("taskrun_completed %s dominates prior %s", g3ID, e.State),
					})
					e.State = StateCompleted
					e.TerminalAt = op.At
					e.TerminalReason = op.Reason
					e.Gate3ApprovalID = g3ID
				} else {
					return nil, nil, fmt.Errorf("%w: taskrun_completed requires bound, got %s for %s", ErrInvalidTransition, e.State, op.TaskRunID)
				}
			default:
				return nil, nil, fmt.Errorf("%w: taskrun_completed requires bound, got %s for %s", ErrInvalidTransition, e.State, op.TaskRunID)
			}
		}
	}

	// Apply Gate 3 approved record dominance overlay (B5 §3.4).
	if len(gate3Approved) > 0 {
		for _, id := range order {
			e := idx[id]
			g3ID, ok := gate3Approved[id]
			if !ok || g3ID == "" {
				continue
			}
			switch e.State {
			case StateBound:
				e.NeedsCompletedAppend = true
				if e.Gate3ApprovalID == "" {
					e.Gate3ApprovalID = g3ID
				}
			case StateStale, StateAbandoned:
				audits = append(audits, CorruptionAudit{
					Kind:      "completed_dominance_over_terminal",
					TaskRunID: id,
					WSID:      e.WSID,
					Detail:    fmt.Sprintf("gate3 approved %s dominates %s", g3ID, e.State),
				})
				e.State = StateCompleted
				e.Gate3ApprovalID = g3ID
				e.NeedsCompletedAppend = true
			}
		}
	}

	out := make([]Entry, 0, len(order))
	for _, id := range order {
		out = append(out, *idx[id])
	}
	return out, audits, nil
}
