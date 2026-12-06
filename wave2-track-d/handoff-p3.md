# 交接紀錄：wave2-track-d-p3-d4-admission

- **目前狀態**：第 6 輪審查修正完成、待複審（分支：`feat/wave2-track-d-p3-d4-admission`，最新 SHA：`04189f979d8e3d661f45527a818cdb1bcbce0fc5`；第 5 輪 SHA：`39d060645923ce1aa275b9645f5f8ccb1c277629`；第 4 輪 SHA：`98d40c174a5912a412b8b122a6a083ba0c47ce79`；第 3 輪 SHA：`ebab0b6911894db8d7fde0466e249e7027bd3969`；第 2 輪 SHA：`495173fe1fc2b354dd13057bb76347b01c189feb`；第 1 輪 SHA：`268cd55848a2633fb38d12683f78117926c4b129`；未推送至遠端）
- **基準起點**：`feat/wave2-track-d`（`ffed3ad8fc2880cd55b5193c6048cec3be63b575`，含 `p1` D3 與 `p2` D2a）
- **相關連結**：規劃書 `docs/superpowers/plans/2026-12-05-wave2-track-d.md`（tag `wave2-track-d-plan-v1`）｜ 審查紀錄 `review-p3-r1.md`、`review-p3-r2.md`、`review-p3-r3.md`、`review-p3-r4.md`、`review-p3-r5.md`

## 1. 已做的決定
- **核心引擎與設計文件（D4）**：`internal/appcore/admission.go`、`internal/appcore/admission_test.go`、`internal/appcore/usage_unix.go`、`internal/appcore/usage_other.go` 與 `docs/architecture/d4-admission-control.md`。`AdmissionController` 不啟動背景 goroutine；所有限額數值維持可組態之工程暫定預設值（待 owner 裁決）。
- **第 2 輪修正（對應 `review-p3-r1.md` 問題 1–5 與問題 7；問題 6 之 prompt rate limit 非 backlog D4 原規格項目，依指示不實作）**：
  1. **[r1 #1] 送出檢查與確認分離（Check + Reserve / Commit / Rollback）**：`internal/appcore/admission.go` 新增唯讀 `CheckPromptTurn` 與保留型 `BeginPromptTurn` → `PromptTurnTicket`（`sync.Once` 冪等 `Commit()` / `Rollback()`），並新增 `pendingWake` / `pendingLogBytes` 保留狀態，保留期間不提前把 `parked` 狀態改寫為 `active`、亦不消耗永久 log 額度，但會佔用併發喚醒名額以防競速超限。`app_sessions.go`（`startSession`、`sendMessage`）與 `app_taskrun.go`（`startTaskRunSession`、`resumeTaskRunSession`）皆先做唯讀 `checkPromptTurn`，僅在取得 submit ownership 且確認 active host 存在後才 `beginPromptTurn` 並 `defer ticket.Rollback()`，僅於 `AcceptSubmit` 成功後 `ticket.Commit()`。修正 `app_taskrun_test.go` 舊斷言，補上失敗重試／log 拒絶不喚醒 parked session 與併發送出測試。
  2. **[r1 #2] `StartSession` 與 `ResumeTaskRunSession` 統一檢查完整 TaskRun context**：`app_sessions.go` 的 `startSession` 改為先呼叫 `prepareTaskRunResumeContext` 取得 `taskRunSettingsJSON`（若有），再以 `len(taskRunSettingsJSON) + len(prompt)` 進行完整 context 長度檢查，與 `StartTaskRunSession`／`ResumeTaskRunSession` 一致。補上回歸測試驗證 prompt 單獨未超限但加上 TaskRun settings 後超限時，兩個入口皆一致拒絕。
  3. **[r1 #3] `loadSessionRegistry` 還原流程強制執行 admission 上限與補償**：`internal/appcore/admission.go` 新增 `CheckRestoreBatch`，`app_session_restore.go` Pass 1 先驗證整體還原批次是否超過 `AdmissionController` per-provider 上限（超限則寫入 `session_registry_admission_rejected` audit、一筆都不還原並回傳包裹 `ErrAdmissionRejected` 之錯誤）；Pass 2 先執行 `AdmitSession` 再 `RestoreDormant`，任何錯誤皆逆序回滾該輪已還原 slot（`RemoveSession` + `ReleaseSession`），確保 Manager 內每個可操作 session 100% 受 `AdmissionController` 追蹤。補上「2 筆 session、cap=1 拒絕且零未追蹤 session」及「`RestoreDormant` 失敗補償 `ReleaseSession`」測試。
  4. **[r1 #4] TaskRun rollback 僅於 `manager.RemoveSession` 成功後釋放 admission**：`app_taskrun.go` 抽出 `rollbackTaskRunWSID`，檢查 `manager.RemoveSession(w)` 回傳錯誤，僅在 `remErr == nil` 時呼叫 `ReleaseSession(w)`；失敗時保留 admission 追蹤、記錄 `taskrun_rollback_remove_failed` audit，並透過 `errors.Join` 回傳錯誤。補上 `RemoveSession` 失敗時 admission 仍維持追蹤之測試。
  5. **[r1 #5] 落實實際 session log／wire log 寫入量上限與 `StartTaskRunSession` 初始 log 檢查**：
     - `internal/appcore/admission.go` 新增 `ObserveSessionLogBytes`（於實際磁碟／wire log 寫入後累加真實位元組數，避免單次大型輸出超限後累計計數停滯導致後續小 prompt 繞過）與 `SessionLogBytes`。
     - `app_admission.go` 新增 `admissionAuditSink`（包裝 `openStateWriters` 與 `newTestAppIn` 的 `Manager` `AuditSink`，於 `<stateDir>/events.jsonl` 寫入成功後依 `receipt.EndOffset - receipt.StartOffset` 呼叫 `observeSessionLogBytes`）；`app_claude.go` 於 `rec.Line(ev.Raw)` 成功後記錄 `len(ev.Raw)+1`；`internal/wirelog/wirelog.go` 新增 `SetOnWrite`（於釋放 `g.mu` 後回呼）並於 `app_codex.go` 接入 `<stateDir>/wire-logs/*.jsonl` 已歸屬 frame 寫入量；首次超限寫入 `admission_log_limit_exceeded` audit 與 `admission:log-limit-exceeded` UI 事件。
     - `app_taskrun.go` `startTaskRunSession` 納入 `CheckLogBytes(int64(len(prompt)))` 與 `BeginPromptTurn`/`Commit`/`Rollback`。
     - 更新 `docs/architecture/d4-admission-control.md` 明確定義受限 log 範圍與觸發點，並補上「小 prompt + 大量 provider 輸出觸及上限後後續 turn 被拒」與「`StartTaskRunSession` 初始 log 檢查」測試。
  6. **[r1 #7] 接入 Idle parking（`ParkIdle` + `OnPark`）與 CPU/RSS 警示（`EvaluateUsage`）至 App 生命週期**：
     - `app_admission.go` 提供 `sweepAdmission`、`onSessionParked`（寫入 `admission_session_parked` audit、發送 `admission:session-parked` 事件，並在 session 非 `turnInFlight` 且存在 live host 時安全經 `endSessionFlowForWSID` 暫停閒置 host）、`sampleUsage`（預設走 `appcore.SampleProcessUsage` 明確標記 `partial`/`unknown`，可注入 `setUsageSampler`）、`emitUsageWarningsIfChanged`（寫入 `admission_usage_warning` audit 與 `admission:usage-warning` 事件，依指標／狀態去重避免輪詢洗版），以及綁定 `startupAfterWriters` → `shutdown` 步驟 2 乾淨收斂的 `startAdmissionMonitor` / `stopAdmissionMonitor`（維持 `shutdownStep` 凍結總序不變）。
     - `app_taskrun.go` `admissionStatus()` 觸發 `sweepAdmission()` 並透過向後相容可選欄位 `AdmissionSnapshotDTO.LastUsage`（同步更新 `frontend/wailsjs/go/models.ts` 與 `frontend/src/types.ts`）反映最新水位與 parked 狀態。
     - 補上決定性時鐘觸發 idle parking（含 host suspend、audit 與 UI 事件）及注入 usage sampler 觸發 CPU/RSS 警示並驗證監控生命週期收斂的 App 整合測試。

- **第 3 輪修正（對應 `review-p3-r2.md` 全部 3 項 P2 問題）**：
  1. **[r2 #1] Active session 送出保留（`pendingTurns`）與 idle parking 嚴格互斥**：`internal/appcore/admission.go` 新增 `pendingTurns` 計數；不論 session 原為 `active` 或 `parked`，`BeginPromptTurn` 簽發 `PromptTurnTicket` 即遞增 `pendingTurns`，`Commit()`／`Rollback()`（`sync.Once`）遞減；`ParkIdle`、`IdleCandidates`、`BeginParkIdle`、`TryBeginPark` 一律跳過 `pendingTurns > 0` 或 `parking` 之 session。補齊決定性時鐘與 barrier 交錯測試 `TestAdmissionActivePendingTurnBlocksParkingAndCommitsCleanly`。
  2. **[r2 #2] 兩階段 Parking 與 Manager 原子確認暫停權（保留失敗名額與重試能力）**：
     - `internal/appcore/admission.go` 新增 `IdleCandidates`、`BeginParkIdle`、`TryBeginPark`、`CommitPark`、`CancelPark` 與 `parking` 狀態：`parking` 期間保留 active 名額不提前釋放 cap，且阻止與 `BeginPromptTurn`/`Touch` 的競態。
     - `internal/appcore/manager.go` 新增 `BeginIdleParkSession`（於 `m.mu` 鎖內一次驗證 phase、無進行中 submission 與 `!turnInFlight`，消除 `manager.State` 與 `endSessionFlowForWSID` 之間的 TOCTOU 競態，涵蓋無 external busy callback 的 Claude 路徑），`internal/appcore/pump.go` 新增 `IdleParkFlow`。
     - `app_admission.go` 以 `parkIdleSessions` / `suspendIdleSession` 取代原本先 park 後 suspend 的 `OnPark` 模式：僅在無 live host（`ErrNoSession`）或暫停成功後才 `CommitPark` 釋放 active 名額並寫入 `admission_session_parked`／UI 事件；若為 busy、取得暫停權競爭失敗或 suspend 失敗，一律呼叫 `CancelPark` 保留 active 名額與重試能力。補齊 `TestManagerBeginIdleParkSessionAtomicChecks`、`TestAdmissionTwoPhaseParkingCapPreservationAndCancelRetry` 與 `TestAdmissionIdleParkSafetyBusyFailureAndRace_D4`（長忙 turn、suspend 失敗重試、idle 檢查後插入新送出不終止新 turn）。
  3. **[r2 #3] 當前 turn 實際 log 體積寫入前檢查與有界抑制（保留稽核與收尾）**：
     - `internal/appcore/admission.go` 新增 `TryObserveSessionLogBytes`、`LogObserveResult` 與 `logExceeded` latch（及 `SessionLogExceeded`）：當 `MaxLogBytes > 0` 且加上本次寫入會超過上限時，拒絕該次成長並鎖存超限狀態，僅於首次超限發出 `admission_log_limit_exceeded` 稽核與 `admission:log-limit-exceeded` UI 事件，並阻斷後續 turn。
     - 於三條受追蹤路徑落實寫入前抑制：`events.jsonl`（`app_admission.go` `admissionAuditSink` 預測序列化長度並抑制超限寫入，且 `Manager.writeAndEmitLocked` 僅於 `receipt.EventID != ""` 時餵給 `TurnIndex`，確保不破壞 `replayindex` 或 `AuditErr()` 且不阻斷 reducer `StateDone` 與 `audit.jsonl`）、`recordings/*.ndjson`（`app_claude.go` 於 `rec.Line` 前檢查 `len(ev.Raw)+1`）、`wire-logs/*.jsonl`（`internal/wirelog/wirelog.go` 新增 `SetBeforeWrite` 於釋放 `g.mu` 後／寫入前檢查並由 `app_codex.go` `newWireGeneration` 接線，超限後不成長檔案、不推進 frame 亦不觸發 error latch）。
     - 同步更新 `docs/architecture/d4-admission-control.md`，並補齊 `TestAdmissionTryObserveSessionLogBytesBounded`、`TestGenerationBeforeWriteSuppressesOverLimitWithoutBreakingFinalize` 與 `TestAdmissionRealLogVolumeAndStartTaskRunInitialLogCheck_D4`（以 `os.Stat` 驗證超限後繼續輸出多筆大資料時三路徑皆停止成長且寫入 `admission_log_limit_exceeded`）。

- **第 4 輪修正（對應 `review-p3-r3.md` 全部 2 項 P2 問題）**：
  1. **[r3 #1] 真正 teardown 失敗／未 quiesce 時保留可重試清理狀態，不因 `ErrNoSession` 誤判為已暫停**：
     - `internal/appcore/pump.go` `IdleParkFlow` 於 `teardown()` 回錯時改呼叫 `CancelEndSession(w, tok)` 還原 Manager 至 live phase（不再無條件 `FinishEndSession`）。
     - `app_claude.go` 抽出 `runClaudeTeardown(host, requireConfirmedRelease)` 與 `claudeIdleParkTeardown(host)`：當 `requireConfirmedRelease == true` 且 `CloseSequence` 回錯或 `!ex.Exited` 時，不提前執行 `Finalize`（保留真實 exit 寫入機會）、不移除 host（保留 `a.hostFor(w)` 與未釋放 broker／socket）、不發 `session:done`。`runClaudeTeardown` 與 `app_codex.go` `codexTeardown` 僅在實際取走並釋放 host 時同步清除 `clearPendingParkCleanup`。
     - `app.go` 與 `app_admission.go` 新增 `pendingParkCleanup` 與 `suspendIdleSession` 殘留目標檢查：當 `IdleParkFlow` 遇 `ErrNoSession` 未執行 `teardown` 但仍有 `hostFor(w)` 或 `pendingParkCleanupFor(w)` 時，仍必須執行清理（Codex 亦先做 `busyCheck`），確認釋放前不得回傳 `nil` 觸發 `CommitPark`。
     - 補齊 `TestIdleParkFlowTeardownFailureCancelsEndingAndRetries` 與 `TestAdmissionIdleParkSafetyBusyFailureAndRace_D4` 子測試（`real_teardown_failure_unquiesced_retains_cap_and_retries_across_sweeps`、`residual_cleanup_target_retried_even_when_manager_reports_err_no_session`）。
  2. **[r3 #2] Log 超限後在有界預算內保留 terminal `state_change` 收尾事件，維持 `replayindex` turn 收尾契約**：
     - `app_admission.go` `admissionAuditSink.Write` 與 `app.go`（`admissionTerminalAfterExceed`）在 `MaxLogBytes` 超限後繼續抑制高頻非收尾事件（deltas、assistant/tool output 等）寫入 `events.jsonl`，但對 terminal `state_change`（`KindStateChange` 且 `State` 為 `done` 或 `failed`）於每個超限 session 至多放行 1 筆寫入 `events.jsonl` 並回傳真實非零 `AppendReceipt`，讓 `Manager.writeAndEmitLocked` 正常呼叫 `Index.Observe` 關閉 turn。
     - 同步更新 `docs/architecture/d4-admission-control.md` 與調整 `TestAdmissionRealLogVolumeAndStartTaskRunInitialLogCheck_D4` 對單筆 terminal `state_change` 界限的斷言（`<= 1024+512` 且後續輸出不成長），並新增端到端回歸測試 `TestAdmissionLogTerminalStateRestart_D4`（canonical user message 落盤 → 大輸出觸及 `MaxLogBytes` → 後續 delta 寫入受抑制 → `state_change=done` 落盤 → `Flush`、`restoreSessions` 跨重啟與移除 `replay-index` 後全量重建，驗證無 open turn 且不被誤修為重啟中斷 `failed`）。

- **第 5 輪修正（對應 `review-p3-r4.md` 全部 1 項 P2 問題）**：
  1. **[r4 #1] `CleanupIncomplete=true` 不可當成資源已釋放，且背景 reaper 收尾在清理未確認完成時保留待重試狀態**：
     - `internal/proc/proc.go` 新增 `Proc.RetryGroupCleanup()`、`internal/claude/session.go` 新增 `Session.RetryCleanup()`：主行程已退出但前次 cleanup 預算耗盡時，重探 process group（`-pgid`）、若仍存活則補送 `SIGKILL` 再探測，僅於 `ESRCH` 確認消失時回傳 `true`（`EPERM`／其他 errno 維持未確認）。
     - `app_claude.go`（`runClaudeTeardown`／`claudeRetryCleanup`）明確區分「主行程已回收（`ex.Exited`）」與「資源清理已確認完成（`confirmedRelease := err == nil && ex.Exited && !ex.CleanupIncomplete`）」：
       - 嚴格 idle teardown（`requireConfirmedRelease == true`）遇 `CleanupIncomplete` 時先透過 `claudeRetryCleanup` 重試確認；若 `!confirmedRelease`（含 `Exited: true, CleanupIncomplete: true`），標記並保留 `pendingParkCleanup`、不移除 host、回傳明確錯誤，使 `IdleParkFlow` 呼叫 `CancelEndSession`、`parkIdleSessions` 呼叫 `CancelPark` 保留 active 名額而不呼叫 `CommitPark`。
       - 非嚴格收尾路徑（`requireConfirmedRelease == false`，包含背景 reaper 與 `EndSession`／`NewSession`／`forcedShutdown`）僅在 `confirmedRelease` 成立時呼叫 `clearPendingParkCleanup`；若 `!confirmedRelease`（如 `CleanupIncomplete: true`），改為保留／標記 `pendingParkCleanup`，並在 `sessionHost` 新增 `disposeOnce` 避免重試確認時重複關閉 broker 或重發 `session:done`。
     - `app_admission.go` `suspendIdleSession` 確保不以新 host 覆蓋既有的不同殘留 `pendingParkCleanup` 目標，並在主目標釋放後補清任何殘留 `pendingParkCleanupFor(w)`；`app_sessions.go` `removeSession` 於明確移除 session 並 `ReleaseSession(w)` 後清除 `pendingParkCleanup(w, nil)`。
     - `app.go` 新增測試注入 hook `hookClaudeWaitExit` 與 `hookClaudeRetryCleanup`（production 恆為 `nil`）；補齊 `TestProcRetryGroupCleanup`、`TestSessionRetryCleanupConfirmedAfterExit`，以及 `app_taskrun_test.go` 兩組回歸子測試（`exited_cleanup_incomplete_strict_idle_teardown_retains_cap_and_pending` 與 `idle_teardown_failure_then_reaper_cleanup_incomplete_retains_pending_and_retries_across_sweeps`）。

- **第 6 輪修正（對應 `review-p3-r5.md` 全部 2 項 P2 問題）**：
  1. **[r5 #2] `pendingParkCleanup` 改為 per-WSID 追蹤多個未確認釋放 host（`map[appcore.WSID][]*sessionHost`）**：
     - `app.go`、`app_admission.go` 將 `pendingParkCleanup` 改為 `map[appcore.WSID][]*sessionHost`；`markPendingParkCleanup` 依指標去重追加、絕不覆寫同一 WSID 既有的舊待清理 host；`clearPendingParkCleanup` 僅移除指定 `host`（slice 變空時刪除 map entry），移除原本 `host == nil` 批次清空分支。
     - `app_admission.go` 抽出 `strictHostTeardown`、`runTrackedHostTeardown` 與 `drainPendingParkCleanup`，在 `suspendIdleSession` 逐一重試該 WSID 的所有 pending hosts，個別清除已確認釋放者、保留未確認者，僅於全部清空時才回傳 `nil` 允許 `CommitPark` 釋放名額。
     - 補齊 `TestAdmissionIdleParkSafetyBusyFailureAndRace_D4/multi_generation_pending_cleanup_preserves_older_host_across_sweeps`（host A 背景收尾保留 pending A → 同 WSID 建立 host B → B teardown 不完整保留 pending B → B reaper 收尾後僅確認 B 釋放並 sweep，驗證 A 仍留在 pending、名額未釋放、未進入 parked → 確認 A 後 sweep，驗證兩者皆清且成功 park 釋放名額）。
  2. **[r5 #1] `removeSession` 釋放名額前確認所有殘留 `pendingParkCleanup` 資源已釋放**：
     - `app_sessions.go` `removeSession` 於 `teardown` 階段（`endSessionFlowForWSID` 之後、早於 `tombstone_persist` 與 `decrement_count`/`ReleaseSession`）呼叫 `drainPendingParkCleanup(w, p)`；若仍有未確認釋放的殘留目標，立即回傳錯誤並保留 Manager slot、admission 名額與 `pendingParkCleanup` 追蹤，同時刪除原本 `ReleaseSession` 後的 `clearPendingParkCleanup(w, nil)`。待所有殘留目標確認釋放後再次呼叫 `RemoveSession` 即可完成移除並釋放名額。
     - 補齊 `TestAdmissionRemoveSessionRetainsCapAndPendingUntilCleanupConfirmed_D4`（背景收尾留下 pending、Manager 已 idle → 呼叫 `RemoveSession` 失敗且保留名額與 pending → 確認釋放後再次 `RemoveSession` 成功移除、清空 pending 並釋放名額）。

## 2. 已驗證／未驗證
- **已驗證**（皆於 worktree `/Users/eason/playground/project/ai-software-engineering-wave2-s3` 對最新 commit `04189f979d8e3d661f45527a818cdb1bcbce0fc5` 實跑通過）：
  - `test -z "$(gofmt -l .)"` → 通過（exit code 0）
  - `go build ./... && go vet ./...` → 通過（exit code 0）
  - `go test -race ./internal/appcore/... ./internal/wirelog/... ./internal/replayindex/... ./internal/proc/... ./internal/claude/... -count=1` → 通過（exit code 0，`appcore 2.121s`、`wirelog 4.297s`、`replayindex 14.384s`、`proc 22.745s`、`claude 2.182s`）
  - `go test -race -run 'TestAdmission|TestEveryBindingIsClassifiedAndHonoursItsShape|TestOnlyThinWrappersAdmit|TestReadyAckRollback|TestAudit|TestVerifyAuditLog_D2a|TestAppTCA|TestRestore|TestWire|TestRemove' . -count=1` → 通過（exit code 0，`48.947s`）
  - `npm --prefix frontend run test` → 通過（exit code 0，`50 files / 729 tests passed`）
  - `npm --prefix frontend run build` → 通過（exit code 0，`vue-tsc --noEmit && vite build`，`7.51s`）
  - `npm --prefix frontend run typecheck:e2e` → 通過（exit code 0）
  - `node .github/scripts/check-bdd-trace.mjs` → 通過（exit code 0，`BDD traceability OK: 8 features, 71/71 active scenarios covered, 162 test mappings.`）
  - `git diff --check ffed3ad8fc2880cd55b5193c6048cec3be63b575...HEAD` → 通過（exit code 0）
- **未驗證**：
  - 尚未執行全量 `go test -race ./... -count=1`、Playwright 瀏覽器 E2E（`npm --prefix frontend run test:e2e*`）與 `wails build` 打包，留待整合者於 4.6 整合驗證執行。
  - 未推送至遠端，且未在紀錄 worktree 執行 `git commit`。

## 3. 下一步
1. 整合者送交 Codex 唯讀第 6 輪複審 `feat/wave2-track-d-p3-d4-admission`（受審 SHA：`04189f979d8e3d661f45527a818cdb1bcbce0fc5`，基準 SHA：`ffed3ad8fc2880cd55b5193c6048cec3be63b575`）。
2. 複審通過後依 4.5 squash 合併進 `feat/wave2-track-d`、執行 4.6 整合驗證並推進 `wave2-track-d-p4`。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- Worktree 內沿用 `frontend/node_modules` 與 `npm --prefix frontend run build` 產生之 `frontend/dist/`（皆已 `.gitignore`，不進 git）。
