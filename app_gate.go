package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/gatepolicy"
	"github.com/slam0504/sdlc-workbench/internal/spec"
)

// ---- Gate 1（M2 Stage A：spec §3.5／§5.4）----

// gateEmitter：gate.Emitter → Manager.EmitWorkspace，轉 []gate.Binding →
// []contract.Binding（同欄位，無新語意）。
type gateEmitter struct{ a *App }

func (g gateEmitter) EmitGateEvent(kind string, bindings []gate.Binding, payload any) {
	cb := make([]contract.Binding, len(bindings))
	for i, b := range bindings {
		cb[i] = contract.Binding{Kind: b.Kind, Ref: b.Ref, Digest: b.Digest}
	}
	g.a.manager.EmitWorkspace(kind, cb, payload)
}

// ensureGate 惰性初始化 gate.Service／spec.GitRepo：journal 落在 **a.stateDir**
// 的 gate.jsonl（spec §5.4：第 2 層 app state、gitignored）。
//
// **綁 a.stateDir 而不是 workspaceDir/.workbench**（owner 2026-08-19）：
// ownership lease 鎖的是 a.stateDir，而 `resolveWorkspace` 的 tmp fallback 會回
// `workspace=os.TempDir()`、`state=<tmp>/sdlc-workbench/.workbench`——兩者**不同
// 值**。舊寫法會讓 gate journal 落在 lease 保護範圍之外，「同一份 journal 的所有
// writer 都被同一把鎖排他」這個保證因此不成立。git repo 仍走 workspaceDir
// （root），只有 journal 路徑跟著受保護的 state root。
//
// 舊路徑上既有的 gate.jsonl **不是靜默忽略**：startupAfterWriters 會在任何惰性
// 初始化之前先把它搬過來，搬不動就中止啟動（見 migrateLegacyState）。所以走到
// 這裡時，a.stateDir 上的那一份就是唯一權威。
func (a *App) ensureGate() (*gate.Service, error) {
	// 遷移中止時連**開檔**都不做：這裡是 gate journal 唯一的開啟點，擋在 once
	// 之前才擋得住所有內部呼叫者（spec/plan watcher 的 reconcile 也走這裡），
	// 不只是 exported binding（reviewer 2026-08-19 P1）。刻意不進 gateOnce：
	// 被擋下的那幾次不得把 once 消耗掉。
	if err := a.stateBlockedErr(); err != nil {
		return nil, err
	}
	a.gateOnce.Do(func() {
		root, err := claude.NormalizeCWD(a.workspaceDir)
		if err != nil {
			a.gateInitErr = err
			return
		}
		wbDir := a.stateDir
		if merr := os.MkdirAll(wbDir, 0o755); merr != nil {
			a.gateInitErr = merr
			return
		}
		j, jerr := gate.OpenJournal(filepath.Join(wbDir, "gate.jsonl"))
		if jerr != nil {
			a.gateInitErr = jerr
			return
		}
		a.specRepo = spec.NewGitRepoCtx(a.procRoot(), root, spec.SpecScope)
		a.planRepo = spec.NewGitRepoCtx(a.procRoot(), root, spec.PlanScope)
		a.planGit = appGitRunner{root: root, ctx: a.procRoot()}
		a.planLoader = appPlanLoader{git: a.planGit}
		a.gateJournal = j
		currentSpecManifest := func() (string, error) { return spec.BuildCurrentManifest(a.specRepo) }
		currentPlanManifest := func() (string, error) {
			return spec.BuildCurrentManifestScoped(a.planRepo, spec.PlanScope)
		}
		currentRiskPolicyDigest := func() (string, error) { return worktreeRiskPolicyDigest(root) }
		currentPermissionManifest := func() (string, error) { return worktreePermissionManifestDigest(root) }
		// currentOracleDigest（Task 21：§3.9 持續重算）：decl 一律來自 TCA 綁定的
		// gate2 approval plan_commit（TCALoader.LoadOracleAt），這裡只負責對「目前
		// 工作區」重算其 manifest digest——鏡射 currentPlanManifest／
		// currentSpecManifest 建 spec.GitRepo(root, scope) 再走
		// BuildCurrentManifestScoped 的既定用法，scope 換成 decl.Scope()（每次呼叫
		// 依 decl 動態決定，不像 Spec／PlanScope 是套件層級常數）。
		currentOracleDigest := func(decl evidence.OracleDecl) (string, error) {
			return spec.BuildCurrentManifestScoped(spec.NewGitRepoCtx(a.procRoot(), root, decl.Scope()), decl.Scope())
		}
		ulidFn := func() string { return contract.NewULID(time.Now()) }
		nowFn := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
		reg := gate.Registry{
			"gate1": gate.NewGate1Policy(currentSpecManifest),
			"gate2": gatepolicy.NewGate2Policy(a.planLoader, a.planGit,
				currentPlanManifest, currentSpecManifest, currentRiskPolicyDigest, currentPermissionManifest),
			"test_contract_approval": gatepolicy.NewTCAPolicyWithRepoRoot(appEvidenceStore{a: a}, appGateReader{a: a},
				a.planLoader, a.planGit, currentOracleDigest, root),
			"gate3_promotion": gatepolicy.NewGate3Policy(a.gate3Deps()),
		}
		a.gateReg = reg // Task 24：submitGateRequest 的 §3.8 (2) pre-validation 用
		a.gateSvc = gate.NewService(j, reg, ulidFn, nowFn, gateEmitter{a})
	})
	return a.gateSvc, a.gateInitErr
}

// gate1Bindings：Gate 1 標準綁定組合（spec §3.5）——committed spec 快照的
// spec_manifest digest ＋ base_commit（spec.BuildCommittedSnapshot 的回傳值）。
func gate1Bindings(manifestDigest, baseCommit string) []gate.Binding {
	return []gate.Binding{
		{Kind: "spec_manifest", Ref: "spec/", Digest: manifestDigest},
		{Kind: "base_commit", Ref: "HEAD", Digest: baseCommit},
	}
}

// SubmitForApproval：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) SubmitForApproval() (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.submitForApproval()
}

// SubmitForApproval 以目前 committed spec 快照送出 Gate 1 核可申請。
// dirty tree／HEAD 位移等錯誤原樣自 spec.BuildCommittedSnapshot 傳回。
func (a *App) submitForApproval() (string, error) {
	svc, err := a.ensureGate()
	if err != nil {
		return "", err
	}
	manifestDigest, baseCommit, err := spec.BuildCommittedSnapshot(a.specRepo)
	if err != nil {
		return "", err
	}
	return a.submitGateRequest(svc, "gate1", "workspace", gate1Bindings(manifestDigest, baseCommit))
}

// GateDecisionTaskDTO：GateDecisionContext 的單一 task risk 列，供 Gate 2
// 卡片渲染 risk decision 輸入介面。
type GateDecisionTaskDTO struct {
	TaskID          string `json:"task_id"`
	Title           string `json:"title"`
	MinimumRiskTier string `json:"minimum_risk_tier"`
	PlannerRiskTier string `json:"planner_risk_tier"`
}

type GateDecisionContextDTO struct {
	Tasks []GateDecisionTaskDTO `json:"tasks"`
}

// GateDecisionContext：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) GateDecisionContext(approvalID string) (GateDecisionContextDTO, error) {
	if err := a.beginTxn(); err != nil {
		return GateDecisionContextDTO{}, err
	}
	defer a.endTxn()
	return a.gateDecisionContext(approvalID)
}

// GateDecisionContext 回傳 approvalID（gate2 的 pending request 或 approved
// record）所綁 committed plan 之 task risk 列。一律從該筆的 base_commit
// （plan_commit）binding 用 PlanLoader.LoadAt 讀 committed plan——絕不讀
// worktree：送核後修改 worktree plan 不得改變這裡的回傳值（committed 才是
// 核可對象），前端不得以目前 worktree plan 推導 minimum／planner。
func (a *App) gateDecisionContext(approvalID string) (GateDecisionContextDTO, error) {
	entries, err := a.gateList()
	if err != nil {
		return GateDecisionContextDTO{}, err
	}
	var found *GateEntryDTO
	for i := range entries {
		if entries[i].ApprovalID == approvalID {
			found = &entries[i]
			break
		}
	}
	if found == nil {
		return GateDecisionContextDTO{}, fmt.Errorf("gate: approval id %q not found", approvalID)
	}
	planID, ok := planIDFromSubject(found.Subject)
	if !ok {
		return GateDecisionContextDTO{}, fmt.Errorf("gate: approval %q is not a gate2 plan approval (subject %q)", approvalID, found.Subject)
	}
	planCommit := gitOIDFromDigest(bindingDigest(found.Bindings, "base_commit"))
	if planCommit == "" {
		return GateDecisionContextDTO{}, fmt.Errorf("gate: approval %q missing base_commit binding", approvalID)
	}
	pl, _, err := a.planLoader.LoadAt(planCommit, planID)
	if err != nil {
		return GateDecisionContextDTO{}, err
	}
	tasks := make([]GateDecisionTaskDTO, 0, len(pl.Tasks))
	for _, t := range pl.Tasks {
		tasks = append(tasks, GateDecisionTaskDTO{TaskID: t.ID, Title: t.Title,
			MinimumRiskTier: t.MinimumRiskTier, PlannerRiskTier: t.PlannerRiskTier})
	}
	return GateDecisionContextDTO{Tasks: tasks}, nil
}

// GateEntryDTO：GateList 的 JSON-friendly projection（前端消費）。
type GateEntryDTO struct {
	ApprovalID         string         `json:"approval_id"`
	State              string         `json:"state"`
	Gate               string         `json:"gate,omitempty"`
	Subject            string         `json:"subject,omitempty"` // Task 12：gate2 為 "plan:<plan_id>"（v1 gate1 請求無此欄位）
	SpecManifestDigest string         `json:"spec_manifest_digest,omitempty"`
	BaseCommit         string         `json:"base_commit,omitempty"`
	CreatedAt          string         `json:"created_at,omitempty"`
	Bindings           []gate.Binding `json:"bindings,omitempty"`
	Decision           string         `json:"decision,omitempty"`
	Reason             string         `json:"reason,omitempty"`
	Approver           *gate.Approver `json:"approver,omitempty"`
	JournalDegraded    bool           `json:"journal_degraded,omitempty"`
	TerminalCause      string         `json:"terminal_cause,omitempty"`
}

// GateList 回傳 Gate 1 projection。Service.List 內部先 Reconcile 才
// Project——projection 永不信任快取的 active（spec §4 權威層）。journal 進入
// degraded（append 失敗過）時每筆都標示，供 UI 提示「核可仍可讀但暫不可寫」。
//
// 這是 Wails binding，所以走 beginTxn（shutdown 等待 ＋ migration blocker）；
// app 內部要同一份 projection 的地方一律呼叫 gateList，不重入交易閘。
func (a *App) GateList() ([]GateEntryDTO, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.gateList()
}

// gateList：GateList 的本體（不進交易閘，見 beginTxn 的 doc）。
// B6 起為 detect-only 投影（B5 §3.2(0)）：呈現與 reconcile 後相同的
// stale 判定，但不落 durable transition——durable stale 只准持
// workflowMu 的寫入路徑（gateListReconciled／reconcileLocked）產生。
func (a *App) gateList() ([]GateEntryDTO, error) {
	svc, err := a.ensureGate()
	if err != nil {
		return nil, err
	}
	entries, err := svc.ListDetectOnly()
	if err != nil {
		return nil, err
	}
	return a.gateEntriesToDTO(entries), nil
}

// gateListReconciled：Reconcile-before-Project 的 durable 版本。
// caller 必須持有 workflowMu（單一寫入者不變式）；目前呼叫者：
// runEvidence（app.go §3.8 接線）。C1a 的 TaskRun 建立臨界區沿用。
func (a *App) gateListReconciled() ([]GateEntryDTO, error) {
	svc, err := a.ensureGate()
	if err != nil {
		return nil, err
	}
	if a.hasTaskRunStore() {
		if rerr := a.reconcileTaskRunLocked(); rerr != nil {
			return nil, rerr
		}
	}
	entries, err := svc.List()
	if err != nil {
		return nil, err
	}
	return a.gateEntriesToDTO(entries), nil
}

// gateEntriesToDTO：原 gateList 的 DTO 映射本體，原樣搬移（含 degraded 標示）。
func (a *App) gateEntriesToDTO(entries []gate.GateEntry) []GateEntryDTO {
	degraded := a.gateJournal != nil && a.gateJournal.Degraded()
	out := make([]GateEntryDTO, 0, len(entries))
	for _, e := range entries {
		dto := GateEntryDTO{ApprovalID: e.ApprovalID, State: string(e.State),
			TerminalCause: e.TerminalCause, JournalDegraded: degraded}
		if e.Request != nil {
			dto.Gate = e.Request.Gate
			dto.Subject = e.Request.Subject
			dto.SpecManifestDigest = e.Request.SpecManifestDigest
			dto.BaseCommit = e.Request.BaseCommit
			dto.CreatedAt = e.Request.CreatedAt
			dto.Bindings = e.Request.Bindings // v2 request carries bindings even while still pending
		}
		if e.Record != nil {
			if dto.Gate == "" {
				dto.Gate = e.Record.Gate
			}
			if dto.Subject == "" {
				dto.Subject = e.Record.Subject
			}
			dto.Bindings = e.Record.Bindings
			dto.Decision = e.Record.Decision
			dto.Reason = e.Record.Reason
			approver := e.Record.Approver
			dto.Approver = &approver
		}
		out = append(out, dto)
	}
	return out
}

// gitConfigValue：`git -C workspace config <key>`；missing key → ""（不是錯誤，
// 由呼叫端判斷是否視為身分缺失）。
func (a *App) gitConfigValue(key string) string {
	out, err := exec.Command("git", "-C", a.workspaceDir, "config", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// gitIdentity：approver 身分來源，預設查 git config；可測試覆寫
// （gitIdentityOverride）以避免依賴執行機器的全域 git 設定。
func (a *App) gitIdentity() (name, email string, err error) {
	if a.gitIdentityOverride != nil {
		return a.gitIdentityOverride()
	}
	return a.gitConfigValue("user.name"), a.gitConfigValue("user.email"), nil
}

// GateDecide：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) GateDecide(approvalID, decision, reason string, riskSelections []gate.RiskSelection) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.gateDecide(approvalID, decision, reason, riskSelections)
}

// GateDecide 對 pending approval 記錄核可／駁回決議。approver 一律取 git
// identity——name／email 皆缺一律拒絕，不生成假 approver ID（spec §5.4）。
// 核可時的 bindings 由 Service 內部從 pending request 複製（不在 decide 當下
// 重掃 worktree——避免決議內容漂移到「核可時」而非「申請時」的快照，也不要求
// decide 當下 worktree 仍乾淨），並以 policy 的 current-binding validation
// 擋掉待核期間已過期的請求（§3.1）。riskSelections 供 gate2 用；gate1 傳空即可。
//
// Task 24（spec §3.10 凍結順序，app 層編排）：整段在 workflowMu 下執行——
// reconcile → validator（PrepareDecision）→ [approved 時 2b：stale 修復解除]
// → blocking escalation 檢查 → append（CommitDecision）。blocker 只能在
// workflowMu 之外排隊，不存在「檢查後、append 前」被插入的窗口。
func (a *App) gateDecide(approvalID, decision, reason string, riskSelections []gate.RiskSelection) error {
	svc, err := a.ensureGate()
	if err != nil {
		return err
	}
	name, email, err := a.gitIdentity()
	if err != nil {
		return err
	}
	id := name
	if id == "" {
		id = email
	}
	if id == "" {
		return errors.New("gate: git identity not configured — set git config user.name (or user.email) before approving")
	}
	approver := gate.Approver{ID: id, Method: "app-local"}

	a.workflowMu.Lock()
	defer a.workflowMu.Unlock()
	if err := a.reconcileLocked(svc); err != nil { // 1. reconcile bindings（含 §3.8 stale／journal-degraded 補建）
		return err
	}
	a.activeGate3Ctx = a.prepareGate3VerifyContext(approvalID)
	defer func() { a.activeGate3Ctx = nil }()

	prepared, err := svc.PrepareDecision(approvalID, decision, reason, approver,
		gate.DecisionInput{RiskSelections: riskSelections}) // 2. 硬性 validator＋approved 的 current-binding validation
	if err != nil {
		if errors.Is(err, gatepolicy.ErrGate3Mismatch) {
			if xerr := svc.ExpirePending(approvalID, err.Error()); xerr != nil {
				return fmt.Errorf("gate3 重驗不符且轉終態失敗（journal 收斂交 repair）：%w", errors.Join(err, xerr))
			}
			return fmt.Errorf("gate3 重驗不符，request 已轉 expired，需重新送核：%w", err)
		}
		return err
	}
	scope := scopeForSubject(prepared.Record.Gate, prepared.Record.Subject)
	if prepared.Record.Decision == "approved" { // 2b. 修復解除（凍結時點）：
		// current-binding validation 已通過 ＝ 同 subject 的 stale 條件已被此修正版
		// 修復；在 blocker 檢查前系統解除舊 stale blocker（stale record 本身是終態，
		// 修復載體是修正版的核可流程）。resolve 寫入失敗 → 拒絕核可（fail closed，
		// §3.10：escalation journal 寫不進去時 Gate 不得放行）。
		key := "stale:" + prepared.Record.Gate + ":" + prepared.Record.Subject
		if rerr := a.escResolveByKeyLocked(key, "superseded-by:"+prepared.Record.ApprovalID); rerr != nil {
			return rerr
		}
	}
	items, berr := a.escBlockingForLocked(scope) // 3. blocking escalation（Project 失敗＝收件匣不可用，一樣拒——不裝空）
	if berr != nil {
		return berr
	}
	if len(items) > 0 {
		return fmt.Errorf("blocked by %d escalation item(s): %s", len(items), summarizeEscalations(items))
	}
	if h := a.decideBarrierHook; h != nil { // 測試 seam：blocker 檢查後、append 前
		h()
	}
	var pendingTaskRunID string
	if prepared.Record.Gate == "gate3_promotion" && prepared.Record.Decision == "approved" {
		trID, ok := strings.CutPrefix(prepared.Record.Subject, "taskrun:")
		if !ok || trID == "" {
			return fmt.Errorf("gate3: invalid subject %q", prepared.Record.Subject)
		}
		trSvc, terr := a.ensureTaskRun()
		if terr != nil {
			return terr
		}
		if merr := trSvc.MarkPendingCompleted(trID); merr != nil {
			return merr
		}
		pendingTaskRunID = trID
	}
	if err := svc.CommitDecision(prepared); err != nil { // 4. append
		return err
	}
	if pendingTaskRunID != "" {
		trSvc, terr := a.ensureTaskRun()
		if terr != nil {
			return terr
		}
		if cerr := trSvc.CompleteTaskRun(pendingTaskRunID, prepared.Record.ApprovalID); cerr != nil {
			return cerr
		}
	}
	return nil
}
