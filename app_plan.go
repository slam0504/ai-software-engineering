package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/plan"
	"github.com/slam0504/sdlc-workbench/internal/proc"
	"github.com/slam0504/sdlc-workbench/internal/spec"
)

// ---- Plan workspace（Task 12：plan/ 綁定＋Gate 2 送核；spec §7 Stage B）----
//
// PlanList／PlanRead／PlanWrite／PreviewPlanCommit／ConfirmPlanCommit 逐字鏡射
// 上方 SpecList／SpecRead／SpecWrite／PreviewSpecCommit／ConfirmSpecCommit（見
// 各自 doc comment 的設計理由，此處不重複展開），scope 換成 spec.PlanScope、
// repo 換成 a.planRepo。SubmitPlanForApproval／GateDecisionContext 是committed
// context 閉環的核心：兩者都只信任 committed（git object database）內容，絕不
// 以 worktree 目前狀態代替已核可／待核的版本。

// appGitRunner 實作 plan.GitRunner（同時也是 gatepolicy.NewGate2Policy 的
// g 參數），走裸 exec.Command(...).Output()、直接回傳未包裝的錯誤——不同於
// spec.GitRepo.git()：後者對 *exec.ExitError 用 %s 攤平成純文字錯誤，會讓
// errors.As(*exec.ExitError) 在呼叫端全部失效（task-12 brief 明確警示）。
// plan.VerifyLineage（merge-base --is-ancestor 的 exit 1 判斷）與
// gatepolicy.Gate2Policy.ReconcileBindings（rev-parse --verify 的 exit 1 vs
// exit 128 判斷）都仰賴 *exec.ExitError 留在 error chain 內，所以這裡刻意
// 不重用 spec.GitRepo 的私有 git()。
// appGitRunner：gate／plan 的 git 讀取。**帶 ctx**——這些呼叫全部發生在 binding
// 的交易內，shutdown 一 cancel procRoot 就必須跟著收斂，否則一個卡住的 git 會讓
// inflight.Wait 無限等下去（reviewer 2026-08-20）。
type appGitRunner struct {
	root string
	ctx  context.Context
}

func (r appGitRunner) Git(args ...string) ([]byte, error) {
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	out, ex, err := proc.Output(ctx, proc.Config{Binary: "git", Args: append([]string{"-C", r.root}, args...)})
	if err != nil {
		return nil, err // 保留 context.Canceled／DeadlineExceeded 的 identity
	}
	if ex.Err != nil {
		// **保留 *exec.ExitError 的鏈**：呼叫端用 errors.As 分辨「exit 1＝找不到／
		// 非祖先」與真正的執行失敗（見 TestAppGitRunnerPreservesExitErrorChain）。
		return nil, fmt.Errorf("git %v: %w", args, ex.Err)
	}
	if ex.Code != 0 {
		return nil, fmt.Errorf("git %v: exit %d: %s", args, ex.Code, strings.TrimSpace(ex.StderrTail))
	}
	return out, nil
}

// appPlanLoader 實作 gatepolicy.PlanLoader：讀 committed plan／risk policy，
// 一律經 `git show <oid>:plan/<planID>.yaml`／`git show <oid>:plan/risk-policy.yaml`
// ——絕不讀 worktree，確保 Gate 2 送核與之後任何 decide-time 重驗都綁在同一份
// 不可變的 commit 內容上（committed context 閉環）。檔名慣例：plan/<plan_id>.yaml。
type appPlanLoader struct{ git plan.GitRunner }

func (l appPlanLoader) LoadAt(commitOID, planID string) (plan.Plan, plan.RiskPolicy, error) {
	planRaw, err := l.git.Git("show", commitOID+":plan/"+planID+".yaml")
	if err != nil {
		return plan.Plan{}, plan.RiskPolicy{}, fmt.Errorf("plan: load plan %q at %s: %w", planID, commitOID, err)
	}
	pl, err := plan.Parse(planRaw)
	if err != nil {
		return plan.Plan{}, plan.RiskPolicy{}, err
	}
	riskRaw, err := l.git.Git("show", commitOID+":plan/risk-policy.yaml")
	if err != nil {
		return plan.Plan{}, plan.RiskPolicy{}, fmt.Errorf("plan: load risk policy at %s: %w", commitOID, err)
	}
	pol, err := plan.ParseRiskPolicy(riskRaw)
	if err != nil {
		return plan.Plan{}, plan.RiskPolicy{}, err
	}
	return pl, pol, nil
}

// LoadOracleAt 實作 evidence.ContextLoader：讀 committed oracle-surface 宣告，
// 同 LoadAt 一律 `git show <oid>:plan/oracle-surface.yaml`——絕不讀 worktree，
// 理由與 LoadAt 相同（committed context 閉環，見上方 doc）。
func (l appPlanLoader) LoadOracleAt(commitOID string) (evidence.OracleDecl, error) {
	raw, err := l.git.Git("show", commitOID+":plan/oracle-surface.yaml")
	if err != nil {
		return evidence.OracleDecl{}, fmt.Errorf("plan: load oracle surface at %s: %w", commitOID, err)
	}
	return evidence.ParseOracleDecl(raw)
}

// appEvidenceStore implements gatepolicy.EvidenceStore over a's evidence
// journal/CAS. Holds a reference to *App (not a value snapshot of
// a.evidenceJournal/a.evidenceCASDir) because those fields are populated by
// startupEvidence(), a function independent of ensureGate()'s lazy init —
// reading through a keeps every call bound to whatever the fields hold at
// call time. Get/Mutation each re-verify the CAS artifacts their journal
// record references (stdout/stderr for a run, the patch for a mutation)
// before returning, folding §3.9's "CAS artifact reread" into the two reads
// TCAPolicy already needs (see gatepolicy.EvidenceStore's doc comment).
type appEvidenceStore struct{ a *App }

func (s appEvidenceStore) Get(evidenceID string) (evidence.EvidenceRun, error) {
	if s.a.evidenceJournal == nil {
		return evidence.EvidenceRun{}, errors.New("evidence: not initialized")
	}
	run, err := s.a.evidenceJournal.Get(evidenceID)
	if err != nil {
		return evidence.EvidenceRun{}, err
	}
	if _, verr := evidence.OpenCAS(s.a.evidenceCASDir, run.StdoutDigest); verr != nil {
		return evidence.EvidenceRun{}, fmt.Errorf("evidence: verify stdout artifact for %s: %w", evidenceID, verr)
	}
	if _, verr := evidence.OpenCAS(s.a.evidenceCASDir, run.StderrDigest); verr != nil {
		return evidence.EvidenceRun{}, fmt.Errorf("evidence: verify stderr artifact for %s: %w", evidenceID, verr)
	}
	return run, nil
}

func (s appEvidenceStore) Mutation(mutationID string) (evidence.Mutation, error) {
	if s.a.evidenceJournal == nil {
		return evidence.Mutation{}, errors.New("evidence: not initialized")
	}
	m, err := s.a.evidenceJournal.GetMutation(mutationID)
	if err != nil {
		return evidence.Mutation{}, err
	}
	if _, verr := evidence.OpenCAS(s.a.evidenceCASDir, m.Digest); verr != nil {
		return evidence.Mutation{}, fmt.Errorf("evidence: verify mutation artifact %s: %w", mutationID, verr)
	}
	return m, nil
}

// appGateReader implements gatepolicy.GateReader by delegating to
// a.gateSvc.Lookup. A thin indirection (rather than passing a.gateSvc
// directly) because the registry that wires TCAPolicy is itself being built
// inside the same ensureGate() call that will assign a.gateSvc — by the time
// any TCAPolicy method runs (always after ensureGate() has returned),
// a.gateSvc is set.
type appGateReader struct{ a *App }

func (r appGateReader) Lookup(approvalID string) (*gate.ApprovalRecord, gate.State, error) {
	return r.a.gateSvc.Lookup(approvalID)
}

// planIDFromSubject／bindingDigest／gitOIDFromDigest mirror
// internal/gatepolicy 的同名未匯出 helper——app 層無法引用其他 package 的未
// 匯出識別字，複製這三個各 4-10 行的小函式比為單一呼叫端擴大 gatepolicy 的
// export surface 更省事（同 gitStatusPath 複製 internal/spec 私有邏輯的先例）。
func planIDFromSubject(subject string) (string, bool) {
	id, ok := strings.CutPrefix(subject, "plan:")
	if !ok || id == "" {
		return "", false
	}
	return id, true
}

func bindingDigest(bs []gate.Binding, kind string) string {
	for _, b := range bs {
		if b.Kind == kind && b.Role == "" {
			return b.Digest
		}
	}
	return ""
}

func gitOIDFromDigest(digest string) string {
	if s, ok := strings.CutPrefix(digest, "git:sha1:"); ok {
		return s
	}
	if s, ok := strings.CutPrefix(digest, "git:sha256:"); ok {
		return s
	}
	return digest
}

// activeGate1Binding 在 GateList() 的 projection 中找 active gate1 項，回傳
// 其 spec_manifest／base_commit binding digest（從 Bindings 讀，不是
// GateEntryDTO.SpecManifestDigest／BaseCommit ——那兩個欄位鏡射 v1 legacy
// GateRequest 頂層欄位，Submit() 的 v2 路徑從未填過，對 v2 送出的 gate1 請求
// 永遠是空字串；Bindings 才是 pending／active 兩種狀態下都正確的來源）。
func activeGate1Binding(entries []GateEntryDTO) (specManifest, baseCommit string, ok bool) {
	for _, e := range entries {
		if e.Gate != "gate1" || e.State != string(gate.Active) {
			continue
		}
		return bindingDigest(e.Bindings, "spec_manifest"), bindingDigest(e.Bindings, "base_commit"), true
	}
	return "", "", false
}

// activeGate2PlanCommit：RunEvidence 唯一信任的 plan_commit 來源——active
// gate2（subject="plan:"+planID）綁定的 base_commit，即 SubmitPlanForApproval
// 當下的 planHeadOID。evidence.Run 的 ContextLoader 一律以此為 rs.PlanCommit
// 讀取 committed TestContract／oracle-surface，絕不信任 caller 傳入或目前
// worktree 的 plan 內容（鏡射 GateDecisionContext 的 committed context 閉環）。
func activeGate2PlanCommit(entries []GateEntryDTO, planID string) (planCommit string, ok bool) {
	subject := "plan:" + planID
	for _, e := range entries {
		if e.Gate != "gate2" || e.State != string(gate.Active) || e.Subject != subject {
			continue
		}
		return gitOIDFromDigest(bindingDigest(e.Bindings, "base_commit")), true
	}
	return "", false
}

// activeGate2ApprovalID：SubmitTestContract 唯一信任的 gate2_approval 來源
// ——active gate2（subject="plan:"+planID）的 approval_id，用來反查完整
// ApprovalRecord（RecordDigest 需要全部欄位，GateEntryDTO 不夠）。
func activeGate2ApprovalID(entries []GateEntryDTO, planID string) (approvalID string, ok bool) {
	subject := "plan:" + planID
	for _, e := range entries {
		if e.Gate != "gate2" || e.State != string(gate.Active) || e.Subject != subject {
			continue
		}
		return e.ApprovalID, true
	}
	return "", false
}

// worktreePlanDoc 在 worktree 的 plan/ 底下找「唯一」一份可解析為 plan.Plan
// 的 plan/*.yaml（直接子層，不遞迴進 permissions/）——risk-policy.yaml／
// 未來的 oracle-surface.yaml 等其他 plan/ scope 內的 YAML 因 schema 不同
// （plan.Parse 的 KnownFields(true) 會擋掉未知欄位）自然被排除，不需要另外
// 硬編排除檔名。零份或多於一份視為無法判定，fail loud——M3a 假設一個
// workspace 同時只有一份 active plan 草稿（多 plan／多 session 屬 M3b）。
func worktreePlanDoc(root string) (relPath string, doc plan.Plan, err error) {
	matches, err := filepath.Glob(filepath.Join(root, "plan", "*.yaml"))
	if err != nil {
		return "", plan.Plan{}, err
	}
	var found []string
	var docs []plan.Plan
	for _, m := range matches {
		raw, rerr := os.ReadFile(m)
		if rerr != nil {
			continue
		}
		p, perr := plan.Parse(raw)
		if perr != nil || p.PlanID == "" {
			continue
		}
		found = append(found, m)
		docs = append(docs, p)
	}
	switch len(found) {
	case 0:
		return "", plan.Plan{}, errors.New("plan: no plan document found under plan/ (expected exactly one plan/<plan_id>.yaml)")
	case 1:
		rel, rerr := filepath.Rel(root, found[0])
		if rerr != nil {
			return "", plan.Plan{}, rerr
		}
		return filepath.ToSlash(rel), docs[0], nil
	default:
		return "", plan.Plan{}, fmt.Errorf("plan: ambiguous plan documents under plan/: %v", found)
	}
}

// worktreeRiskPolicyDigest reads plan/risk-policy.yaml straight from the
// worktree (§3.9 "持續重算" — the risk_policy binding's current comparator).
func worktreeRiskPolicyDigest(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "plan", "risk-policy.yaml"))
	if err != nil {
		return "", err
	}
	return specDigestOf(raw), nil
}

// permissionManifestScope: canonical digest formula for the permission_manifest
// binding — an ad-hoc Scope (not spec.PlanScope itself; only the permission
// files a plan's tasks actually reference, not every file under plan/) reusing
// the same {scope_version,patterns,files} canonical formula every other
// manifest-shaped binding in this codebase uses (spec.Scope.ManifestDigest).
var permissionManifestScope = spec.Scope{Version: 1, Patterns: []string{"plan/permissions/**"}}

// taskPermissionRefs collects each task's permissions_ref (in task order;
// duplicates across tasks are fine — permissionRefEntries dedups by path).
func taskPermissionRefs(pl plan.Plan) []string {
	refs := make([]string, 0, len(pl.Tasks))
	for _, t := range pl.Tasks {
		refs = append(refs, t.PermissionsRef)
	}
	return refs
}

// permissionRefEntries builds the sorted-by-ManifestDigest FileEntry list for
// refs (paths relative to plan/, e.g. "permissions/T1.yaml"), reading raw
// bytes via read. An empty ref or a read failure (missing file) fails loud —
// §「所有 task permissions_ref 檔案的 canonical manifest digest，缺檔即拒」.
func permissionRefEntries(refs []string, read func(relToPlan string) ([]byte, error)) ([]spec.FileEntry, error) {
	seen := map[string]bool{}
	var entries []spec.FileEntry
	for _, ref := range refs {
		if ref == "" {
			return nil, errors.New("plan: task permissions_ref must not be empty")
		}
		full := "plan/" + ref
		if seen[full] {
			continue
		}
		seen[full] = true
		raw, err := read(ref)
		if err != nil {
			return nil, fmt.Errorf("plan: permissions_ref %q: %w", ref, err)
		}
		entries = append(entries, spec.FileEntry{Path: full, SHA256: spec.HashBytes(raw)})
	}
	return entries, nil
}

// worktreePermissionManifestDigest recomputes the permission_manifest
// binding's current digest against the worktree's current plan document and
// worktree permission files (§3.9 "持續重算").
func worktreePermissionManifestDigest(root string) (string, error) {
	_, pl, err := worktreePlanDoc(root)
	if err != nil {
		return "", err
	}
	entries, err := permissionRefEntries(taskPermissionRefs(pl), func(rel string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, "plan", filepath.FromSlash(rel)))
	})
	if err != nil {
		return "", err
	}
	return permissionManifestScope.ManifestDigest(entries)
}

// parseScenarioTags extracts scenario IDs from Gherkin feature content: the
// @Tag token(s) on the line immediately above a "Scenario:"/"Scenario Outline:"
// line become that scenario's ID(s). A scenario with no tag line directly
// above it contributes no ID — such a scenario cannot be referenced by a
// plan task (task-12 brief: 無 tag 的 scenario 不可引用).
func parseScenarioTags(content string) map[string]bool {
	ids := map[string]bool{}
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "Scenario:") && !strings.HasPrefix(trimmed, "Scenario Outline:") {
			continue
		}
		if i == 0 {
			continue
		}
		prev := strings.TrimSpace(lines[i-1])
		if !strings.HasPrefix(prev, "@") {
			continue
		}
		for _, tok := range strings.Fields(prev) {
			if id, ok := strings.CutPrefix(tok, "@"); ok && id != "" {
				ids[id] = true
			}
		}
	}
	return ids
}

// gate1ScenarioIDs enumerates every spec/features/** file at gate1HeadOID
// (the active Gate 1 approval's committed spec tree — never the worktree)
// and unions parseScenarioTags across all of them. A missing spec/features/
// directory at that commit is not an error — `git ls-tree` on a non-existent
// pathspec returns empty output, exit 0 — it just yields no scenario IDs.
func gate1ScenarioIDs(g plan.GitRunner, gate1HeadOID string) (map[string]bool, error) {
	out, err := g.Git("ls-tree", "-r", "--name-only", gate1HeadOID, "--", "spec/features")
	if err != nil {
		return nil, fmt.Errorf("plan: list spec/features at %s: %w", gate1HeadOID, err)
	}
	ids := map[string]bool{}
	for _, path := range strings.Split(string(out), "\n") {
		if path == "" {
			continue
		}
		content, err := g.Git("show", gate1HeadOID+":"+path)
		if err != nil {
			return nil, fmt.Errorf("plan: read %s at %s: %w", path, gate1HeadOID, err)
		}
		for id := range parseScenarioTags(string(content)) {
			ids[id] = true
		}
	}
	return ids, nil
}

// PlanList：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 唯讀也要進閘（reviewer 2026-08-20）：它讀的是 startup 才發布的資源，
// 而 Wails 的 OnStartup 與 bindings 會並行——啟動期讀到的是半發布的狀態。
func (a *App) PlanList() ([]FileNode, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.planList()
}

// PlanList 列出納管 plan 樹（spec.PlanScope.Match 過濾），鏡射 SpecList。
func (a *App) planList() ([]FileNode, error) {
	root, err := claude.NormalizeCWD(a.workspaceDir)
	if err != nil {
		return nil, err
	}
	planRoot := filepath.Join(root, "plan")
	var out []FileNode
	err = filepath.WalkDir(planRoot, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			if os.IsNotExist(werr) && path == planRoot {
				return nil // plan/ 尚未建立：無納管檔
			}
			return werr
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() || !spec.PlanScope.Match(rel) {
			return nil
		}
		out = append(out, FileNode{Name: d.Name(), Path: rel, IsDir: false})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PlanRead：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 唯讀也要進閘（reviewer 2026-08-20）：它讀的是 startup 才發布的資源，
// 而 Wails 的 OnStartup 與 bindings 會並行——啟動期讀到的是半發布的狀態。
func (a *App) PlanRead(rel string) (SpecFile, error) {
	if err := a.beginTxn(); err != nil {
		return SpecFile{}, err
	}
	defer a.endTxn()
	return a.planRead(rel)
}

// PlanRead 讀既有納管 plan 檔；Digest 格式同 SpecRead（specDigestOf）。
func (a *App) planRead(rel string) (SpecFile, error) {
	if !spec.PlanScope.Match(rel) {
		return SpecFile{}, fmt.Errorf("path %q is not a managed plan file", rel)
	}
	p, err := a.resolveInWorkspace(rel)
	if err != nil {
		return SpecFile{}, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return SpecFile{}, err
	}
	return SpecFile{Content: string(raw), Digest: specDigestOf(raw)}, nil
}

// ErrPlanWriteConflict：PlanWrite 版的 ErrSpecWriteConflict（同一 optimistic
// concurrency 語意，見其 doc comment），獨立錯誤值供呼叫端以 errors.Is 區分
// 是 spec 樹還是 plan 樹撞鎖。
var ErrPlanWriteConflict = errors.New("plan write conflict: expected_digest does not match current file")

// PlanWrite：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) PlanWrite(rel, content, expectedDigest string) (newDigest string, err error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.planWrite(rel, content, expectedDigest)
}

// PlanWrite 逐字鏡射 SpecWrite（atomic rename＋optimistic concurrency＋
// symlink-escape containment；完整威脅模型與逐步理由見 SpecWrite 的 doc
// comment，此處不重複），差異僅：scope 檢查換 spec.PlanScope.Match、衝突錯誤
// 換 ErrPlanWriteConflict、暫存檔前綴換 ".plan-write-*.tmp"。
func (a *App) planWrite(rel, content, expectedDigest string) (newDigest string, err error) {
	if !spec.PlanScope.Match(rel) {
		return "", fmt.Errorf("path %q is not a managed plan file", rel)
	}
	root, err := claude.NormalizeCWD(a.workspaceDir)
	if err != nil {
		return "", err
	}
	if slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), "..") {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}
	target := filepath.Join(root, filepath.Clean("/"+rel))
	parent := filepath.Dir(target)

	if raw, rerr := os.ReadFile(target); rerr == nil {
		if expectedDigest != specDigestOf(raw) {
			return "", ErrPlanWriteConflict
		}
	} else if os.IsNotExist(rerr) {
		if expectedDigest != "" {
			return "", ErrPlanWriteConflict
		}
	} else {
		return "", rerr
	}

	ancestor, aerr := deepestExistingAncestor(parent, root)
	if aerr != nil {
		return "", aerr
	}
	resolvedAncestor, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", err
	}
	if resolvedAncestor != root && !strings.HasPrefix(resolvedAncestor, root+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}

	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	canonicalParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	if canonicalParent != root && !strings.HasPrefix(canonicalParent, root+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}
	finalTarget := filepath.Join(canonicalParent, filepath.Base(target))

	tmp, err := os.CreateTemp(canonicalParent, ".plan-write-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, werr := tmp.WriteString(content); werr != nil {
		_ = tmp.Close()
		return "", werr
	}
	if cerr := tmp.Close(); cerr != nil {
		return "", cerr
	}
	if rerr := os.Rename(tmpPath, finalTarget); rerr != nil {
		return "", rerr
	}
	return specDigestOf([]byte(content)), nil
}

// PreviewPlanCommit：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) PreviewPlanCommit() (SpecCommitPreview, error) {
	if err := a.beginTxn(); err != nil {
		return SpecCommitPreview{}, err
	}
	defer a.endTxn()
	return a.previewPlanCommit()
}

// PreviewPlanCommit 回傳目前 plan/ 樹相對 HEAD 的 diff與 CommitToken；
// token.AnalysisBase 取自 worktree 唯一 plan 文件的 analysis_base_commit——
// 讀不到（plan/ 沒有或有多份候選文件）或欄位為空即拒絕（§3.0：lineage 驗證
// 的起點必須先在 worktree 就確立，Confirm 時再核對是否漂移）。
func (a *App) previewPlanCommit() (SpecCommitPreview, error) {
	if _, err := a.ensureGate(); err != nil { // 惰性初始化 a.planRepo
		return SpecCommitPreview{}, err
	}
	root, err := claude.NormalizeCWD(a.workspaceDir)
	if err != nil {
		return SpecCommitPreview{}, err
	}
	_, pl, err := worktreePlanDoc(root)
	if err != nil {
		return SpecCommitPreview{}, fmt.Errorf("preview plan commit: %w", err)
	}
	if pl.AnalysisBaseCommit == "" {
		return SpecCommitPreview{}, errors.New("plan: analysis_base_commit missing in worktree plan — run PlannerAssist and keep its value before commit")
	}
	tok, diff, err := a.planRepo.PreviewSpecCommit()
	if err != nil {
		return SpecCommitPreview{}, err
	}
	tok.AnalysisBase = pl.AnalysisBaseCommit
	return SpecCommitPreview{Token: tok, Diff: diff}, nil
}

// ConfirmPlanCommit：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) ConfirmPlanCommit(tok spec.CommitToken, message string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.confirmPlanCommit(tok, message)
}

// ConfirmPlanCommit 以 PreviewPlanCommit 回傳的 token 提交 plan/ 樹異動。除
// planRepo.ConfirmSpecCommit 既有的 HeadOID／TreeDigest staleness 檢查外，
// 額外重讀 worktree plan 的 analysis_base_commit：與 token.AnalysisBase 不符
// （含此時讀不到）視同 token 過期，回 spec.ErrCommitStale——commit 期間
// analysis_base_commit 被改動，Preview 當下核對過的 lineage 起點已不可信。
func (a *App) confirmPlanCommit(tok spec.CommitToken, message string) error {
	if _, err := a.ensureGate(); err != nil {
		return err
	}
	root, err := claude.NormalizeCWD(a.workspaceDir)
	if err != nil {
		return err
	}
	_, pl, err := worktreePlanDoc(root)
	if err != nil || pl.AnalysisBaseCommit == "" || pl.AnalysisBaseCommit != tok.AnalysisBase {
		return spec.ErrCommitStale
	}
	return a.planRepo.ConfirmSpecCommit(tok, message)
}

// ---- analysis_base bump（Task 5，spec §3.2）----
//
// PreviewAnalysisBaseBump／ConfirmAnalysisBaseBump 是唯讀-then-write-back 的
// 兩段式流程：Preview 只讀（不動任何檔案），把驗證過的 old／head／後端自算
// 的 buffer digest 綁進 BumpToken；Confirm 拿著這個 token 重驗一次目前狀態
// （buffer／planRel／HEAD 皆須與 Preview 當下一致），通過後才用字串定位把
// buffer 內那一行的值換成新的 HEAD，回傳 updatedBuffer——不寫檔、不
// commit，落地交給呼叫端（wailsjs 重生留給 Task 6 前端任務）。digest 一律
// 後端 sha256(buffer) 自算：BumpToken 沒有欄位讓前端塞自己算的值，Confirm
// 重算 currentBuffer 才拿去跟 token 比對，前端不可能偽造出一個能通過驗證
// 的 token。Confirm 通過後、儲存前 HEAD 再動的 TOCTOU，由呼叫端接下來要走
// 的 ConfirmPlanCommit 的 commit token 鏈（HeadOID／TreeDigest staleness
// 檢查）接手防護——本函式只保證回傳當下 updatedBuffer 的內容正確。

// BumpToken binds a PreviewAnalysisBaseBump result to the exact plan path,
// old analysis_base_commit value, HEAD, and buffer digest at preview time —
// every field ConfirmAnalysisBaseBump re-verifies before touching anything,
// so a stale preview (HEAD moved, buffer edited elsewhere, wrong plan) fails
// loud instead of silently replacing the wrong value.
type BumpToken struct {
	PlanRel      string `json:"plan_rel"`
	Old          string `json:"old"`
	Head         string `json:"head"`
	BufferDigest string `json:"buffer_digest"` // 後端 sha256(buffer)，hex
}

// BumpPreview is PreviewAnalysisBaseBump's result. NoBumpNeeded true means
// no token was issued (Token stays the zero value) — old already equals
// HEAD, or every path old..HEAD touched stays inside plan/**, so there is
// nothing for a bump to move.
type BumpPreview struct {
	Token        BumpToken    `json:"token"`
	Old          string       `json:"old"`
	Head         string       `json:"head"`
	Commits      []CommitInfo `json:"commits"`
	TouchedFiles []string     `json:"touched_files"`
	NoBumpNeeded bool         `json:"no_bump_needed"`
}

// fullOIDPattern rejects abbreviated/short OIDs — a bump must anchor to an
// unambiguous, fully-qualified commit id, never a prefix that could resolve
// to a different object as the repository grows.
var fullOIDPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// bumpPlanDoc is a minimal decode target for extracting analysis_base_commit
// out of a plan buffer — deliberately not plan.Parse's KnownFields(true)
// schema: bump only needs this one field and must not reject on unrelated
// schema drift elsewhere in an in-progress editor buffer (task-5-brief:
// buffer 解析 analysis_base_commit，yaml 解析取值即可).
type bumpPlanDoc struct {
	AnalysisBaseCommit string `yaml:"analysis_base_commit"`
}

// parseAnalysisBaseCommit extracts buffer's analysis_base_commit and
// validates it is a full 40-hex commit OID — a prerequisite for the
// existence／ancestor checks PreviewAnalysisBaseBump performs next. Neither
// check touches git; a malformed/empty value fails here without spawning a
// process.
func parseAnalysisBaseCommit(buffer string) (string, error) {
	var doc bumpPlanDoc
	if err := yaml.Unmarshal([]byte(buffer), &doc); err != nil {
		return "", fmt.Errorf("plan: bump: parse buffer: %w", err)
	}
	old := doc.AnalysisBaseCommit
	if !fullOIDPattern.MatchString(old) {
		return "", fmt.Errorf("plan: bump: analysis_base_commit %q is not a full commit id — re-run PlannerAssist", old)
	}
	return old, nil
}

// bumpExitCoder matches *exec.ExitError's ExitCode() method structurally —
// same trick as plan.VerifyLineage／gatepolicy.Gate2Policy.ReconcileBindings
// — so an expected git exit code ("commit missing", "not an ancestor") can
// be told apart from a fatal/unrecognized failure without importing os/exec.
type bumpExitCoder interface{ ExitCode() int }

// verifyCommitExists checks oid names a real commit object, via
// `git rev-parse --verify --quiet <oid>^{commit}` — the same existence
// check gatepolicy.Gate2Policy.ReconcileBindings uses for base_commit
// (exit 1 = missing, anything else = fatal, fail closed).
func verifyCommitExists(g plan.GitRunner, oid string) error {
	if _, err := g.Git("rev-parse", "--verify", "--quiet", oid+"^{commit}"); err != nil {
		var ec bumpExitCoder
		if errors.As(err, &ec) && ec.ExitCode() == 1 {
			return fmt.Errorf("plan: bump: analysis_base_commit %s not found in this repository — re-run PlannerAssist", oid)
		}
		return err
	}
	return nil
}

// verifyIsAncestor checks ancestor is a git ancestor of descendant, via
// `git merge-base --is-ancestor` — same exit-code split as
// plan.VerifyLineage, but deliberately not VerifyLineage itself: that
// function also rejects any touched path outside an allow scope, the
// opposite of what a bump needs (a bump exists precisely because something
// outside plan/** changed).
func verifyIsAncestor(g plan.GitRunner, ancestor, descendant string) error {
	if _, err := g.Git("merge-base", "--is-ancestor", ancestor, descendant); err != nil {
		var ec bumpExitCoder
		if errors.As(err, &ec) && ec.ExitCode() == 1 {
			return fmt.Errorf("plan: bump: analysis_base_commit %s is not an ancestor of HEAD — re-run PlannerAssist", ancestor)
		}
		return err
	}
	return nil
}

// splitBumpNULFields splits a `git diff --name-status -z` record stream on
// NUL. Mirrors internal/plan/lineage.go's unexported splitNULFields
// (duplicated rather than exported cross-package for this single caller,
// to keep plan's I/O-free package boundary unchanged) — real output always
// ends with a trailing NUL after the last field, which must be dropped.
func splitBumpNULFields(out []byte) []string {
	trimmed := bytes.TrimRight(out, "\x00")
	if len(trimmed) == 0 {
		return nil
	}
	return strings.Split(string(trimmed), "\x00")
}

// bumpTouchedFiles lists paths changed in old..head via
// `git diff --name-status -z --find-renames` — same record shape
// plan.VerifyLineage parses (NUL-delimited; an R/C rename/copy record
// carries two paths, everything else carries one). paths is the flat list
// for display (a rename contributes its new path only — what an operator
// wants to see changed); allPlanOnly folds in BOTH sides of every
// rename/copy record, because a path that moved from outside plan/** into
// plan/** (or vice versa) is a real change to the non-plan tree even though
// its post-rename path alone would satisfy spec.PlanScope.Match (review F2:
// `git diff --name-only` alone only reports the new path and would
// misclassify such a move as plan-only).
func bumpTouchedFiles(g plan.GitRunner, old, head string) (paths []string, allPlanOnly bool, err error) {
	out, err := g.Git("diff", "--name-status", "-z", "--find-renames", old+".."+head)
	if err != nil {
		return nil, false, err
	}
	fields := splitBumpNULFields(out)
	allPlanOnly = true
	for i := 0; i < len(fields); {
		status := fields[i]
		i++
		if status == "" {
			continue
		}
		switch status[0] {
		case 'R', 'C':
			if i+1 >= len(fields) {
				return nil, false, fmt.Errorf("plan: bump: malformed diff entry: status %q missing paths", status)
			}
			oldPath, newPath := fields[i], fields[i+1]
			i += 2
			paths = append(paths, newPath)
			if !spec.PlanScope.Match(oldPath) || !spec.PlanScope.Match(newPath) {
				allPlanOnly = false
			}
		default:
			if i >= len(fields) {
				return nil, false, fmt.Errorf("plan: bump: malformed diff entry: status %q missing path", status)
			}
			p := fields[i]
			i++
			paths = append(paths, p)
			if !spec.PlanScope.Match(p) {
				allPlanOnly = false
			}
		}
	}
	return paths, allPlanOnly, nil
}

// PreviewAnalysisBaseBump：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) PreviewAnalysisBaseBump(planRel, buffer string) (BumpPreview, error) {
	if err := a.beginTxn(); err != nil {
		return BumpPreview{}, err
	}
	defer a.endTxn()
	return a.previewAnalysisBaseBump(planRel, buffer)
}

// PreviewAnalysisBaseBump（§3.2）reads buffer's analysis_base_commit (never
// trusts a caller-supplied value) and validates it is a full, existing
// commit OID that is an ancestor of the current HEAD — any failure rejects
// with guidance to re-run PlannerAssist. old == HEAD, or every path
// old..HEAD touched staying inside plan/**, both mean there is nothing to
// bump (NoBumpNeeded: true, no token issued). Otherwise returns a BumpToken
// (carrying a backend-computed sha256(buffer) digest, never a
// caller-supplied one) plus the commit log and touched files for the
// operator to review before confirming.
func (a *App) previewAnalysisBaseBump(planRel, buffer string) (BumpPreview, error) {
	if _, err := a.ensureGate(); err != nil { // 惰性初始化 a.planGit
		return BumpPreview{}, err
	}
	old, err := parseAnalysisBaseCommit(buffer)
	if err != nil {
		return BumpPreview{}, err
	}
	if err := verifyCommitExists(a.planGit, old); err != nil {
		return BumpPreview{}, err
	}
	headOut, err := a.planGit.Git("rev-parse", "HEAD")
	if err != nil {
		return BumpPreview{}, err
	}
	head := strings.TrimSpace(string(headOut))

	if old == head {
		return BumpPreview{Old: old, Head: head, NoBumpNeeded: true}, nil
	}
	if err := verifyIsAncestor(a.planGit, old, head); err != nil {
		return BumpPreview{}, err
	}

	touched, allPlanOnly, err := bumpTouchedFiles(a.planGit, old, head)
	if err != nil {
		return BumpPreview{}, err
	}
	if allPlanOnly {
		return BumpPreview{Old: old, Head: head, TouchedFiles: touched, NoBumpNeeded: true}, nil
	}

	logOut, err := a.planGit.Git("log", "--format=%H%x00%s", "-n", "50", old+".."+head)
	if err != nil {
		return BumpPreview{}, err
	}

	tok := BumpToken{PlanRel: planRel, Old: old, Head: head, BufferDigest: spec.HashBytes([]byte(buffer))}
	return BumpPreview{
		Token:        tok,
		Old:          old,
		Head:         head,
		Commits:      parseCommitCandidates(logOut),
		TouchedFiles: touched,
	}, nil
}

// analysisBaseCommitKey is the plan schema's analysis_base_commit key,
// including its trailing colon — the string-anchor every step below keys
// off of (isAnalysisBaseCommitLine's prefix check and
// parseAnalysisBaseCommitLine's split point).
const analysisBaseCommitKey = "analysis_base_commit:"

// isAnalysisBaseCommitLine reports whether line's trimmed content begins
// with the plan schema's analysis_base_commit key. This is only a
// structural/textual filter — a multi-line block scalar's content line can
// coincidentally satisfy it too (review F1); parseAnalysisBaseCommitLine's
// extracted value must additionally equal the expected old value before a
// line is trusted as the real key.
func isAnalysisBaseCommitLine(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), analysisBaseCommitKey)
}

// parseAnalysisBaseCommitLine splits a line isAnalysisBaseCommitLine has
// already confirmed into: prefix (indentation + key + colon + separating
// whitespace, kept verbatim), quote (0 for a bare/plain scalar, or the
// quote byte — a double or single quote character — the value is wrapped
// in), value (the scalar's literal content — dequoted, so it is directly
// comparable to a BumpToken's Old/Head, which are always bare Go strings
// regardless of how the source YAML quoted them), and rest (everything
// after the value: inline comment,
// trailing whitespace, kept verbatim). ok is false for anything this
// deliberately-not-a-YAML-parser line scan cannot safely handle — no value
// at all, or an unterminated quote — so callers never index into a failed
// parse (review F3: the previous regex-based version indexed a nil
// submatch and panicked on exactly this shape).
func parseAnalysisBaseCommitLine(line string) (prefix string, quote byte, value string, rest string, ok bool) {
	idx := strings.Index(line, analysisBaseCommitKey)
	if idx < 0 {
		return "", 0, "", "", false
	}
	prefix = line[:idx+len(analysisBaseCommitKey)]
	remainder := line[idx+len(analysisBaseCommitKey):]
	sp := 0
	for sp < len(remainder) && (remainder[sp] == ' ' || remainder[sp] == '\t') {
		sp++
	}
	prefix += remainder[:sp]
	remainder = remainder[sp:]
	if remainder == "" {
		return "", 0, "", "", false
	}
	if remainder[0] == '"' || remainder[0] == '\'' {
		q := remainder[0]
		end := strings.IndexByte(remainder[1:], q)
		if end < 0 {
			return "", 0, "", "", false
		}
		return prefix, q, remainder[1 : 1+end], remainder[1+end+1:], true
	}
	if end := strings.IndexAny(remainder, " \t"); end >= 0 {
		return prefix, 0, remainder[:end], remainder[end:], true
	}
	return prefix, 0, remainder, "", true
}

// replaceAnalysisBaseCommitLine returns line with only its
// analysis_base_commit value replaced by newVal, preserving the original
// quote characters verbatim if the value was quoted (review F4: a bare
// `(\S+)` replacement previously swallowed a `"..."` value's closing quote,
// corrupting the YAML). ok is false when line does not parse as an
// analysis_base_commit line at all (see parseAnalysisBaseCommitLine).
func replaceAnalysisBaseCommitLine(line, newVal string) (string, bool) {
	prefix, quote, _, rest, ok := parseAnalysisBaseCommitLine(line)
	if !ok {
		return "", false
	}
	if quote != 0 {
		return prefix + string(quote) + newVal + string(quote) + rest, true
	}
	return prefix + newVal + rest, true
}

// ConfirmAnalysisBaseBump：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) ConfirmAnalysisBaseBump(tok BumpToken, planRel, currentBuffer string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.confirmAnalysisBaseBump(tok, planRel, currentBuffer)
}

// ConfirmAnalysisBaseBump（§3.2）re-verifies every field of tok against the
// caller's current state — planRel unchanged, currentBuffer's backend-
// recomputed digest still matches (never trusts a caller-supplied digest),
// HEAD unmoved since preview — then scans currentBuffer for
// analysis_base_commit lines. Any such line whose extracted (dequoted)
// value does not equal tok.Old rejects immediately and specifically: it
// is either malformed (review F3) or, as it stands, most likely
// unrelated text that coincidentally starts with the same key text — e.g.
// inside a block scalar (review F1) — which the previous count-only "恰
// 一處" check could not tell apart from the real key, permanently rejecting
// (re-running preview never changes a buffer's own text, so that was a
// dead-end retry loop, not a recoverable staleness error). Once every
// matching line's value is confirmed consistent, exactly one such line must
// remain (0 or ≥2 still rejects: string-position replacement is only
// well-defined with exactly one). On success, replaces only that line's
// value with tok.Head — preserving quotes if the value was quoted (review
// F4) — and returns the full updatedBuffer; every other byte, including
// comments and formatting, untouched. Does not write to disk or commit; the
// caller decides when to land the result.
func (a *App) confirmAnalysisBaseBump(tok BumpToken, planRel, currentBuffer string) (string, error) {
	if _, err := a.ensureGate(); err != nil {
		return "", err
	}
	if planRel != tok.PlanRel {
		return "", errors.New("plan: bump: plan path changed since preview — re-run preview")
	}
	if spec.HashBytes([]byte(currentBuffer)) != tok.BufferDigest {
		return "", errors.New("plan: bump: buffer changed since preview — re-run preview")
	}
	headOut, err := a.planGit.Git("rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(headOut)) != tok.Head {
		return "", errors.New("plan: bump: HEAD moved since preview — re-run preview")
	}

	lines := strings.Split(currentBuffer, "\n")
	var matchIdx []int
	for i, l := range lines {
		if !isAnalysisBaseCommitLine(l) {
			continue
		}
		_, _, value, _, ok := parseAnalysisBaseCommitLine(l)
		if !ok {
			return "", fmt.Errorf("plan: bump: line %d looks like an analysis_base_commit key but its value could not be parsed: %q — re-run preview", i+1, l)
		}
		if value != tok.Old {
			return "", fmt.Errorf("plan: bump: line %d looks like an analysis_base_commit key but holds %q, not the expected old value %q — likely unrelated text coincidentally starting with the same key (e.g. inside a block scalar); edit the buffer to remove the ambiguity, then re-run preview", i+1, value, tok.Old)
		}
		matchIdx = append(matchIdx, i)
	}
	if len(matchIdx) != 1 {
		return "", fmt.Errorf("plan: bump: buffer must contain exactly one analysis_base_commit line holding the expected old value %q, found %d — re-run preview", tok.Old, len(matchIdx))
	}

	newLine, ok := replaceAnalysisBaseCommitLine(lines[matchIdx[0]], tok.Head)
	if !ok {
		return "", fmt.Errorf("plan: bump: line %d could not be rewritten: %q", matchIdx[0]+1, lines[matchIdx[0]])
	}
	lines[matchIdx[0]] = newLine
	return strings.Join(lines, "\n"), nil
}

// gate2Bindings assembles the five §3.3 required Gate 2 bindings.
func gate2Bindings(specManifest, planManifest, baseCommit, riskPolicyDigest, permissionManifestDigest string) []gate.Binding {
	return []gate.Binding{
		{Kind: "spec_manifest", Ref: "spec/", Digest: specManifest},
		{Kind: "plan", Ref: "plan/", Digest: planManifest},
		{Kind: "base_commit", Ref: "HEAD", Digest: baseCommit},
		{Kind: "risk_policy", Ref: "plan/risk-policy.yaml", Digest: riskPolicyDigest},
		{Kind: "permission_manifest", Ref: "plan/permissions/", Digest: permissionManifestDigest},
	}
}

// SubmitPlanForApproval：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) SubmitPlanForApproval(planID string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.submitPlanForApproval(planID)
}

// SubmitPlanForApproval 送出 Gate 2 核可申請（committed context 閉環，凍結
// 順序，見 task-12-brief.md）：
//  1. 存在 active Gate 1；spec_manifest／base_commit 直接取自其 binding
//     （不重算 worktree——兩者不一致由 Gate 1 STALE 機制處理，非本函式職責）
//  2. plan/ scope dirty-tree 拒核（BuildCommittedSnapshot with PlanScope）
//  3. 讀 committed plan（LoadAt(plan_commit=HEAD, planID)）
//  4. scenario 集合取自 active Gate 1 綁定的 committed spec tree
//  5. plan.Validate（fail 即拒）
//  6. lineage 驗證（analysis_base_commit..plan_commit 限 plan/**）
//  7. 組五筆 bindings → Submit("gate2","plan:"+planID,bindings)
func (a *App) submitPlanForApproval(planID string) (string, error) {
	svc, err := a.ensureGate()
	if err != nil {
		return "", err
	}

	entries, err := a.gateList()
	if err != nil {
		return "", err
	}
	gate1SpecManifest, gate1BaseCommit, ok := activeGate1Binding(entries)
	if !ok {
		return "", errors.New("plan: no active Gate 1 approval — approve the spec before submitting a plan for Gate 2")
	}

	planManifestDigest, planBaseCommit, err := spec.BuildCommittedSnapshotScoped(a.planRepo, spec.PlanScope)
	if err != nil {
		return "", err
	}
	planHeadOID := gitOIDFromDigest(planBaseCommit)

	pl, pol, err := a.planLoader.LoadAt(planHeadOID, planID)
	if err != nil {
		return "", fmt.Errorf("plan: load committed plan %q at %s: %w", planID, planHeadOID, err)
	}
	if pl.PlanID != planID {
		return "", fmt.Errorf("plan: committed plan.yaml plan_id %q does not match filename-derived plan ID %q", pl.PlanID, planID)
	}

	gate1HeadOID := gitOIDFromDigest(gate1BaseCommit)
	specScenarios, err := gate1ScenarioIDs(a.planGit, gate1HeadOID)
	if err != nil {
		return "", err
	}

	if errs := plan.Validate(pl, pol, specScenarios); len(errs) > 0 {
		verr := fmt.Errorf("plan: validation failed（scenario not found 時，檢查該 scenario 是否以上一行 @tag 命名——parseScenarioTags 只認上一行的 @tag）: %w", errors.Join(errs...))
		if isRiskUnclassifiable(errs) { // §3.8 (1)：risk 分類失敗（minimum 無法重算）
			a.workflowMu.Lock()
			_, cerr := a.escCreateSystemLocked("risk-unclassifiable:"+planID, "gate2:"+planID, true,
				"plan "+planID+" 的 risk 分類驗證失敗（minimum 無法重算）", "plan:"+planID)
			a.workflowMu.Unlock()
			if cerr != nil {
				return "", errors.Join(verr, cerr)
			}
		}
		return "", verr
	}
	// (1) 權威修復：新版 committed plan 通過 plan.Validate 即系統解除同 key
	// （無未 resolved 項時 no-op）。
	a.workflowMu.Lock()
	riskResolveErr := a.escResolveByKeyLocked("risk-unclassifiable:"+planID, "validated:"+planHeadOID)
	a.workflowMu.Unlock()
	if riskResolveErr != nil {
		return "", riskResolveErr
	}

	if err := plan.VerifyLineage(a.planGit, pl.AnalysisBaseCommit, planHeadOID, spec.PlanScope.Match); err != nil {
		return "", err
	}

	riskPolicyRaw, err := a.planGit.Git("show", planHeadOID+":plan/risk-policy.yaml")
	if err != nil {
		return "", fmt.Errorf("plan: read committed risk policy at %s: %w", planHeadOID, err)
	}
	riskPolicyDigest := specDigestOf(riskPolicyRaw)

	permEntries, err := permissionRefEntries(taskPermissionRefs(pl), func(rel string) ([]byte, error) {
		return a.planGit.Git("show", planHeadOID+":plan/"+rel)
	})
	if err != nil {
		return "", err
	}
	permissionManifestDigest, err := permissionManifestScope.ManifestDigest(permEntries)
	if err != nil {
		return "", err
	}

	bindings := gate2Bindings(gate1SpecManifest, planManifestDigest, planBaseCommit, riskPolicyDigest, permissionManifestDigest)
	return a.submitGateRequest(svc, "gate2", "plan:"+planID, bindings)
}

// isRiskUnclassifiable：plan.Validate 的錯誤中是否含 §3.8 (1) 的 risk 分類
// 失敗（minimum 重算不符、planner 低於 minimum、tier 名稱未知）。改用
// errors.Is 對 plan.ErrRiskUnclassifiable 判定（review 補強），取代先前以訊息
// 片段比對的脆弱作法。
func isRiskUnclassifiable(errs []error) bool {
	for _, e := range errs {
		if errors.Is(e, plan.ErrRiskUnclassifiable) {
			return true
		}
	}
	return false
}
