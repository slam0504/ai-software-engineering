# D4 資源 Admission Control 設計文件

> 狀態：工程機制實作完成（`internal/appcore/admission.go`、`internal/appcore/admission_test.go`）；**所有上限數值仍為可設定的工程暫定預設值，待 owner 正式裁決（`上限數值需 owner 裁決`）**。
> 對應追蹤：`docs/architecture/pre-m4-readiness-backlog.md`（`D4`，第 454–459 行）、`docs/architecture/external-references.md`（§0、§3.7）。

---

## 1. 背景與設計邊界

- `pre-m4-readiness-backlog.md`（`D4`）指出單一 idle Claude 子行程實測約 385 MB RSS，而「長對話、多工具、高頻輸出」尖峰尚未實測；在第三 provider／ACP 接入前，必須具備資源準入控制與警示機制。
- 依 `external-references.md` §0 與 §3.7：
  - **不沿用外部專案數值**：`DefaultAdmissionConfig()` 內的期限、上限與門檻皆為獨立訂定的可組態工程預設值，未照搬 `review-bridge` 預設值。
  - **明確區分機制與裁決**：`AdmissionController` 與組態結構為工程交付項；正式上限數值（`上限數值需 owner 裁決`）需經 owner 核定後才視為最終產品配額。
  - **顯式量測狀態（`known` / `partial` / `unknown`）**：採樣失敗、缺失、負值或 `NaN`/`Inf` 必須明確標記為 `unknown`（或部分觀測為 `partial`），**絕不把未知用量偽裝成 `0` 或健康狀態**。

---

## 2. 實作模組與五項 D4 能力

實作位於 `internal/appcore/admission.go`，以單一互斥鎖 `sync.Mutex` 保護所有狀態、**不建立任何背景 goroutine**，並透過注入 `Clock func() time.Time` 達成決定性測試。

| D4 驗收項目 | 型別 / 方法 | 行為摘要 |
|---|---|---|
| 1. 每 provider active session 上限 | `AdmissionConfig.DefaultMaxSessionsPerProvider`、`MaxSessionsPerProvider`、`AdmitSession`、`ReleaseSession` | 按 provider 分別計數 `active`（未 parked）session；達上限立即回傳包裝 `ErrAdmissionRejected` 的 `*AdmissionError`。可按 provider 個別覆寫上限。 |
| 2. Idle parking / suspend 追蹤與 hook | `IdleTimeout`、`OnPark`、`Touch`、`ParkIdle`、`IdleCandidates`、`BeginParkIdle`、`TryBeginPark`、`CommitPark`、`CancelPark`、`SessionState` | 比對 `now.Sub(lastActive) >= IdleTimeout` 時先排除任何持有進行中送出保留（`pendingTurns > 0`／`pendingWake`）或正在 `parking` 之 session。兩階段流程由 `IdleCandidates`/`TryBeginPark` 標記 `parking`（期間仍保留 active 名額且阻斷新 `BeginPromptTurn`/`Touch`），經 `Manager.BeginIdleParkSession`（單一 `m.mu` 鎖內原子驗證 phase、無進行中提交且 `!turnInFlight`）與 `IdleParkFlow` 執行清理；當 `teardown` 失敗或未確認退出／quiesce 時，`IdleParkFlow` 呼叫 `CancelEndSession` 還原 Manager 至 live phase 並保留 host／待重試清理目標，再呼叫 `CancelPark` 保留 active 名額，後續 sweep 即使遇 `ErrNoSession` 仍會重試該殘留清理目標，直到真正確認資源釋放才移除 host、`FinishEndSession` 與 `CommitPark`。 |
| 3. CPU / RSS 水位警示 | `UsageReading`、`MetricAvailability`（`known`/`partial`/`unknown`）、`EvaluateUsage`、`UsageReport` | 對 `CPUWarnPercent` 與 `RSSWarnBytes` 檢查水位。`unknown`（含未填寫狀態與非法負值/`NaN`）不作 0% 通過判定，寫入 `UnknownMetrics`；`partial` 寫入 `PartialMetrics`，且若已觀察到的下界已達水位仍發出 `WatermarkWarning`。只有全部指標皆為 `known` 且無警示時，`FullyKnownWithinLimits()` 才回傳 `true`。 |
| 4. Context 長度與 log 體積上限 | `MaxContextBytes`、`MaxLogBytes`、`CheckContextBytes`、`CheckLogBytes`、`RecordSessionLogBytes`、`ObserveSessionLogBytes`、`TryObserveSessionLogBytes`、`SessionLogExceeded`、`CheckPromptTurn`、`BeginPromptTurn` | 拒絕負值與超限輸入；`RecordSessionLogBytes` 先檢查 `int64` 溢位與累計總量是否超過 `MaxLogBytes`，超限時原子拒絕且不改動既有累計值；`TryObserveSessionLogBytes` 於實際磁碟／wire log 寫入前檢查並累加位元組數，若本次寫入會超過 `MaxLogBytes` 則拒絕該次寫入並鎖存 `logExceeded`，抑制超限後的持續落盤成長並阻斷後續 turn。 |
| 5. Evidence runner 併行上限 | `MaxConcurrentEvidenceRuns`、`AcquireEvidenceSlot`、`EvidenceSlotToken.Release`、`ActiveEvidenceSlots` | 併行數達上限時立即回傳 `*AdmissionError`（`ErrAdmissionRejected`）；`EvidenceSlotToken.Release()` 透過 `sync.Once` 保證冪等釋放、不發生雙重扣減或負數計數。 |

---

## 3. 可組態工程預設值（待 owner 裁決）

`DefaultAdmissionConfig()` 目前提供下列工程暫定預設值；所有欄位設為 `<= 0`（或 `RSSWarnBytes == 0`）時皆可視為停用該維度限制：

| 組態欄位 | 工程暫定預設值 | 說明與待裁決事項 |
|---|---|---|
| `DefaultMaxSessionsPerProvider` | `4`（對齊既有凍結常數 `appcore.MaxSessionsPerProvider`） | 單一 provider 預設 active session 上限；**待 owner 確認是否沿用或調整**。 |
| `MaxSessionsPerProvider` | 空 map（無個別覆寫） | 可為特定 provider（如 `claude`、`codex` 或未來第三 provider）設定獨立上限。 |
| `IdleTimeout` | `30m` | 閒置轉入 `parked`／觸發 suspend hook 的工程暫定門檻；**需 owner 裁決**。 |
| `CPUWarnPercent` | `80.0` | CPU 水位警示百分比；**需 owner 裁決**。 |
| `RSSWarnBytes` | `1 GiB`（`1024 * 1024 * 1024`） | 基於單一 idle Claude 子行程約 385 MB RSS 之暫定警示水位，尚未涵蓋尖峰實測；**需 owner 裁決**。 |
| `MaxContextBytes` | `512 KiB`（`512 * 1024`） | 單筆 context payload 上限；**需 owner 裁決**。 |
| `MaxLogBytes` | `16 MiB`（`16 * 1024 * 1024`） | 單次／單 session 累計 log 體積上限；**需 owner 裁決**。 |
| `MaxConcurrentEvidenceRuns` | `2` | 同時執行中的 evidence runner slot 上限；**需 owner 裁決**。 |

---

## 4. 併發安全與接線說明

1. **無背景 goroutine（核心隔離）**：`AdmissionController` 不啟動 ticker 或監看 goroutine，避免生命週期洩漏；週期性 `ParkIdle()` 與資源採樣由 `App` 生命週期管理的 `startAdmissionMonitor` / `stopAdmissionMonitor`（綁定 `startupAfterWriters` → `shutdown`，`shutdown` 步驟 2 停止並等待收斂）與 `sweepAdmission()` 驅動。hook（`OnPark`）一律於釋放 `AdmissionController.mu` 後執行，容許 hook 回呼 `Snapshot()` 或其他唯讀查詢而不死鎖。
2. **受限 log 範圍與寫入前有界抑制（保留稽核與收尾）**：
   - **範圍**：單一 session（以 `WSID` 為單位）之累計受限 log 體積涵蓋三條實際落盤路徑：
     1. `<stateDir>/events.jsonl`（`app_admission.go` 之 `admissionAuditSink` 包裝 `Manager` `AuditSink`，於寫入前依序列化行長檢查歸屬於 `WorkspaceSessionID` 的位元組數；超限後抑制一般／高頻輸出事件寫入 `events.jsonl`（不寫入零值 receipt 至 `replayindex` 亦不毒化 `Manager.AuditErr()`），但**在有界預算內保留每個超限 session 至多一筆 terminal `state_change`（`done` 或 `failed`）收尾事件**並回傳真實非零 `AppendReceipt`，使 `Manager.writeAndEmitLocked` 正常呼叫 `Index.Observe` 關閉 turn，確保 `replayindex` 不殘留 open turn、重啟還原亦不會誤修復為中斷）；
     2. `<stateDir>/recordings/<recordCase>.ndjson`（`app_claude.go` 於 `rec.Line(ev.Raw)` 寫入前檢查 `len(ev.Raw)+1` 位元組；超限後停止寫入 recording 檔案）；
     3. `<stateDir>/wire-logs/<wireLogID>.jsonl`（`app_codex.go` 經 `wirelog.Generation.SetBeforeWrite` 於寫入前檢查已歸屬 `wsid` 之預測寫入量；超限後不寫入該 frame、不推進 frame 編號亦不觸發 recorder error latch，未歸屬之 connection-level frame 與正常收尾 `Finalize` 不受阻斷）。
   - **觸發點與收尾保留**：三條路徑於寫入前呼叫 `tryObserveSessionLogBytes` → `TryObserveSessionLogBytes(wsid, predictedBytes)`；首次超限時寫入 `admission_log_limit_exceeded` 至獨立之 `audit.jsonl`（不受 `events.jsonl` 抑制影響）並發送 `admission:log-limit-exceeded` UI 事件。超限後既有進行中 turn 之 `Manager.emitLocked` 仍正常將事件遞交至 reducer（`StateDone`/`StateFailed`）與 UI，同時 `admissionAuditSink` 保留 terminal `state_change=done|failed` 落盤以維護 `replayindex` 的 turn 收尾契約；所有送出入口（`StartSession`、`SendMessage`、`StartTaskRunSession`、`ResumeTaskRunSession`）於送出前亦透過 `CheckPromptTurn` / `CheckLogBytes` 拒絕已超限 session 之後續 turn。
3. **送出檢查與確認分離（Check + Reserve / Commit / Rollback）與兩階段 Idle Parking**：
   - 送出前先執行唯讀 `CheckPromptTurn`（檢查完整 context 長度，其中 `StartSession`、`StartTaskRunSession` 與 `ResumeTaskRunSession` 統一以 `len(taskRunSettingsJSON) + len(prompt)` 計算、parked 喚醒名額、非 `parking` 狀態與累計 log 上限），**不**提前喚醒 parked session、**不**扣除 log 額度。
   - 取得 submit ownership（`BeginSubmit` / `BeginNewSessionSubmit`）且確認 active host 存在後，才呼叫 `BeginPromptTurn` 取得 `PromptTurnTicket`（`defer ticket.Rollback()`；不論 session 原為 `active` 或 `parked` 皆遞增 `pendingTurns` 並與 `BeginParkIdle`/`TryBeginPark` 嚴格互斥），僅在 `AcceptSubmit` 成功後執行 `ticket.Commit()`；失敗送出或重試一律回滾，不消耗額度亦不喚醒 parked session。
   - `sweepAdmission()` 透過兩階段 `IdleCandidates` → `TryBeginPark`（保留 active 名額）→ `Manager.BeginIdleParkSession` + `IdleParkFlow`（同一 `m.mu` 鎖內檢查 phase、submission ownership 與 `!turnInFlight`；若 teardown 失敗或未確認退出／quiesce，則以 `CancelEndSession` 還原 Manager、保留 host 與待重試清理目標，再 `CancelPark` 保留 active 名額）→ 確認釋放後才 `FinishEndSession` 與 `CommitPark`。
4. **與現有 `Manager` 關係與 `*App` 接線**：`Manager`（`internal/appcore/manager.go`）仍維持既有的 `MaxSessionsPerProvider = 4` slot reservation 不變量；`AdmissionController` 已接線至 `app.go`、`app_admission.go`（`sweepAdmission`、`onSessionParked` 安全暫停閒置 live host 與稽核／UI 事件、`sampleDefaultProcessUsage` 與 `admission_usage_warning` 警示出口）、`app_lifecycle.go`（監控生命週期與 sink 包裝）、`app_sessions.go`（`CreateSession`／失敗回滾／`RemoveSession` 釋放、`StartSession`／`SendMessage`）、`app_session_restore.go`（`loadSessionRegistry` Pass 1 `CheckRestoreBatch` 與 Pass 2 先 `AdmitSession` 後 `RestoreDormant`、失敗回滾並記錄 `session_registry_admission_rejected`，確保 Manager 內每個可操作 session 100% 受追蹤）、`app_evidence.go` 與 `app_taskrun.go`（`StartTaskRunSession`／`rollbackTaskRunWSID` 僅於 `RemoveSession` 成功時釋放 admission／`ResumeTaskRunSession`／`RunImplementationEvidence`／`AdmissionStatus`）。
5. **錯誤語意**：所有準入拒絕皆以 `errors.Is(err, appcore.ErrAdmissionRejected)` 辨識，並可透過 `errors.As(err, &ae)` 讀取 `Dimension`、`Current`、`Limit`、`Provider`、`WSID` 與 `Reason`。
