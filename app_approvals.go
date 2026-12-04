package main

import (
	"errors"
	"fmt"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/approval"
	"github.com/slam0504/sdlc-workbench/internal/contract"
)

// pendingApproval：等待使用者裁決的 approval。wsid 是提出請求的那個 workspace
// session（M3b §3.3）——多 session 之後 provider 不再足以定位 approval 該回哪個
// slot／哪個 broker，決議事件必須發回原 session。
type pendingApproval struct {
	wsid     appcore.WSID
	provider string
	resolve  func(allow bool, reason string) error
}

// ---- approvals（雙 provider 共用 UI 流；envelope 一律經 Manager）----

func (a *App) registerApproval(id string, w appcore.WSID, provider string, resolve func(bool, string) error) {
	a.apprMu.Lock()
	a.apprPending[id] = &pendingApproval{wsid: w, provider: provider, resolve: resolve}
	a.apprOrder = append(a.apprOrder, id)
	a.apprMu.Unlock()
}

// removeApprOrderLocked：從 apprOrder 移除 id——呼叫端須持有 apprMu，且與
// apprPending 的刪除同一把鎖內完成，避免 promotionOrder 短暫看到已從 map 消失
// 但仍留在 order 裡的 id。找不到（例如重複刪除）視為 no-op。
func (a *App) removeApprOrderLocked(id string) {
	for i, oid := range a.apprOrder {
		if oid == id {
			a.apprOrder = append(a.apprOrder[:i], a.apprOrder[i+1:]...)
			return
		}
	}
}

// promotionOrder：目前 pending approval 的登記順序快照（§3.6.4：多筆待核可
// FIFO promotion）——供前端／呼叫端決定同時有多筆待核可時該先顯示哪一筆。
func (a *App) promotionOrder() []string {
	a.apprMu.Lock()
	defer a.apprMu.Unlock()
	out := make([]string, len(a.apprOrder))
	copy(out, a.apprOrder)
	return out
}

// pendingByID：唯讀查詢 pending approval（不移除；ResolveApproval 才是消費端）。
func (a *App) pendingByID(id string) *pendingApproval {
	a.apprMu.Lock()
	defer a.apprMu.Unlock()
	return a.apprPending[id]
}

// ResolveApproval：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) ResolveApproval(id string, allow bool, reason string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.resolveApproval(id, allow, reason)
}

// freezeImplementationSession——B5 spec §4.2(1)(b)(2)：freeze latch 設定端。
// caller 必須持有 workflowMu（單一寫入者）。鎖序固定：manager 鎖 →
// apprMu（同持，FreezeTurns 的 during 窗口內取得）→ 設兩旗標＋原子 drain
// → 逆序釋放 → 鎖外逐筆 resolve(false)（best-effort：失敗合併回傳＋不
// 回滾旗標——旗標與 drain 是不可回滾的記憶體操作，resolve 失敗不解除
// freeze）。除本路徑外，任何程式不得同時持有 manager 鎖與 apprMu。
func (a *App) freezeImplementationSession(w appcore.WSID, reason string) error {
	var drained []*pendingApproval
	err := a.manager.FreezeTurns(w, func() {
		a.apprMu.Lock()
		defer a.apprMu.Unlock()
		a.apprFrozen[w] = true
		for id, p := range a.apprPending {
			if p.wsid != w {
				continue
			}
			drained = append(drained, p)
			delete(a.apprPending, id)
			a.removeApprOrderLocked(id) // 與 apprPending 同鎖內同步刪除，避免 apprOrder 短暫不一致
		}
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range drained {
		if rerr := p.resolve(false, reason); rerr != nil { // 沿 denyApprovalsForRemove 鎖外逐筆呼叫的既有慣例
			errs = append(errs, rerr)
		}
	}
	return errors.Join(errs...) // 合併回報；不回滾旗標
}

func (a *App) resolveApproval(id string, allow bool, reason string) error {
	a.apprMu.Lock()
	p, ok := a.apprPending[id]
	if !ok {
		a.apprMu.Unlock()
		return fmt.Errorf("no pending approval %s (timed out?)", id) // 既有 not-found 錯誤形狀不變
	}
	// B6 Task 9（B5 spec §4.2(2)(3)）：freeze latch 檢查——線性化點＝apprMu
	// 臨界區內、p.resolve 呼叫前完成。旗標僅阻擋 allow=true；deny 永遠合
	// 法，因此放在「找到 pending」與「自 map 移除」之間，且只在 allow 分
	// 支短路。frozen-allow 分支刻意不移除 pending：同一筆之後仍可被 deny。
	if allow && a.apprFrozen[p.wsid] {
		a.apprMu.Unlock()
		return fmt.Errorf("app: approval %s session frozen (fail closed)，僅可 deny", id)
	}
	delete(a.apprPending, id)
	a.removeApprOrderLocked(id)
	a.apprMu.Unlock()
	err := p.resolve(allow, reason)
	// 廣播 dismiss：dev 模式（原生視窗＋browser devserver）或多視窗下，
	// 未按下按鈕的前端也要收掉彈窗
	// reason 一併帶出：§3.6.4 凍結的六種「恢復原釘選」觸發裡，remove 與 shutdown
	// 都是經 denyApprovals → 這條 resolved 路徑出去的，只看 cause 分不出來。
	a.emit("approval:dismiss", map[string]any{
		"id": id, "wsid": string(p.wsid), "cause": "resolved", "reason": reason})
	return err
}

// pumpApprovals：把某個 session 的 broker pending queue 轉成 UI 請求＋
// pendingApproval 登記（M3b §3.3：每個 session 各自一份 broker／socket，pump 因此
// 綁單一 session 而非 provider）。approval 事件一律發回該 session 的 WSID slot。
//
// 刻意收窄值而非整個 *sessionHost（review Important #2）：這條 goroutine 在 host
// publish 之前就啟動，拿到 host 指標就有機會讀到尚未寫入的欄位。sessionID 是由
// startClaude 提供、內部走 a.mu 的存取器。
func (a *App) pumpApprovals(w appcore.WSID, provider contract.Provider,
	br *approval.Broker, sessionID func() string) {
	for req := range br.Pending() {
		id := req.ID
		a.registerApproval(id, w, string(provider), func(allow bool, reason string) error {
			behavior := "deny"
			decision := "deny"
			if allow {
				behavior, decision = "allow", "allow"
			}
			err := br.Resolve(id, approval.Decision{Behavior: behavior, Message: reason})
			a.noteWSEmitError("approval_decision", w,
				a.manager.EmitApprovalDecision(w, id, sessionID(), decision, reason))
			return err
		})
		a.noteWSEmitError("approval_request", w,
			a.manager.EmitApprovalRequest(w, id, sessionID(), req.ToolName, req.Input))
		// wsid：前端依它把對話框路由到來源 session 的 pane（§3.6.4；未釘選時
		// transient secondary presentation）。provider 保留供顯示用。
		a.emit("approval:request", map[string]any{
			"id": id, "wsid": string(w), "provider": string(provider), "toolName": req.ToolName,
			"inputJson": string(req.Input),
		})
	}
}
