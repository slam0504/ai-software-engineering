package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/escalation"
	"github.com/slam0504/sdlc-workbench/internal/gate"
)

// ---- Escalation inbox（Task 24：spec §3.8／§3.10）----

// ensureEscalation 惰性初始化 escalation.Service，journal 落在 **a.stateDir** 的
// escalation.jsonl（同 ensureGate 之於 gate.jsonl——一律綁受 ownership lease
// 保護的 state root，理由見 ensureGate）。
//
// 舊路徑的 escalation.jsonl 同樣由 migrateLegacyState 在啟動早期搬過來：那份
// journal 裡可能還有未解除的系統管控項目，靜默忽略會直接改變核可結果。
func (a *App) ensureEscalation() (*escalation.Service, error) {
	if err := a.stateBlockedErr(); err != nil { // 同 ensureGate：擋在 once 之前
		return nil, err
	}
	a.escOnce.Do(func() {
		if _, err := claude.NormalizeCWD(a.workspaceDir); err != nil {
			a.escInitErr = err
			return
		}
		wbDir := a.stateDir
		if merr := os.MkdirAll(wbDir, 0o755); merr != nil {
			a.escInitErr = merr
			return
		}
		j, jerr := escalation.OpenJournal(filepath.Join(wbDir, "escalation.jsonl"))
		if jerr != nil {
			a.escInitErr = jerr
			return
		}
		a.escJournal = j
		a.escSvc = escalation.NewService(j,
			func() string { return contract.NewULID(time.Now()) },
			func() string { return time.Now().UTC().Format(time.RFC3339Nano) })
	})
	return a.escSvc, a.escInitErr
}

// scopeForSubject 把 (gate, subject) 映射到 escalation block scope（§3.8）：
// gate1→"workspace"、gate2 "plan:<id>"→"gate2:<id>"、tca "task:<p>/<t>"→
// "tca:<p>/<t>"。未知 gate 一律映到 "workspace"（最寬 scope，fail closed）。
func scopeForSubject(gateName, subject string) string {
	switch gateName {
	case "gate1":
		return "workspace"
	case "gate2":
		if id, ok := planIDFromSubject(subject); ok {
			return "gate2:" + id
		}
		return "gate2:" + subject
	case "test_contract_approval":
		if rest, ok := strings.CutPrefix(subject, "task:"); ok {
			return "tca:" + rest
		}
		return "tca:" + subject
	case "gate3_promotion":
		if rest, ok := strings.CutPrefix(subject, "taskrun:"); ok {
			return "gate3:" + rest
		}
		return "gate3:" + subject
	default:
		return "workspace"
	}
}

// summarizeEscalations：blocker 拒絕訊息的項目摘要（key＋summary；手動項無
// key 用 escalation_id）。
func summarizeEscalations(items []escalation.Entry) string {
	parts := make([]string, 0, len(items))
	for _, e := range items {
		label := e.Item.ConditionKey
		if label == "" {
			label = e.Item.EscalationID
		}
		parts = append(parts, label+"（"+e.Item.Summary+"）")
	}
	return strings.Join(parts, "; ")
}

// esc*Locked：已持有 workflowMu 的路徑專用（重入規約見 workflowMu 欄位 doc）。

func (a *App) escCreateSystemLocked(conditionKey, blockScope string, hard bool, summary, sourceRef string) (string, error) {
	svc, err := a.ensureEscalation()
	if err != nil {
		return "", err
	}
	return svc.CreateSystem(conditionKey, blockScope, hard, summary, sourceRef)
}

func (a *App) escResolveByKeyLocked(conditionKey, evidenceRef string) error {
	svc, err := a.ensureEscalation()
	if err != nil {
		return err
	}
	return svc.ResolveByKey(conditionKey, evidenceRef)
}

// escBlockingForLocked 回傳覆蓋 scope 的未 resolved blocking 項。escalation
// 初始化失敗或 Project 失敗都回錯——收件匣不可用時 Gate 決議 fail closed，
// 絕不把「讀不到」當成「沒有 blocker」（§3.8）。
func (a *App) escBlockingForLocked(scope string) ([]escalation.Entry, error) {
	svc, err := a.ensureEscalation()
	if err != nil {
		return nil, err
	}
	entries, err := svc.Entries()
	if err != nil {
		return nil, err
	}
	return escalation.BlockingFor(entries, scope), nil
}

// reconcileLocked（呼叫端持 workflowMu）：svc.List()（= Reconcile＋Project）
// 之後依權威 projection 補建 §3.8 自動來源——
//
//	(3)(4) stale：State==Stale 且同 (gate,subject) 沒有 Active 修正版核可的
//	  項目 → "stale:<gate>:<subject>"（hard=true，scope 依 scopeForSubject）。
//	  同 key 去重由 escalation.Service.CreateSystem 保證，重複掃描冪等；已被
//	  修正版核可（同 subject 有 Active）者不補建——其修復時點凍結在 GateDecide
//	  2b，補建在這裡再開會讓已修復的 blocker 復活。
//	(8) journal degraded：gate／evidence journal 已 degraded → workspace hard
//	  項；journal 健康（例如重啟後重開成功）→ 系統解除同 key（修復條件）。
//	  escalation journal 自身 degraded 無法寫入自己的 journal-degraded 項——
//	  它的 fail-closed 由 esc* 呼叫端回錯（Gate 拒核）承擔。
//
// 接線點選擇（brief 給兩案：比對 Reconcile 前後 projection vs. 掛
// EmitGateEvent binding_stale hook）：選權威狀態掃描——binding_stale 事件在
// gate.Service 持內部 mu 時發出，hook 內回讀 gate（Lookup 補 gate/subject）
// 必死鎖，且事件是通知層、掃描才符合「啟動／讀取補建」的冪等語意。
func (a *App) reconcileLocked(svc *gate.Service) error {
	if a.hasTaskRunStore() {
		if err := a.reconcileTaskRunLocked(); err != nil {
			return err
		}
	}
	entries, err := svc.List()
	if err != nil {
		return err
	}
	// (8) journal-degraded 補建／修復
	if a.gateJournal != nil {
		if err := a.escJournalDegradedLocked("gate", a.gateJournal.Degraded(), filepath.Join(a.stateDir, "gate.jsonl")); err != nil {
			return err
		}
	}
	if a.evidenceJournal != nil {
		if err := a.escJournalDegradedLocked("evidence", a.evidenceJournal.Degraded(), filepath.Join(a.stateDir, "evidence", "evidence.jsonl")); err != nil {
			return err
		}
	}
	// (3)(4) stale 補建
	active := map[string]bool{}
	for _, e := range entries {
		if e.State == gate.Active && e.Record != nil {
			active[e.Record.Gate+":"+e.Record.Subject] = true
		}
	}
	for _, e := range entries {
		if e.State != gate.Stale || e.Record == nil {
			continue
		}
		gs := e.Record.Gate + ":" + e.Record.Subject
		if active[gs] {
			continue
		}
		if _, cerr := a.escCreateSystemLocked("stale:"+gs, scopeForSubject(e.Record.Gate, e.Record.Subject), true,
			"核可 "+e.ApprovalID+"（"+e.Record.Gate+" "+e.Record.Subject+"）的綁定已 stale——"+
				"修正後必須建立修正版並重新送核；還原檔案內容不會讓舊核可恢復生效",
			e.ApprovalID); cerr != nil {
			return cerr
		}
	}
	return nil
}

// escJournalDegradedLocked：§3.8 (8) 單一 journal 的補建／修復（呼叫端持
// workflowMu）。degraded → workspace hard 項；健康 → 系統解除同 key（no-op
// 若本無未 resolved 項）。
func (a *App) escJournalDegradedLocked(which string, degraded bool, ref string) error {
	key := "journal-degraded:" + which
	if degraded {
		_, err := a.escCreateSystemLocked(key, "workspace", true,
			which+" journal 寫入已 degraded——重啟修復前拒絕新核可", ref)
		return err
	}
	return a.escResolveByKeyLocked(key, "journal-reopened")
}

// wireEvidenceEscalation：§3.8 (5)(6)(7) 的 evidence finalize 接線＋A8 修復。
// 呼叫端不得持 evidenceMu 或 workflowMu（lock ordering：finalize 臨界區結束
// 後才進來，evidenceMu 與 workflowMu 不巢狀）。key 綁 plan/task/kind 而非
// evidence_id——新 run 成功即可 ResolveByKey 舊項（A8）。
func (a *App) wireEvidenceEscalation(planID, taskID, kind, evidenceID, result string) error {
	a.workflowMu.Lock()
	defer a.workflowMu.Unlock()
	scope := "tca:" + planID + "/" + taskID
	errKey := "evidence-error:" + planID + "/" + taskID + "/" + kind
	ncKey := "negative-control-missed:" + planID + "/" + taskID
	switch result {
	case "passed": // A8：同 key 新 run 通過＝權威修復，系統解除
		if err := a.escResolveByKeyLocked(errKey, "passed:"+evidenceID); err != nil {
			return err
		}
		if kind == "negative_control" {
			return a.escResolveByKeyLocked(ncKey, "passed:"+evidenceID)
		}
		return nil
	case "error": // (5)(6)：runner 逾時／環境錯誤／輸出超限／expected-red error 原因
		_, err := a.escCreateSystemLocked(errKey, scope, false,
			"evidence run "+evidenceID+"（"+kind+"）結果為 error", "evidence:"+evidenceID)
		return err
	case "failed":
		if kind == "negative_control" { // (7)：negative control 未抓到 mutation
			_, err := a.escCreateSystemLocked(ncKey, scope, false,
				"negative control run "+evidenceID+" 未抓到 mutation（result=failed）", "evidence:"+evidenceID)
			return err
		}
		return nil
	default:
		return nil
	}
}

// submitGateRequest：svc.Submit 的 §3.8 (2) 接線包裝——系統組裝的送核請求先
// 過該 gate policy 的 ValidateRequest：失敗即開 "missing-binding:<gate>:<subject>"
// 項（同 key 去重）；通過且 Submit 成功即系統解除同 key（同 subject 新 request
// 通過驗證＝(2) 的權威修復條件）。Submit 內部會再驗一次同一 policy——重複驗證
// 是刻意的：app 層需要把「ValidateRequest 失敗」從其他 Submit 錯誤（journal
// 寫入失敗等）中區分出來，而不擴大 gate.Service 的介面。
func (a *App) submitGateRequest(svc *gate.Service, gateName, subject string, bindings []gate.Binding) (string, error) {
	key := "missing-binding:" + gateName + ":" + subject
	if policy, ok := a.gateReg[gateName]; ok {
		req := gate.GateRequest{Type: "gate_request", SchemaVersion: 2, Gate: gateName,
			Subject: subject, Bindings: bindings}
		if verr := policy.ValidateRequest(req); verr != nil {
			a.workflowMu.Lock()
			_, cerr := a.escCreateSystemLocked(key, scopeForSubject(gateName, subject), true,
				"系統組裝的送核請求缺必要 binding："+verr.Error(), subject)
			a.workflowMu.Unlock()
			if cerr != nil {
				return "", errors.Join(verr, cerr)
			}
			return "", verr
		}
	}
	// B5 spec §3.2(0)：Submit 的 request append 也是 gate journal append——
	// 單一寫入者不變式涵蓋任何 append。三條送核路徑（gate1/gate2/TCA）都經
	// 本 wrapper，此處是唯一 Submit 呼叫點；missing-binding escalation 契約
	// 在鎖外原樣保留。
	a.workflowMu.Lock()
	id, err := svc.Submit(gateName, subject, bindings)
	a.workflowMu.Unlock()
	if err != nil {
		return "", err
	}
	a.workflowMu.Lock()
	rerr := a.escResolveByKeyLocked(key, "request:"+id)
	a.workflowMu.Unlock()
	if rerr != nil { // 已送出但修復解除寫不進去：fail loud（不無聲留下已修復的 blocker）
		return "", rerr
	}
	return id, nil
}

// planner enforcement condition keys（§3.8 (9)；spec §3.4 erratum，owner
// 2026-08-14 裁決 key 分離）：
//   - preflight key：spawn 前靜態 preflight 驗不過 → 建立；同 provider 的
//     preflight 重新通過（runner 啟動前，時點不變）→ 系統解除。
//   - runtime key：runner 回 typed *assist.EnforcementViolation（Codex
//     runtime 違規）→ 建立；**只有一次完整 PlanAssist 成功結束（runner.Run
//     回 nil、全程無 violation）才系統解除**。一般錯誤／逾時／取消／
//     escalation 寫入失敗皆不解除。
//
// 分離理由：共用 key 時「上次已實證 runtime 違規」的 workspace blocker 會在
// 下次 PlanAssist 僅通過靜態 preflight、runner 尚未證明安全的窗口內被提前
// 解除，Gate decision 可能於該窗口通過——靜態 preflight 證明不了 runtime
// 行為已恢復。
func plannerPreflightKey(provider string) string {
	return "planner-enforcement-preflight:" + provider
}

func plannerRuntimeKey(provider string) string {
	return "planner-enforcement-runtime:" + provider
}

// escPlannerPreflightFailedLocked／escPlannerRuntimeViolationLocked：(9) 的
// 建立函式（呼叫端持 workflowMu）。皆 hard=true：安全不變量缺口僅系統可依
// 各自修復條件解除，UI 不可手動 resolve。
func (a *App) escPlannerPreflightFailedLocked(provider, detail string) (string, error) {
	return a.escCreateSystemLocked(plannerPreflightKey(provider), "workspace", true,
		"PlannerAssist preflight 失敗（"+provider+"）："+detail, "provider:"+provider)
}

func (a *App) escPlannerRuntimeViolationLocked(provider, detail string) (string, error) {
	return a.escCreateSystemLocked(plannerRuntimeKey(provider), "workspace", true,
		"PlannerAssist runtime enforcement 違規（"+provider+"）："+detail, "provider:"+provider)
}

// EscalationList：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) EscalationList() ([]escalation.Entry, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.escalationList()
}

// EscalationList 回傳收件匣 projection（Wails 綁定）。Project 失敗回錯——
// 收件匣標不可用，絕不裝空（§3.8）。
func (a *App) escalationList() ([]escalation.Entry, error) {
	svc, err := a.ensureEscalation()
	if err != nil {
		return nil, err
	}
	a.workflowMu.Lock()
	defer a.workflowMu.Unlock()
	return svc.Entries()
}

// EscalationCreate：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) EscalationCreate(sourceRef, blockScope, summary string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.escalationCreate(sourceRef, blockScope, summary)
}

// EscalationCreate 建立手動 escalation 項（Wails 綁定；sourceRef 必填，
// blockScope 空字串＝非阻擋資訊項）。
func (a *App) escalationCreate(sourceRef, blockScope, summary string) (string, error) {
	svc, err := a.ensureEscalation()
	if err != nil {
		return "", err
	}
	if h := a.onWorkflowMuAttempt; h != nil { // 測試 seam：Lock() 前
		h()
	}
	a.workflowMu.Lock()
	defer a.workflowMu.Unlock()
	if h := a.onWorkflowMuAcquired; h != nil { // 測試 seam：取得 mutex 後、寫入前
		h()
	}
	return svc.CreateManual(sourceRef, blockScope, summary)
}

// EscalationAck：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) EscalationAck(id string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.escalationAck(id)
}

// EscalationAck 標記已認知（不解除 block，§3.8）。
func (a *App) escalationAck(id string) error {
	svc, err := a.ensureEscalation()
	if err != nil {
		return err
	}
	a.workflowMu.Lock()
	defer a.workflowMu.Unlock()
	return svc.Ack(id)
}

// EscalationResolve：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 這個形狀由 app_binding_surface_test.go 逐一驗證；不得在此處插入任何其他
// 敘述（含參數驗證），那會讓別的失敗訊息蓋掉 lifecycle 的拒絕原因。
func (a *App) EscalationResolve(id, resolution, reason string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.escalationResolve(id, resolution, reason)
}

// EscalationResolve 手動 resolve（Wails 綁定）。actor 一律取 git identity
// （同 GateDecide 的 approver 來源）；hard 項由 Service 拒絕（僅系統可 resolve）。
func (a *App) escalationResolve(id, resolution, reason string) error {
	svc, err := a.ensureEscalation()
	if err != nil {
		return err
	}
	name, email, err := a.gitIdentity()
	if err != nil {
		return err
	}
	actor := name
	if actor == "" {
		actor = email
	}
	if actor == "" {
		return errors.New("escalation: git identity not configured — set git config user.name (or user.email) before resolving")
	}
	a.workflowMu.Lock()
	defer a.workflowMu.Unlock()
	return svc.Resolve(id, resolution, reason, actor)
}
