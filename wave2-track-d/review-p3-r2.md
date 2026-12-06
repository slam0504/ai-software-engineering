本輪需修正：仍有 parking 與送出交錯造成名額低估的競態、未成功 suspend 卻釋放名額，以及 log 超限後仍持續寫入的問題。

- 階段：`wave2-track-d-p3`，第 2 輪，D4 資源 admission control。
- 基準 SHA：`ffed3ad8fc2880cd55b5193c6048cec3be63b575`
- 受審 SHA：`495173fe1fc2b354dd13057bb76347b01c189feb`
- 前次紀錄：[review-p3-r1.md](/Users/eason/playground/project/ai-software-engineering-records/wave2-track-d/review-p3-r1.md)
- 交接紀錄：[handoff-p3.md](/Users/eason/playground/project/ai-software-engineering-records/wave2-track-d/handoff-p3.md)
- 依草案 4.4 與 backlog D4 五項條件審查；依本輪指示，排除 r1 #6 的 prompt rate limit。
- 已確認 HEAD 等於受審 SHA、基準為其祖先，審查前後工作目錄皆無變更。全程未修改檔案或執行 git 寫入。

**問題清單**

以下為實際程式路徑的靜態判定與可重現交錯順序，未宣稱已完成動態重現。

1. **[P2] Active session 的送出保留未阻止 parking，成功送出後可能仍被計為 parked。**

   [admission.go:513](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/appcore/admission.go:513) 只排除 `pendingWake`，沒有排除 active session 正在進行的 prompt ticket；`BeginPromptTurn` 對原本 active 的 session 不設定 `pendingWake`，也不更新活動時間。

   因此可以出現：active session 取得 ticket → 到達 idle timeout → monitor 將其改為 parked 並釋放名額 → provider 啟動／送出成功 → ticket commit。[admission.go:961](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/appcore/admission.go:961) 只有 `reservedWake == true` 才恢復 active，這筆 ticket 因而不會恢復狀態。若 parking 發生在 host 發布前，hook 又會因沒有 host 直接返回，最後留下 live host 與 parked 計數。

   這會讓其他 session 使用已被錯誤釋放的名額。應明確追蹤所有進行中的送出保留，讓 parking 與送出保留互斥；不能在 commit 時無條件喚醒，因為名額可能已被其他 session 取得。需補決定性時鐘與 barrier 測試，涵蓋 active ticket、parking、成功 commit 的交錯。

2. **[P2] Parking 在確認可 suspend 前就釋放名額；busy 或競爭失敗後沒有恢復與重試。**

   [admission.go:517](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/appcore/admission.go:517) 先將 session 改為 parked，之後才執行 hook。[app_admission.go:150](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_admission.go:150) 發現 turn 仍在執行時直接返回，沒有恢復 active。只要一輪在 idle timeout 期間沒有產生受追蹤的 log，就可能被誤判為閒置；它仍持有 provider 資源，卻已不占 active 名額。往後 `ParkIdle` 會略過 parked session，該 host 即使稍後完成 turn，也不會再被自動 suspend。

   此外，`manager.State` 與 `endSessionFlowForWSID` 是分開取得狀態的操作。兩者之間可以完成另一筆送出；既有 `BeginEndSession` 只檢查 phase／submission ownership，沒有重新檢查 reducer 的 turn 狀態，而 Claude 路徑沒有 busy callback，因此可能用過期的 idle 判定終止剛開始的新 turn。

   應在 Manager 的同一受鎖操作中確認可暫停並取得暫停權，再協調 admission 狀態；失敗時保留名額及後續重試能力。需補長時間 busy、suspend 失敗，以及 idle 檢查後插入新送出的測試。

3. **[P2／驗收缺口] 已接入真實 log 計數，但仍沒有限制當前 turn 的 log 體積。**

   [app_claude.go:225](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_claude.go:225) 在寫入後才計數；[app_admission.go:65](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_admission.go:65) 收到超限結果後，只發出一次 audit／UI 通知。event sink 與 wire log 路徑同樣沒有停止、輪替或其他有界處置。

   因此，小 prompt 觸發持續大量輸出時，即使已超過 `MaxLogBytes`，當前 turn 仍可持續寫入。新增測試證明的是「超限後下一輪被拒絕」，尚不能證明 backlog 要求的 log 體積上限已落實。

   應對超限後的持續輸出提供有界處置，並保留必要的稽核及收尾資訊；測試應驗證超限後繼續輸出時，檔案成長受到限制。若要採用僅限制後續 turn 的政策，需另有明確裁決，不能直接等同於既定體積上限。

**r1 問題核對**

| r1 問題 | 本輪判定 |
|---|---|
| #1 失敗送出消耗額度／提前喚醒 | 各入口已加入 ticket commit／rollback，主要失敗補償已修正；但與 parking 交錯仍有問題，見本輪問題 1。 |
| #2 `StartSession` 完整 context 檢查 | 靜態核對已修正：先取得 TaskRun settings，再檢查 settings＋prompt；有對應回歸測試。 |
| #3 還原忽略 admission 拒絕 | 正常啟動路徑已修正：批次預檢、逐筆 admission、還原失敗補償與錯誤回報均已加入；有超限拒絕與補償測試。 |
| #4 TaskRun rollback 無條件釋放 | 靜態核對已修正：Manager 移除成功才釋放 admission；失敗保留追蹤並回傳合併錯誤，有對應測試。 |
| #5 未計入實際 log | 已接入 events、Claude recording 與 Codex wire log 寫入量；體積上限仍有本輪問題 3。 |
| #7 parking／usage 未接正式流程 | 已加入生命週期 monitor、usage sampler、audit／UI 警示及整合測試；parking 正確性仍有本輪問題 1、2。 |

其餘靜態核對結果：

- Evidence 兩個入口共用 admission slot，取得後立即安排 `defer Release`；token 以 `sync.Once` 防止重複釋放。
- 核心計數有 mutex 保護，snapshot 複製可變資料；`OnPark` 與 wire log observer 均在各自核心鎖外呼叫。已檢視路徑未發現明確的鎖順序循環，但未完成動態死結與資源洩漏驗證。
- `AdmissionStatus` 保留薄包裝形狀；DTO、Wails binding、adapter 與 mock 表面靜態一致，保留 `VerifyAuditLog`。
- backlog、D3 的 `internal/evidence`／`internal/gatepolicy`、D2a 的 `internal/audit`，以及 binding surface 測試檔均未修改。新增 lifecycle、provider log 與 wire log 變更直接服務 D4；靜態差異未發現無關功能擴張。

**本次實際驗證結果**

| 檢查 | 結果 |
|---|---|
| HEAD、基準祖先關係、工作目錄狀態 | 通過 |
| 指定 SHA 的 `git diff --check` | 通過 |
| 變更 Go 檔案的 `gofmt -l` | 無輸出，通過 |
| `vue-tsc --noEmit` | 通過 |
| `npm --prefix frontend run typecheck:e2e` | 通過 |
| BDD traceability | 通過：8 features、71/71 active scenarios、162 mappings |
| `go test -race ./internal/appcore/... -count=1` | 測試未啟動：唯讀環境拒絕建立 Go 工作目錄 |

**未驗證項目**

本次未完成 Go build／vet、Go 單元與 race 測試、binding AST 測試，以及 D3／D2a／restore 的動態回歸；亦未執行前端單元測試、Vite build、Playwright E2E、Wails 打包或真實 provider 試跑。上述併發交錯未動態重現，不能宣稱已確認沒有競態、死結或資源洩漏。

交接紀錄列出的測試通過結果屬執行者回報，本次未取得原始測試輸出，不視為獨立重驗結果。既有測試內容保留與靜態差異檢查，也不能代替回歸測試。

**試跑觀察**

依 skill 的唯讀審查規則，Go 測試受阻後列為未驗證，未擴權執行。Git 查詢出現 macOS `xcrun` 暫存快取建立遭拒訊息，但 SHA、祖先、差異與狀態查詢皆成功返回。交接紀錄註明尚未推送；本次結論綁定指定的本機受審 SHA，未核對遠端頂端。

審查結論：需修正