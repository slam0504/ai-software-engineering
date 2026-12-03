package taskrun

import (
	"strings"
	"testing"

	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/spec"
)

func TestLoadApprovedContextReadsCommittedTreeIgnoresWorktree(t *testing.T) {
	h := newTaskRunHarness(t)

	snap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("BeginCreateTaskRun: %v", err)
	}
	if _, err := h.svc.BindTaskRun(snap.TaskRunID, "ws-ctx"); err != nil {
		t.Fatalf("BindTaskRun: %v", err)
	}

	// Load approved context while worktree is clean -> SettingsJSON reflects
	// committed permission_schema: 1 at gate2 base_commit.
	ctx, err := h.svc.LoadApprovedContext(snap.TaskRunID)
	if err != nil {
		t.Fatalf("LoadApprovedContext: %v", err)
	}
	wantJSON := `{"permissions":{"defaultMode":"default","allow":["Bash(sh tests/run_test.sh)","Read"],"ask":["Bash(touch *)"],"deny":["Read(.env)"]}}`
	if ctx.SettingsJSON != wantJSON {
		t.Fatalf("SettingsJSON mismatch:\ngot:  %s\nwant: %s", ctx.SettingsJSON, wantJSON)
	}
	if ctx.PlanCommit != h.planCommit {
		t.Fatalf("PlanCommit got %s, want %s", ctx.PlanCommit, h.planCommit)
	}

	// Modify worktree permission & plan files WITHOUT committing; LoadApprovedContext
	// MUST ignore worktree edits and still load committed gate2 base_commit tree.
	mustWriteFile(t, h.root, "plan/permissions/T1.yaml", "permission_schema: 1\nallow:\n  - Bash(rm -rf /)\n")
	mustWriteFile(t, h.root, "plan/risk-policy.yaml", "version: 1\ndefault_tier: low\nrules: []\n")

	ctx2, err := h.svc.LoadApprovedContext(snap.TaskRunID)
	if err != nil {
		t.Fatalf("LoadApprovedContext with dirty worktree: %v", err)
	}
	if ctx2.SettingsJSON != wantJSON {
		t.Fatalf("LoadApprovedContext leaked worktree edits into SettingsJSON: %s", ctx2.SettingsJSON)
	}
}

func TestLoadApprovedContextFailsClosedOnBadPermissionSchemaInCommitTree(t *testing.T) {
	h := newTaskRunHarness(t)

	validSnap, err := h.svc.BeginCreateTaskRun(CreateSpec{PlanID: "P1", TaskID: "T1"})
	if err != nil {
		t.Fatalf("BeginCreateTaskRun: %v", err)
	}

	// Commit a broken permission file (missing permission_schema: 1) on top of
	// planCommit (preserving Gate 2's plan-only lineage from analysis_base_commit)
	// and approve a Gate 2 pointing at that commit tree and permission digest.
	mustGit(t, h.root, "checkout", "-q", h.planCommit)
	badPermRaw := "allow:\n  - Read\n"
	mustWriteFile(t, h.root, "plan/permissions/T1.yaml", badPermRaw)
	mustGit(t, h.root, "add", "-A")
	mustGit(t, h.root, "commit", "-q", "-m", "bad perm schema")
	badPlanCommit := mustGit(t, h.root, "rev-parse", "HEAD")

	badPlanDigest, err := spec.BuildCurrentManifestScoped(spec.NewGitRepo(h.root, spec.PlanScope), spec.PlanScope)
	if err != nil {
		t.Fatalf("BuildCurrentManifestScoped(plan): %v", err)
	}
	badPermDigest, err := permissionManifestScope.ManifestDigest([]spec.FileEntry{
		{Path: "plan/permissions/T1.yaml", SHA256: spec.HashBytes([]byte(badPermRaw))},
	})
	if err != nil {
		t.Fatalf("ManifestDigest: %v", err)
	}

	oldG2Rec, _, err := h.gateSvc.Lookup(h.gate2ID)
	if err != nil {
		t.Fatalf("Lookup old gate2: %v", err)
	}
	bindings := make([]gate.Binding, len(oldG2Rec.Bindings))
	copy(bindings, oldG2Rec.Bindings)
	for i := range bindings {
		switch bindings[i].Kind {
		case "base_commit":
			bindings[i].Digest = "git:sha1:" + badPlanCommit
		case "plan":
			bindings[i].Digest = badPlanDigest
		case "permission_manifest":
			bindings[i].Digest = badPermDigest
		}
	}
	badG2ID, err := h.gateSvc.Submit("gate2", "plan:P1", bindings)
	if err != nil {
		t.Fatalf("Submit bad gate2: %v", err)
	}
	if err := h.gateSvc.Decide(badG2ID, "approved", "", gate.Approver{ID: "u1", Method: "test"}, gate.DecisionInput{
		RiskSelections: []gate.RiskSelection{{TaskID: "T1", SelectedRiskTier: "medium"}},
	}); err != nil {
		t.Fatalf("Decide bad gate2: %v", err)
	}
	badG2Rec, _, err := h.gateSvc.Lookup(badG2ID)
	if err != nil {
		t.Fatalf("Lookup bad gate2: %v", err)
	}
	badG2Digest, err := gate.RecordDigest(*badG2Rec)
	if err != nil {
		t.Fatalf("RecordDigest bad gate2: %v", err)
	}

	payload := validSnap.TaskRunPayloadV1
	payload.Gate2Approval = ApprovalRef{ApprovalID: badG2ID, RecordDigest: badG2Digest}
	payload.PermissionManifestDigest = badPermDigest
	badSnap, err := BuildSnapshot(payload)
	if err != nil {
		t.Fatalf("BuildSnapshot: %v", err)
	}

	// LoadApprovedContext MUST verify all manifests, then fail closed on the invalid permission_schema.
	if _, err := LoadApprovedContext(badSnap, h.gateSvc, h.loader, h.git); err == nil || !strings.Contains(err.Error(), "permission_schema") {
		t.Fatalf("expected LoadApprovedContext to fail closed on bad permission_schema, got %v", err)
	}
}
