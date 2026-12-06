package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

// ---- 啟動：session registry 載入／遷移／dormant 還原（M3b §3.2.2／§3.2.4-6）----

// legacyProviders：legacy 遷移的來源 provider（restore.json 的兩個固定 key，
// 同 restore.go:52 的補齊清單）。
var legacyProviders = []string{"claude", "codex"}

// legacyEntries：把 M3a provider-keyed restore.json 轉成 wsregistry.Migrate 的
// 輸入。轉換是呼叫端的責任（wsregistry 不碰檔案）；資料來源是 App 已持有的
// restoreStore，不重讀檔案——restore.json 的 ownership 只有一份。
//
// 「空 entry 不建立、不佔 slot」（§3.2.5）的判準刻意用 spec 的字面語意——
// resume identity／taskID 皆空**且 view window 內沒有事件**——而不是「
// ViewStartEventID 是否為空」：restore.json 不存在或 malformed 時
// openRestoreStore 會用 audit high-watermark 幫**兩個** provider 都補齊 entry
// （restore.go:42-56），那種 entry 的 ViewStartEventID 非空但 window 內必然
// 零事件。只看欄位非空的話，只用過 claude 的使用者升級後會憑空多出一個
// codex session 並吃掉一個名額。window 判定改用 scanLegacyWindow（非
// replayViewWindow）：掃描失敗（開檔或 Scanner.Err()）必須讓本函式回 error，
// 不能把「讀不到」誤判成「window 內沒有事件」而靜默跳過遷移——那正是
// transcript-only 使用者被永久遷成空 entries 的路徑。
//
// 與 wsregistry.Migrate 判準的一格分歧（owner 2026-08-15 裁決：接受為已知
// 行為，兩邊都不改）——「window 內有事件、但 ViewStartEventID 為空且無
// resume／taskID」這一格：本函式判定該遷（window 非空），而 Migrate 的欄位
// 檢查（三者皆空即跳過）會把它靜默丟掉，於是該 provider 不獲得 legacy
// session。不改的理由是兩個 filter 各自擋的洞都是真的：這裡的 window 檢查擋
// 「憑空多出一個使用者從沒用過的 codex session 並吃掉名額」；Migrate 的欄位
// 檢查擋「ViewStartEventID 為空時 view window 等於該 provider 的**全部歷史**」，
// 而 §3.2.5 明文禁止把全部歷史丟進 legacy session。放寬任一邊，就會重新打開
// 它原本擋住的、更嚴重的那個洞。這一格的後果限於極窄族群（用過 codex 但從未
// Accept、也沒按過 New Session）：升級後不獲得 legacy session、改為全新開始，
// events.jsonl 稽核歷史完整——影響是 view 連續性，不是資料。
//
// restore store 尚未開啟（a.restore == nil）一律回錯，不當成空資料：遷移
// marker 是單向的，以零 legacy entry 標記 migrated 會讓舊 session 永遠不可能
// 再被遷出。這是載入順序 bug，必須 fail loud。
func (a *App) legacyEntries() (map[string]wsregistry.LegacyEntry, error) {
	if a.restore == nil {
		return nil, errors.New("app: restore store not opened before session registry migration")
	}
	out := make(map[string]wsregistry.LegacyEntry, len(legacyProviders))
	for _, p := range legacyProviders {
		e := a.restore.Get(p)
		window, scanned, werr := scanLegacyWindow(a.eventsPath(), p, e.ViewStartEventID)
		if werr != nil {
			return nil, werr
		}
		if !scanned {
			return nil, fmt.Errorf("app: events.jsonl 無法掃描（scanned=false，可能為降級啟動），不得判定 legacy transcript 存在與否：provider=%s", p)
		}
		hasTranscript := len(window) > 0
		if e.ResumeSessionID == "" && e.TaskID == "" && !hasTranscript {
			continue
		}
		out[p] = wsregistry.LegacyEntry{
			ViewStartEventID:    e.ViewStartEventID,
			ResumeSessionID:     e.ResumeSessionID,
			TaskID:              e.TaskID,
			HasLegacyTranscript: hasTranscript,
		}
	}
	return out, nil
}

// loadSessionRegistry：§3.2.4 啟動修復序列的前半段——載入／遷移 registry →
// 還原 Manager dormant slots。後半段（index 驗證／重建 → incomplete turn 修復
// → 才開放 UI 與 provider 啟動）見 Task 20。
//
// a.wsReg 只在整段序列成功後才接線，這是「Migrate 先於任何 Put」的第一道
// 防線：CreateSession 唯一的 registry 入口是 a.wsReg，nil 即早退
// （errNoSessionRegistry）。若在 Open 之後就接線，遷移失敗的那次啟動仍可
// Put，那筆 entry 會在下次啟動被 MarkMigrated 的整批取代語意無聲蒸發（或撞上
// Migrate 的第二道 guard，讓 app 從此無法完成遷移）。wsregistry.Migrate 內的
// entryCount guard 是最後防線，不是第一道。
//
// 失敗處置一律 fail loud、不自動修復（owner 2026-08-14 裁決）：
//   - registry 檔 malformed：wsregistry.Open 本身就不重建（重建等於抹掉使用者
//     所有 session），這裡只把錯誤升級成可操作指引——檔案完整路徑、「備份後
//     移除該檔即可以空清單啟動」、以及 events.jsonl 稽核歷史不受影響。刻意
//     **不**自動把壞檔改名：若 corruption 其實是暫時性／環境性的讀取錯誤，
//     改名會讓一份沒壞的檔案靜默消失，比不修復更危險。
//   - migration 落盤失敗：回錯、不標記 migrated、不啟動 provider（§3.2.6）。
//
// 還原分兩段（先全量驗證、再全量還原）：Manager 目前沒有移除 committed slot
// 的 API（Task 22 才有），「還原到一半失敗再回滾」根本做不到，所以用驗證取代
// 回滾——驗證不過就一筆都不還原，不留 Manager 與 registry 不一致的半還原狀態。
func (a *App) loadSessionRegistry() ([]wsregistry.Entry, error) {
	a.startupStep("registry_load")
	path := filepath.Join(a.stateDir, "workspace-sessions.json")
	store, err := wsregistry.Open(path)
	if err != nil {
		return nil, fmt.Errorf("session registry 載入失敗：%w\n"+
			"檔案：%s\n"+
			"此檔是所有 workspace session 的權威記錄，刻意不自動重建或改名——重建等於抹掉全部 session。\n"+
			"請先備份該檔；確認無法修復後移除它，即可以空 session 清單重新啟動。\n"+
			"events.jsonl 的稽核歷史完整未受影響，不會因此遺失", err, path)
	}
	// Migrated() 在 Migrate 內也會再檢查一次（冪等由那裡保證）；這裡先擋一層
	// 只為省掉 legacyEntries 對 events.jsonl 的掃描——正常啟動每次都會走到。
	a.startupStep("migrate")
	if !store.Migrated() {
		legacy, lerr := a.legacyEntries()
		if lerr != nil {
			return nil, lerr
		}
		if _, merr := wsregistry.Migrate(store, legacy,
			func() string { return contract.NewULID(time.Now()) }); merr != nil {
			return nil, merr
		}
	}

	// Pass 1：只分類與驗證，不動任何 Manager 狀態。
	//
	// 三類壞資料一律「跳過該筆、不刪除、不阻擋啟動」（決策 2 的精神）——
	// workspace-sessions.json 是使用者可手動編輯的檔案，單筆無法還原的 entry
	// 不該讓整個 app 開不起來，跳過也是非破壞性的（entry 仍在磁碟，修好或該
	// provider 回歸即可還原）。三類都必須在這裡擋掉而不是留給 Pass 2，否則
	// 「前面幾筆已還原、中途才失敗」就會留下 Manager 有 slot 而 wsReg 為 nil
	// 的半還原狀態，正是兩段式要消滅的東西。
	live := store.Live()
	restorable := make([]wsregistry.Entry, 0, len(live))
	perProvider := map[string]int{}
	seen := map[string]bool{}
	var unknownProv, invalid []string
	for _, e := range live {
		switch {
		// WSID 欄位為空：JSON map key 與 Entry.WSID 是兩回事，key 有值而欄位
		// 空是合法 JSON，但 RestoreDormant 對空 WSID 回 ErrSessionNotFound。
		case e.WSID == "":
			invalid = append(invalid, fmt.Sprintf("(empty wsid, provider=%q)", e.Provider))
		// 兩個 map key 帶同一個 WSID：provider 不同時 RestoreDormant 回
		// ErrProviderMismatch；相同時兩筆會靜默共用一個 slot。都不放行。
		case seen[e.WSID]:
			invalid = append(invalid, fmt.Sprintf("%s(duplicate wsid)", e.WSID))
		case !knownProvider(e.Provider):
			unknownProv = append(unknownProv, fmt.Sprintf("%s(provider=%q)", e.WSID, e.Provider))
		default:
			seen[e.WSID] = true
			perProvider[e.Provider]++
			restorable = append(restorable, e)
		}
	}
	// 診斷軌跡先發：之後就算限額驗證失敗直接回錯，audit 也留得下來。
	if len(unknownProv) > 0 {
		a.audit("session_registry_unknown_provider",
			map[string]any{"count": len(unknownProv), "skipped": unknownProv, "path": path})
	}
	if len(invalid) > 0 {
		a.audit("session_registry_invalid_entry",
			map[string]any{"count": len(invalid), "skipped": invalid, "path": path})
	}
	for _, p := range knownProviders { // 固定順序：錯誤訊息不得隨 map 迭代漂移
		if n := perProvider[p]; n > appcore.MaxSessionsPerProvider {
			return nil, fmt.Errorf("session registry 有 %d 筆 live %s session，上限為 %d："+
				"一筆都不還原（避免 Manager 與 registry 半還原不一致）。\n"+
				"檔案：%s——請備份後手動移除多餘 entry", n, p, appcore.MaxSessionsPerProvider, path)
		}
	}

	adm := a.ensureAdmission()
	restoreTargets := make([]appcore.AdmissionRestoreTarget, len(restorable))
	for i, e := range restorable {
		restoreTargets[i] = appcore.AdmissionRestoreTarget{
			WSID:     appcore.WSID(e.WSID),
			Provider: contract.Provider(e.Provider),
		}
	}
	if aerr := adm.CheckRestoreBatch(restoreTargets); aerr != nil {
		a.audit("session_registry_admission_rejected", map[string]any{
			"path":  path,
			"error": aerr.Error(),
		})
		return nil, fmt.Errorf("session registry 還原遭 admission control 拒絕（一筆都不還原，避免 Manager 與 admission 不一致）：%w", aerr)
	}

	// Pass 2：驗證通過才真的還原。
	a.startupStep("restore_dormant")
	type restoredRollback struct {
		wsid          appcore.WSID
		newlyAdmitted bool
		newlyRestored bool
	}
	applied := make([]restoredRollback, 0, len(restorable))
	rollbackRestore := func() {
		for i := len(applied) - 1; i >= 0; i-- {
			item := applied[i]
			if item.newlyRestored {
				_ = a.manager.RemoveSession(item.wsid)
			}
			if item.newlyAdmitted {
				adm.ReleaseSession(item.wsid)
			}
		}
	}
	for _, e := range restorable {
		w := appcore.WSID(e.WSID)
		p := contract.Provider(e.Provider)
		_, wasTracked := adm.SessionState(w)
		if aerr := adm.AdmitSession(p, w); aerr != nil {
			rollbackRestore()
			a.audit("session_registry_admission_rejected", map[string]any{
				"path":     path,
				"wsid":     e.WSID,
				"provider": e.Provider,
				"error":    aerr.Error(),
			})
			return nil, fmt.Errorf("app: admit restored session wsid=%s provider=%s: %w", e.WSID, e.Provider, aerr)
		}
		_, hadSlot := a.manager.ProviderOf(w)
		if rerr := a.manager.RestoreDormant(w, p); rerr != nil {
			if !wasTracked {
				adm.ReleaseSession(w)
			}
			rollbackRestore()
			return nil, fmt.Errorf("app: restore dormant wsid=%s provider=%s: %w", e.WSID, e.Provider, rerr)
		}
		applied = append(applied, restoredRollback{
			wsid:          w,
			newlyAdmitted: !wasTracked,
			newlyRestored: !hadSlot,
		})
	}
	// 跳過筆數是**降級但還能用**的那一類，所以走 noteStartupWarning（往後接），
	// 不是 blocker。rev2 之前這裡有一段「刻意留到最後才寫、因為 first-wins」的
	// rationale——noteStartupWarning 改成累積＋嚴重度優先之後那個理由已經死了，
	// 而它造成的順序正好把良性那則放在 `.meta` 單行版面唯一看得見的位置
	// （rev3 review Minor）。順序現在由嚴重度決定，不由呼叫位置決定。
	if n := len(unknownProv) + len(invalid); n > 0 {
		a.noteStartupWarning(fmt.Sprintf(
			"session registry: 跳過 %d 筆無法還原的 entry（未刪除，仍在 %s）：%s",
			n, path, strings.Join(slices.Concat(unknownProv, invalid), ", ")))
	}
	a.wsReg = store
	// backfill 必須在 a.wsReg 接線之後：判準（providerRestoreUnambiguous）同時看
	// Manager slot 與 registry live entry，兩邊此刻才都就位（Pass 2 剛還原完）。
	// 它本身不是「載入序列的一部分」，失敗不阻擋啟動——見函式 doc。
	a.backfillResumeFromLegacy(store)
	// legacy transcript 補寫同理不阻擋啟動：找不到唯一候選只代表使用者捲到底
	// 看不到 legacy 對話那段，不是資料完整性問題（events.jsonl 稽核歷史不受
	// 影響）。noteStartupBlocker 沿用 backfillResumeFromLegacy 失敗的前例——
	// blocker 只影響訊息排序，不阻擋啟動（見 noteStartupBlocker doc）。
	if err := a.backfillLegacyTranscript(store); err != nil {
		err = a.noteRegistryUncertainErr("legacy_transcript_backfill", "", err)
		a.audit("legacy_transcript_backfill_failed", map[string]any{"error": err.Error()})
		a.noteStartupBlocker("session registry: legacy transcript 標記補寫失敗（部分舊對話捲動到底時可能看不到更早的歷史訊息）：" + err.Error())
	}
	return restorable, nil
}

// backfillResumeFromLegacy：一次性升級補寫（owner 2026-08-17 D2）——把已經跑過
// 現行 M3b build 的使用者留在 provider-keyed restore.json 的續聊身分，搬進對應的
// per-WSID entry。
//
// 不做的話，今天能自動續聊的既有 session 升級後全部開新對話（events.jsonl 完整，
// 但續聊斷掉）——那是使用者可見的行為退步。
//
// 判準沿用 providerRestoreUnambiguous：「該 provider 恰有一筆 live session」才搬，
// 多筆時**不猜、不填**，失敗方向與它取代掉的 providerResumeFallback 完全一致
// （少一次續聊 vs 接到別人的對話）。
//
// 冪等：靠 store 的 resume_backfilled marker（單向）＋「只填空值」兩層。單靠後者
// 不夠——使用者按過 NewSession（resume 已清空）之後重啟，會被 stale 的 restore.json
// 值再次回填、靜默復活舊對話。
//
// 失敗一律不阻擋啟動：backfill 是續聊的便利性，不是資料完整性。persist 失敗時
// marker 未設，下次啟動會重試。
func (a *App) backfillResumeFromLegacy(store *wsregistry.Store) {
	if store.ResumeBackfilled() || a.restore == nil {
		return
	}
	fill := map[string]string{}
	for _, p := range knownProviders {
		id := a.restore.Get(p).ResumeSessionID
		if id == "" {
			continue
		}
		if !a.providerRestoreUnambiguous(contract.Provider(p)) {
			a.audit("resume_backfill_skipped", map[string]any{
				"provider": p, "candidate": id, "reason": "multiple sessions for provider"})
			continue
		}
		for _, e := range store.Live() {
			if e.Provider == p && e.ResumeSessionID == "" {
				fill[e.WSID] = id
			}
		}
	}
	if err := a.noteRegistryUncertainErr("resume_backfill", "", store.BackfillResume(fill)); err != nil {
		a.audit("resume_backfill_failed", map[string]any{"error": err.Error()})
		a.noteStartupBlocker("session registry: 續聊身分升級補寫失敗（本次啟動不自動接續舊對話）：" + err.Error())
		return
	}
	if len(fill) > 0 {
		wsids := make([]string, 0, len(fill))
		for wsid := range fill {
			wsids = append(wsids, wsid)
		}
		slices.Sort(wsids) // 固定順序：audit 訊息不得隨 map 迭代漂移
		a.audit("resume_backfilled", map[string]any{"count": len(fill), "wsids": wsids})
	}
	// D6：搬完就把 restore.json 的續聊身分清空（檔案保留，作為 M3a 使用者的最後
	// 備份與 legacy 遷移輸入）。清除失敗只是留下一份永遠不會再被讀的舊值——
	// marker 已經落盤，backfill 不會重跑，所以不 fail loud 成使用者可見錯誤。
	for _, p := range knownProviders {
		if err := a.restore.ClearResume(p); err != nil {
			a.audit("restore_clear_failed", map[string]any{"provider": p, "error": err.Error()})
		}
	}
}

// backfillLegacyTranscript：legacy transcript 的一次性補寫——用 restore.json
// 快照對每個 legacy provider 精確比對五條件，找出恰好一個候選 WSID 後標記
// LegacyTranscript=true（讓 hydrate 之後知道哪個 entry 要接 legacy 對話）。
//
// 五條件：(1) live（tombstone 不算候選——Live() 本身已排除）、(2) provider
// 與掃描的 provider 相同、(3) entry 的 ViewStartEventID 與 restore.json 該
// provider 的快照**精確相等**（差一字元即不算，不做前綴／模糊比對）、(4) 該
// provider 在此 boundary 之後確有無 WSID 的 legacy 事件（scanLegacyWindow 非
// 空——沒有事件就沒有 transcript 好接，不構成候選）、(5) 每個 provider 恰有
// 一個候選——0 個安全略過，2 個以上不猜、fail loud。
//
// 快照 ViewStartEventID 為空字串時，該 provider 直接略過比對（等同零候選，
// 不落入五條件判定、也不掃描 events.jsonl）——空字串在這個系統代表「沒有
// boundary」，不是一個可信的比對值：CreateSession 建 entry 時不設
// ViewStartEventID（唯一寫入者是 ResetView），而首次啟動時若 events.jsonl
// 為空，restore.json 快照會被 freshEntries(auditHighWatermark) 初始化成 ""
// （restore.go:56、137-141）。放行空字串比對會讓「該 provider 目前沒有可信
// boundary」被誤判成「找到了」：同快照為 "" 的多個 entry 會被誤判成多候選，
// 使 marker 永遠卡在未落盤、每次啟動都重新 fail loud；若當下恰好只剩一筆
// ViewStart="" 的 entry，則會把整段 pre-migration 歷史誤標給它——owner 已否
// 決的失效模式。略過＝零候選是 §4 已接受的降級語意：無可信比對證據就不猜，
// 該 provider 這次拿不到 legacy 標記，但不阻擋 marker 落盤（其他 provider
// 仍照常判定）。
//
// 零候選（掃描成功、但沒有 entry 對得上任一 provider）仍視為「已完成一次檢
// 查」，marker 照樣落盤：不落的話每次啟動都要重新掃一次 events.jsonl。
//
// scan error 與多候選都必須 fail loud、marker 不落盤（可重試、不占用單向
// marker 的唯一一次機會）——兩者都不能被誤判成「零候選」，那會把「這次讀
// 不到」或「猜不出來」固化成「永遠沒有」。
//
// 冪等：LegacyTranscriptBackfilled() 為 true 時 early return，不重掃
// events.jsonl（見 TestBackfillLegacyTranscriptIdempotentAfterMarker）。
func (a *App) backfillLegacyTranscript(store *wsregistry.Store) error {
	if store.LegacyTranscriptBackfilled() || a.restore == nil {
		return nil
	}
	var candidates []string
	for _, p := range legacyProviders {
		re := a.restore.Get(p)
		if re.ViewStartEventID == "" {
			continue // 無可信 boundary，不猜（見上方 doc）——guard 放在掃描之前，省一次全檔掃描
		}
		window, scanned, werr := scanLegacyWindow(a.eventsPath(), p, re.ViewStartEventID)
		if werr != nil {
			return werr
		}
		if !scanned {
			return fmt.Errorf("app: legacy transcript backfill: events.jsonl 無法掃描（scanned=false，可能為降級啟動），不落 backfill marker：provider=%s", p)
		}
		if len(window) == 0 {
			continue
		}
		var match []string
		for _, e := range store.Live() {
			if e.Provider == p && e.ViewStartEventID == re.ViewStartEventID {
				match = append(match, e.WSID)
			}
		}
		switch len(match) {
		case 0:
			continue
		case 1:
			candidates = append(candidates, match[0])
		default:
			return fmt.Errorf("legacy transcript backfill: provider %s 有 %d 個候選 entry "+
				"view_start_event_id=%q，不猜：%v", p, len(match), re.ViewStartEventID, match)
		}
	}
	return store.BackfillLegacyTranscript(candidates)
}

// markIndexUnverified：把 replay index 切到 unverified latch（寫入端停手，見
// replayindex 的 unverified 欄位 doc）＋發出 fail-loud 訊號。
//
// 訊號留在 App 層而不是 replayindex 的 Config.Notify：那個出口接的是
// degraded → runtime 重建排程，而這個狀態需要的恰恰是**不要**自動重建；把兩
// 者混進同一條通知路徑，使用者會收到一則語意錯誤的 degraded 通知，實際的重建
// 又會以 ErrNotDegraded 空轉一輪。
func (a *App) markIndexUnverified(reason string) {
	if a.replayIndex == nil {
		return
	}
	a.replayIndex.MarkUnverified()
	a.audit("replay_index_unverified", map[string]any{"reason": reason})
}

// startupStep：§3.2.4 凍結啟動順序的探針。步驟名代表「這個階段跑到了」，
// 不是「這個階段做了事」——`migrate` 在 registry 已遷移時仍會發（該階段的
// 工作就是判定要不要遷），`index_verify` 同理。唯一的例外是
// `emit_stream_error`：它命名的是一個**動作**，只有真的補了修復事件才發，
// 否則「重跑必須冪等」那條測試就會看到一個沒有事件的步驟。
func (a *App) startupStep(step string) {
	if a.hookStartupStep != nil {
		a.hookStartupStep(step)
	}
}

// restoreSessions：§3.2.4 的完整凍結序列。
//
//	registry_load → migrate → restore_dormant   （loadSessionRegistry，Task 6）
//	→ index_verify → detect_incomplete → emit_stream_error
//	→ open_ui（修復完才開放 UI 與 provider 啟動）
//
// 順序不可調換的兩個理由：(1) incomplete turn 的判定來源是 replay index 的
// per-WSID open turn 狀態，index 必須先與 audit 對齊才問得出正確答案；
// (2) 修復本身會 emit 事件、也會再寫回 index，若 UI／provider 已經開放，
// 使用者送出的新 turn 會與修復事件交錯，`stream_error → failed` 可能落在新
// turn 中間。
//
// 錯誤處置分兩級（刻意不同）：
//   - registry 載入／遷移失敗 → 回錯，呼叫端據此不啟動 provider（§3.2.6）。
//   - index 驗證／重建失敗 → **不回錯**。index 是快取，讓它擋住整個 app 啟
//     動就是把快取升級成權威；改為 audit ＋ 啟動警告，跳過 incomplete turn
//     修復（沒有可信的偵測來源就不猜）並照常開放 UI。
func (a *App) restoreSessions() ([]wsregistry.Entry, error) {
	live, err := a.loadSessionRegistry()
	if err != nil {
		// registry 載入失敗 → `index_verify` 這一步**從未執行**，但 a.replayIndex
		// 早在 startup() 就已建立並接進 Manager 的 Config.Index：Observe 會無條件
		// 把 checkpointOffset 推到第一筆 live 事件的 receipt.EndOffset（workspace
		// lane 的 gate／assist／通知不需要 session slot，照樣會發），shutdown 的
		// Flush() 再把它落盤——下次啟動的 checkpoint 反而變成「可信」，中間那段
		// audit 從此沒人會補。這與「驗證跑了但失敗」是同一個靜默且永久的缺口
		// （見 indexUnverified 欄位 doc），只是缺口來自「驗證根本沒跑」。
		//
		// 同樣只 latch、不排程 runtime 重建：bulkRebuild 從
		// max(rebuildCursor, checkpointOffset) 起掃，而驗證沒跑過時那個值本身
		// 不可信，自動重建只會把缺口固化。
		//
		// **兩層 latch 缺一不可**：a.indexUnverified 是 App 層的，只擋讀
		// （LoadTurnsBefore fail loud）；擋寫的是 index 自己的 unverified
		// latch——Observe 與 Flush 都不知道 App 有那個旗標，沒有這一行，磁碟
		// checkpoint 仍會被推過那段沒索引到的 audit，下次啟動驗證反而「通
		// 過」，缺口被永久固化（見 replayindex 的 unverified 欄位 doc）。
		a.indexUnverified.Store(true)
		a.markIndexUnverified("registry 載入失敗，index_verify 從未執行：" + err.Error())
		return nil, err
	}

	a.startupStep("index_verify")
	indexUsable := a.replayIndex != nil
	if indexUsable {
		if verr := a.replayIndex.VerifyOrRebuild(a.eventsPath()); verr != nil {
			indexUsable = false
			a.indexUnverified.Store(true) // latch：視窗化載入自此 fail loud（見欄位 doc）
			// 同上，寫入端也要停：verifyOrRebuildLocked 是邊做邊改狀態的，中途
			// 失敗留下的記憶體 checkpoint 同樣沒有對帳過，再讓它落盤會把「掃到
			// 一半」凍成下次啟動看起來可信的起掃點。
			a.markIndexUnverified("VerifyOrRebuild 失敗：" + verr.Error())
			a.audit("replay_index_verify_error", map[string]any{"error": verr.Error()})
			a.noteStartupWarning("replay index 驗證／重建失敗，視窗化載入已停用（未完成 turn 修復本次跳過）；" +
				"請重啟 app 讓啟動期重建再跑一次：" + verr.Error())
		}
	}
	if indexUsable {
		if rerr := a.repairIncompleteTurns(live); rerr != nil {
			// 修復本身失敗不阻擋啟動：受影響的只有那個 WSID 的 view 會停在未
			// 完成 turn，其餘 session 完全正常。但必須 fail loud。
			a.audit("startup_repair_error", map[string]any{"error": rerr.Error()})
			a.noteStartupWarning("未完成 turn 修復失敗：" + rerr.Error())
		}
	} else {
		a.startupStep("detect_incomplete") // 階段仍走到，只是沒有可信來源可偵測
	}

	a.openUIAndProviders()
	return live, nil
}

// errAppRestartInterrupted：§3.2.3 的修復事件內容。文字是使用者在 transcript
// 裡會看到的那一行，措辭凍結——前端與稽核都靠它辨識這是重啟修復、不是
// provider 真的回報了錯誤。
var errAppRestartInterrupted = errors.New("app restart: interrupted turn")

// repairIncompleteTurns：§3.2.3 stuck busy 解除。某個 WSID 的最後一個 turn 未
// 完成時，經 Manager emit 一筆帶 WSID 的 stream_error，由 reducer 追發
// `state_change=failed` 結束該 turn。
//
// 「最後一個 turn 未完成」的唯一判定來源是 replay index 的 open turn 狀態——
// 它就是 audit 的重放結果（VerifyOrRebuild 剛把它與 events.jsonl 對齊過），
// 不另外實作一份 audit 尾掃描。
//
// **冪等**（§3.2.3 明文要求，crash 於修復中途、重啟重跑不得疊加）由同一個
// 判定來源保證，不需要額外的「末筆是不是 app-restart stream_error」比對：
// 補上的 stream_error 會導出 terminal `state_change=failed`，turn boundary 狀
// 態機看到它就把該 WSID 的 turn 收掉。所以修復過的 WSID 下一次啟動不再有
// open turn（不論是同一個 process 內重跑，或 crash 後重啟——後者由
// VerifyOrRebuild 重掃 audit 得到相同結論）。
//
// 逐 WSID 的失敗不中斷其他 WSID（errors.Join 收集）：一個 session 的 slot 出
// 問題不該讓其他 session 停在未完成 turn。WSID 排序後處理，讓多 session 的
// 修復事件順序穩定、可重現。
func (a *App) repairIncompleteTurns(entries []wsregistry.Entry) error {
	a.startupStep("detect_incomplete")

	var incomplete []wsregistry.Entry
	for _, e := range entries {
		if _, open := a.replayIndex.OpenTurnStart(e.WSID); open {
			incomplete = append(incomplete, e)
		}
	}
	if len(incomplete) == 0 {
		return nil
	}
	slices.SortFunc(incomplete, func(x, y wsregistry.Entry) int { return strings.Compare(x.WSID, y.WSID) })

	a.startupStep("emit_stream_error")
	var errs []error
	for _, e := range incomplete {
		if err := a.manager.Emit(appcore.WSID(e.WSID), contract.Event{
			Provider: contract.Provider(e.Provider),
			Kind:     contract.KindStreamError,
			Err:      errAppRestartInterrupted,
			Raw:      []byte(`{"source":"app_restart_repair"}`),
		}); err != nil {
			errs = append(errs, fmt.Errorf("wsid=%s: %w", e.WSID, err))
		}
	}
	a.audit("startup_repaired_incomplete_turns",
		map[string]any{"count": len(incomplete) - len(errs), "failed": len(errs)})
	return errors.Join(errs...)
}

// ---- M1.5：重啟恢復與 NewSession ----

// failLoudRestore：restore commit 失敗的凍結語意（plan D6 第三輪 P1-2）——
// session 保持 active、呼叫照樣成功，僅以 stream_error fail loud。
func (a *App) failLoudRestore(p contract.Provider, err error) {
	a.emit("workbench:event", contract.Envelope{
		EventID: contract.NewULID(time.Now()), TS: time.Now().UTC().Format(time.RFC3339Nano),
		Provider: string(p), Kind: string(contract.KindStreamError),
		Error: "restore store: " + err.Error(),
	})
	a.audit("restore_store_error", map[string]any{"provider": string(p), "error": err.Error()})
}

// commitClaudeResume：claude init 抵達時 commit resumeSessionID。guard：
// (1) host 仍是該 WSID 目前登記的 host（late init 於 NewSession 之後 → 指標
// 不符、不寫）
// (2) 該 WSID 的 session 已 accepted（init-before-Accept 只暫存於 host.sessionID，
//
//	由 StartSession Accept 成功後補 commit）。
func (a *App) commitClaudeResume(host *sessionHost, sessionID string) {
	if host == nil || a.hostFor(host.wsid) != host || !a.manager.IsActive(host.wsid) {
		return
	}
	if a.wsReg == nil {
		return
	}
	// 已 tombstone／entry 不存在由 SetResume 在 store mutex 內拒絕（全序，
	// 不是 check-then-act）——見 noteRegistryWriteResult。
	a.noteRegistryWriteResult(host.wsid, contract.ProviderClaude, "set_resume",
		a.wsReg.SetResume(string(host.wsid), sessionID))
}

// RestoreViews：provider-keyed 的 view 重放來源（唯讀——不 spawn provider、
// 不回寫 audit）。
//
// **Task 26 之後前端不再呼叫它**：session 清單改由 ListSessions（registry 權威）
// 提供，transcript 改由 §3.8 的 LoadTurnsBefore 以 WSID 視窗化載入；`frontend/src`
// 對它零引用，連 makeBindings 都沒有轉發。
//
// 保留的理由僅有一個且要說準：它是 M1.5 恢復語意測試的既有唯讀出口（Go 端數處
// **測試**引用），刪掉會連帶重寫那一組。它**不是** resume 的讀取端——M3b per-WSID
// writer 之後 production 的 resume 讀取走 registryResume(wsid)（該 WSID 自己的
// registry entry），`a.restore.Get(...)` 與 providerResumeFallback 都已不在那條
// 路徑上（後者已移除）。restore.json 現在只剩 legacy 遷移與升級 backfill 兩個
// 消費者，本方法可在 M3b 收尾時直接刪除。
// RestoreViews：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
//
// **簽章加上 error**（reviewer 2026-08-20）：它讀的是 startup 才發布的
// a.restore，而 Wails 的 OnStartup 與 bindings 會並行——啟動期呼叫會 nil pointer
// panic。加了 error 之後，「還沒 ready」才有辦法據實回報；回一個空 map 假裝沒有
// 待還原的 view 是更糟的謊。
func (a *App) RestoreViews() (map[string]RestoredView, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.restoreViews()
}

func (a *App) restoreViews() (map[string]RestoredView, error) {
	out := map[string]RestoredView{}
	for _, p := range []string{"claude", "codex"} {
		e := a.restore.Get(p)
		out[p] = RestoredView{
			Envelopes:       replayViewWindow(a.eventsPath(), p, e.ViewStartEventID),
			ResumeSessionID: e.ResumeSessionID,
			TaskID:          e.TaskID,
		}
	}
	return out, nil
}
