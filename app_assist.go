package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/assist"
	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/proc"
	"github.com/slam0504/sdlc-workbench/internal/spec"
)

// assistGen：單一 SpecAssist 一次性執行的 generation（correlation 貫穿其全部事件）。
type assistGen struct {
	correlationID string
	cancel        context.CancelFunc
	done          chan struct{} // teardown 完成後關閉（shutdown reclaim 等待點）
	once          sync.Once
}

// ErrAssistActive：同一 provider 已有 active SpecAssist（獨佔性；第二個請求回此）。
var ErrAssistActive = errors.New("assist already active for provider")

// assistTimeout：單一 one-shot 草擬的上限（timeout 為 once/token 收尾觸發之一）。
const assistTimeout = 3 * time.Minute

// ---- SpecAssist（Task 11：隔離 one-shot 草擬＋lifecycle；Stage A §5.1／§8-risk-1）----

// SpecAssist：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) SpecAssist(provider, purpose, prompt string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.specAssist(provider, purpose, prompt)
}

// SpecAssist 以隔離的一次性 AI 呼叫草擬 spec 內容，帶 provider 端強制的零 workspace
// 變更保證（Claude `--tools ""`／Codex readOnly+never，見 internal/assist）。
//
// lifecycle 不變量：
//   - 獨佔性：每個 provider 至多一個 active；第二個併發請求回 ErrAssistActive。
//   - 交易閘：beginTxn 於啟動（shutdown 後拒新），endTxn 於收尾一次。
//   - shutdown reclaim：shutdown cancel in-flight one-shot、等其收尾（endTxn）
//     後才 Manager.Close（reclaimAssists＋inflight.Wait）。
//   - ownership 隔離：不碰 sessionHosts／a.codexConn（assist runner 為獨立 process）；
//     晚到舊 generation 事件（correlation 不符）丟棄並發 stream_error（fail loud）。
//   - once/token 收尾：result／abort／timeout／shutdown 任一先觸發即收一次。
//
// 事件經 Manager.EmitAssist 出口（scope=session、provider、correlation_id、
// purpose="spec_assist"）——保留稽核＋檔案級 event_id，但**不進 provider slot**
// （前端依 purpose 二次分流，不污染 reducer／Chat／totals）。
func (a *App) specAssist(provider, purpose, prompt string) (string, error) {
	if !knownProvider(provider) {
		return "", fmt.Errorf("unknown provider %q", provider)
	}
	// root context 在任何其他敘述之前取得（同 planAssist 的理由；形狀由
	// TestAssistImplementationsTakeRootContextFirst 驗）。
	ctx, cancel := context.WithTimeout(a.procRoot(), assistTimeout)
	// Pin the assist purpose at the emit boundary (defense in depth): this is the
	// isolated assist lane, so every emitted envelope MUST carry
	// purpose="spec_assist" regardless of the caller-supplied argument. Trusting
	// the caller would let a future caller passing "" or another value leak
	// assist (scope=session) events into the provider slot — restore.go's
	// replayViewWindow buckets by purpose, and EmitAssist has no purpose guard.
	purpose = "spec_assist"
	// B4 確認閘（spec §5.4 固定順序）：外層交易 → knownProvider → root context → purpose pin
	// → 拒絕時一定會執行的 cancel 收尾 → 確認閘 → gen／assistActive／runner。閘門不得插在
	// root context 與 purpose pin 之間（TestAssistImplementationsTakeRootContextFirst）。
	// 拒絕時 gen 尚未建立，所以取消不能依賴 gen 建立之後才安排的 teardown：這裡先 defer cancel()，
	// 拒絕分支再 inline cancel() 一次（CancelFunc 可重複呼叫；通過閘門之後既有的 teardown 再取消
	// 也無害，不需要條件式解除）。拒絕時不登記 gen、不進 assistActive、不執行 runner。
	// 不新增內層 beginTxn。
	defer cancel()
	if gerr := a.requireWorkspaceConfirmed("spec_assist", provider, ""); gerr != nil {
		if h := a.hookAssistGateRejected; h != nil {
			h(ctx)
		}
		cancel()
		return "", gerr
	}
	gen := &assistGen{correlationID: contract.NewULID(time.Now()), cancel: cancel, done: make(chan struct{})}

	// gen（含 cancel）必須早於 beginTxn 進 assistActive——shutdown 的 reclaim
	// 掃描此結構。若 txn 先登記進 inflight、gen 卻尚不可見，reclaim 會掃到空集合、
	// cancel 不到，inflight.Wait 卻等到 assistTimeout（~3min stall）。反轉順序後：
	// 任何會被 inflight.Wait 等到的 assist，其 gen 必已可被 reclaim cancel。
	a.assistMu.Lock()
	if _, exists := a.assistActive[provider]; exists { // 獨佔性：第二個併發請求被拒
		a.assistMu.Unlock()
		cancel()
		return "", ErrAssistActive
	}
	a.assistActive[provider] = gen
	a.assistMu.Unlock()

	if h := a.hookAssistBeforeTxn; h != nil { // 測試 barrier：gen 已可見、txn 未登記
		h()
	}
	// **不再開內層交易**：binding 薄包裝進場時就登記了（見 procRootCtx 的
	// doc）。內外兩層各自 admission 會讓操作做到一半才失敗。

	// once/token 收尾：result／abort／timeout／shutdown 任一先觸發，恰好收一次。
	teardown := func() {
		gen.once.Do(func() {
			cancel()
			a.assistMu.Lock()
			if a.assistActive[provider] == gen {
				delete(a.assistActive, provider)
			}
			a.assistMu.Unlock()
			close(gen.done)
		})
	}
	defer teardown()

	runner, err := a.newAssistRunner(provider)
	if err != nil {
		return gen.correlationID, err
	}

	prov := contract.Provider(provider)
	sink := func(env contract.Envelope) {
		a.assistMu.Lock()
		cur, ok := a.assistActive[provider]
		a.assistMu.Unlock()
		if !ok || cur != gen { // 晚到舊 generation：丟棄並 fail loud（不進 provider slot）
			a.manager.EmitAssist(prov, gen.correlationID, purpose,
				contract.Event{Provider: prov, Kind: contract.KindStreamError,
					Raw: []byte(`{"assist":"stale_generation_event_dropped"}`),
					Err: errors.New("assist: late event from stale generation dropped")})
			return
		}
		a.manager.EmitAssist(prov, gen.correlationID, purpose, assistEnvelopeToEvent(prov, env))
	}
	err = runner.Run(ctx, prompt, sink)
	return gen.correlationID, err
}

// after：claudeTeardown 的 appcore.CloseSequence 等待來源，nil（production）
// 回 appcore.RealAfter；測試以 afterFn 注入受控 timer（見 App 欄位 doc）。
func (a *App) after() appcore.After {
	if a.afterFn != nil {
		return a.afterFn
	}
	return appcore.RealAfter
}

// newAssistRunner：production 造 provider 專屬隔離 one-shot Runner；測試以
// assistRunnerFactory 注入 fake。
func (a *App) newAssistRunner(provider string) (assist.Runner, error) {
	if a.assistRunnerFactory != nil {
		return a.assistRunnerFactory(provider)
	}
	cwd, err := claude.NormalizeCWD(a.workspaceDir)
	if err != nil {
		return nil, err
	}
	if provider == "claude" {
		return assist.NewClaudeAssist(a.claudeCLIPath(), cwd, a.childEnv()), nil
	}
	return assist.NewCodexAssist(a.codexCLIPath(), cwd, a.childEnv()), nil
}

// ---- PlanAssist（Task 11：PlannerAssist 唯讀探索 one-shot；spec §5）----

// nonPlanDirtyPaths 回傳 workspace 中「不在 plan/** 範圍內」的未提交變更路徑
// （staged／unstaged／untracked 皆算，--untracked-files=all 展開目錄到檔案級）。
// 空回傳表示除 plan/** 外整棵樹乾淨——PlannerAssist 唯讀分析的前置條件。
// .workbench/ 是 app state（gate journal 等），不屬受管 code，比照
// assertWorkspaceUnchanged（app_assist_test.go）同一慣例排除，不計入 dirty。
func (a *App) nonPlanDirtyPaths(ctx context.Context) ([]string, error) {
	// process group 收尾（見 proc.Output）：CommandContext 只殺直接 child，
	// 忽略 TERM 的孫程序會讓取消不收斂（reviewer 2026-08-20）。
	out, ex, err := proc.Output(ctx, proc.Config{Binary: "git",
		Args: []string{"-C", a.workspaceDir, "status", "--porcelain", "--untracked-files=all"}})
	if err != nil {
		return nil, fmt.Errorf("assist: git status: %w", err) // 保留 context.Canceled identity
	}
	if ex.Err != nil {
		return nil, fmt.Errorf("assist: git status: %s: %w", strings.TrimSpace(ex.StderrTail), ex.Err) // 保留 typed error
	}
	if ex.Code != 0 {
		return nil, fmt.Errorf("assist: git status: exit %d: %s", ex.Code, strings.TrimSpace(ex.StderrTail))
	}
	var dirty []string
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		p := gitStatusPath(line)
		if p == "" || p == ".workbench" || strings.HasPrefix(p, ".workbench/") {
			continue
		}
		if !spec.PlanScope.Match(p) {
			dirty = append(dirty, p)
		}
	}
	return dirty, nil
}

// gitStatusPath 從 `git status --porcelain` 一行擷取路徑（"XY path" 或 rename
// 的 "XY old -> new" 取新路徑）。與 internal/spec/gitrepo.go 的私有 statusPath
// 邏輯相同——app 層無法引用該未匯出函式，此為此檔唯一需要解析 status 行之處，
// 複製比新增 spec 匯出面來得省事。
func gitStatusPath(line string) string {
	if len(line) < 4 {
		return ""
	}
	rest := line[3:]
	if idx := strings.Index(rest, " -> "); idx >= 0 {
		rest = rest[idx+4:]
	}
	return strings.Trim(rest, "\"")
}

// activeGate1SpecManifestDigest 在 gate.List() 內找 gate1 的 active 項，回傳其
// spec_manifest binding digest；無 active gate1 項回 ok=false。
func activeGate1SpecManifestDigest(entries []GateEntryDTO) (digest string, ok bool) {
	for _, e := range entries {
		if e.Gate != "gate1" || e.State != string(gate.Active) {
			continue
		}
		return e.SpecManifestDigest, true
	}
	return "", false
}

// PlanAssist：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) PlanAssist(provider, prompt string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.planAssist(provider, prompt)
}

// PlanAssist（Task 11：PlannerAssist 唯讀探索 one-shot；spec §5）以隔離的一次
// 性 AI 呼叫唯讀探索 workspace 並草擬 plan YAML。lifecycle 鏡射 SpecAssist
// （corr_id、EmitAssist、reclaim——見其 doc，此處不重複展開），差異僅：
//   - Runner 換唯讀白名單／sandbox（Claude ClaudePlannerArgs／Codex readOnly+
//     never 原樣，見 internal/assist）；
//   - purpose 固定 "plan_draft"（前端依 purpose 二次分流，不進 provider slot）；
//   - 呼叫 runner 前有兩項前置檢查，任一不符即 fail closed、完全不啟動
//     runner／不佔用 assist 獨佔性：
//     (a) 存在 active Gate 1（§5 輸入即其 spec_manifest digest；無則回錯）；
//     (b) workspace 除 plan/** 外無未提交變更（PlannerAssist 需在乾淨 code
//     tree 上分析——plan/** 本身允許 dirty，因為草稿要寫回這裡）。
//
// 通過後把 analysis_base_commit=HEAD（完整 OID）與 active Gate 1 的
// spec_manifest digest 明文注入 prompt 前綴：模型草擬的 plan YAML 之
// analysis_base_commit 欄位須等於此處注入的值（§9 契約，Task 12 的
// VerifyLineage 以此為 lineage 起點）。
func (a *App) planAssist(provider, prompt string) (string, error) {
	if !knownProvider(provider) {
		return "", fmt.Errorf("unknown provider %q", provider)
	}
	// **root context 必須在任何會阻塞的前置工作之前取得**（reviewer 2026-08-20）：
	// 下面的 gate reconcile、gateList、git status、binary SHA、preflight（最多
	// 30s）、escalation journal、HeadCommit 全都會 spawn 子行程或寫檔。先前 ctx
	// 到最後才建立，於是一個忽略 TERM 的 git 就能讓 shutdown 卡在 inflight.Wait
	// ——cancel 根 context 也影響不到還沒拿到它的工作。
	ctx, cancel := context.WithTimeout(a.procRoot(), assistTimeout)
	defer cancel() // 下面成功走到 run 時會把 cancel 交給 gen，這裡的 defer 冪等

	// B4 確認閘（spec §5.4）：root context 與既有的 defer cancel() 之後、ensureGate() 之前。
	// 拒絕時由上面的 defer cancel() 取消本次 context；不登記 gen、不跑 gate／git／preflight／
	// runner。不新增內層 beginTxn。
	if gerr := a.requireWorkspaceConfirmed("plan_assist", provider, ""); gerr != nil {
		if h := a.hookAssistGateRejected; h != nil {
			h(ctx)
		}
		return "", gerr
	}

	if _, err := a.ensureGate(); err != nil {
		return "", err
	}
	entries, err := a.gateList()
	if err != nil {
		return "", err
	}
	specManifestDigest, hasActiveGate1 := activeGate1SpecManifestDigest(entries)
	if !hasActiveGate1 {
		return "", errors.New("assist: 無生效規格核可——先完成 Gate 1")
	}

	dirty, err := a.nonPlanDirtyPaths(ctx)
	if err != nil {
		return "", err
	}
	if len(dirty) > 0 {
		return "", errors.New("assist: workspace 有未提交的非 plan 變更——PlannerAssist 需在乾淨 code tree 上分析")
	}

	// provider capability preflight（M3a.1 Task 7：spec §3.4）：spawn 前驗 pin
	// 版本＋argv 凍結基準。失敗 → fail closed：不啟動 runner、workflowMu 下建
	// hard preflight 項並回明確錯誤；escalation 寫入失敗仍不啟動且錯誤含
	// journal 失敗。重新通過 → 系統解除 preflight key（僅此 key——runtime
	// blocker 的修復條件是一次完整成功 run，見 plannerRuntimeKey doc）。
	pf, pferr := a.planPreflight(ctx, provider)
	// **收尾取消不是 enforcement failure**（reviewer 2026-08-20）：先前把所有
	// preflight error 都包成 ErrEnforcementUnproven 並寫一筆 hard escalation，
	// 於是 shutdown 取消正在跑的 `claude --version` 之後，journal 會留下一筆說
	// 「這個 provider 的 enforcement 前提未證明」的阻擋項——那是錯的，而且是
	// hard 項，使用者無法自行解除。
	//
	// 判準是**根 context**：被 shutdown／使用者取消就原樣回傳（保留
	// context.Canceled 的 identity），只有 preflight 自己那 30 秒 deadline 或真正
	// 的驗證失敗才算 enforcement failure。
	if cerr := ctx.Err(); cerr != nil {
		return "", cerr
	}
	if pferr != nil || !pf.OK {
		reason := pf.Reason
		if pferr != nil {
			reason = pferr.Error()
		}
		failErr := fmt.Errorf("%w：%s preflight 失敗：%s", assist.ErrEnforcementUnproven, provider, reason)
		a.workflowMu.Lock()
		_, cerr := a.escPlannerPreflightFailedLocked(provider, reason)
		a.workflowMu.Unlock()
		if cerr != nil {
			return "", errors.Join(failErr, cerr)
		}
		return "", failErr
	}
	a.workflowMu.Lock()
	rerr := a.escResolveByKeyLocked(plannerPreflightKey(provider), "preflight-pass:"+pf.BinaryDigest)
	a.workflowMu.Unlock()
	if rerr != nil { // 已重新通過但修復解除寫不進去：fail loud（不無聲留下已修復的 blocker）
		return "", rerr
	}

	headOID, err := a.specRepo.HeadCommit()
	if err != nil {
		return "", fmt.Errorf("assist: resolve HEAD: %w", err)
	}
	prompt = fmt.Sprintf(
		"analysis_base_commit=%s\nspec_manifest_digest=%s\n\n"+
			"以上為本次唯讀分析的基準 commit（analysis_base_commit）與目前生效 Gate 1 核可的"+
			" spec manifest digest；產出的 plan YAML 草稿其 analysis_base_commit 欄位須等於"+
			"上述 analysis_base_commit 值。\n\n%s",
		headOID, specManifestDigest, prompt)

	const purpose = "plan_draft"
	gen := &assistGen{correlationID: contract.NewULID(time.Now()), cancel: cancel, done: make(chan struct{})}

	// 同 SpecAssist：gen 先入 assistActive 才 beginTxn（shutdown reclaim 窗口
	// 不變量，見 SpecAssist doc）。共用同一張 a.assistActive／同一把 a.assistMu
	// ——每個 provider 至多一個 active（SpecAssist／PlanAssist 共用同一獨佔性
	// 與 reclaim 基礎設施，reclaimAssists 無需另行改動即涵蓋兩者）。
	a.assistMu.Lock()
	if _, exists := a.assistActive[provider]; exists {
		a.assistMu.Unlock()
		cancel()
		return "", ErrAssistActive
	}
	a.assistActive[provider] = gen
	a.assistMu.Unlock()

	if h := a.hookAssistBeforeTxn; h != nil {
		h()
	}
	// **不再開內層交易**：binding 薄包裝進場時就登記了（見 procRootCtx 的
	// doc）。內外兩層各自 admission 會讓操作做到一半才失敗。

	teardown := func() {
		gen.once.Do(func() {
			cancel()
			a.assistMu.Lock()
			if a.assistActive[provider] == gen {
				delete(a.assistActive, provider)
			}
			a.assistMu.Unlock()
			close(gen.done)
		})
	}
	defer teardown()

	runner, err := a.newPlanAssistRunner(provider)
	if err != nil {
		return gen.correlationID, err
	}

	prov := contract.Provider(provider)
	sink := func(env contract.Envelope) {
		a.assistMu.Lock()
		cur, ok := a.assistActive[provider]
		a.assistMu.Unlock()
		if !ok || cur != gen { // 晚到舊 generation：丟棄並 fail loud（不進 provider slot）
			a.manager.EmitAssist(prov, gen.correlationID, purpose,
				contract.Event{Provider: prov, Kind: contract.KindStreamError,
					Raw: []byte(`{"assist":"stale_generation_event_dropped"}`),
					Err: errors.New("assist: late event from stale generation dropped")})
			return
		}
		a.manager.EmitAssist(prov, gen.correlationID, purpose, assistEnvelopeToEvent(prov, env))
	}
	err = runner.Run(ctx, prompt, sink)
	// 誤分類禁止（§3.4）：preflight 通過後的 runner 啟動失敗／逾時是一般錯誤，
	// 不建 enforcement 項；只有 typed *EnforcementViolation（Codex 在
	// readOnly+never 下仍送 escalation/approval request）才建 runtime hard 項。
	var viol *assist.EnforcementViolation
	switch {
	case errors.As(err, &viol):
		a.workflowMu.Lock()
		_, cerr := a.escPlannerRuntimeViolationLocked(viol.Provider, viol.Detail)
		a.workflowMu.Unlock()
		if cerr != nil { // fail loud：違規發生但 journal 寫不進去，錯誤要帶出來
			err = errors.Join(err, cerr)
		}
	case err == nil:
		// runtime blocker 修復條件（spec §3.4 erratum 2026-08-14）：一次完整
		// PlanAssist 成功結束、全程無 violation——此刻才系統解除。一般錯誤／
		// 逾時／取消不會走到這裡（err != nil），blocker 續留。
		a.workflowMu.Lock()
		rerr := a.escResolveByKeyLocked(plannerRuntimeKey(provider), "clean-run:"+gen.correlationID)
		a.workflowMu.Unlock()
		if rerr != nil { // 已修復但解除寫不進去：fail loud（blocker 續留、錯誤帶出）
			err = rerr
		}
	}
	return gen.correlationID, err
}

// planPreflight（§3.4）：provider 的 PlanAssist spawn 前 capability preflight，
// 帶 digest-keyed 快取（見 preflightCache 欄位 doc）。cache miss 時 hash 會在
// Preflight* 內重算一次——只發生在 miss，維持單一實作比省一次 hash 值得。
func (a *App) planPreflight(ctx context.Context, provider string) (assist.PreflightResult, error) {
	bin := a.claudeCLIPath()
	if provider == "codex" {
		bin = a.codexCLIPath()
	}
	digest, err := assist.BinarySHA256(ctx, bin)
	if err != nil {
		return assist.PreflightResult{Provider: provider, BinaryPath: bin}, err
	}
	key := bin + "|" + digest
	a.preflightMu.Lock()
	cached, hit := a.preflightCache[key]
	a.preflightMu.Unlock()
	if hit {
		return cached, nil
	}
	var res assist.PreflightResult
	if provider == "claude" {
		res, err = assist.PreflightClaude(ctx, bin, assist.ClaudePlannerArgs())
	} else {
		res, err = assist.PreflightCodex(ctx, bin)
	}
	if err == nil && res.OK { // 只快取 OK：失敗每次重驗（恢復即刻可見）
		// key 用 res.BinaryDigest（Preflight* 驗證當下同一次 hash 的結果），
		// 不用上面 lookup 用的 digest——兩次 hash 之間 binary 若被抽換，存入
		// 的 key 仍與驗證結果自洽，抽換後的 binary 下次 lookup 必 miss 重驗。
		a.preflightMu.Lock()
		a.preflightCache[bin+"|"+res.BinaryDigest] = res
		a.preflightMu.Unlock()
	}
	return res, err
}

// newPlanAssistRunner：production 造 provider 專屬唯讀 PlannerAssist Runner；
// 測試沿用 assistRunnerFactory 注入 fake（同 newAssistRunner 的注入點——單一
// factory 欄位涵蓋 SpecAssist／PlanAssist 兩條 one-shot 路徑）。
func (a *App) newPlanAssistRunner(provider string) (assist.Runner, error) {
	if a.assistRunnerFactory != nil {
		return a.assistRunnerFactory(provider)
	}
	cwd, err := claude.NormalizeCWD(a.workspaceDir)
	if err != nil {
		return nil, err
	}
	if provider == "claude" {
		return assist.NewClaudePlanner(a.claudeCLIPath(), cwd, a.childEnv()), nil
	}
	return assist.NewCodexPlanner(a.codexCLIPath(), cwd, a.childEnv()), nil
}

// reclaimAssists：shutdown 對 in-flight SpecAssist 的收束——cancel 每個 active
// generation（runner 界限內退出 → teardown 清 active＋endTxn＋close done）。
// 必須早於 inflight.Wait（assist 持 txn，否則 Wait 死等）與 Manager.Close
// （稽核收尾在 sink 關閉前完成）。bounded 由 runner 尊重 ctx（proc TermGrace）保證。
// procRoot：**所有可取消子行程工作**的根 context（assist run、gate 的 git 呼叫、
// preflight 的 --version 探測）。惰性建立；shutdown 之後回一個已 cancel 的。
func (a *App) procRoot() context.Context {
	a.assistMu.Lock()
	defer a.assistMu.Unlock()
	if a.procRootCtx == nil {
		a.procRootCtx, a.procRootCancel = context.WithCancel(context.Background())
	}
	return a.procRootCtx
}

// cancelProcRoot：cancel 根 context，並保證之後建立的工作也拿到已 cancel 的那一份
// （收尾後才進場的子行程不得真的跑起來）。
func (a *App) cancelProcRoot() {
	a.assistMu.Lock()
	if a.procRootCtx == nil {
		a.procRootCtx, a.procRootCancel = context.WithCancel(context.Background())
	}
	cancel := a.procRootCancel
	a.assistMu.Unlock()
	cancel()
}

// reclaimAssists：cancel 根 context（權威手段）＋ 逐一 cancel 已登記的 gen
// （補強，讓已在跑的那些立即收到訊號而不必等 ctx 傳播）。
func (a *App) reclaimAssists() {
	a.cancelProcRoot()
	a.assistMu.Lock()
	gens := make([]*assistGen, 0, len(a.assistActive))
	for _, g := range a.assistActive {
		gens = append(gens, g)
	}
	a.assistMu.Unlock()
	for _, g := range gens {
		g.cancel()
	}
}

// assistEnvelopeToEvent：Runner 送出的 envelope → Event（EmitAssist 於出口重蓋
// 檔案級 event_id／ts／scope／correlation／purpose）。rich 內容原樣保留。
func assistEnvelopeToEvent(prov contract.Provider, env contract.Envelope) contract.Event {
	ev := contract.Event{
		Provider:  prov,
		Kind:      contract.Kind(env.Kind),
		SessionID: env.SessionID,
		Role:      env.Role,
		Text:      env.Text,
		Thinking:  env.Thinking,
		IsError:   env.IsError,
		CostUSD:   env.CostUSD,
		Usage:     env.Usage,
		Raw:       []byte(env.Raw),
	}
	if env.Error != "" {
		ev.Err = errors.New(env.Error)
	}
	if len(ev.Raw) == 0 { // Wrap 對空 Raw 無妨，但保守給合法 JSON
		ev.Raw = []byte(`{}`)
	}
	return ev
}
