package taskrun

import (
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/plan"
	"github.com/slam0504/sdlc-workbench/internal/spec"
)

// ApprovedContext holds the commit-tree-verified artifacts injected into an
// implementation session (B5 §3.3). Zero fields come from the worktree.
type ApprovedContext struct {
	Snapshot         Snapshot
	Plan             plan.Plan
	RiskPolicy       plan.RiskPolicy
	Task             plan.Task
	PlanCommit       string
	PermissionConfig claude.PermissionConfig
	SettingsJSON     string
}

var permissionManifestScope = spec.Scope{Version: 1, Patterns: []string{"plan/permissions/**"}}

// LoadApprovedContext loads plan, risk policy, spec manifest, and task
// permissions exclusively from the gate2 base_commit commit tree (NEVER the
// worktree), recomputes every manifest digest fail-closed, and produces the
// deterministic Claude SettingsJSON (B5 §3.3).
func LoadApprovedContext(snap Snapshot, gates GateStore, loader ContextLoader, git GitRunner) (ApprovedContext, error) {
	if gates == nil || loader == nil || git == nil {
		return ApprovedContext{}, errors.New("taskrun: context load: gates, loader, and git are required")
	}
	if err := validateSnapshot(snap); err != nil {
		return ApprovedContext{}, err
	}

	gate1Rec, gate1State, err := gates.Lookup(snap.Gate1Approval.ApprovalID)
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: lookup gate1 %s: %w", snap.Gate1Approval.ApprovalID, err)
	}
	if gate1State != gate.Active || gate1Rec == nil || gate1Rec.Decision != "approved" {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: gate1 %s is not active (state=%s)", snap.Gate1Approval.ApprovalID, gate1State)
	}
	gate1Digest, err := gate.RecordDigest(*gate1Rec)
	if err != nil {
		return ApprovedContext{}, err
	}
	if gate1Digest != snap.Gate1Approval.RecordDigest {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: gate1 record digest mismatch")
	}

	gate2Rec, gate2State, err := gates.Lookup(snap.Gate2Approval.ApprovalID)
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: lookup gate2 %s: %w", snap.Gate2Approval.ApprovalID, err)
	}
	if gate2State != gate.Active || gate2Rec == nil || gate2Rec.Decision != "approved" {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: gate2 %s is not active (state=%s)", snap.Gate2Approval.ApprovalID, gate2State)
	}
	gate2Digest, err := gate.RecordDigest(*gate2Rec)
	if err != nil {
		return ApprovedContext{}, err
	}
	if gate2Digest != snap.Gate2Approval.RecordDigest {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: gate2 record digest mismatch")
	}

	planCommit := gitOIDFromBinding(bindingDigest(gate2Rec.Bindings, "base_commit", ""))
	if !reGitOID.MatchString(planCommit) {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: gate2 %s missing valid base_commit binding", snap.Gate2Approval.ApprovalID)
	}

	// Verify commit exists in git object database.
	if _, err := git.Git("rev-parse", "--verify", "--quiet", planCommit+"^{commit}"); err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: plan_commit %s missing or unreadable: %w", planCommit, err)
	}

	// Load committed plan & risk policy exclusively from gate2 base_commit tree.
	pl, pol, err := loader.LoadAt(planCommit, snap.PlanID)
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: LoadAt(%s, %s): %w", planCommit, snap.PlanID, err)
	}
	if pl.PlanID != snap.PlanID {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: plan_id mismatch %q != %q", pl.PlanID, snap.PlanID)
	}

	// Recompute spec_manifest from the same commit tree and compare against gate2 & gate1.
	specEntries, err := readScopedCommitTree(git, planCommit, spec.SpecScope)
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: read spec tree at %s: %w", planCommit, err)
	}
	specDigest, err := spec.SpecScope.ManifestDigest(specEntries)
	if err != nil {
		return ApprovedContext{}, err
	}
	gate2SpecDigest := bindingDigest(gate2Rec.Bindings, "spec_manifest", "")
	if specDigest != gate2SpecDigest {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: spec_manifest mismatch at %s (got %s, want %s)", planCommit, specDigest, gate2SpecDigest)
	}
	gate1SpecDigest := bindingDigest(gate1Rec.Bindings, "spec_manifest", "")
	if gate1SpecDigest != "" && gate1SpecDigest != gate2SpecDigest {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: gate1 spec_manifest %s != gate2 spec_manifest %s", gate1SpecDigest, gate2SpecDigest)
	}

	// Recompute plan manifest from gate2 base_commit tree.
	planEntries, err := readScopedCommitTree(git, planCommit, spec.PlanScope)
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: read plan tree at %s: %w", planCommit, err)
	}
	planDigest, err := spec.PlanScope.ManifestDigest(planEntries)
	if err != nil {
		return ApprovedContext{}, err
	}
	gate2PlanDigest := bindingDigest(gate2Rec.Bindings, "plan", "")
	if planDigest != gate2PlanDigest {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: plan manifest mismatch at %s (got %s, want %s)", planCommit, planDigest, gate2PlanDigest)
	}

	// Recompute risk_policy digest from gate2 base_commit tree.
	riskRaw, err := git.Git("show", planCommit+":plan/risk-policy.yaml")
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: read risk-policy.yaml at %s: %w", planCommit, err)
	}
	riskDigest := "sha256:" + spec.HashBytes(riskRaw)
	gate2RiskDigest := bindingDigest(gate2Rec.Bindings, "risk_policy", "")
	if riskDigest != gate2RiskDigest {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: risk_policy digest mismatch at %s (got %s, want %s)", planCommit, riskDigest, gate2RiskDigest)
	}

	// Recompute permission_manifest digest from gate2 base_commit tree and compare
	// against both gate2 record and snapshot.
	permRawMap := map[string][]byte{}
	permEntries, err := collectCommitPermissionEntries(git, planCommit, pl, permRawMap)
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: read permission files at %s: %w", planCommit, err)
	}
	permManifestDigest, err := permissionManifestScope.ManifestDigest(permEntries)
	if err != nil {
		return ApprovedContext{}, err
	}
	gate2PermDigest := bindingDigest(gate2Rec.Bindings, "permission_manifest", "")
	if permManifestDigest != gate2PermDigest {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: permission_manifest mismatch against gate2 (got %s, want %s)", permManifestDigest, gate2PermDigest)
	}
	if permManifestDigest != snap.PermissionManifestDigest {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: permission_manifest mismatch against snapshot (got %s, want %s)", permManifestDigest, snap.PermissionManifestDigest)
	}

	// Locate task and strict-decode its schema v1 permission config.
	task, ok := findPlanTask(pl, snap.TaskID)
	if !ok {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: task %q not found in plan %q", snap.TaskID, snap.PlanID)
	}
	permRaw, ok := permRawMap[task.PermissionsRef]
	if !ok {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: missing permission bytes for %q", task.PermissionsRef)
	}
	permCfg, err := claude.ParsePermissionConfig(permRaw)
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: task %q permissions_ref %q: %w", snap.TaskID, task.PermissionsRef, err)
	}
	settingsJSON, err := permCfg.SettingsJSON()
	if err != nil {
		return ApprovedContext{}, fmt.Errorf("taskrun: context load: build settings json: %w", err)
	}

	return ApprovedContext{
		Snapshot:         snap,
		Plan:             pl,
		RiskPolicy:       pol,
		Task:             task,
		PlanCommit:       planCommit,
		PermissionConfig: permCfg,
		SettingsJSON:     settingsJSON,
	}, nil
}

func readScopedCommitTree(git GitRunner, commitOID string, sc spec.Scope) ([]spec.FileEntry, error) {
	out, err := git.Git("ls-tree", "-r", "--name-only", commitOID)
	if err != nil {
		return nil, err
	}
	var entries []spec.FileEntry
	for _, p := range strings.Split(string(out), "\n") {
		p = strings.TrimSpace(p)
		if p == "" || !sc.Match(p) {
			continue
		}
		blob, err := git.Git("cat-file", "blob", commitOID+":"+p)
		if err != nil {
			return nil, err
		}
		entries = append(entries, spec.FileEntry{Path: p, SHA256: spec.HashBytes(blob)})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

func collectCommitPermissionEntries(git GitRunner, commitOID string, pl plan.Plan, rawOut map[string][]byte) ([]spec.FileEntry, error) {
	seen := map[string]bool{}
	var entries []spec.FileEntry
	for _, t := range pl.Tasks {
		ref := t.PermissionsRef
		if ref == "" {
			return nil, fmt.Errorf("task %q has empty permissions_ref", t.ID)
		}
		cleanRef := path.Clean(ref)
		if strings.HasPrefix(cleanRef, "../") || cleanRef == ".." || path.IsAbs(cleanRef) {
			return nil, fmt.Errorf("task %q has invalid permissions_ref %q", t.ID, ref)
		}
		full := "plan/" + ref
		if seen[full] {
			continue
		}
		seen[full] = true
		raw, err := git.Git("show", commitOID+":"+full)
		if err != nil {
			return nil, fmt.Errorf("permissions_ref %q: %w", ref, err)
		}
		if rawOut != nil {
			rawOut[ref] = raw
		}
		entries = append(entries, spec.FileEntry{Path: full, SHA256: spec.HashBytes(raw)})
	}
	return entries, nil
}

func findPlanTask(pl plan.Plan, taskID string) (plan.Task, bool) {
	for _, t := range pl.Tasks {
		if t.ID == taskID {
			return t, true
		}
	}
	return plan.Task{}, false
}

func bindingDigest(bs []gate.Binding, kind, role string) string {
	for _, b := range bs {
		if b.Kind == kind && b.Role == role {
			return b.Digest
		}
	}
	return ""
}

func findBinding(bs []gate.Binding, kind, role string) (gate.Binding, bool) {
	for _, b := range bs {
		if b.Kind == kind && b.Role == role {
			return b, true
		}
	}
	return gate.Binding{}, false
}

func gitOIDFromBinding(digest string) string {
	if s, ok := strings.CutPrefix(digest, "git:sha1:"); ok {
		return s
	}
	if s, ok := strings.CutPrefix(digest, "git:sha256:"); ok {
		return s
	}
	return digest
}
