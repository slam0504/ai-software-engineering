package taskrun

import (
	"errors"
	"fmt"
	"strings"

	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/gate"
)

type exitCoder interface{ ExitCode() int }

// StaleResult describes a bound TaskRun evaluated as STALE during
// DetectAndFreezeStale.
type StaleResult struct {
	TaskRunID       string
	WSID            string
	Cause           string
	Owner           CauseOwner
	RuntimeFrozen   bool
	GateReconciled  bool
	TaskRunAppended bool
}

type staleAssessment struct {
	entry         Entry
	owner         CauseOwner
	cause         string
	upstreamCause string
	localCause    string
}

// DetectAndFreezeStale implements the B5 §§4.1–4.2 STALE protocol inside
// workflowMu:
//
//  1. (a) Detect-only evaluation (gates.ListDetectOnly + local commit/snapshot
//     checks; simple HEAD advance NEVER triggers STALE; git read errors fail
//     closed as errors, never false STALE).
//  2. (b) Runtime freeze FIRST (before any fallible durable append): set
//     monotonic runtime latch and invoke FreezeSession(wsid, cause).
//  3. (c) Cause-owner durable append:
//     - Upstream gate policy cause (or both): call gates.Reconcile() FIRST;
//     only append taskrun_stale if gate Reconcile succeeded! If gate
//     append fails, retain runtime latch and return error (forbids
//     "TaskRun=stale, gate=Active" reverse split).
//     - TaskRun-local cause only: append taskrun_stale directly.
//     - While pending-completed is active for a TaskRun, never append
//     taskrun_stale for it (B5 §3.4).
func (s *Service) DetectAndFreezeStale() ([]StaleResult, error) {
	if s.gates == nil {
		return nil, errors.New("taskrun: DetectAndFreezeStale requires Gates")
	}

	gateEntries, err := s.gates.ListDetectOnly()
	if err != nil {
		return nil, fmt.Errorf("taskrun: detect-only gate list: %w", err)
	}
	gate3Approved := map[string]string{}
	for _, e := range gateEntries {
		if e.Record != nil && e.Record.Gate == "gate3_promotion" && e.Record.Decision == "approved" {
			if id, ok := strings.CutPrefix(e.Record.Subject, "taskrun:"); ok && id != "" {
				gate3Approved[id] = e.ApprovalID
			}
		}
	}

	entries, audits, err := Project(s.j.Ops(), gate3Approved)
	if err != nil {
		return nil, err
	}
	for _, a := range audits {
		s.emitCorruption(a.Kind, a.TaskRunID, a.WSID, a.Detail)
	}

	// Step (a): assess every bound TaskRun without mutating any journal.
	var affected []staleAssessment
	for _, e := range entries {
		if e.State != StateBound {
			continue
		}
		if s.IsPendingCompleted(e.TaskRunID) {
			continue // B5 §3.4: freeze sequence must not transition while pending-completed
		}
		assess, isStale, aerr := s.assessBoundTaskRun(e, gateEntries)
		if aerr != nil {
			return nil, aerr // fail closed on git/store read error
		}
		if isStale {
			affected = append(affected, assess)
		} else if s.IsLatched(e.TaskRunID) {
			// Runtime latch was already set previously (e.g. previous append failed)
			// -> converge during runtime repair using TaskRun-local latch cause.
			affected = append(affected, staleAssessment{
				entry:      e,
				owner:      CauseOwnerTaskRunLocal,
				cause:      "runtime freeze latch convergence",
				localCause: "runtime freeze latch convergence",
			})
		}
	}
	if len(affected) == 0 {
		return nil, nil
	}

	// Step (b): runtime freeze BEFORE any fallible durable append (B5 §4.2(1)(b)).
	var freezeErrs []error
	results := make([]StaleResult, len(affected))
	for i, a := range affected {
		s.setLatched(a.entry.TaskRunID)
		frozen := true
		live := s.isLiveSession == nil || s.isLiveSession(a.entry.WSID)
		if a.entry.WSID != "" && s.freezeSession != nil && live {
			if ferr := s.freezeSession(a.entry.WSID, a.cause); ferr != nil {
				freezeErrs = append(freezeErrs, fmt.Errorf("freeze wsid %s (taskrun %s): %w", a.entry.WSID, a.entry.TaskRunID, ferr))
			}
		}
		results[i] = StaleResult{
			TaskRunID:     a.entry.TaskRunID,
			WSID:          a.entry.WSID,
			Cause:         a.cause,
			Owner:         a.owner,
			RuntimeFrozen: frozen,
		}
	}

	// Step (c): cause-owner durable append (B5 §4.2(1)(c)).
	needsGateReconcile := false
	for _, a := range affected {
		if a.owner == CauseOwnerGatePolicy || a.owner == CauseOwnerBoth {
			needsGateReconcile = true
			break
		}
	}

	gateReconciledOK := true
	var durableErrs []error
	if needsGateReconcile {
		if rerr := s.gates.Reconcile(); rerr != nil {
			gateReconciledOK = false
			durableErrs = append(durableErrs, fmt.Errorf("gate reconcile before taskrun_stale: %w", rerr))
		}
	}

	for i, a := range affected {
		if s.IsPendingCompleted(a.entry.TaskRunID) {
			continue
		}
		if (a.owner == CauseOwnerGatePolicy || a.owner == CauseOwnerBoth) && !gateReconciledOK {
			// Gate-first invariant: gate append failed/uncertain -> MUST NOT write taskrun_stale.
			continue
		}
		if a.owner == CauseOwnerGatePolicy || a.owner == CauseOwnerBoth {
			results[i].GateReconciled = true
		}
		if aerr := s.j.AppendStale(a.entry.TaskRunID, a.cause, a.owner, s.now()); aerr != nil {
			durableErrs = append(durableErrs, fmt.Errorf("append taskrun_stale %s: %w", a.entry.TaskRunID, aerr))
			continue
		}
		results[i].TaskRunAppended = true
	}

	allErr := errors.Join(append(freezeErrs, durableErrs...)...)
	return results, allErr
}

// CheckTaskRunStale checks whether taskRunID (linked from an approved or
// pending Gate 3 record) is STALE or has lost currentness (for
// Gate3Policy.ReconcileBindings and Gate3Deps.VerifyTaskRun).
//
// IMPORTANT: This method is invoked from inside Gate3Policy callbacks while
// gate.Service holds its internal mutex. Therefore it MUST NOT call
// Gates.ListDetectOnly, Gates.List, or Gates.Reconcile (which re-acquire
// gate.Service.mu and would deadlock); it reads TaskRun journal ops directly
// and uses Gates.Lookup (which only projects gate journal ops).
func (s *Service) CheckTaskRunStale(taskRunID, expectedSnapshotDigest string) (bool, string, error) {
	if s.gates == nil {
		return false, "", errors.New("taskrun: CheckTaskRunStale requires Gates")
	}
	entries, _, err := Project(s.j.Ops(), nil)
	if err != nil {
		return false, "", err
	}
	var found *Entry
	for i := range entries {
		if entries[i].TaskRunID == taskRunID {
			found = &entries[i]
			break
		}
	}
	if found == nil {
		return true, "taskrun not found: " + taskRunID, nil
	}
	if expectedSnapshotDigest != "" && found.Snapshot.SnapshotDigest != expectedSnapshotDigest {
		return true, "taskrun snapshot_digest mismatch", nil
	}
	if found.State == StateStale || (found.State != StateCompleted && s.IsLatched(taskRunID)) {
		cause := found.StaleCause
		if cause == "" {
			cause = "taskrun stale"
		}
		return true, cause, nil
	}
	if found.State == StateAborted || found.State == StateAbandoned {
		return true, "taskrun terminal state: " + string(found.State), nil
	}
	if found.State == StateCreated {
		return true, "taskrun not bound", nil
	}

	// Build gateEntries snapshot from Lookup (no gate.Service.mu lock!).
	var gateEntries []gate.GateEntry
	for _, id := range []string{
		found.Snapshot.Gate1Approval.ApprovalID,
		found.Snapshot.Gate2Approval.ApprovalID,
		found.Snapshot.TCAApproval.ApprovalID,
	} {
		rec, st, lerr := s.gates.Lookup(id)
		if lerr != nil {
			if strings.Contains(lerr.Error(), "not found") {
				continue
			}
			return false, "", lerr // fail closed on gate journal read error
		}
		gateEntries = append(gateEntries, gate.GateEntry{
			ApprovalID: id,
			State:      st,
			Record:     rec,
		})
	}

	assess, isStale, err := s.assessBoundTaskRun(*found, gateEntries)
	if err != nil {
		return false, "", err
	}
	if isStale {
		return true, assess.cause, nil
	}
	return false, "", nil
}

func (s *Service) assessBoundTaskRun(e Entry, gateEntries []gate.GateEntry) (staleAssessment, bool, error) {
	var upstreamCauses []string
	var localCauses []string

	// 1. Upstream gate status + record_digest checks (via ListDetectOnly + Lookup).
	var g2Rec, tcaRec *gate.ApprovalRecord
	for _, item := range []struct {
		name string
		ref  ApprovalRef
	}{
		{"gate1", e.Snapshot.Gate1Approval},
		{"gate2", e.Snapshot.Gate2Approval},
		{"test_contract_approval", e.Snapshot.TCAApproval},
	} {
		ge := findGateEntry(gateEntries, item.ref.ApprovalID)
		if ge == nil {
			upstreamCauses = append(upstreamCauses, fmt.Sprintf("%s %s missing", item.name, item.ref.ApprovalID))
			continue
		}
		rec, _, err := s.gates.Lookup(item.ref.ApprovalID)
		if err != nil {
			return staleAssessment{}, false, fmt.Errorf("taskrun: lookup %s %s: %w", item.name, item.ref.ApprovalID, err)
		}
		if rec == nil {
			upstreamCauses = append(upstreamCauses, fmt.Sprintf("%s %s missing record", item.name, item.ref.ApprovalID))
			continue
		}
		d, err := gate.RecordDigest(*rec)
		if err != nil {
			return staleAssessment{}, false, err
		}
		if d != item.ref.RecordDigest {
			upstreamCauses = append(upstreamCauses, fmt.Sprintf("%s %s record_digest changed", item.name, item.ref.ApprovalID))
		}
		if ge.State != gate.Active {
			detail := string(ge.State)
			if ge.TerminalCause != "" {
				detail += ": " + ge.TerminalCause
			}
			upstreamCauses = append(upstreamCauses, fmt.Sprintf("%s %s %s", item.name, item.ref.ApprovalID, detail))
		}
		switch item.name {
		case "gate2":
			g2Rec = rec
		case "test_contract_approval":
			tcaRec = rec
		}
	}

	// 2. TaskRun-local checks: commit existence (implementation_base_commit & test_commit).
	// Note: simple HEAD advance is NOT checked and MUST NOT trigger STALE (B5 §4.1).
	if s.git != nil {
		for _, c := range []struct {
			name string
			oid  string
		}{
			{"implementation_base_commit", e.Snapshot.ImplementationBaseCommit},
			{"test_commit", e.Snapshot.TestCommit},
		} {
			missing, err := s.isCommitMissing(c.oid)
			if err != nil {
				return staleAssessment{}, false, err // fail closed: git error != missing
			}
			if missing {
				localCauses = append(localCauses, fmt.Sprintf("%s %s missing", c.name, c.oid))
			}
		}
	}

	// 3. TaskRun-local check: snapshot copied fields vs authoritative upstream records.
	if g2Rec != nil {
		if tier, ok := selectedRiskTierFromRecord(g2Rec, e.Snapshot.TaskID); !ok || tier != e.Snapshot.SelectedRiskTier {
			localCauses = append(localCauses, "selected_risk_tier disagrees with gate2")
		}
		if pd := bindingDigest(g2Rec.Bindings, "permission_manifest", ""); pd != e.Snapshot.PermissionManifestDigest {
			localCauses = append(localCauses, "permission_manifest_digest disagrees with gate2")
		}
	}
	if tcaRec != nil {
		if od := bindingDigest(tcaRec.Bindings, "oracle_surface", ""); od != e.Snapshot.OracleSurfaceDigest {
			localCauses = append(localCauses, "oracle_surface_digest disagrees with tca")
		}
		if redB, ok := findBinding(tcaRec.Bindings, "evidence_run", "expected_red"); !ok ||
			redB.Ref != e.Snapshot.ExpectedRedEvidence.EvidenceID ||
			redB.Digest != e.Snapshot.ExpectedRedEvidence.EvidenceRunDigest {
			localCauses = append(localCauses, "expected_red_evidence disagrees with tca")
		}
		if negB, ok := findBinding(tcaRec.Bindings, "evidence_run", "negative_control"); !ok ||
			negB.Ref != e.Snapshot.NegativeControlEvidence.EvidenceID ||
			negB.Digest != e.Snapshot.NegativeControlEvidence.EvidenceRunDigest {
			localCauses = append(localCauses, "negative_control_evidence disagrees with tca")
		}
		if s.ev != nil {
			redRun, err := s.ev.Get(e.Snapshot.ExpectedRedEvidence.EvidenceID)
			if err != nil {
				return staleAssessment{}, false, fmt.Errorf("taskrun: verify expected_red evidence %s: %w", e.Snapshot.ExpectedRedEvidence.EvidenceID, err)
			}
			if rd, derr := evidence.EvidenceRunDigest(redRun); derr != nil {
				return staleAssessment{}, false, derr
			} else if rd != e.Snapshot.ExpectedRedEvidence.EvidenceRunDigest {
				localCauses = append(localCauses, "expected_red evidence digest changed")
			}
			if redRun.TestCommit != e.Snapshot.TestCommit {
				localCauses = append(localCauses, "test_commit disagrees with expected_red evidence")
			}
		}
	}

	if len(upstreamCauses) == 0 && len(localCauses) == 0 {
		return staleAssessment{}, false, nil
	}

	var owner CauseOwner
	var combined []string
	switch {
	case len(upstreamCauses) > 0 && len(localCauses) > 0:
		owner = CauseOwnerBoth
		combined = append(upstreamCauses, localCauses...)
	case len(upstreamCauses) > 0:
		owner = CauseOwnerGatePolicy
		combined = upstreamCauses
	default:
		owner = CauseOwnerTaskRunLocal
		combined = localCauses
	}

	return staleAssessment{
		entry:         e,
		owner:         owner,
		cause:         strings.Join(combined, "; "),
		upstreamCause: strings.Join(upstreamCauses, "; "),
		localCause:    strings.Join(localCauses, "; "),
	}, true, nil
}

func (s *Service) isCommitMissing(oid string) (bool, error) {
	if _, err := s.git.Git("rev-parse", "--verify", "--quiet", oid+"^{commit}"); err != nil {
		var ec exitCoder
		if errors.As(err, &ec) && ec.ExitCode() == 1 {
			return true, nil
		}
		return false, fmt.Errorf("taskrun: rev-parse commit %s: %w", oid, err)
	}
	return false, nil
}
