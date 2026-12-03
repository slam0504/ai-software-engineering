package taskrun

import (
	"errors"
	"strings"
	"testing"

	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

func TestCreatePreconditionsAndTwoPhaseBinding(t *testing.T) {
	h := newTaskRunHarness(t)

	// An empty-diff fast-forward commit on top of test_commit is allowed (B5 §2.2(3)).
	mustGit(t, h.root, "commit", "--allow-empty", "-q", "-m", "empty ff")
	ffHead := mustGit(t, h.root, "rev-parse", "HEAD")

	// CS-A: BeginCreateTaskRun
	snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("BeginCreateTaskRun: %v", err)
	}
	if snap.ImplementationBaseCommit != ffHead || snap.TestCommit != h.testCommit {
		t.Fatalf("commits mismatch: impl=%s ffHead=%s test=%s", snap.ImplementationBaseCommit, ffHead, snap.TestCommit)
	}

	// CS-B: BindTaskRun
	const wsid = "ws-impl-1"
	if _, err := h.svc.BindTaskRun(snap.TaskRunID, wsid); err != nil {
		t.Fatalf("BindTaskRun: %v", err)
	}
	if err := h.wsReg.Put(wsregistry.Entry{WSID: wsid, Provider: "claude", CreatedAt: "2026-08-28T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.CommitEntryBinding(snap.TaskRunID); err != nil {
		t.Fatalf("CommitEntryBinding: %v", err)
	}

	regEntry, ok := h.wsReg.Get(wsid)
	if !ok || regEntry.TaskRunID != snap.TaskRunID || regEntry.SnapshotDigest != snap.SnapshotDigest {
		t.Fatalf("wsregistry binding mismatch: %+v", regEntry)
	}
}

func TestCreatePreconditionsRejectInvalidCases(t *testing.T) {
	t.Run("dirty_worktree_rejected", func(t *testing.T) {
		h := newTaskRunHarness(t)
		mustWriteFile(t, h.root, "untracked.txt", "dirty")
		if _, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"}); !errors.Is(err, ErrPreconditionFailed) {
			t.Fatalf("expected ErrPreconditionFailed for dirty worktree, got %v", err)
		}
	})

	t.Run("non_empty_tree_diff_between_test_and_head_rejected", func(t *testing.T) {
		h := newTaskRunHarness(t)
		mustWriteFile(t, h.root, "src/app.sh", "#!/bin/sh\nexit 0\n")
		mustGit(t, h.root, "add", "-A")
		mustGit(t, h.root, "commit", "-q", "-m", "unvetted code commit before taskrun")
		if _, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"}); !errors.Is(err, ErrPreconditionFailed) {
			t.Fatalf("expected ErrPreconditionFailed for non-empty tree diff, got %v", err)
		}
	})

	t.Run("test_commit_not_ancestor_rejected", func(t *testing.T) {
		h := newTaskRunHarness(t)
		// Reset HEAD back to planCommit (parent of testCommit) -> testCommit is not ancestor of HEAD.
		mustGit(t, h.root, "reset", "--hard", h.planCommit)
		if _, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"}); !errors.Is(err, ErrPreconditionFailed) {
			t.Fatalf("expected ErrPreconditionFailed when test_commit is not ancestor, got %v", err)
		}
	})

	t.Run("copied_field_disagreement_fails_loud", func(t *testing.T) {
		h := newTaskRunHarness(t)
		if _, err := h.svc.BeginCreateTaskRun(CreateSpec{
			PlanID:   "P1",
			TaskID:   "T1",
			Expected: &CopiedFields{SelectedRiskTier: "high"}, // gate2 selected medium
		}); !errors.Is(err, ErrPreconditionFailed) {
			t.Fatalf("expected ErrPreconditionFailed on copied field disagreement, got %v", err)
		}
	})

	t.Run("tca_gate2_mismatch_rejected", func(t *testing.T) {
		h := newTaskRunHarness(t)
		// Submit & approve a newer gate2 (supersedes h.gate2ID), while TCA still binds h.gate2ID!
		if err := h.gateSvc.Decide(
			mustSubmitGate2(t, h), "approved", "",
			gate.Approver{ID: "u1", Method: "test"},
			gate.DecisionInput{RiskSelections: []gate.RiskSelection{{TaskID: "T1", SelectedRiskTier: "medium"}}},
		); err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"}); !errors.Is(err, ErrPreconditionFailed) {
			t.Fatalf("expected ErrPreconditionFailed when TCA becomes stale/mismatched with new gate2, got %v", err)
		}
	})

	t.Run("git_error_fails_closed_not_precondition_false", func(t *testing.T) {
		h := newTaskRunHarness(t)
		brokenGit := failingGitRunner{err: errors.New("git binary crashed (exit 128)")}
		svcBroken, err := NewService(ServiceDeps{
			Journal:  h.trJournal,
			Gates:    h.gateSvc,
			Evidence: testEvidenceAdapter{j: h.evJournal, casDir: h.casDir},
			Loader:   h.loader,
			Git:      brokenGit,
			ULID:     h.svc.ulid,
			Now:      h.svc.now,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svcBroken.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
		if err == nil || errors.Is(err, ErrPreconditionFailed) {
			t.Fatalf("git read failure must fail closed without reporting ErrPreconditionFailed, got %v", err)
		}
	})
}

type failingGitRunner struct{ err error }

func (f failingGitRunner) Git(args ...string) ([]byte, error) { return nil, f.err }

func mustSubmitGate2(t *testing.T, h *taskrunHarness) string {
	t.Helper()
	g2Rec, _, err := h.gateSvc.Lookup(h.gate2ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := h.gateSvc.Submit("gate2", "plan:P1", g2Rec.Bindings)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestTwoPhaseCSBCurrentnessFailureAndAbort(t *testing.T) {
	h := newTaskRunHarness(t)
	snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatal(err)
	}

	// Between CS-A and CS-B, spec changes so Gate 1/2 become stale on CS-B List().
	mustWriteFile(t, h.root, "spec/features/f1.feature", "Feature: F1\n  @S1\n  Scenario: S1\n    Given changed\n")

	if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-late"); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("CS-B must reject when upstream became stale between CS-A and CS-B, got %v", err)
	}
	if err := h.svc.AbortCreatedTaskRun(snap.TaskRunID, "csb_currentness_failed"); err != nil {
		t.Fatalf("AbortCreatedTaskRun: %v", err)
	}
	entry, err := h.svc.Lookup(snap.TaskRunID)
	if err != nil || entry.State != StateAborted {
		t.Fatalf("expected aborted, got entry=%+v err=%v", entry, err)
	}
}

func TestValidateResumeAndAbandonOnRemove(t *testing.T) {
	h := newTaskRunHarness(t)
	snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatal(err)
	}
	const wsid = "ws-res"
	if _, err := h.svc.BindTaskRun(snap.TaskRunID, wsid); err != nil {
		t.Fatal(err)
	}
	// Entry exists WITHOUT binding fields yet -> ValidateResume backfills from authoritative journal.
	if err := h.wsReg.Put(wsregistry.Entry{WSID: wsid, Provider: "claude", CreatedAt: "2026-08-28T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}

	res, err := h.svc.ValidateResume(wsid)
	if err != nil {
		t.Fatalf("ValidateResume: %v", err)
	}
	if res.TaskRunID != snap.TaskRunID || !res.Backfilled {
		t.Fatalf("expected backfill for %s, got %+v", snap.TaskRunID, res)
	}
	regEntry, _ := h.wsReg.Get(wsid)
	if regEntry.TaskRunID != snap.TaskRunID || regEntry.SnapshotDigest != snap.SnapshotDigest {
		t.Fatalf("expected backfilled entry, got %+v", regEntry)
	}

	// Non-TaskRun session AbandonOnRemove is a no-op.
	if err := h.svc.AbandonOnRemove("ws-non-taskrun", "user_removed"); err != nil {
		t.Fatalf("expected no-op for non-taskrun session, got %v", err)
	}

	// Pending-completed blocks AbandonOnRemove.
	if err := h.svc.MarkPendingCompleted(snap.TaskRunID); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.AbandonOnRemove(wsid, "user_removed"); !errors.Is(err, ErrPendingCompleted) {
		t.Fatalf("expected ErrPendingCompleted, got %v", err)
	}

	// Clear pending-completed via CompleteTaskRun -> AbandonOnRemove becomes no-op (already terminal).
	if err := h.svc.CompleteTaskRun(snap.TaskRunID, "G3_OK"); err != nil {
		t.Fatal(err)
	}
	if h.svc.IsPendingCompleted(snap.TaskRunID) {
		t.Fatal("pending-completed should be cleared after CompleteTaskRun")
	}
	if err := h.svc.AbandonOnRemove(wsid, "user_removed"); err != nil {
		t.Fatalf("AbandonOnRemove on completed TaskRun should be no-op, got %v", err)
	}
	entry, _ := h.svc.Lookup(snap.TaskRunID)
	if entry.State != StateCompleted {
		t.Fatalf("state must stay completed, got %s", entry.State)
	}

	// Bound TaskRun (not pending-completed) transitions to abandoned on RemoveSession.
	snap2, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.BindTaskRun(snap2.TaskRunID, "ws-abn"); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.AbandonOnRemove("ws-abn", "user_removed"); err != nil {
		t.Fatalf("AbandonOnRemove: %v", err)
	}
	entry2, _ := h.svc.Lookup(snap2.TaskRunID)
	if entry2.State != StateAbandoned || !strings.Contains(entry2.TerminalReason, "user_removed") {
		t.Fatalf("expected abandoned, got %+v", entry2)
	}
}
