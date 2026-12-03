package taskrun

import (
	"errors"
	"fmt"
	"strings"

	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

// RepairReport summarizes all crash-split repairs and resumable TaskRuns
// discovered during StartupRepair or RuntimeRepair (B5 §§3.2(3), 3.4, 4.2(4)).
type RepairReport struct {
	AbortedCreated      []string
	BackfilledEntries   []string
	ResumableTaskRuns   []string
	AbandonedTombstoned []string
	RedrivenRemovals    []string
	CompletedAppended   []string
	ClearedEntryWSIDs   []string
	ClearedPendingFlags []string
	LatchedTaskRuns     []string
	Corruptions         []CorruptionAudit
}

// StartupRepair runs full crash-split reconciliation across TaskRun journal,
// wsregistry, Gate journal, and runtime freeze latches (B5 §§3.2(3), 4.2(4)).
// Must run under workflowMu before any resume or TaskRun write occurs.
func (s *Service) StartupRepair() (RepairReport, error) {
	return s.repairLocked(true)
}

// RuntimeRepair runs incremental convergence upon entering a workflowMu write
// path (B5 §4.2(4)(ii)).
func (s *Service) RuntimeRepair() (RepairReport, error) {
	return s.repairLocked(false)
}

func (s *Service) runtimeRepairLocked() (RepairReport, error) {
	return s.repairLocked(false)
}

func (s *Service) repairLocked(isStartup bool) (RepairReport, error) {
	var rep RepairReport
	var errs []error

	// Determine Gate 3 approved status via detect-only read (if Gates wired).
	gate3Approved, gateErr := s.gate3ApprovedMapDetectOnly()
	if gateErr != nil && isStartup {
		// Fail closed on unreadable gate state during startup repair? Keep proceeding
		// with TaskRun-local repairs while surfacing gateErr.
		errs = append(errs, fmt.Errorf("gate detect-only read during repair: %w", gateErr))
	}

	entries, audits, err := Project(s.j.Ops(), gate3Approved)
	if err != nil {
		return rep, err
	}
	for _, a := range audits {
		rep.Corruptions = append(rep.Corruptions, a)
		s.emitCorruption(a.Kind, a.TaskRunID, a.WSID, a.Detail)
	}

	// Converge pending-completed flags (B5 §3.4 shapes (b) and (c)).
	for _, trID := range s.pendingCompletedSnapshot() {
		if gateErr == nil {
			if g3ID, ok := gate3Approved[trID]; ok && g3ID != "" {
				if cerr := s.j.AppendCompleted(trID, g3ID, s.now()); cerr != nil {
					errs = append(errs, fmt.Errorf("repair pending-completed %s: %w", trID, cerr))
				} else {
					s.clearPendingCompleted(trID)
					rep.CompletedAppended = append(rep.CompletedAppended, trID)
				}
			} else {
				// Gate journal read succeeded and confirmed no approved Gate 3 record ->
				// Decision was not committed; clear flag so request remains retryable.
				s.clearPendingCompleted(trID)
				rep.ClearedPendingFlags = append(rep.ClearedPendingFlags, trID)
			}
		}
	}

	// Re-project after pending-completed convergence if anything changed.
	if len(rep.CompletedAppended) > 0 {
		entries, _, err = Project(s.j.Ops(), gate3Approved)
		if err != nil {
			return rep, err
		}
	}

	byID := map[string]Entry{}
	byWSID := map[string]Entry{}
	for _, e := range entries {
		byID[e.TaskRunID] = e
		if e.WSID != "" {
			byWSID[e.WSID] = e
		}
	}

	for _, e := range entries {
		// Validate snapshot_digest integrity (Row 7 guard).
		if verr := validateSnapshot(e.Snapshot); verr != nil {
			audit := CorruptionAudit{
				Kind:      "snapshot_digest_mismatch",
				TaskRunID: e.TaskRunID,
				WSID:      e.WSID,
				Detail:    verr.Error(),
			}
			rep.Corruptions = append(rep.Corruptions, audit)
			s.emitCorruption(audit.Kind, audit.TaskRunID, audit.WSID, audit.Detail)
			errs = append(errs, verr)
			continue
		}

		// Row 5: Gate 3 approved record exists without taskrun_completed ->
		// deterministically append taskrun_completed (dominates prior state).
		if e.NeedsCompletedAppend {
			if cerr := s.j.AppendCompleted(e.TaskRunID, e.Gate3ApprovalID, s.now()); cerr != nil {
				errs = append(errs, fmt.Errorf("repair row 5 append completed %s: %w", e.TaskRunID, cerr))
			} else {
				s.clearPendingCompleted(e.TaskRunID)
				rep.CompletedAppended = append(rep.CompletedAppended, e.TaskRunID)
				e.State = StateCompleted
				e.NeedsCompletedAppend = false
				byID[e.TaskRunID] = e
			}
		}

		switch e.State {
		case StateCreated:
			// Row 1 (startup repair only): created without bound -> append taskrun_aborted.
			// Runtime repair must NOT abort created TaskRuns that are actively between CS-A and CS-B.
			if isStartup {
				if aerr := s.j.AppendAborted(e.TaskRunID, "crash_recovery: created without bound", s.now()); aerr != nil {
					errs = append(errs, fmt.Errorf("repair row 1 abort created %s: %w", e.TaskRunID, aerr))
				} else {
					rep.AbortedCreated = append(rep.AbortedCreated, e.TaskRunID)
				}
			}

		case StateBound:
			var regEntry wsregistry.Entry
			var hasReg bool
			if s.reg != nil && e.WSID != "" {
				regEntry, hasReg = s.reg.Get(e.WSID)
			}

			// Row 3: Entry tombstoned (RemovedAt != "") while journal is bound and no abandoned ->
			// NO resurrection! Append taskrun_abandoned + corruption audit.
			if hasReg && regEntry.RemovedAt != "" {
				audit := CorruptionAudit{
					Kind:      "tombstoned_entry_with_bound_taskrun",
					TaskRunID: e.TaskRunID,
					WSID:      e.WSID,
					Detail:    "entry tombstoned without taskrun_abandoned; converging to abandoned without resurrection",
				}
				rep.Corruptions = append(rep.Corruptions, audit)
				s.emitCorruption(audit.Kind, audit.TaskRunID, audit.WSID, audit.Detail)
				if !s.IsPendingCompleted(e.TaskRunID) {
					if aerr := s.j.AppendAbandoned(e.TaskRunID, "tombstone_repair", s.now()); aerr != nil {
						errs = append(errs, fmt.Errorf("repair row 3 append abandoned %s: %w", e.TaskRunID, aerr))
					} else {
						rep.AbandonedTombstoned = append(rep.AbandonedTombstoned, e.TaskRunID)
					}
				}
				continue
			}

			// Row 7: Entry has snapshot_digest mismatch or partial pair -> fail loud, refuse resume.
			if hasReg && (regEntry.TaskRunID != "" || regEntry.SnapshotDigest != "") {
				if (regEntry.TaskRunID == "") != (regEntry.SnapshotDigest == "") ||
					regEntry.TaskRunID != e.TaskRunID ||
					regEntry.SnapshotDigest != e.Snapshot.SnapshotDigest {
					audit := CorruptionAudit{
						Kind:      "entry_snapshot_digest_mismatch",
						TaskRunID: e.TaskRunID,
						WSID:      e.WSID,
						Detail:    fmt.Sprintf("entry=(%s,%s) journal=(%s,%s)", regEntry.TaskRunID, regEntry.SnapshotDigest, e.TaskRunID, e.Snapshot.SnapshotDigest),
					}
					rep.Corruptions = append(rep.Corruptions, audit)
					s.emitCorruption(audit.Kind, audit.TaskRunID, audit.WSID, audit.Detail)
					errs = append(errs, fmt.Errorf("%w: wsid %s entry disagrees with bound TaskRun %s", ErrSnapshotDigestMismatch, e.WSID, e.TaskRunID))
					continue
				}
			}

			// Row 2 & Row 8: bound with missing Entry / missing binding fields / no live session
			// -> backfill Entry if non-tombstoned Entry exists without binding, and mark resumable.
			if s.reg != nil && hasReg && regEntry.TaskRunID == "" && regEntry.RemovedAt == "" {
				if berr := s.reg.SetTaskRunBinding(e.WSID, e.TaskRunID, e.Snapshot.SnapshotDigest); berr != nil {
					errs = append(errs, fmt.Errorf("repair row 2 backfill %s: %w", e.WSID, berr))
				} else {
					rep.BackfilledEntries = append(rep.BackfilledEntries, e.WSID)
				}
			}

			live := s.isLiveSession != nil && s.isLiveSession(e.WSID)
			if !hasReg || !live {
				rep.ResumableTaskRuns = append(rep.ResumableTaskRuns, e.TaskRunID)
			}

		case StateAbandoned:
			// Row 4: taskrun_abandoned appended, removal incomplete (Entry not tombstoned or session live)
			// -> re-drive removal flow to tombstone_persist.
			if s.reg != nil && e.WSID != "" {
				regEntry, hasReg := s.reg.Get(e.WSID)
				live := s.isLiveSession != nil && s.isLiveSession(e.WSID)
				if (hasReg && regEntry.RemovedAt == "") || live {
					if s.driveRemove == nil {
						errs = append(errs, fmt.Errorf("repair row 4: DriveRemove callback required to finish removal of %s", e.WSID))
					} else if derr := s.driveRemove(e.WSID); derr != nil {
						errs = append(errs, fmt.Errorf("repair row 4 re-drive remove %s: %w", e.WSID, derr))
					} else {
						rep.RedrivenRemovals = append(rep.RedrivenRemovals, e.WSID)
					}
				}
			}

		case StateStale:
			// §4.2(2) & (4)(i): rebuild monotonic runtime freeze latch from terminal stale.
			if s.setLatched(e.TaskRunID) {
				rep.LatchedTaskRuns = append(rep.LatchedTaskRuns, e.TaskRunID)
			}
			if e.WSID != "" && s.freezeSession != nil && (s.isLiveSession == nil || s.isLiveSession(e.WSID)) {
				cause := e.StaleCause
				if cause == "" {
					cause = "taskrun stale"
				}
				if ferr := s.freezeSession(e.WSID, cause); ferr != nil {
					errs = append(errs, fmt.Errorf("repair rebuild freeze latch %s: %w", e.WSID, ferr))
				}
			}
		}
	}

	// Row 6: Entry has binding fields without corresponding journal bound for that WSID ->
	// corruption audit + clear Entry binding fields (journal authoritative).
	if s.reg != nil {
		for _, regEntry := range s.reg.Live() {
			if regEntry.TaskRunID == "" && regEntry.SnapshotDigest == "" {
				continue
			}
			// Partial pair without matching journal bound is also Row 6 corruption.
			je, exists := byID[regEntry.TaskRunID]
			if !exists || !je.HadBound || je.WSID != regEntry.WSID {
				audit := CorruptionAudit{
					Kind:      "entry_bound_without_journal_bound",
					TaskRunID: regEntry.TaskRunID,
					WSID:      regEntry.WSID,
					Detail:    "wsregistry entry carries TaskRun binding without corresponding journal taskrun_bound",
				}
				rep.Corruptions = append(rep.Corruptions, audit)
				s.emitCorruption(audit.Kind, audit.TaskRunID, audit.WSID, audit.Detail)
				if cerr := s.reg.ClearTaskRunBinding(regEntry.WSID); cerr != nil {
					errs = append(errs, fmt.Errorf("repair row 6 clear binding %s: %w", regEntry.WSID, cerr))
				} else {
					rep.ClearedEntryWSIDs = append(rep.ClearedEntryWSIDs, regEntry.WSID)
				}
			}
		}
	}
	_ = byWSID

	// §4.2(4): scan remaining bound TaskRuns for STALE currentness / latched convergence.
	if s.gates != nil {
		staleRes, serr := s.DetectAndFreezeStale()
		if serr != nil {
			errs = append(errs, serr)
		}
		for _, r := range staleRes {
			if r.RuntimeFrozen {
				rep.LatchedTaskRuns = append(rep.LatchedTaskRuns, r.TaskRunID)
			}
		}
	}

	// Remove stale/non-bound from ResumableTaskRuns if DetectAndFreezeStale just froze them.
	if len(rep.ResumableTaskRuns) > 0 && len(rep.LatchedTaskRuns) > 0 {
		latchedSet := map[string]bool{}
		for _, id := range rep.LatchedTaskRuns {
			latchedSet[id] = true
		}
		var filtered []string
		for _, id := range rep.ResumableTaskRuns {
			if !latchedSet[id] {
				filtered = append(filtered, id)
			}
		}
		rep.ResumableTaskRuns = filtered
	}

	return rep, errors.Join(errs...)
}

// ReconcileGate3ApprovedOverlay checks if any bound TaskRun has an approved
// Gate 3 record in gateEntries and returns the taskRunID -> gate3ApprovalID map.
func ExtractGate3ApprovedMap(entries []Entry, gate3SubjectPrefix string) map[string]string {
	out := map[string]string{}
	for _, e := range entries {
		if e.Gate3ApprovalID != "" && strings.HasPrefix("taskrun:"+e.TaskRunID, gate3SubjectPrefix) {
			out[e.TaskRunID] = e.Gate3ApprovalID
		}
	}
	return out
}
