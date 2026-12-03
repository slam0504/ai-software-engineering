package taskrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

type spyGateStore struct {
	GateStore
	callLog      *[]string
	reconcileErr error
}

func (s spyGateStore) ListDetectOnly() ([]gate.GateEntry, error) {
	*s.callLog = append(*s.callLog, "gate_list_detect_only")
	return s.GateStore.ListDetectOnly()
}

func (s spyGateStore) Reconcile() error {
	*s.callLog = append(*s.callLog, "gate_reconcile")
	if s.reconcileErr != nil {
		return s.reconcileErr
	}
	return s.GateStore.Reconcile()
}

func TestStaleSimpleHEADAdvanceDoesNotTriggerStale(t *testing.T) {
	h := newTaskRunHarness(t)
	snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-head"); err != nil {
		t.Fatal(err)
	}
	h.liveWSIDs["ws-head"] = true

	// Advance HEAD with normal implementation commits (src/**, not touching spec/plan/oracle).
	mustWriteFile(t, h.root, "src/app.sh", "#!/bin/sh\nexit 0\n")
	mustGit(t, h.root, "add", "-A")
	mustGit(t, h.root, "commit", "-q", "-m", "impl commit 1")
	mustWriteFile(t, h.root, "src/extra.txt", "more impl\n")
	mustGit(t, h.root, "add", "-A")
	mustGit(t, h.root, "commit", "-q", "-m", "impl commit 2")

	res, err := h.svc.DetectAndFreezeStale()
	if err != nil {
		t.Fatalf("DetectAndFreezeStale: %v", err)
	}
	if len(res) != 0 {
		t.Fatalf("simple HEAD advance must NOT trigger STALE, got %+v", res)
	}
	entry, _ := h.svc.Lookup(snap.TaskRunID)
	if entry.State != StateBound || h.frozenWSIDs["ws-head"] {
		t.Fatalf("TaskRun must stay bound & unfrozen on HEAD advance, got state=%s frozen=%v", entry.State, h.frozenWSIDs["ws-head"])
	}
}

func TestStaleProtocolFreezeFirstAndCauseOwnerRouting(t *testing.T) {
	t.Run("upstream_gate_cause_freeze_before_gate_reconcile_and_gate_fail_blocks_taskrun_stale", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-up"); err != nil {
			t.Fatal(err)
		}
		h.liveWSIDs["ws-up"] = true

		// Wrap Gates with spy that fails Reconcile() first to test gate-first ordering & latch-only fail closed.
		spy := &spyGateStore{GateStore: h.gateSvc, callLog: &h.callLog, reconcileErr: errors.New("gate journal write failed")}
		h.svc.gates = spy

		// Trigger upstream permission_manifest change (Gate 2 policy cause).
		mustWriteFile(t, h.root, "plan/permissions/T1.yaml", "permission_schema: 1\nallow:\n  - Bash(echo mutated)\n")

		res, err := h.svc.DetectAndFreezeStale()
		if err == nil {
			t.Fatal("expected error when gate Reconcile fails")
		}
		// Verify exact order: detect-only -> runtime freeze -> gate_reconcile
		if len(h.callLog) < 3 || h.callLog[0] != "gate_list_detect_only" || h.callLog[1] != "freeze:ws-up" || h.callLog[2] != "gate_reconcile" {
			t.Fatalf("unexpected call order (freeze MUST precede durable append): %v", h.callLog)
		}
		if !h.svc.IsLatched(snap.TaskRunID) || !h.frozenWSIDs["ws-up"] {
			t.Fatal("runtime latch must remain set even when gate append fails")
		}
		if len(res) != 1 || res[0].TaskRunAppended || res[0].GateReconciled {
			t.Fatalf("must NOT append taskrun_stale when gate append failed (forbids reverse split): %+v", res)
		}
		entry, _ := h.svc.Lookup(snap.TaskRunID)
		if entry.State != StateBound {
			t.Fatalf("journal must stay bound (no TaskRun=stale while gate=Active), got %s", entry.State)
		}

		// Now gate journal recovers -> RuntimeRepair converges both gate stale and taskrun_stale!
		spy.reconcileErr = nil
		if _, err := h.svc.RuntimeRepair(); err != nil {
			t.Fatalf("RuntimeRepair after gate recovery: %v", err)
		}
		entry, _ = h.svc.Lookup(snap.TaskRunID)
		if entry.State != StateStale || entry.CauseOwner != CauseOwnerGatePolicy {
			t.Fatalf("expected StateStale with gate_policy owner after convergence, got %+v", entry)
		}
	})

	t.Run("taskrun_local_cause_writes_taskrun_stale_directly_gate_stays_active", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-local"); err != nil {
			t.Fatal(err)
		}
		h.liveWSIDs["ws-local"] = true

		// Simulate TaskRun-local commit missing (e.g. a pruned/missing implementation_base_commit OID)
		// without changing any upstream gate binding.
		origGit := h.svc.git
		h.svc.git = missingCommitGitRunner{inner: origGit, missingOID: snap.ImplementationBaseCommit}

		res, err := h.svc.DetectAndFreezeStale()
		if err != nil {
			t.Fatalf("DetectAndFreezeStale local cause: %v", err)
		}
		if len(res) != 1 || res[0].Owner != CauseOwnerTaskRunLocal || !res[0].TaskRunAppended || res[0].GateReconciled {
			t.Fatalf("unexpected local stale result: %+v", res)
		}
		entry, _ := h.svc.Lookup(snap.TaskRunID)
		if entry.State != StateStale {
			t.Fatalf("expected StateStale, got %s", entry.State)
		}
		// Gate 2 and TCA remain Active (valid combination for TaskRun-local cause).
		_, g2State, _ := h.gateSvc.Lookup(h.gate2ID)
		if g2State != gate.Active {
			t.Fatalf("gate2 should remain Active on TaskRun-local cause, got %s", g2State)
		}
	})

	t.Run("best_effort_freeze_error_does_not_rollback_latch", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-fe"); err != nil {
			t.Fatal(err)
		}
		h.liveWSIDs["ws-fe"] = true
		h.freezeErr = errors.New("best-effort resolve failed")
		h.svc.git = missingCommitGitRunner{inner: h.git, missingOID: snap.ImplementationBaseCommit}

		_, err = h.svc.DetectAndFreezeStale()
		if err == nil || !strings.Contains(err.Error(), "best-effort resolve failed") {
			t.Fatalf("expected merged freeze error, got %v", err)
		}
		if !h.svc.IsLatched(snap.TaskRunID) {
			t.Fatal("latch must NOT roll back on best-effort freeze error")
		}
		entry, _ := h.svc.Lookup(snap.TaskRunID)
		if entry.State != StateStale {
			t.Fatalf("durable taskrun_stale should still append, got %s", entry.State)
		}
	})
}

type missingCommitGitRunner struct {
	inner      GitRunner
	missingOID string
}

type fakeExitCodeErr struct{ code int }

func (e fakeExitCodeErr) Error() string { return "exit 1" }
func (e fakeExitCodeErr) ExitCode() int { return e.code }

func (m missingCommitGitRunner) Git(args ...string) ([]byte, error) {
	if len(args) >= 4 && args[0] == "rev-parse" && strings.HasPrefix(args[3], m.missingOID) {
		return nil, fakeExitCodeErr{code: 1}
	}
	return m.inner.Git(args...)
}

func TestRepairMatrixAllEightRowsAndPendingCompleted(t *testing.T) {
	t.Run("row1_created_without_bound_aborted", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		rep, err := h.svc.StartupRepair()
		if err != nil {
			t.Fatalf("StartupRepair: %v", err)
		}
		if len(rep.AbortedCreated) != 1 || rep.AbortedCreated[0] != snap.TaskRunID {
			t.Fatalf("expected row 1 abort, got %+v", rep)
		}
		entry, _ := h.svc.Lookup(snap.TaskRunID)
		if entry.State != StateAborted {
			t.Fatalf("want StateAborted, got %s", entry.State)
		}
	})

	t.Run("row2_and_row8_bound_without_entry_or_live_session_resumes_and_backfills", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-r2"); err != nil {
			t.Fatal(err)
		}
		// Entry exists without binding fields and NO live session (simulating Start failure / pre-Entry crash).
		if err := h.wsReg.Put(wsregistry.Entry{WSID: "ws-r2", Provider: "claude", CreatedAt: "2026-08-28T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		rep, err := h.svc.StartupRepair()
		if err != nil {
			t.Fatalf("StartupRepair: %v", err)
		}
		if len(rep.BackfilledEntries) != 1 || rep.BackfilledEntries[0] != "ws-r2" {
			t.Fatalf("expected backfill for ws-r2, got %+v", rep)
		}
		if len(rep.ResumableTaskRuns) != 1 || rep.ResumableTaskRuns[0] != snap.TaskRunID {
			t.Fatalf("expected resumable TaskRun %s, got %+v", snap.TaskRunID, rep)
		}
		e, _ := h.wsReg.Get("ws-r2")
		if e.TaskRunID != snap.TaskRunID || e.SnapshotDigest != snap.SnapshotDigest {
			t.Fatalf("backfill mismatch: %+v", e)
		}
	})

	t.Run("row3_tombstoned_entry_with_bound_never_resurrects_converges_abandoned", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-r3"); err != nil {
			t.Fatal(err)
		}
		if err := h.wsReg.Put(wsregistry.Entry{WSID: "ws-r3", Provider: "claude", CreatedAt: "2026-08-28T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		if err := h.wsReg.Remove("ws-r3", "user_removed"); err != nil {
			t.Fatal(err)
		}
		rep, err := h.svc.StartupRepair()
		if err != nil {
			t.Fatalf("StartupRepair: %v", err)
		}
		if len(rep.AbandonedTombstoned) != 1 || rep.AbandonedTombstoned[0] != snap.TaskRunID {
			t.Fatalf("expected row 3 abandoned, got %+v", rep)
		}
		if len(rep.Corruptions) == 0 {
			t.Fatal("expected corruption audit for row 3")
		}
		entry, _ := h.svc.Lookup(snap.TaskRunID)
		if entry.State != StateAbandoned {
			t.Fatalf("want StateAbandoned, got %s", entry.State)
		}
	})

	t.Run("row4_abandoned_with_untombstoned_entry_redrives_removal", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-r4"); err != nil {
			t.Fatal(err)
		}
		if err := h.wsReg.Put(wsregistry.Entry{WSID: "ws-r4", Provider: "claude", CreatedAt: "2026-08-28T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.CommitEntryBinding(snap.TaskRunID); err != nil {
			t.Fatal(err)
		}
		h.liveWSIDs["ws-r4"] = true
		if err := h.svc.AbandonOnRemove("ws-r4", "user_removed"); err != nil {
			t.Fatal(err)
		}
		// Crash occurred before tombstone_persist!
		rep, err := h.svc.StartupRepair()
		if err != nil {
			t.Fatalf("StartupRepair row 4: %v", err)
		}
		if len(rep.RedrivenRemovals) != 1 || rep.RedrivenRemovals[0] != "ws-r4" {
			t.Fatalf("expected row 4 re-driven removal, got %+v", rep)
		}
		e, _ := h.wsReg.Get("ws-r4")
		if e.RemovedAt == "" {
			t.Fatal("expected ws-r4 to be tombstoned after row 4 repair")
		}
	})

	t.Run("row5_gate3_approved_without_taskrun_completed_appends_completed", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-r5"); err != nil {
			t.Fatal(err)
		}
		// Submit & approve Gate 3 without calling CompleteTaskRun (simulating crash between CommitDecision and taskrun_completed).
		g3ID := submitAndApproveGate3(t, h, snap)

		rep, err := h.svc.StartupRepair()
		if err != nil {
			t.Fatalf("StartupRepair row 5: %v", err)
		}
		if len(rep.CompletedAppended) != 1 || rep.CompletedAppended[0] != snap.TaskRunID {
			t.Fatalf("expected row 5 completed append, got %+v", rep)
		}
		entry, _ := h.svc.Lookup(snap.TaskRunID)
		if entry.State != StateCompleted || entry.Gate3ApprovalID != g3ID {
			t.Fatalf("want StateCompleted with Gate3ApprovalID=%s, got %+v", g3ID, entry)
		}
	})

	t.Run("row6_entry_bound_without_journal_bound_clears_entry_and_audits", func(t *testing.T) {
		h := newTaskRunHarness(t)
		if err := h.wsReg.Put(wsregistry.Entry{
			WSID:           "ws-r6",
			Provider:       "claude",
			CreatedAt:      "2026-08-28T00:00:00Z",
			TaskRunID:      "01ARZ3NDEKTSV4RRFFQ69G5FAV",
			SnapshotDigest: "sha256:" + strings.Repeat("a", 64),
		}); err != nil {
			t.Fatal(err)
		}
		rep, err := h.svc.StartupRepair()
		if err != nil {
			t.Fatalf("StartupRepair row 6: %v", err)
		}
		if len(rep.ClearedEntryWSIDs) != 1 || rep.ClearedEntryWSIDs[0] != "ws-r6" {
			t.Fatalf("expected row 6 clear, got %+v", rep)
		}
		if len(rep.Corruptions) == 0 {
			t.Fatal("expected corruption audit for row 6")
		}
		e, _ := h.wsReg.Get("ws-r6")
		if e.TaskRunID != "" || e.SnapshotDigest != "" {
			t.Fatalf("expected cleared binding fields, got %+v", e)
		}
	})

	t.Run("row7_snapshot_digest_mismatch_fails_loud_and_refuses_resume", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-r7"); err != nil {
			t.Fatal(err)
		}
		if err := h.wsReg.Put(wsregistry.Entry{
			WSID:           "ws-r7",
			Provider:       "claude",
			CreatedAt:      "2026-08-28T00:00:00Z",
			TaskRunID:      snap.TaskRunID,
			SnapshotDigest: "sha256:" + strings.Repeat("f", 64),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.StartupRepair(); !errors.Is(err, ErrSnapshotDigestMismatch) {
			t.Fatalf("expected ErrSnapshotDigestMismatch in StartupRepair, got %v", err)
		}
		if _, err := h.svc.ValidateResume("ws-r7"); !errors.Is(err, ErrSnapshotDigestMismatch) {
			t.Fatalf("ValidateResume must refuse on snapshot_digest mismatch, got %v", err)
		}
	})

	t.Run("pending_completed_blocks_stale_and_clears_when_gate3_absent", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-pc"); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.MarkPendingCompleted(snap.TaskRunID); err != nil {
			t.Fatal(err)
		}

		// Even if upstream becomes dirty while pending-completed is active, DetectAndFreezeStale MUST NOT append taskrun_stale.
		mustWriteFile(t, h.root, "plan/permissions/T1.yaml", "permission_schema: 1\nallow:\n  - Bash(echo changed)\n")
		// Call DetectAndFreezeStale directly: pending-completed blocks it.
		res, err := h.svc.DetectAndFreezeStale()
		if err != nil || len(res) != 0 {
			t.Fatalf("pending-completed must block STALE transition, got res=%+v err=%v", res, err)
		}

		// Reopen/repair when gate3 approved record is confirmed ABSENT -> clears pending-completed flag (shape (c)).
		// Restore clean permission file first so DetectAndFreezeStale doesn't freeze after flag clears.
		mustWriteFile(t, h.root, "plan/permissions/T1.yaml", "permission_schema: 1\nallow:\n  - Read\n  - Bash(sh tests/run_test.sh)\nask:\n  - Bash(touch *)\ndeny:\n  - Read(.env)\n")
		rep, err := h.svc.RuntimeRepair()
		if err != nil {
			t.Fatalf("RuntimeRepair: %v", err)
		}
		if len(rep.ClearedPendingFlags) != 1 || rep.ClearedPendingFlags[0] != snap.TaskRunID {
			t.Fatalf("expected pending-completed flag cleared (shape c), got %+v", rep)
		}
		if h.svc.IsPendingCompleted(snap.TaskRunID) {
			t.Fatal("pending-completed should be cleared")
		}
	})
}

func TestGate3ApprovedReconcileBindingsWithTaskRunCheckNoDeadlock(t *testing.T) {
	h := newTaskRunHarness(t)
	snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-g3"); err != nil {
		t.Fatal(err)
	}
	g3ID := submitAndApproveGate3(t, h, snap)

	// Mark TaskRun stale locally (simulate missing commit), then run ListDetectOnly
	// and List on gateSvc (which calls Gate3Policy.ReconcileBindings -> OnTaskRunStale -> CheckTaskRunStale).
	h.svc.git = missingCommitGitRunner{inner: h.git, missingOID: snap.ImplementationBaseCommit}
	if _, err := h.svc.DetectAndFreezeStale(); err != nil {
		t.Fatal(err)
	}

	entries, err := h.gateSvc.ListDetectOnly()
	if err != nil {
		t.Fatalf("ListDetectOnly with Gate3 OnTaskRunStale: %v", err)
	}
	var g3State gate.State
	for _, e := range entries {
		if e.ApprovalID == g3ID {
			g3State = e.State
		}
	}
	if g3State != gate.Stale {
		t.Fatalf("expected approved gate3 %s to be Stale when linked TaskRun is STALE, got %s", g3ID, g3State)
	}

	// Also verify List() (which holds gate.Service.mu and calls ReconcileBindings) does not deadlock.
	entries2, err := h.gateSvc.List()
	if err != nil {
		t.Fatalf("List with Gate3 OnTaskRunStale: %v", err)
	}
	for _, e := range entries2 {
		if e.ApprovalID == g3ID && e.State != gate.Stale {
			t.Fatalf("expected durable Stale for gate3 %s, got %s", g3ID, e.State)
		}
	}
}

func submitAndApproveGate3(t *testing.T, h *taskrunHarness, snap Snapshot) string {
	t.Helper()
	// Create a dedicated Service sharing h.gateJournal with an all-pass Gate3Policy
	// to append a real gate3 approved record without modifying gateSvc's unexported reg.
	d := "sha256:" + strings.Repeat("ab", 32)
	oid := "git:sha1:" + snap.ImplementationBaseCommit
	passReg := gate.Registry{
		"gate3_promotion": passGate3Policy(snap),
	}
	tmpSvc := gate.NewService(h.gateJournal, passReg, h.svc.ulid, h.svc.now, noopEmitter{})
	id, err := tmpSvc.Submit("gate3_promotion", "taskrun:"+snap.TaskRunID, []gate.Binding{
		{Kind: "task_run", Ref: "taskrun:" + snap.TaskRunID, Digest: snap.SnapshotDigest},
		{Kind: "promotion_head", Ref: oid, Digest: oid},
		{Kind: "main_base", Ref: oid, Digest: oid},
		{Kind: "oracle_surface", Digest: snap.OracleSurfaceDigest},
		{Kind: "required_check_manifest", Digest: d},
		{Kind: "review_evidence_provenance", Digest: d},
	})
	if err != nil {
		t.Fatalf("submit gate3: %v", err)
	}
	if err := tmpSvc.Decide(id, "approved", "", gate.Approver{ID: "u1", Method: "test"}, gate.DecisionInput{}); err != nil {
		t.Fatalf("decide gate3: %v", err)
	}
	return id
}

type stubGate3Policy struct{}

func (stubGate3Policy) ValidateRequest(req gate.GateRequest) error { return nil }
func (stubGate3Policy) BuildDecision(req gate.GateRequest, decision string, input gate.DecisionInput) (*gate.Metadata, error) {
	return nil, nil
}
func (stubGate3Policy) SupersessionKey(g, s string) string { return g + "|" + s }
func (stubGate3Policy) ReconcileBindings(rec gate.ApprovalRecord) ([]gate.StaleCause, error) {
	return nil, nil
}

func passGate3Policy(snap Snapshot) gate.GatePolicy {
	_ = snap
	return stubGate3Policy{}
}

func TestCompletedDominancePersistenceAndReopenRegression(t *testing.T) {
	t.Run("runtime_repair_persists_pending_completed_when_stale_preceded_gate3", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-dom-repair"); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.j.AppendStale(snap.TaskRunID, "race stale", CauseOwnerTaskRunLocal, h.svc.now()); err != nil {
			t.Fatal(err)
		}
		g3ID := submitAndApproveGate3(t, h, snap)
		h.svc.setPendingCompleted(snap.TaskRunID)

		rep, err := h.svc.RuntimeRepair()
		if err != nil {
			t.Fatalf("RuntimeRepair must converge pending-completed over prior taskrun_stale when Gate 3 is approved (B5 §3.4): %v", err)
		}
		if len(rep.CompletedAppended) != 1 || rep.CompletedAppended[0] != snap.TaskRunID {
			t.Fatalf("expected CompletedAppended=%s, got %+v", snap.TaskRunID, rep)
		}
		entry, err := h.svc.Lookup(snap.TaskRunID)
		if err != nil || entry.State != StateCompleted || entry.Gate3ApprovalID != g3ID {
			t.Fatalf("expected StateCompleted with Gate3ApprovalID=%s, got %+v err=%v", g3ID, entry, err)
		}
	})

	t.Run("open_journal_allows_completed_after_stale_under_dominance", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "taskruns.jsonl")
		j, err := OpenJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := BuildSnapshot(samplePayload())
		if err != nil {
			t.Fatal(err)
		}
		if err := j.AppendCreated(snap, "2026-08-28T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
		if err := j.AppendBound(snap.TaskRunID, "ws-dom-open", "2026-08-28T00:00:01Z"); err != nil {
			t.Fatal(err)
		}
		if err := j.AppendStale(snap.TaskRunID, "late race", CauseOwnerTaskRunLocal, "2026-08-28T00:00:02Z"); err != nil {
			t.Fatal(err)
		}
		_ = j.Close()

		completedLine := `{"_type":"taskrun_completed","schema_version":1,"task_run_id":"` + snap.TaskRunID + `","at":"2026-08-28T00:00:03Z","gate3_approval_id":"G3_1"}` + "\n"
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(completedLine); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()

		j2, err := OpenJournal(path)
		if err != nil {
			t.Fatalf("OpenJournal must not fail with ErrCorruptJournal when taskrun_completed follows taskrun_stale (B5 §3.4 dominance): %v", err)
		}
		defer j2.Close()

		entries, _, err := Project(j2.Ops(), map[string]string{snap.TaskRunID: "G3_1"})
		if err != nil || len(entries) != 1 || entries[0].State != StateCompleted {
			t.Fatalf("expected StateCompleted after reopen, got entries=%+v err=%v", entries, err)
		}
	})

	t.Run("startup_repair_row5_persists_completed_when_stale_preceded_gate3_without_pending_flag", func(t *testing.T) {
		h := newTaskRunHarness(t)
		snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-dom-row5"); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.j.AppendStale(snap.TaskRunID, "stale before gate3", CauseOwnerTaskRunLocal, h.svc.now()); err != nil {
			t.Fatal(err)
		}
		g3ID := submitAndApproveGate3(t, h, snap)

		// Do NOT set pendingCompleted (simulating process restart before StartupRepair).
		rep, err := h.svc.StartupRepair()
		if err != nil {
			t.Fatalf("StartupRepair Row 5 dominance failed: %v", err)
		}
		if len(rep.CompletedAppended) != 1 || rep.CompletedAppended[0] != snap.TaskRunID {
			t.Fatalf("expected CompletedAppended=%s, got %+v", snap.TaskRunID, rep)
		}
		entry, err := h.svc.Lookup(snap.TaskRunID)
		if err != nil || entry.State != StateCompleted || entry.Gate3ApprovalID != g3ID {
			t.Fatalf("expected StateCompleted with Gate3ApprovalID=%s, got %+v err=%v", g3ID, entry, err)
		}
	})

	t.Run("rejects_completed_without_gate3_id_or_after_created_aborted_completed", func(t *testing.T) {
		snap, err := BuildSnapshot(samplePayload())
		if err != nil {
			t.Fatal(err)
		}
		base := []JournalOp{
			{Type: OpCreated, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t1", Snapshot: &snap},
		}
		// Created -> Completed rejected
		if _, _, err := Project(append(append([]JournalOp{}, base...), JournalOp{
			Type: OpCompleted, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t2", Gate3ApprovalID: "G3_1",
		}), nil); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("expected ErrInvalidTransition after created, got %v", err)
		}
		// Aborted -> Completed rejected
		aborted := append(append([]JournalOp{}, base...), JournalOp{
			Type: OpAborted, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t2", Reason: "abort",
		}, JournalOp{
			Type: OpCompleted, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t3", Gate3ApprovalID: "G3_1",
		})
		if _, _, err := Project(aborted, nil); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("expected ErrInvalidTransition after aborted, got %v", err)
		}
		// Stale -> Completed with empty Gate3ApprovalID and nil gate3Approved rejected
		staleEmpty := append(append([]JournalOp{}, base...),
			JournalOp{Type: OpBound, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t2", WSID: "ws-1"},
			JournalOp{Type: OpStale, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t3", Cause: "c", CauseOwner: CauseOwnerTaskRunLocal},
			JournalOp{Type: OpCompleted, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t4", Gate3ApprovalID: ""},
		)
		if _, _, err := Project(staleEmpty, nil); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("expected ErrInvalidTransition for empty Gate3ApprovalID after stale, got %v", err)
		}
		// Completed -> Completed rejected
		dupComp := append(append([]JournalOp{}, base...),
			JournalOp{Type: OpBound, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t2", WSID: "ws-1"},
			JournalOp{Type: OpCompleted, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t3", Gate3ApprovalID: "G3_1"},
			JournalOp{Type: OpCompleted, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t4", Gate3ApprovalID: "G3_2"},
		)
		if _, _, err := Project(dupComp, nil); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("expected ErrInvalidTransition for duplicate completed, got %v", err)
		}
	})
}

type threadSafeMissingCommitGitRunner struct {
	inner      GitRunner
	mu         sync.RWMutex
	missingIDs map[string]bool
}

func (m *threadSafeMissingCommitGitRunner) markMissing(oid string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.missingIDs[oid] = true
}

func (m *threadSafeMissingCommitGitRunner) Git(args ...string) ([]byte, error) {
	if len(args) >= 4 && args[0] == "rev-parse" {
		m.mu.RLock()
		for oid := range m.missingIDs {
			if strings.HasPrefix(args[3], oid) {
				m.mu.RUnlock()
				return nil, fakeExitCodeErr{code: 1}
			}
		}
		m.mu.RUnlock()
	}
	return m.inner.Git(args...)
}

func TestConcurrentStateReadsAndWorkflowWritesRace(t *testing.T) {
	h := newTaskRunHarness(t)
	gitRunner := &threadSafeMissingCommitGitRunner{
		inner:      h.git,
		missingIDs: map[string]bool{},
	}
	var cbMu sync.Mutex
	frozen := map[string]bool{}
	live := map[string]bool{}
	svc, err := NewService(ServiceDeps{
		Journal:  h.trJournal,
		Gates:    h.gateSvc,
		Evidence: testEvidenceAdapter{j: h.evJournal, casDir: h.casDir},
		Loader:   h.loader,
		Git:      gitRunner,
		Registry: NewWSRegistryAdapter(h.wsReg),
		ULID:     h.svc.ulid,
		Now:      h.svc.now,
		FreezeSession: func(wsid, reason string) error {
			cbMu.Lock()
			frozen[wsid] = true
			cbMu.Unlock()
			return nil
		},
		IsLiveSession: func(wsid string) bool {
			cbMu.Lock()
			defer cbMu.Unlock()
			return live[wsid]
		},
		Audit: h.svc.audit,
	})
	if err != nil {
		t.Fatal(err)
	}

	const pairs = 4
	compSnaps := make([]Snapshot, pairs)
	staleSnaps := make([]Snapshot, pairs)
	for i := 0; i < pairs; i++ {
		if i > 0 {
			// Give each stale TaskRun a distinct ImplementationBaseCommit via an empty commit
			// so marking one stale does not affect others.
			mustGit(t, h.root, "commit", "--allow-empty", "-q", "-m", fmt.Sprintf("empty-%d", i))
		}
		cs, err := svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		wsComp := fmt.Sprintf("ws-race-comp-%d", i)
		if _, err := svc.BindTaskRun(cs.TaskRunID, wsComp); err != nil {
			t.Fatal(err)
		}
		compSnaps[i] = cs

		mustGit(t, h.root, "commit", "--allow-empty", "-q", "-m", fmt.Sprintf("empty-stale-%d", i))
		ss, err := svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		wsStale := fmt.Sprintf("ws-race-stale-%d", i)
		if _, err := svc.BindTaskRun(ss.TaskRunID, wsStale); err != nil {
			t.Fatal(err)
		}
		cbMu.Lock()
		live[wsComp] = true
		live[wsStale] = true
		cbMu.Unlock()
		staleSnaps[i] = ss
	}

	stop := make(chan struct{})
	var readersWG sync.WaitGroup
	for r := 0; r < 6; r++ {
		readersWG.Add(1)
		go func() {
			defer readersWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for i := 0; i < pairs; i++ {
					_ = svc.IsLatched(compSnaps[i].TaskRunID)
					_ = svc.IsPendingCompleted(compSnaps[i].TaskRunID)
					_ = svc.IsLatched(staleSnaps[i].TaskRunID)
					_ = svc.IsPendingCompleted(staleSnaps[i].TaskRunID)
					_, _, _ = svc.CheckTaskRunStale(compSnaps[i].TaskRunID, compSnaps[i].SnapshotDigest)
					_, _, _ = svc.CheckTaskRunStale(staleSnaps[i].TaskRunID, staleSnaps[i].SnapshotDigest)
				}
			}
		}()
	}

	// Writer loop simulating workflowMu-serialized lifecycle transitions concurrently with readers.
	for i := 0; i < pairs; i++ {
		if err := svc.MarkPendingCompleted(compSnaps[i].TaskRunID); err != nil {
			close(stop)
			readersWG.Wait()
			t.Fatalf("MarkPendingCompleted(%d): %v", i, err)
		}
		gitRunner.markMissing(staleSnaps[i].ImplementationBaseCommit)
		if _, err := svc.DetectAndFreezeStale(); err != nil {
			close(stop)
			readersWG.Wait()
			t.Fatalf("DetectAndFreezeStale(%d): %v", i, err)
		}
		if err := svc.CompleteTaskRun(compSnaps[i].TaskRunID, fmt.Sprintf("G3_RACE_%d", i)); err != nil {
			close(stop)
			readersWG.Wait()
			t.Fatalf("CompleteTaskRun(%d): %v", i, err)
		}
		if _, err := svc.RuntimeRepair(); err != nil {
			close(stop)
			readersWG.Wait()
			t.Fatalf("RuntimeRepair(%d): %v", i, err)
		}
	}

	close(stop)
	readersWG.Wait()

	for i := 0; i < pairs; i++ {
		if !svc.IsLatched(staleSnaps[i].TaskRunID) {
			t.Fatalf("expected staleSnap[%d] to be latched", i)
		}
		if svc.IsPendingCompleted(compSnaps[i].TaskRunID) {
			t.Fatalf("expected compSnap[%d] pendingCompleted to be cleared", i)
		}
	}
}
