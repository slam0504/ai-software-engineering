本輪需修正：r2 #1 的送出保留互斥已靜態確認修妥；r2 #2 仍有真正 teardown 失敗後釋放名額的漏洞；r2 #3 已限制持續寫入，但會遺失持久化的 turn 收尾資訊。

- 階段：`wave2-track-d-p3`，第 3 輪，D4 資源 admission control。
- 基準 SHA：`ffed3ad8fc2880cd55b5193c6048cec3be63b575`
- 受審 SHA：`ebab0b6911894db8d7fde0466e249e7027bd3969`
- 審查依據：git-branch-workflow 草案 4.4、backlog 第 454–460 行、指定 r2 審查紀錄與交接紀錄。
- 已確認 HEAD 等於受審 SHA、基準為其祖先；審查前後工作目錄皆無變更。全程未修改檔案或執行 git 寫入。

**問題清單**

以下為實際程式路徑的靜態判定，尚未動態重現。

1. **[P2] 真正 teardown 失敗後，下一次 sweep 會把 Manager idle 當成暫停成功，失去清理重試能力並釋放名額。**

   [pump.go:113](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/appcore/pump.go:113) 在 `teardown()` 回傳錯誤後，仍無條件執行 `FinishEndSession`，使 Manager 進入 idle。第一次 sweep 雖然透過 `CancelPark` 保留 admission 名額，但下一次 `IdleParkFlow` 收到 `ErrNoSession` 就直接成功返回，隨後 [app_admission.go:181](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_admission.go:181) 執行 `CommitPark`，不會再次清理。

   此路徑不能保證 provider 資源已釋放：[pump.go:57](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/appcore/pump.go:57) 明確允許 terminate 後仍未 quiesce，以 `Exited:false` 收尾；[app_claude.go:310](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_claude.go:310) 隨後仍移除 host。若資源尚存，後續 sweep 就可能錯誤釋放其名額。

   新測試在 [app_taskrun_test.go:2281](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_taskrun_test.go:2281) 於取得 Manager 暫停權及 teardown **之前**注入失敗，因此沒有涵蓋上述路徑。

   應保留可重試的清理狀態與資源識別，只有確認資源已釋放才提交 parking。需補真正 teardown 失敗／清理未完成後連續兩次 sweep 的測試，驗證名額不被提前釋放且能再次嘗試清理。

2. **[P2] Log 超限後連 terminal state-change 都被抑制，已完成的 turn 會在持久化重播中留下未完成狀態。**

   [app_admission.go:100](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_admission.go:100) 對所有帶 WSID 的 envelope 使用相同抑制政策。超限後，`result`、`stream_error` 衍生的 `state_change=done|failed` 也不寫入，並回傳零值 receipt；[manager.go:959](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/appcore/manager.go:959) 因此略過索引更新。

   若 canonical user message 已落盤，之後輸出才觸及上限，replay index 就無法收到結束 turn 的唯一邊界。既有契約在 [index.go:368](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/replayindex/index.go:368) 明定只有 terminal state-change 才關閉 turn。UI／reducer 即使正常完成，持久化資料仍保持 open；下次啟動會由 [app_session_restore.go:519](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_session_restore.go:519) 將其當成重啟中斷，補成 failed。

   獨立 `audit.jsonl` 的超限通知沒有參與這個收尾契約，不能取代 terminal boundary。應在有界預算內保留必要的收尾事件與截斷標記，並補測「user message 已保存 → 超限 → 正常完成 → Flush／重建／重啟」，確認不殘留 open turn，也不被誤修復為中斷。

**r2 修正與 D4 驗收核對**

| 核對項目 | 本輪判定 |
|---|---|
| r2 #1：active session 送出保留與 parking 互斥 | 靜態確認修妥。所有 ticket 均增加 `pendingTurns`；parking 各入口共同排除 pending／parking，commit、rollback 冪等釋放。 |
| r2 #2：兩階段 parking、原子暫停權、失敗保留與重試 | 部分修妥。Manager 鎖內檢查 phase、submission、turn 狀態，busy／競爭失敗保留名額；真正 teardown 失敗仍有問題 1。 |
| r2 #3：三條 log 路徑寫入前有界抑制並保留稽核與收尾 | 已接入寫入前檢查、超限鎖存與獨立稽核；持久化收尾仍有問題 2。 |
| 每 provider session 上限 | 已接入建立、喚醒與還原路徑；parking 失敗時的計數可靠性受問題 1 影響。 |
| CPU／RSS 警示 | 採樣、警示與生命週期監控已接入；self-process 用量明確標示 partial／unknown，未假稱涵蓋子行程。 |
| Context 長度與 log 體積上限 | Context 檢查保留；log 抑制機制存在，但收尾完整性未達標。 |
| Evidence runner 併行上限 | 兩個入口共用 admission slot，取得後安排 `defer Release`；token 以 `sync.Once` 防止重複釋放。 |

未發現本輪差異新增明確的鎖順序循環；這不等於已動態證明沒有競態或死結。Backlog 與基準完全一致，未發現無關功能擴張；本輪新增 Manager、pump 與 wirelog 變更直接服務 D4。

**本次實際驗證結果**

| 檢查 | 結果 |
|---|---|
| HEAD、基準祖先關係、工作目錄狀態 | 通過 |
| 指定 SHA 差異的 `git diff --check` | 通過 |
| 變更 Go 檔案的 `gofmt -l` | 無輸出，通過 |
| Backlog 與基準比較 | 無差異 |
| `vue-tsc --noEmit -p frontend/tsconfig.json` | 通過 |
| `npm --prefix frontend run typecheck:e2e` | 通過 |
| BDD traceability | 通過：8 features、71/71 active scenarios、162 mappings |
| `go test -race ./internal/appcore/... ./internal/wirelog/... -count=1` | 未啟動：唯讀環境拒絕建立 Go 工作目錄 |

**未驗證項目**

本次未完成 Go build／vet、Go 單元與 race 測試、binding AST 測試、D3／D2a／restore 動態回歸、前端單元測試、Vite build、Playwright E2E、Wails 打包及真實 provider 試跑。上述兩項問題未動態重現，亦未完成資源洩漏與死結驗證。

交接紀錄列出的測試通過結果屬執行者回報，本次未取得原始輸出，不視為獨立重驗結果。正式上限數值仍待 owner 裁決，本輪不將工程預設值視為產品配額核定。

**試跑觀察**

依 skill 的唯讀審查規則，Go 測試受阻後列為未驗證，未擴權執行。Git 查詢出現 macOS `xcrun` 暫存快取建立遭拒訊息，但 SHA、祖先、差異與狀態查詢成功返回。交接註明尚未推送；本紀錄綁定指定的本機受審 SHA，未核對遠端頂端。

審查結論：需修正