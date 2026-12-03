package taskrun

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestJournalStateMachineAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "taskrun.jsonl")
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
	// Duplicate created rejected.
	if err := j.AppendCreated(snap, "2026-08-28T00:00:01Z"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition for duplicate created, got %v", err)
	}
	// Terminal op from created (stale/completed/abandoned) rejected.
	if err := j.AppendStale(snap.TaskRunID, "stale", CauseOwnerTaskRunLocal, "2026-08-28T00:00:01Z"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition for stale before bound, got %v", err)
	}
	if err := j.AppendBound(snap.TaskRunID, "ws-1", "2026-08-28T00:00:02Z"); err != nil {
		t.Fatal(err)
	}
	// Aborted after bound is illegal (B5 §3.4: aborted only from created).
	if err := j.AppendAborted(snap.TaskRunID, "late", "2026-08-28T00:00:03Z"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition for aborted after bound, got %v", err)
	}
	// Binding second TaskRun to same ws-1 is rejected (1:1 cardinality).
	p2 := samplePayload()
	p2.TaskRunID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	snap2, _ := BuildSnapshot(p2)
	if err := j.AppendCreated(snap2, "2026-08-28T00:00:04Z"); err != nil {
		t.Fatal(err)
	}
	if err := j.AppendBound(snap2.TaskRunID, "ws-1", "2026-08-28T00:00:05Z"); !errors.Is(err, ErrAlreadyBound) {
		t.Fatalf("expected ErrAlreadyBound for duplicate wsid, got %v", err)
	}

	if err := j.AppendCompleted(snap.TaskRunID, "G3_1", "2026-08-28T00:00:06Z"); err != nil {
		t.Fatal(err)
	}
	if err := j.AppendAborted(snap2.TaskRunID, "resource alloc failed", "2026-08-28T00:00:07Z"); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen and verify replay.
	j2, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j2.Close()

	entries, audits, err := Project(j2.Ops(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 0 || len(entries) != 2 {
		t.Fatalf("unexpected projection: entries=%d audits=%+v", len(entries), audits)
	}
	if entries[0].State != StateCompleted || entries[0].WSID != "ws-1" || entries[0].Gate3ApprovalID != "G3_1" {
		t.Fatalf("unexpected entry[0]: %+v", entries[0])
	}
	if entries[1].State != StateAborted || entries[1].TerminalReason != "resource alloc failed" {
		t.Fatalf("unexpected entry[1]: %+v", entries[1])
	}
}

func TestOpenJournalRejectsCorruption(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{name: "unknown_op", line: `{"_type":"taskrun_bogus","schema_version":1,"task_run_id":"01ARZ3NDEKTSV4RRFFQ69G5FAV","at":"2026-08-28T00:00:00Z"}`},
		{name: "unknown_field", line: `{"_type":"taskrun_aborted","schema_version":1,"task_run_id":"01ARZ3NDEKTSV4RRFFQ69G5FAV","at":"2026-08-28T00:00:00Z","extra":true}`},
		{name: "bad_schema_version", line: `{"_type":"taskrun_aborted","schema_version":2,"task_run_id":"01ARZ3NDEKTSV4RRFFQ69G5FAV","at":"2026-08-28T00:00:00Z"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "taskrun.jsonl")
			if err := os.WriteFile(path, []byte(tc.line+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenJournal(path); !errors.Is(err, ErrCorruptJournal) {
				t.Fatalf("expected ErrCorruptJournal, got %v", err)
			}
		})
	}
}

func TestProjectCompletedDominance(t *testing.T) {
	snap, err := BuildSnapshot(samplePayload())
	if err != nil {
		t.Fatal(err)
	}
	ops := []JournalOp{
		{Type: OpCreated, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t1", Snapshot: &snap},
		{Type: OpBound, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t2", WSID: "ws-1"},
		{Type: OpStale, SchemaVersion: 1, TaskRunID: snap.TaskRunID, At: "t3", Cause: "late race", CauseOwner: CauseOwnerTaskRunLocal},
	}
	// Gate 3 approved record dominates stale -> projected StateCompleted + audit.
	entries, audits, err := Project(ops, map[string]string{snap.TaskRunID: "G3_APPROVED"})
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].State != StateCompleted || entries[0].Gate3ApprovalID != "G3_APPROVED" {
		t.Fatalf("expected StateCompleted dominance, got %+v", entries[0])
	}
	if len(audits) != 1 {
		t.Fatalf("expected 1 corruption audit on conflicting terminal op, got %+v", audits)
	}
}
