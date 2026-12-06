package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/plan"
)

// ---- Evidence run（Task 20：M3a §4-5，wraps internal/evidence）----

// RegisterMutation：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) RegisterMutation(taskRef, patch string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.registerMutation(taskRef, patch)
}

// RegisterMutation 把一份 negative_control 用的 patch 存進 evidence CAS
// store，再把描述它的 Mutation 記錄 append 進 evidence journal，回傳新產生的
// mutation_id。RunEvidence 的 negative_control 路徑只接受 mutation_id（不接受
// 原始 patch bytes）——patch 內容一律經由此登記，落盤與可稽核的紀錄同時成立
// （鏡射 Task 17 CAS＋Task 20 journal 的既定順序：CAS 先落盤才 append）。
func (a *App) registerMutation(taskRef, patch string) (string, error) {
	// nil journal 有兩種成因（真的沒初始化／遷移中止讓 startupEvidence 沒跑），
	// 所以檢查排在交易閘之後——同 RunEvidence。
	if a.evidenceJournal == nil {
		return "", errors.New("evidence: not initialized")
	}
	digest, _, err := evidence.PutCAS(a.evidenceCASDir, []byte(patch))
	if err != nil {
		return "", fmt.Errorf("evidence: put mutation patch in CAS: %w", err)
	}
	m := evidence.Mutation{
		MutationID: contract.NewULID(time.Now()),
		TaskRef:    taskRef,
		Digest:     digest,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := a.evidenceJournal.AppendMutation(m); err != nil {
		return "", fmt.Errorf("evidence: append mutation: %w", err)
	}
	return m.MutationID, nil
}

// ErrStaleGeneration：RunEvidence 的 CAS 換版失敗——呼叫端（TcaWorkspace）
// 讀取 active Gate 2 approval 當下的 approval_id（expectedGate2ApprovalID）到
// 這次呼叫實際取得 workflowMu 之間，那筆 approval 已被換版（gate2 supersede：
// 新 SubmitPlanForApproval→GateDecide 核可）。錯誤訊息前端原文顯示（§3.3.2）。
var ErrStaleGeneration = errors.New("evidence: gate2 approval changed since view was loaded")

// RunEvidence：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) RunEvidence(expectedGate2ApprovalID, planID, taskID, testCommit, kind, mutationID string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.runEvidence(expectedGate2ApprovalID, planID, taskID, testCommit, kind, mutationID)
}

// RunEvidence 同步執行 planID/taskID 已核可（Gate 2 active）的 TestContract，
// 對 testCommit 的 committed tree 產生一筆 EvidenceRun，回傳 evidence_id。
// kind="negative_control" 時 mutationID 必填，其登記的 patch（RegisterMutation）
// 會被套用；kind="expected_red" 時 mutationID 必須為空（evidence.Run 本身拒絕
// 帶 mutation 的 expected_red，見 runner.go）。
//
// expectedGate2ApprovalID：呼叫端（TcaWorkspace）觀察到的 active Gate 2
// approval_id 快照——RunEvidence 以它跟自己在 workflowMu 下重讀的權威值做 CAS
// 比對（§3.3.2）：不符即代表使用者按下按鈕後、這次呼叫真正取得 workflowMu
// 之前，該 plan 的 Gate 2 已換版，回 ErrStaleGeneration，且**零 side
// effect**——不發 started event、不載入 mutation、不建 worktree（凍結順序見
// 下方 Step 2 分段）。
//
// Lifecycle ownership（task-20-brief.md 凍結，不依賴 Task 24 的
// workflowMu）：beginTxn() 是 shutdown gate 的入場點（沿 app.go:152 慣例，
// shutdown 後拒新 run）；執行 context 衍生自 a.ctx（app 的 shutdown-scoped
// context，同 SpecAssist／StartSession 的既定用法），供 reclaimEvidenceRuns
// 手動 cancel。evidence.Run 內部才會 mint evidence_id（ulid callback），所以
// active-run registry 的登記時機挪進 ulid callback 本身。
//
// beginTxn 成功到 ulid callback 執行之間，evidence.Run 已經先跑了
// LoadAt／LoadOracleAt／VerifyLineage／OracleDigestAt 這串 git 呼叫——這段
// 窗口 evidenceActive 還沒有這筆 run 的登記，若 shutdown 的 reclaimEvidenceRuns
// snapshot 剛好落在這裡，它會拿到空清單、cancel 永遠送不到這個 run（review
// M1）。ulid callback 因此在登記進 a.evidenceActive 之後，於 shutMu 下複查
// a.shuttingDown：若已經在 shutdown 中（不論 reclaimEvidenceRuns 是否已經跑
// 過、還是根本還沒開始），就自我 cancel——不依賴任何人「之後」再來 cancel
// 一次，因為 reclaimEvidenceRuns 那一次性的 snapshot 可能已經錯過。
// registry 移除與 journal finalize（AppendEvidenceRun）在同一個 evidenceMu
// 臨界區內完成：這是「恰一次 finalize」的落點。若 ctx 在 Run 返回時已被取消
// （shutdown reclaim 或上述自我 cancel 造成），即使 evidence.Run 本身回傳了
// 一筆語意完整的 EvidenceRun（ctx 取消走的是 abortReason="context
// canceled"，不是 Go error），也視為未完成、不 finalize——一個被 shutdown
// 中止的 run 不能被當成有效證據收進 journal。
//
// M3a.1 T8（§3.3.2）凍結順序：beginTxn → workflowMu.Lock → 讀取並固定
// 權威 active gate2 approval_id／plan_commit（GateList 挪到 beginTxn 之
// 後、workflowMu 下讀——不再信任呼叫前的快照）→ CAS 比對 expected（不符→
// Unlock→endTxn→ErrStaleGeneration）→ workflowMu.Unlock → Step 2b：
// shutMu 下重查 shuttingDown（沿 pre-ulid 窗自我 cancel 先例——CAS 通過後到
// started event 之間若 shutdown 已開始，零副作用返回，不指望 ulid callback
// 那次複查還來得及，因為這個 run 這時甚至還沒發過 started event）→ started
// event／mutation 載入／worktree 建立／run → finalize → endTxn。
// runEvidenceCASHook（測試 seam，沿 decideBarrierHook 命名慣例）在
// beginTxn 成功後、workflowMu.Lock 前觸發——特意早於 Lock，讓 hook 內部
// 可呼叫 GateDecide 之類同樣取 workflowMu 的操作換版，而不會跟本呼叫自己的
// Lock 死鎖。
func (a *App) runEvidence(expectedGate2ApprovalID, planID, taskID, testCommit, kind, mutationID string) (string, error) {
	if kind != "expected_red" && kind != "negative_control" {
		return "", fmt.Errorf("evidence: unknown kind %q", kind)
	}
	if kind == "negative_control" {
		if mutationID == "" {
			return "", errors.New("evidence: negative_control requires a mutation_id")
		}
	} else if mutationID != "" {
		return "", errors.New("evidence: expected_red must not carry a mutation_id")
	}

	// **排在交易閘之後**：evidenceJournal 為 nil 有兩種成因——真的沒初始化，
	// 以及遷移中止讓 startupEvidence 根本沒跑。後者要回「遷移未完成」，回
	// 「not initialized」等於把使用者該處理的事藏起來（reviewer 2026-08-19 P1）。
	if a.evidenceJournal == nil {
		return "", errors.New("evidence: not initialized")
	}
	if slotTok, aerr := a.ensureAdmission().AcquireEvidenceSlot(); aerr != nil {
		return "", aerr
	} else {
		defer slotTok.Release()
	}

	if h := a.runEvidenceCASHook; h != nil { // 測試 seam：見上方函式 doc
		h()
	}

	a.workflowMu.Lock()
	entries, err := a.gateListReconciled()
	if err != nil {
		a.workflowMu.Unlock()
		return "", err
	}
	approvalID, aok := activeGate2ApprovalID(entries, planID)
	planCommit, pok := activeGate2PlanCommit(entries, planID)
	if !aok || !pok {
		a.workflowMu.Unlock()
		return "", fmt.Errorf("evidence: no active Gate 2 approval for plan %q", planID)
	}
	if approvalID != expectedGate2ApprovalID { // CAS：不符即換版，零 side effect
		a.workflowMu.Unlock()
		return "", ErrStaleGeneration
	}
	a.workflowMu.Unlock()

	// Step 2b（review M1 pre-ulid 窗自我 cancel 的同一先例）：CAS 通過後、
	// started event 之前重查 shutdown——已進 shutdown 即零副作用返回，不發
	// started、不載入 mutation、不建 worktree。
	a.shutMu.Lock()
	shuttingDown := a.phase == phaseShuttingDown
	a.shutMu.Unlock()
	if shuttingDown {
		return "", errors.New("app shutting down")
	}

	var mutationPatch []byte
	if kind == "negative_control" {
		m, merr := a.evidenceJournal.GetMutation(mutationID)
		if merr != nil {
			return "", fmt.Errorf("evidence: load mutation %q: %w", mutationID, merr)
		}
		patch, oerr := evidence.OpenCAS(a.evidenceCASDir, m.Digest)
		if oerr != nil {
			return "", fmt.Errorf("evidence: open mutation patch: %w", oerr)
		}
		mutationPatch = patch
	}

	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()

	a.manager.EmitWorkspace(evidenceRunEventKind, nil, map[string]any{
		"phase": "started", "plan_id": planID, "task_id": taskID,
		"kind": kind, "test_commit": testCommit, "gate2_approval_id": approvalID,
	})

	var evidenceID string
	ulidFn := func() string {
		id := contract.NewULID(time.Now())
		a.evidenceMu.Lock()
		a.evidenceActive[id] = cancel
		a.evidenceMu.Unlock()
		evidenceID = id

		// review M1：登記後立刻複查 shuttingDown——若 shutdown 已經開始（不論
		// reclaimEvidenceRuns 的 snapshot 是落在登記之前還是之後），自我
		// cancel，不指望還會有第二次 reclaim 機會來 cancel 這筆剛登記的 run。
		a.shutMu.Lock()
		shuttingDown := a.phase == phaseShuttingDown
		a.shutMu.Unlock()
		if shuttingDown {
			cancel()
		}
		return id
	}
	nowFn := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	ld := evidence.ContextLoader(a.planLoader)
	if a.evidenceContextLoaderOverride != nil { // 測試注入：見 evidenceContextLoaderOverride 欄位 doc
		ld = a.evidenceContextLoaderOverride
	}
	rs := evidence.RunSpec{
		Kind: kind, PlanID: planID, TaskID: taskID,
		PlanCommit: planCommit, TestCommit: testCommit, MutationPatch: mutationPatch,
	}
	run, runErr := evidence.Run(ctx, a.workspaceDir, a.evidenceCASDir, a.evidenceRegistryPath,
		ld, rs, ulidFn, nowFn)
	if runErr == nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			runErr = fmt.Errorf("evidence: run canceled: %w", ctxErr)
		}
	}

	a.evidenceMu.Lock()
	if evidenceID != "" {
		delete(a.evidenceActive, evidenceID)
	}
	var appendErr error
	if runErr == nil {
		appendErr = a.evidenceJournal.AppendEvidenceRun(run)
	}
	a.evidenceMu.Unlock()

	finalErr := runErr
	if finalErr == nil {
		finalErr = appendErr
	}

	// Task 24（§3.8 (5)(6)(7)＋A8）：finalize 成功（run 已 durable）才接線
	// escalation 自動來源。workflowMu 在 evidenceMu 臨界區之外另取（lock
	// ordering：兩把鎖不巢狀，見 workflowMu 欄位 doc）；escalation 寫入失敗
	// fail loud——run 記錄本身已 durable，但自動來源沒記上不得無聲。
	if finalErr == nil {
		if escErr := a.wireEvidenceEscalation(planID, taskID, kind, evidenceID, run.Result); escErr != nil {
			finalErr = escErr
		}
	} else if runErr != nil && ctx.Err() == nil {
		// review Medium（§3.8 (5) 環境錯誤子類補洞）：command 無法啟動等
		// runner-level error 不產 EvidenceRun（journal 未寫、上面的 result 分流
		// 走不到）——同 key 開 evidence-error 項，key 同構故 A8 的「同 key 新
		// run passed → resolveByKey」自然涵蓋解除。shutdown cancel
		// （ctx.Err()!=nil）不開項：那是 reclaim，不是環境錯誤。appendErr
		// （runErr==nil 但 journal 寫入失敗）也不在此開項——那屬 (8)
		// journal-degraded，由 reconcileLocked 的掃描補建。
		a.workflowMu.Lock()
		_, cerr := a.escCreateSystemLocked("evidence-error:"+planID+"/"+taskID+"/"+kind,
			"tca:"+planID+"/"+taskID, false,
			"evidence run（"+kind+"）啟動失敗："+runErr.Error(), "run:"+planID+"/"+taskID+"/"+kind)
		a.workflowMu.Unlock()
		if cerr != nil {
			finalErr = errors.Join(finalErr, cerr)
		}
	}

	payload := map[string]any{
		"phase": "finished", "evidence_id": evidenceID,
		"plan_id": planID, "task_id": taskID, "kind": kind, "gate2_approval_id": approvalID,
	}
	if finalErr != nil {
		payload["error"] = finalErr.Error()
	} else {
		payload["result"] = run.Result
	}
	a.manager.EmitWorkspace(evidenceRunEventKind, nil, payload)

	if finalErr != nil {
		return "", finalErr
	}
	return evidenceID, nil
}

// evidenceRunEventKind：RunEvidence 進度事件的 EmitWorkspace kind——additive
// only（每次呼叫各發一筆 started／finished，從不覆寫既有事件）。
const evidenceRunEventKind = "evidence_run"

// EvidenceGet：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) EvidenceGet(evidenceID string) (evidence.EvidenceRun, error) {
	if err := a.beginTxn(); err != nil {
		return evidence.EvidenceRun{}, err
	}
	defer a.endTxn()
	return a.evidenceGet(evidenceID)
}

// EvidenceGet 回傳 journal 內 evidenceID 對應的完整 EvidenceRun（含 journal
// 重播後重建的紀錄）。
func (a *App) evidenceGet(evidenceID string) (evidence.EvidenceRun, error) {
	if a.evidenceJournal == nil {
		return evidence.EvidenceRun{}, errors.New("evidence: not initialized")
	}
	return a.evidenceJournal.Get(evidenceID)
}

// CommitInfo is a single candidate for TcaWorkspace's test_commit dropdown
// (Task 22): OID/Subject only — the UI shows a short OID + subject, the full
// value goes into ValidateTestCommit/RunEvidence untouched.
type CommitInfo struct {
	OID     string `json:"oid"`
	Subject string `json:"subject"`
}

// ValidateTestCommit：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) ValidateTestCommit(planID, taskID, testCommit string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.validateTestCommit(planID, taskID, testCommit)
}

// ValidateTestCommit is the UI's pre-flight lineage check (Task 22, §6/A4):
// before spending a worktree checkout + command run on RunEvidence, let
// TcaWorkspace surface a plan_commit..testCommit lineage error immediately.
// It reuses exactly the checks evidence.Run performs before ever touching a
// worktree — LoadAt (task must exist in the committed plan) and
// LoadOracleAt+plan.VerifyLineage (every path touched in that range must
// stay within the declared oracle surface) — against the same active Gate 2
// plan_commit RunEvidence trusts (activeGate2PlanCommit), never the
// caller-supplied testCommit's own ancestry. Validate only: no worktree, no
// command execution.
func (a *App) validateTestCommit(planID, taskID, testCommit string) error {
	entries, err := a.gateList()
	if err != nil {
		return err
	}
	planCommit, ok := activeGate2PlanCommit(entries, planID)
	if !ok {
		return fmt.Errorf("evidence: no active Gate 2 approval for plan %q", planID)
	}
	pl, _, err := a.planLoader.LoadAt(planCommit, planID)
	if err != nil {
		return err
	}
	found := false
	for _, t := range pl.Tasks {
		if t.ID == taskID {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("evidence: task %q not found in plan %q at %s", taskID, planID, planCommit)
	}
	oracleDecl, err := a.planLoader.LoadOracleAt(planCommit)
	if err != nil {
		return err
	}
	return plan.VerifyLineage(a.planGit, planCommit, testCommit, oracleDecl.Match)
}

// EvidenceCommitCandidates：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) EvidenceCommitCandidates(planID string) ([]CommitInfo, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.evidenceCommitCandidates(planID)
}

// EvidenceCommitCandidates lists the most recent commits after the active
// Gate 2 plan_commit (Task 22): the data source for TcaWorkspace's
// test_commit dropdown — `git log --format=%H%x00%s -n 20 <plan_commit>..HEAD`,
// newest first (git log's default order). Returns an empty (non-nil) slice
// when the range has no commits, never nil, so the frontend can render it
// without a null-check.
func (a *App) evidenceCommitCandidates(planID string) ([]CommitInfo, error) {
	entries, err := a.gateList()
	if err != nil {
		return nil, err
	}
	planCommit, ok := activeGate2PlanCommit(entries, planID)
	if !ok {
		return nil, fmt.Errorf("evidence: no active Gate 2 approval for plan %q", planID)
	}
	out, err := a.planGit.Git("log", "--format=%H%x00%s", "-n", "20", planCommit+"..HEAD")
	if err != nil {
		return nil, err
	}
	return parseCommitCandidates(out), nil
}

// parseCommitCandidates parses `git log --format=%H%x00%s` output (one
// "<oid>\x00<subject>" record per line, newline-delimited — git log's
// default record separator, unlike the -z NUL-delimited format
// plan.VerifyLineage's diff parsing needs).
func parseCommitCandidates(out []byte) []CommitInfo {
	trimmed := strings.TrimRight(string(out), "\n")
	if trimmed == "" {
		return []CommitInfo{}
	}
	lines := strings.Split(trimmed, "\n")
	result := make([]CommitInfo, 0, len(lines))
	for _, ln := range lines {
		parts := strings.SplitN(ln, "\x00", 2)
		ci := CommitInfo{OID: parts[0]}
		if len(parts) > 1 {
			ci.Subject = parts[1]
		}
		result = append(result, ci)
	}
	return result
}

// tcaBindings assembles the six §3.4 required test_contract_approval
// bindings (Task 21). gate2ApprovalID/gate2RecordDigest/gate2BaseCommitDigest
// anchor this contract to the specific gate2 ApprovalRecord it was decided
// under (§3.0); the evidence_run/mutation digests are read straight from
// already-computed journal/CAS values — SubmitTestContract never re-derives
// or pre-validates them itself, that is entirely TCAPolicy's job.
func tcaBindings(gate2ApprovalID, gate2RecordDigest, gate2BaseCommitDigest string,
	testCommit, oracleSurfaceDigest string,
	redEvidenceID, redDigest, negEvidenceID, negDigest, mutationID, mutationDigest string) []gate.Binding {
	return []gate.Binding{
		{Kind: "gate2_approval", Ref: "approval:" + gate2ApprovalID, Digest: gate2RecordDigest},
		{Kind: "base_commit", Ref: "plan_commit", Digest: gate2BaseCommitDigest},
		{Kind: "oracle_surface", Ref: testCommit, Digest: oracleSurfaceDigest},
		{Kind: "evidence_run", Role: "expected_red", Ref: redEvidenceID, Digest: redDigest},
		{Kind: "evidence_run", Role: "negative_control", Ref: negEvidenceID, Digest: negDigest},
		{Kind: "mutation", Ref: mutationID, Digest: mutationDigest},
	}
}

// SubmitTestContract：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) SubmitTestContract(planID, taskID, testCommit, expectedRedID, negativeControlID, mutationID string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.submitTestContract(planID, taskID, testCommit, expectedRedID, negativeControlID, mutationID)
}

// SubmitTestContract 送出 TCA（test_contract_approval）核可申請（Task 21，
// §3.4）：讀 active gate2（subject="plan:"+planID）取得其完整 ApprovalRecord
// ——gate2_approval binding 的 ref/digest 來源，base_commit binding 原樣複製
// 其 base_commit（§3.0 錨定，TCAPolicy.BuildDecision 另外覆核兩者相符）；再讀
// expectedRedID／negativeControlID 兩筆 EvidenceRun（EvidenceRunDigest 現算）
// 與 mutationID 的 Mutation（digest 直接取 CAS digest），組六筆 bindings 後
// Submit——bindings 本身是否彼此一致（role/kind、兩筆 passed、descriptor 等）
// 全交給 TCAPolicy.ValidateRequest／BuildDecision，這裡只負責組裝已有的值。
func (a *App) submitTestContract(planID, taskID, testCommit, expectedRedID, negativeControlID, mutationID string) (string, error) {
	svc, err := a.ensureGate()
	if err != nil {
		return "", err
	}
	if a.evidenceJournal == nil {
		return "", errors.New("evidence: not initialized")
	}

	entries, err := a.gateList()
	if err != nil {
		return "", err
	}
	gate2ApprovalID, ok := activeGate2ApprovalID(entries, planID)
	if !ok {
		return "", fmt.Errorf("evidence: no active Gate 2 approval for plan %q", planID)
	}
	gate2Rec, _, err := svc.Lookup(gate2ApprovalID)
	if err != nil {
		return "", err
	}
	if gate2Rec == nil {
		return "", fmt.Errorf("gate: gate2 approval %q has no record", gate2ApprovalID)
	}
	gate2RecordDigest, err := gate.RecordDigest(*gate2Rec)
	if err != nil {
		return "", err
	}
	gate2BaseCommitDigest := bindingDigest(gate2Rec.Bindings, "base_commit")

	redRun, err := a.evidenceJournal.Get(expectedRedID)
	if err != nil {
		return "", fmt.Errorf("evidence: load expected_red evidence %q: %w", expectedRedID, err)
	}
	redDigest, err := evidence.EvidenceRunDigest(redRun)
	if err != nil {
		return "", err
	}
	negRun, err := a.evidenceJournal.Get(negativeControlID)
	if err != nil {
		return "", fmt.Errorf("evidence: load negative_control evidence %q: %w", negativeControlID, err)
	}
	negDigest, err := evidence.EvidenceRunDigest(negRun)
	if err != nil {
		return "", err
	}
	m, err := a.evidenceJournal.GetMutation(mutationID)
	if err != nil {
		return "", fmt.Errorf("evidence: load mutation %q: %w", mutationID, err)
	}

	bindings := tcaBindings(gate2ApprovalID, gate2RecordDigest, gate2BaseCommitDigest,
		testCommit, redRun.OracleSurfaceDigest,
		expectedRedID, redDigest, negativeControlID, negDigest, mutationID, m.Digest)
	return a.submitGateRequest(svc, "test_contract_approval", "task:"+planID+"/"+taskID, bindings)
}

// reclaimEvidenceRuns：shutdown 對 in-flight RunEvidence 的收束——cancel 每個
// active run 的 context（鏡射 reclaimAssists，task-20-brief.md 凍結順序：必須
// 早於 inflight.Wait，RunEvidence 持 txn，否則長時 runner 會讓 Wait 死等）。
// runner 的 ctx cancel 路徑（evidence.Run→runCommand）負責收拾 process group
// 與 worktree；下次啟動的 CleanupOrphans／CleanOrphanTemps 兜底任何未收乾淨
// 的殘留（見 startupEvidence）。
func (a *App) reclaimEvidenceRuns() {
	a.evidenceMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(a.evidenceActive))
	for _, c := range a.evidenceActive {
		cancels = append(cancels, c)
	}
	a.evidenceMu.Unlock()
	for _, c := range cancels {
		c()
	}
}
